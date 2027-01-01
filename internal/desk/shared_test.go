package desk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/orchard-suite/graft/internal/host"
	"github.com/orchard-suite/graft/internal/hub"
	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/program/programtest"
	"github.com/orchard-suite/graft/internal/runtime/claude"
	"github.com/orchard-suite/graft/internal/store"
	"github.com/orchard-suite/graft/internal/toolshed"
	"github.com/orchard-suite/graft/internal/vantage"
)

// Runner runs the contract's runner in the fake sandbox, on the scripted
// agent, as a sandbox's engine does. With no secret its agent could not
// reach the model, so it refuses, as Claude Code does.
func (s boxEngine) Unpack(ctx context.Context, dir string, pack io.Reader) error {
	return claude.NewEngine(dir).Unpack(ctx, dir, pack)
}

func (s boxEngine) Runner(ctx context.Context, st claude.RunnerStart, in io.Reader, out io.Writer) error {
	if st.Token == "" && !st.Attach {
		return errors.New("not logged in: the runner was given no secret for the gate")
	}
	s.c.mu.Lock()
	s.c.runners = append(s.c.runners, st)
	s.c.mu.Unlock()
	if c, ok := in.(io.Closer); ok {
		stop := context.AfterFunc(ctx, func() { _ = c.Close() })
		defer stop()
	}
	if st.Key != "" {
		return s.c.keeper.Run(ctx, st, in, out, s.serve)
	}
	return s.serve(st, in, out)
}

// serve is the runner itself, on the scripted agent.
func (s boxEngine) serve(st claude.RunnerStart, in io.Reader, out io.Writer) error {
	dir := st.State
	if dir == "" {
		tmp, err := os.MkdirTemp("", "runner-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		dir = tmp
	}
	runner, agent := filepath.Join(dir, "runner"), filepath.Join(dir, "agent")
	for _, d := range []string{runner, agent} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	s.c.mu.Lock()
	tick := s.c.tick
	s.c.mu.Unlock()
	h := &host.Host{Person: st.Person, Kept: &host.Kept{Dir: runner}, Agent: &host.Scripted{Dir: agent, Tick: tick}}
	return h.Serve(in, out)
}

// packed lists what the hub keeps of a conversation's files.
func packed(t *testing.T, v *vantage.Fake, id string) []string {
	t.Helper()
	pack, err := v.KeptFiles(context.Background(), id)
	if err != nil {
		t.Fatalf("no files kept for %s: %v", id, err)
	}
	defer pack.Close()
	cmd := exec.Command("tar", "--zstd", "-tf", "-")
	cmd.Stdin = pack
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("the kept pack does not list: %v", err)
	}
	return strings.Fields(string(out))
}

// sharedLine is the hub's end of the shared line.
type sharedLine struct {
	down chan string
	up   chan string
	// takes is what the hub answers it takes beyond the contract's frames.
	takes []string
}

func (l *sharedLine) Commands(ctx context.Context, each func(string)) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case f := <-l.down:
			each(f)
		}
	}
}

func (l *sharedLine) Say(_ context.Context, lines []string) ([]string, error) {
	for _, f := range lines {
		l.up <- f
	}
	return l.takes, nil
}

// heard reads what came up the line until a frame matches, and answers it.
func (l *sharedLine) heard(t *testing.T, match func(map[string]any) bool) map[string]any {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case f := <-l.up:
			var m map[string]any
			if err := json.Unmarshal([]byte(f), &m); err != nil {
				t.Fatalf("not a frame: %q", f)
			}
			if match(m) {
				return m
			}
		case <-deadline:
			t.Fatal("the shared host never said it")
		}
	}
}

func re(id string) func(map[string]any) bool {
	return func(m map[string]any) bool { return m["re"] == id }
}

func eventOf(conversation, kind string) func(map[string]any) bool {
	return func(m map[string]any) bool {
		e, _ := m["event"].(map[string]any)
		return m["conversation"] == conversation && e != nil && e["kind"] == kind
	}
}

// The shared host runs each conversation's runner in a sandbox of its own,
// opened under a secret of its own for the person the hub reads back, and
// closes it when its session ends; it opens none for a conversation the
// hub says is another person's (ORC-0077 point 4). A sandbox is throwaway:
// the conversation's files and session go to the hub when it ends, and
// the next sandbox takes them back and goes on (ORC-0077 point 9).
func TestTheSharedHostRunsEachConversationInASandboxOfItsOwnForItsPerson(t *testing.T) {
	fx, boxes := conversationFixture(t)
	line := &sharedLine{down: make(chan string), up: make(chan string, 1000)}
	boxes.work = filepath.Join(t.TempDir(), "work")
	fx.d.line, fx.d.cfg.SharedHost, fx.d.cfg.WorkDir = line, true, boxes.work
	fx.vantage.PutShared(vantage.Shared{ID: "conv-a", Person: "ana@example.com", Open: true, BudgetUSD: 2})
	fx.vantage.PutShared(vantage.Shared{ID: "conv-b", Person: "ben@example.com", Open: true, BudgetUSD: 2})
	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		fx.d.workers.Wait()
	}()
	go fx.d.HostShared(ctx)

	hello := line.heard(t, func(m map[string]any) bool { _, ok := m["hello"]; return ok })
	if can, _ := json.Marshal(hello["can"]); string(can) != `["files","limits","rewind","fork","grow","secrets","model","effort","switch","persona","hold","watched"]` {
		t.Fatalf("the shared host's hello does not name what a chat does there: %v", hello)
	}
	if hello["person"] != "" {
		t.Fatalf("the shared host's hello names a person: %v", hello)
	}
	// The hub names the agent the hello said it runs as the conversation's template: that is Graft's own agent, no template.
	line.down <- `{"id":"c1","do":"start","conversation":"conv-a","person":"ana@example.com","name":"","template":"claude-code"}`
	started := line.heard(t, re("c1"))
	if started["ok"] != true || started["session"] == "" {
		t.Fatalf("the start was not taken: %v", started)
	}
	// A quiet chat lets its sandbox go soon, though the stray sweep waits longer.
	boxes.mu.Lock()
	idle := boxes.runners[len(boxes.runners)-1].IdleSeconds
	boxes.mu.Unlock()
	if idle != int(chatRest/time.Second) || chatRest > 2*time.Minute || fx.d.cfg.SandboxIdle <= chatRest {
		t.Fatalf("a chat's sandbox rests after %ds with the sweep's idle of %s; want %s", idle, fx.d.cfg.SandboxIdle, chatRest)
	}
	line.down <- `{"id":"c2","do":"send","conversation":"conv-a","turn":"t1","message":"m1","words":"Reply with exactly this one word and nothing else: FIG"}`
	line.heard(t, re("c2"))
	if e := line.heard(t, eventOf("conv-a", "turn.ended")); e["event"].(map[string]any)["outcome"] != "done" {
		t.Fatalf("the turn did not end done: %v", e)
	}
	if err := os.WriteFile(filepath.Join(boxes.work, "notes.txt"), []byte("kept"), 0o644); err != nil {
		t.Fatal(err)
	}
	line.down <- `{"id":"c3","do":"start","conversation":"conv-b","person":"ana@example.com","name":""}`
	if r := line.heard(t, re("c3")); r["ok"] != false || r["why"] != "failed" {
		t.Fatalf("a conversation the hub says is another person's was opened: %v", r)
	}
	line.down <- `{"id":"c4","do":"send","conversation":"conv-x","turn":"t1","message":"m1","words":"hi"}`
	if r := line.heard(t, re("c4")); r["why"] != "no-conversation" {
		t.Fatalf("a command for a conversation nothing holds: %v", r)
	}
	line.down <- `{"id":"c5","do":"stop","conversation":"conv-a"}`
	line.heard(t, eventOf("conv-a", "session.ended"))

	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, _, closed := boxes.seen(); len(closed) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the ended conversation's sandbox was never closed")
		}
		time.Sleep(5 * time.Millisecond)
	}
	asked, _, _ := boxes.seen()
	if len(asked) != 1 || asked[0].Secret == "" || asked[0].For != "ana@example.com" || asked[0].Template != "" || asked[0].Image != "" || !strings.HasPrefix(asked[0].Request, "conversation:conv-a") {
		t.Fatalf("one sandbox, for its person, under a secret of its own, on the estate's own image: %+v", asked)
	}
	if owner, err := fx.d.Session(ctx, asked[0].Secret); err == nil {
		t.Fatalf("the ended conversation's secret still opens the gate, for %s", owner)
	}
	if entries := packed(t, fx.vantage, "conv-a"); !slices.Contains(entries, "./notes.txt") || slices.Contains(entries, "./") || slices.Contains(entries, ".") {
		t.Fatalf("the kept pack must hold what is in the work folder, never the folder itself, which a sandbox that does not own it cannot unpack: %q", entries)
	}
	if held, err := fx.st.Budget(ctx, "conversation:conv-a"); err != nil || held != nil {
		t.Fatalf("a quiet conversation still holds its person's budget: %+v %v", held, err)
	}

	resume, _ := json.Marshal(map[string]any{"id": "c6", "do": "resume", "conversation": "conv-a", "person": "ana@example.com", "name": "", "session": started["session"]})
	line.down <- string(resume)
	if r := line.heard(t, re("c6")); r["ok"] != true || r["session"] != started["session"] {
		t.Fatalf("a new sandbox did not go on with the conversation's session: %v", r)
	}
	if b, err := os.ReadFile(filepath.Join(boxes.work, "notes.txt")); err != nil || string(b) != "kept" {
		t.Fatalf("a file the conversation wrote did not come back: %q %v", b, err)
	}
	line.down <- `{"id":"c7","do":"send","conversation":"conv-a","turn":"t2","message":"m2","words":"What was the one word I first asked you to reply with in this conversation? Reply with exactly that word and nothing else."}`
	line.heard(t, re("c7"))
	if e := line.heard(t, eventOf("conv-a", "text")); e["event"].(map[string]any)["delta"] != "FIG" {
		t.Fatalf("the conversation came back without what was said: %v", e)
	}
	if asked, _, _ := boxes.seen(); len(asked) != 2 {
		t.Fatalf("the conversation that came back did not get a sandbox of its own: %+v", asked)
	}
	line.down <- `{"id":"c8","do":"stop","conversation":"conv-a"}`
	line.heard(t, eventOf("conv-a", "session.ended"))
}

// A conversation's files and session are kept at the end of each of its
// turns, so one whose sandbox was lost goes on in the next knowing what
// was said, though the lost one kept nothing when it ended.
func TestASharedConversationWhoseSandboxWasLostGoesOnFromItsLastTurn(t *testing.T) {
	fx, boxes := conversationFixture(t)
	line := &sharedLine{down: make(chan string), up: make(chan string, 1000)}
	boxes.work = filepath.Join(t.TempDir(), "work")
	fx.d.line, fx.d.cfg.SharedHost, fx.d.cfg.WorkDir = line, true, boxes.work
	fx.vantage.PutShared(vantage.Shared{ID: "conv-a", Person: "ana@example.com", Open: true, BudgetUSD: 2})
	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		fx.d.workers.Wait()
	}()
	go fx.d.HostShared(ctx)
	line.heard(t, func(m map[string]any) bool { _, ok := m["hello"]; return ok })
	line.down <- `{"id":"c1","do":"start","conversation":"conv-a","person":"ana@example.com","name":""}`
	started := line.heard(t, re("c1"))
	line.down <- `{"id":"c2","do":"send","conversation":"conv-a","turn":"t1","message":"m1","words":"Reply with exactly this one word and nothing else: FIG"}`
	line.heard(t, re("c2"))
	line.heard(t, eventOf("conv-a", "turn.ended"))

	// Kept as the turn left it, while the sandbox still stands.
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := fx.vantage.KeptFiles(ctx, "conv-a"); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the turn's end kept nothing")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if entries := packed(t, fx.vantage, "conv-a"); !slices.Contains(entries, "./.conversation/") {
		t.Fatalf("the turn's pack holds no session: %q", entries)
	}
	if _, _, closed := boxes.seen(); len(closed) != 0 {
		t.Fatalf("the turn's end shut its sandbox: %q", closed)
	}

	// The sandbox is lost: it keeps nothing when it ends.
	boxes.mu.Lock()
	boxes.lost = true
	boxes.mu.Unlock()
	line.down <- `{"id":"c3","do":"stop","conversation":"conv-a"}`
	line.heard(t, eventOf("conv-a", "session.ended"))
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, _, closed := boxes.seen(); len(closed) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the lost sandbox was never shut")
		}
	}
	boxes.mu.Lock()
	boxes.lost = false
	boxes.mu.Unlock()

	resume, _ := json.Marshal(map[string]any{"id": "c4", "do": "resume", "conversation": "conv-a", "person": "ana@example.com", "name": "", "session": started["session"]})
	line.down <- string(resume)
	if r := line.heard(t, re("c4")); r["ok"] != true || r["session"] != started["session"] {
		t.Fatalf("a new sandbox did not go on with the session its last turn kept: %v", r)
	}
	line.down <- `{"id":"c5","do":"send","conversation":"conv-a","turn":"t2","message":"m2","words":"What was the one word I first asked you to reply with in this conversation? Reply with exactly that word and nothing else."}`
	line.heard(t, re("c5"))
	if e := line.heard(t, eventOf("conv-a", "text")); e["event"].(map[string]any)["delta"] != "FIG" {
		t.Fatalf("the conversation came back without what was said: %v", e)
	}
	line.down <- `{"id":"c6","do":"stop","conversation":"conv-a"}`
	line.heard(t, eventOf("conv-a", "session.ended"))
}

// A conversation started on an agent template runs as that template's
// agent (ORC-0077 point 10): Claude Code on its model and instructions,
// and the gate lends it the tools the template serves, for its person, in
// a sandbox on the estate's own image. A template this Graft does not run is
// refused.
func TestASharedConversationRunsOnTheTemplateItsStartNames(t *testing.T) {
	fx, boxes := conversationFixture(t)
	line := &sharedLine{down: make(chan string), up: make(chan string, 1000)}
	boxes.work = filepath.Join(t.TempDir(), "work")
	fx.d.line, fx.d.cfg.SharedHost, fx.d.cfg.WorkDir = line, true, boxes.work
	tmpl := fx.d.prog.Template("brief-writer")
	tmpl.Tool("lookup").Serve = &program.Serve{URL: "LOOKUP_URL", Token: "LOOKUP_TOKEN"}
	// The hub names the model the conversation runs on and how hard it thinks, what its chat is, and its person's stack (ORC-0080).
	stack := &vantage.SharedStack{Text: "<person-instructions>Call me Ana.</person-instructions>", Version: "v1", Parts: []vantage.StackPart{{Layer: "person", Name: "standing", Version: "1a"}}}
	fx.vantage.PutSharedOn(vantage.Shared{ID: "conv-t", Person: "ana@example.com", Open: true, BudgetUSD: 2, Model: "opus", Effort: "high", Chat: "How the chat shows your words.", Stack: stack, Skills: []vantage.SpaceSkill{{Plugin: "space-shop", Name: "greet", Text: "Say hello."}}}, tmpl.Name)
	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		fx.d.workers.Wait()
	}()
	go fx.d.HostShared(ctx)

	line.down <- `{"id":"c1","do":"start","conversation":"conv-t","person":"ana@example.com","name":"","template":"no-such"}`
	if r := line.heard(t, re("c1")); r["ok"] != false || r["why"] != "failed" || !strings.Contains(r["says"].(string), "no-such") {
		t.Fatalf("a template this Graft does not run was not refused: %v", r)
	}
	// A version whose tests have not passed runs for its first group alone.
	tmpl.Version = 3
	line.down <- `{"id":"c1b","do":"start","conversation":"conv-t","person":"ana@example.com","name":"","template":"brief-writer"}`
	if r := line.heard(t, re("c1b")); r["ok"] != false || !strings.Contains(r["says"].(string), "first group") {
		t.Fatalf("an untested version ran for a person outside its first group: %v", r)
	}
	tmpl.Version = 2
	line.down <- `{"id":"c2","do":"start","conversation":"conv-t","person":"ana@example.com","name":"","template":"brief-writer"}`
	if r := line.heard(t, re("c2")); r["ok"] != true {
		t.Fatalf("the start on a template was not taken: %v", r)
	}
	asked, _, _ := boxes.seen()
	last := asked[len(asked)-1]
	// It runs in the template's own sandbox and image (ORC-0075); the
	// sandbox service runs this Graft's engine on that image.
	if last.Image != tmpl.Image || last.Template != tmpl.Name || last.Entity != program.TemplateEntity(tmpl.Name) {
		t.Fatalf("a template's conversation did not run on its template's own sandbox and image: %+v", last)
	}
	boxes.mu.Lock()
	st := boxes.runners[len(boxes.runners)-1]
	boxes.mu.Unlock()
	if st.Model != "opus" || st.Effort != "high" || strings.Index(st.Instructions, "Write briefs") < 0 || strings.Index(st.Instructions, "Call me Ana.") < strings.Index(st.Instructions, "Write briefs") || !between(st.Instructions, "Write briefs", "How the chat shows your words.", "Call me Ana.") || st.Env["LOOKUP_URL"] != ServedURL(fx.d.cfg.HandleURL, "lookup") || st.Env["LOOKUP_TOKEN"] != st.Token || !st.Handed || !st.Drawn || len(st.Skills) != 1 || st.Skills[0].Plugin != "space-shop" {
		t.Fatalf("the runner was not started as the template's agent: %+v", st)
	}
	if _, err := fx.d.Lend(ctx, hostedSession+"conv-t", "nope", "GET", "/", ""); !errors.Is(err, ErrNotServed) {
		t.Fatalf("a tool the template does not hold: %v", err)
	}
	if _, err := fx.d.Lend(ctx, hostedSession+"conv-t", "lookup", "GET", "/", ""); errors.Is(err, ErrNoHandle) || errors.Is(err, ErrNotServed) {
		t.Fatalf("the gate did not take the conversation's call to its served tool: %v", err)
	}
	line.down <- `{"id":"c3","do":"stop","conversation":"conv-t"}`
	line.heard(t, eventOf("conv-t", "session.ended"))
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := fx.d.Lend(ctx, hostedSession+"conv-t", "lookup", "GET", "/", ""); errors.Is(err, ErrNoHandle) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("an ended conversation is still lent its template's tools")
		}
		time.Sleep(5 * time.Millisecond)
	}
	// A tool an admin of the hub holds the person's agent back from is not
	// lent, though the template holds it.
	fx.vantage.PutSharedOn(vantage.Shared{ID: "conv-a", Person: "ana@example.com", Open: true, BudgetUSD: 2, Model: "opus", Apps: map[string]string{"lookup": "none"}}, tmpl.Name)
	line.down <- `{"id":"a1","do":"start","conversation":"conv-a","person":"ana@example.com","name":"","template":"brief-writer"}`
	if r := line.heard(t, re("a1")); r["ok"] != true {
		t.Fatalf("a conversation with an app held back did not start: %v", r)
	}
	if _, err := fx.d.Lend(ctx, hostedSession+"conv-a", "lookup", "GET", "/", ""); !errors.Is(err, ErrNotServed) {
		t.Fatalf("a tool an admin turned off was lent: %v", err)
	}
	// The hub names the copy that runs: the one approved before a version
	// that waits, from the copy Graft kept, or none, with why (ORC-2008).
	if err := fx.d.keepVersion(ctx, tmpl); err != nil {
		t.Fatal(err)
	}
	approved := vantage.Served{Name: tmpl.Name, Version: tmpl.Version, Mark: hub.Mark(tmpl)}
	tmpl.Version, tmpl.Instructions = 4, "Write poems."
	for i, c := range []struct {
		serves vantage.Served
		why    string
	}{
		{approved, ""},
		{vantage.Served{Name: tmpl.Name, Version: 1, Mark: "gone"}, "keeps no copy"},
		{vantage.Served{Name: tmpl.Name, Why: "nobody gave you brief-writer"}, "nobody gave you brief-writer"},
		{vantage.Served{Name: "other", Version: 4, Mark: hub.Mark(tmpl)}, "runs on other"},
	} {
		conv, id := fmt.Sprintf("conv-n%d", i), fmt.Sprintf("n%d", i)
		fx.vantage.PutShared(vantage.Shared{ID: conv, Person: "ana@example.com", Open: true, BudgetUSD: 2, Model: "opus", Template: &c.serves})
		line.down <- `{"id":"` + id + `","do":"start","conversation":"` + conv + `","person":"ana@example.com","name":"","template":"brief-writer"}`
		r := line.heard(t, re(id))
		if c.why != "" {
			if r["ok"] != false || !strings.Contains(r["says"].(string), c.why) {
				t.Errorf("the hub's word was %+v, and the start answered %v", c.serves, r)
			}
			continue
		}
		boxes.mu.Lock()
		st = boxes.runners[len(boxes.runners)-1]
		boxes.mu.Unlock()
		if r["ok"] != true || !strings.Contains(st.Instructions, "Write briefs") || strings.Contains(st.Instructions, "Write poems.") {
			t.Errorf("the copy the hub named did not run: %v %s", r, st.Instructions)
		}
	}
}

// A conversation the hub fired for an install's run is that run: the gate
// lends its tools the install's authority, and each turn that ends is the
// run's entry in the catalog, where the hub meters the install (ORC-0077
// point 1).
func TestAJobConversationActsAsItsInstallAndEachTurnIsItsRunInTheCatalog(t *testing.T) {
	fx, boxes := conversationFixture(t)
	line := &sharedLine{down: make(chan string), up: make(chan string, 1000)}
	boxes.work = filepath.Join(t.TempDir(), "work")
	fx.d.line, fx.d.cfg.SharedHost, fx.d.cfg.WorkDir = line, true, boxes.work
	tmpl := fx.d.prog.Template("brief-writer")
	tool := tmpl.Tool("lookup")
	tool.Authority, tool.Paths, tool.Serve = program.AsHub, []string{"/items"}, &program.Serve{URL: "LOOKUP_URL", Token: "LOOKUP_TOKEN"}
	fx.d.doors = map[string]vantage.Door{"brief-writer": vantage.NewAgent("http://hub.example.com", "agent-token")}
	fx.vantage.PutSharedOn(vantage.Shared{ID: "conv-j", Person: "ana@example.com", Open: true, BudgetUSD: 2, Chat: "How the chat shows your words.",
		Job: &vantage.SharedJob{Install: "ins-1", Run: "run-1", Workspace: "shop", Mode: vantage.ModePersonal, By: "ben@example.com"}}, tmpl.Name)
	fx.vantage.PutInstall(vantage.Install{ID: "ins-1", Template: "brief-writer", Workspace: "shop", Mode: vantage.ModePersonal, On: true}, map[string]bool{"ana@example.com": true})
	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		fx.d.workers.Wait()
	}()
	go fx.d.HostShared(ctx)

	// A run fired while its version waits for its tests waits for them, rather than fail.
	tmpl.Version, fx.d.testsWait = 3, time.Millisecond
	line.down <- `{"id":"j1","do":"start","conversation":"conv-j","person":"ana@example.com","name":"","template":"brief-writer"}`
	if err := fx.st.PutTemplateTest(ctx, store.TemplateTest{Name: "brief-writer", Version: 3, Passed: true}); err != nil {
		t.Fatal(err)
	}
	if r := line.heard(t, re("j1")); r["ok"] != true {
		t.Fatalf("the job's start was not taken: %v", r)
	}
	// An agent that leaves out where the hub's API sits names the same call; a path outside the tool's is still refused.
	if bare, err := fx.d.Lend(ctx, hostedSession+"conv-j", "lookup", "GET", "/items", ""); err != nil || bare.Target.String() != "http://hub.example.com/api/v1/items" {
		t.Fatalf("a path with no /api/v1 reached %+v %v", bare, err)
	}
	for _, at := range []string{"/api/v1x/items", "/admin", "/api/v1/admin", "/api/v1/../items"} {
		if _, err := fx.d.Lend(ctx, hostedSession+"conv-j", "lookup", "GET", at, ""); err == nil {
			t.Fatalf("the gate lent %s, which the tool does not reach", at)
		}
	}
	lent, err := fx.d.Lend(ctx, hostedSession+"conv-j", "lookup", "GET", "/api/v1/items", "")
	if err != nil || lent.Header.Get(vantage.InstallHeader) != "ins-1" || lent.Header.Get(vantage.RunHeader) != "run-1" {
		t.Fatalf("the gate did not lend the job's hub tool its install's authority: %v %v", lent, err)
	}
	line.down <- `{"id":"j2","do":"send","conversation":"conv-j","turn":"t1","message":"m1","words":"Reply with exactly this one word and nothing else: FIG"}`
	line.heard(t, re("j2"))
	line.heard(t, eventOf("conv-j", "turn.ended"))
	deadline := time.Now().Add(10 * time.Second)
	for {
		fx.hub.mu.Lock()
		var got *hub.Run
		for i := range fx.hub.runEntries {
			if fx.hub.runEntries[i].ID == "conversation-conv-j" {
				got = &fx.hub.runEntries[i]
			}
		}
		fx.hub.mu.Unlock()
		if got != nil {
			// A personal job's run is for its person, never for who turned the job on for them.
			if got.Install != "ins-1" || got.RunID != "run-1" || got.JobPerson != "ana@example.com" || got.Person != "ana@example.com" || got.State != store.StateDone || got.Spend.AgentRuns != 1 {
				t.Fatalf("the turn's catalog entry is not the job's run: %+v", got)
			}
			// A job never waits on a person: its sandbox rests soon after its turn, not after a chat's idle.
			boxes.mu.Lock()
			idle, drawn := boxes.runners[len(boxes.runners)-1].IdleSeconds, boxes.runners[len(boxes.runners)-1].Drawn
			boxes.mu.Unlock()
			if idle != int(jobRest/time.Second) || fx.d.cfg.SandboxIdle <= jobRest {
				t.Fatalf("a job's sandbox rests after %ds with a chat's idle of %s; want %s", idle, fx.d.cfg.SandboxIdle, jobRest)
			}
			// No chat draws a job's words, so the plugin's hooks hold its replies as they hold a laptop's.
			if drawn {
				t.Fatal("a job was started as a conversation the hub's chat draws")
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("a job conversation's turn that ended wrote no run to the catalog")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A job runs on the model its install names, which the hub answers for an
// install on the word strongest; a template on the word with no model to
// answer it opens no sandbox.
func TestAJobConversationRunsOnItsInstallsModel(t *testing.T) {
	fx, boxes := conversationFixture(t)
	line := &sharedLine{down: make(chan string), up: make(chan string, 1000)}
	boxes.work = filepath.Join(t.TempDir(), "work")
	fx.d.line, fx.d.cfg.SharedHost, fx.d.cfg.WorkDir = line, true, boxes.work
	fx.d.prog.Template("brief-writer").Model = program.Strongest
	for _, c := range []struct{ id, install, model string }{{"conv-s", "ins-s", "claude-opus-5-5"}, {"conv-n", "ins-n", ""}} {
		fx.vantage.PutSharedOn(vantage.Shared{ID: c.id, Person: "ana@example.com", Open: true, BudgetUSD: 2,
			Job: &vantage.SharedJob{Install: c.install, Run: "run-" + c.id, Workspace: "shop", Mode: vantage.ModePersonal, By: "ana@example.com"}}, "brief-writer")
		fx.vantage.PutInstall(vantage.Install{ID: c.install, Template: "brief-writer", Workspace: "shop", Mode: vantage.ModePersonal, Model: c.model, On: true}, map[string]bool{"ana@example.com": true})
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		fx.d.workers.Wait()
	}()
	go fx.d.HostShared(ctx)

	line.down <- `{"id":"s1","do":"start","conversation":"conv-s","person":"ana@example.com","name":"","template":"brief-writer"}`
	if r := line.heard(t, re("s1")); r["ok"] != true {
		t.Fatalf("a job whose install names a model was not taken: %v", r)
	}
	line.down <- `{"id":"s2","do":"send","conversation":"conv-s","turn":"t1","message":"m1","words":"hi"}`
	line.heard(t, re("s2"))
	line.heard(t, eventOf("conv-s", "turn.ended"))
	boxes.mu.Lock()
	model := boxes.runners[len(boxes.runners)-1].Model
	boxes.mu.Unlock()
	if model != "claude-opus-5-5" {
		t.Fatalf("the job ran on %q, not its install's model", model)
	}

	line.down <- `{"id":"n1","do":"start","conversation":"conv-n","person":"ana@example.com","name":"","template":"brief-writer"}`
	if r := line.heard(t, re("n1")); r["ok"] == true || !strings.Contains(r["says"].(string), "the hub names none") {
		t.Fatalf("a job on the word strongest with no model to answer it: %v", r)
	}
}

// A template on the word strongest is tested on the model the hub's estate
// calls strongest now, and its test says why when the hub names none.
func TestATemplateOnTheStrongestModelIsTestedOnTheEstatesStrongest(t *testing.T) {
	fx, _ := conversationFixture(t)
	tm := fx.d.prog.Template("brief-writer")
	tm.Model = program.Strongest
	if _, err := fx.d.testModel(context.Background(), tm); err == nil || !strings.Contains(err.Error(), "the hub names none") {
		t.Fatalf("a test with no strongest model named: %v", err)
	}
	fx.vantage.SetStrongest("claude-opus-5-5")
	if got, err := fx.d.testModel(context.Background(), tm); err != nil || got != "claude-opus-5-5" {
		t.Fatalf("tested on %q: %v", got, err)
	}
}

// A release never stops a conversation (GRF-1005). Two copies of Graft run
// on one database: the one that leads runs the conversation, and either
// answers its sandbox's gate. The leader stops mid-turn and leaves the
// conversation's runner going in its sandbox, with its session and its
// budget; the other copy's gate answers it all the while, and as it takes
// the lead it finds the sandbox again, says in its hello that it holds the
// conversation, and carries the turn to its end.
func TestATurnGoesOnWhileGraftRestarts(t *testing.T) {
	fx, boxes := conversationFixture(t)
	boxes.tick = 10 * time.Millisecond
	boxes.work = filepath.Join(t.TempDir(), "work")
	line := &sharedLine{down: make(chan string), up: make(chan string, 1000)}
	fx.d.line, fx.d.cfg.SharedHost, fx.d.cfg.WorkDir = line, true, boxes.work
	fx.vantage.PutSharedOn(vantage.Shared{ID: "conv-r", Person: "ana@example.com", Open: true, BudgetUSD: 2, Sprout: true}, "brief-writer")
	// Its person's packs hold notes as it opens.
	fx.d.prog.Shelf = programtest.Shelf(t, strings.ReplaceAll(packShelf, "PRODUCT", "https://graph.example.com"))
	held := &shed{packs: map[string]toolshed.Packs{"ana@example.com": {Packs: []toolshed.Pack{{Pack: "mine", Shelf: []toolshed.Shelf{{Tool: "notes", Level: "read"}}}}}}}
	fx.d.packs = held
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		fx.d.HostShared(ctx)
		close(stopped)
	}()
	line.heard(t, func(m map[string]any) bool { _, ok := m["hello"]; return ok })
	line.down <- `{"id":"c1","do":"start","conversation":"conv-r","person":"ana@example.com","name":"","template":"brief-writer"}`
	if r := line.heard(t, re("c1")); r["ok"] != true {
		t.Fatalf("the start was not taken: %v", r)
	}
	line.down <- `{"id":"c2","do":"send","conversation":"conv-r","turn":"t1","message":"m1","words":"Write the whole numbers from 1 to 200 in order, one on each line, and nothing else."}`
	line.heard(t, re("c2"))
	first := line.heard(t, eventOf("conv-r", "text"))

	// A second copy, which does not lead, answers the conversation's gate.
	bg := context.Background()
	again := New(fx.d.cfg, Deps{Store: fx.st, Forge: fx.forge, Vantage: fx.vantage, Sandboxes: boxes, Hub: fx.hub, Packs: held,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	answers := func(when string) {
		t.Helper()
		if v, err := again.gateViewOf(bg, "conv-r"); err != nil || v.person != "ana@example.com" {
			t.Fatalf("%s, the other copy's gate does not know the conversation: %+v %v", when, v, err)
		}
		if v, _ := again.gateViewOf(bg, "conv-r"); v.template == nil || v.template.Tool("notes") == nil {
			t.Fatalf("%s, the conversation lost a tool its session opened with", when)
		}
		if !again.holdsAddress(bg, "conv-r", "https://docs.example.com/count") {
			t.Fatalf("%s, the other copy's gate does not know the address a search found", when)
		}
		if _, err := again.SproutMCP(bg, hostedSession+"conv-r", []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)); err != nil {
			t.Fatalf("%s, the other copy's gate refuses Sprout's tools: %v", when, err)
		}
	}
	// A web search the model ran through it is the conversation's, on
	// every copy.
	again.Found(bg, hostedSession+"conv-r", []string{"https://docs.example.com/count"})
	if !fx.d.holdsAddress(bg, "conv-r", "https://docs.example.com/count") {
		t.Fatal("the leader does not know an address the other copy's gate heard")
	}
	answers("while the leader runs it")

	// Graft stops mid-turn.
	cancel()
	<-stopped
	fx.d.workers.Wait()
	answers("while no copy leads")
	kept, err := fx.st.KeptConversations(bg)
	if err != nil || len(kept) != 1 || kept[0].ID != "conv-r" || kept[0].Turn != "t1" {
		t.Fatalf("the stopping Graft did not keep the conversation it left going: %+v %v", kept, err)
	}
	if _, _, closed := boxes.seen(); len(closed) != 0 {
		t.Fatalf("a stopping Graft shut a sandbox whose turn was under way: %v", closed)
	}
	if held, err := fx.st.Budget(bg, "conversation:conv-r"); err != nil || held == nil {
		t.Fatalf("a stopping Graft let go of the budget of a turn under way: %v", err)
	}

	// The packs hold other tools by now. The next session takes them; this
	// one keeps what it opened with.
	held.packs = nil

	// The other copy takes the lead and picks it up.
	line2 := &sharedLine{down: make(chan string), up: make(chan string, 1000)}
	again.line = line2
	ctx2, cancel2 := context.WithCancel(bg)
	defer func() {
		cancel2()
		again.workers.Wait()
	}()
	go again.HostShared(ctx2)
	hello := line2.heard(t, func(m map[string]any) bool { _, ok := m["hello"]; return ok })
	if holds, _ := hello["holds"].([]any); len(holds) != 1 || holds[0] != "conv-r" {
		t.Fatalf("the next Graft's hello does not say it holds the conversation: %v", hello)
	}
	text := line2.heard(t, eventOf("conv-r", "text"))
	if text["n"].(float64) <= first["n"].(float64) {
		t.Fatalf("the next Graft's events do not go on from the first's: %v after %v", text, first)
	}
	ended := line2.heard(t, eventOf("conv-r", "turn.ended"))
	if e := ended["event"].(map[string]any); e["outcome"] != "done" || e["turn"] != "t1" {
		t.Fatalf("the turn did not end done: %v", ended)
	}
	if kept, _ := fx.st.KeptConversations(bg); len(kept) != 0 {
		t.Fatalf("a conversation picked up is still kept for the next Graft: %+v", kept)
	}
	answers("once it is picked up")
	if asked, _, _ := boxes.seen(); len(asked) != 2 || asked[1].Secret != "" {
		t.Fatalf("the next Graft started a sandbox in place of finding the one standing: %+v", asked)
	}

	// It goes on as any conversation does, and ends.
	line2.down <- `{"id":"c3","do":"stop","conversation":"conv-r"}`
	line2.heard(t, eventOf("conv-r", "session.ended"))
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, _, closed := boxes.seen(); len(closed) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the picked-up conversation's sandbox was never shut")
		}
		time.Sleep(5 * time.Millisecond)
	}
	// Once it ends, no copy's gate lends it anything.
	for _, d := range []*Desk{fx.d, again} {
		if _, err := d.gateViewOf(bg, "conv-r"); !errors.Is(err, ErrNoHandle) {
			t.Fatalf("an ended conversation's gate still answers: %v", err)
		}
		if _, err := d.SproutMCP(bg, hostedSession+"conv-r", nil); !errors.Is(err, ErrNoSprout) {
			t.Fatalf("an ended conversation's gate still hands on Sprout's tools: %v", err)
		}
	}
}

// between says a, b, and c all appear in s, in that order.
func between(s, a, b, c string) bool {
	i, j, k := strings.Index(s, a), strings.Index(s, b), strings.Index(s, c)
	return i >= 0 && i < j && j < k
}
