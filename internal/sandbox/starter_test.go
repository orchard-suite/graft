package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/orchard-suite/graft/internal/desk"
	"github.com/orchard-suite/graft/internal/hub"
	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/shell"
	"github.com/orchard-suite/graft/internal/workspace"
)

// fakeStarter is the hub and its job starter as ORY-4005 sets them: a run
// of a sandbox's action starts a sandbox whose workspace takes a claim,
// reports it ready with its address after a read or two, suspends and
// resumes it when asked, and ends when the asker ends it.
type fakeStarter struct {
	mu       sync.Mutex
	declared []hub.SandboxAction
	asked    []string
	runs     map[string]*fakeRun
	ended    []string
	// fail ends each run before it is ready; noSuspend refuses a suspend;
	// snapshotFails fails each suspend on its way; awaits holds each run
	// for an approval; mayNot refuses Graft's token the action.
	fail, noSuspend, snapshotFails, awaits, mayNot bool
	work                                           string
	withdrawn                                      []string
}

func (f *fakeStarter) Withdraw(_ context.Context, id, reason string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.withdrawn = append(f.withdrawn, id+" "+reason)
	f.runs[id].state = "cancelled"
	return nil
}

type fakeRun struct {
	action         string
	sandbox, state string
	reads          int
	srv            *httptest.Server
}

func (f *fakeStarter) sandboxAt(run *fakeRun) {
	ws := &workspace.Server{Root: f.work, Claimable: true}
	run.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { ws.Handler().ServeHTTP(w, r) }))
}

func (f *fakeStarter) DeclareSandbox(_ context.Context, a hub.SandboxAction) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.declared = append(f.declared, a)
	return nil
}

func (f *fakeStarter) AskSandbox(_ context.Context, action, entity, person string, inputs map[string]any) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.mayNot {
		return "", fmt.Errorf("%w %s: give that action access: 403", hub.ErrMayNotAsk, action)
	}
	id := fmt.Sprintf("run%d", len(f.asked)+1)
	f.asked = append(f.asked, fmt.Sprintf("%s %s %s %v %v", action, entity, person, inputs["request"], inputs["stage"]))
	run := &fakeRun{action: action, sandbox: "starting", state: "running"}
	if f.awaits {
		run.state = "awaiting"
	}
	f.sandboxAt(run)
	f.runs[id] = run
	return id, nil
}

func (f *fakeStarter) StandingRuns(_ context.Context, action string) ([]hub.StandingRun, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []hub.StandingRun
	for id, run := range f.runs {
		if run.action == action && run.state == "running" {
			out = append(out, hub.StandingRun{ID: id, Asked: time.Unix(1, 0)})
		}
	}
	return out, nil
}

func (f *fakeStarter) SandboxRun(_ context.Context, id string) (hub.SandboxRun, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	run := f.runs[id]
	if run == nil {
		return hub.SandboxRun{}, errors.New("no run")
	}
	run.reads++
	if f.fail && run.state == "running" {
		run.state = "failed"
	}
	switch run.sandbox {
	case "starting", "resuming":
		if run.reads > 1 {
			run.sandbox = "ready"
		}
	case "suspending":
		run.sandbox = "suspended"
		if f.snapshotFails {
			run.sandbox = "suspend-failed"
		}
	}
	out := hub.SandboxRun{State: run.state, Sandbox: run.sandbox, Suspends: !f.noSuspend, Summary: "the pool is empty"}
	if run.sandbox == "ready" {
		out.Address = strings.TrimPrefix(run.srv.URL, "http://")
	}
	return out, nil
}

func (f *fakeStarter) EndRun(_ context.Context, id string, failed bool, summary string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ended = append(f.ended, fmt.Sprintf("%s failed=%v %s", id, failed, summary))
	f.runs[id].state = "succeeded"
	return nil
}

func (f *fakeStarter) SuspendRun(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.noSuspend {
		return errors.New("409: this run's starter cannot suspend its sandbox")
	}
	f.runs[id].sandbox, f.runs[id].reads = "suspending", 0
	return nil
}

func (f *fakeStarter) ResumeRun(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	run := f.runs[id]
	// The sandbox comes back at an address of its own, its workspace with
	// no memory of the token it took.
	run.srv.Close()
	f.sandboxAt(run)
	run.sandbox, run.reads = "resuming", 0
	return nil
}

const starterProgram = `
program: acme
forge: { kind: gitlab, url: https://gitlab.example.com }
committer: { email: graft@example.com }
repositories:
- { path: acme/api, entity: "repository:acme-api" }
approvers: [{ values: [lead@example.com] }]
lanes:
- { id: user, fallback: true }
`

func newStarter(t *testing.T) (*Starter, *fakeStarter) {
	t.Helper()
	prog, err := program.Parse([]byte(starterProgram))
	if err != nil {
		t.Fatal(err)
	}
	tmpl, err := program.ParseTemplate([]byte(`
name: writer
version: 1
owner: lead@example.com
discipline: work
image: registry.example.com/agents/writer:2
model: claude-sonnet-5-5
instructions: Write.
budget: { run: 1, window: 5, per: 7d }
runs_per_person: 1
lives: 2h
waits: 1d
handed_by: [{ values: [lead@example.com] }]
offered: { kinds: [WORK] }
tests: [{ task: Say hi., expect: [hi] }]
`))
	if err != nil {
		t.Fatal(err)
	}
	if err := prog.UseTemplates([]*program.Template{tmpl}); err != nil {
		t.Fatal(err)
	}
	f := &fakeStarter{runs: map[string]*fakeRun{}, work: t.TempDir()}
	t.Cleanup(func() {
		for _, r := range f.runs {
			if r.srv != nil {
				r.srv.Close()
			}
		}
	})
	s := &Starter{Runs: f, Prog: prog, Source: "job-starter", Template: "graft", Image: "registry.example.com/graft:10", StartWait: 5 * time.Second,
		Lives: 24 * time.Hour, WorkDir: f.work, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), every: 10 * time.Millisecond}
	return s, f
}

func TestEachSandboxIsARunTheStarterStartsAndGraftEnds(t *testing.T) {
	s, f := newStarter(t)
	ctx := context.Background()
	box, err := s.Open(ctx, desk.BoxFor{Request: "abc", Stage: "work", Template: "writer", For: "lead@example.com", Entity: "agent_template:writer"})
	if err != nil {
		t.Fatal(err)
	}
	if want := "graft_acme_sandbox_agents agent_template:writer lead@example.com abc work"; len(f.asked) != 1 || f.asked[0] != want {
		t.Fatalf("asked %q", f.asked)
	}
	if box.Address != "127.0.0.1" || box.Held["run"] != "run1" || box.Held["token"] == "" {
		t.Fatalf("box address %q held %v", box.Address, box.Held)
	}
	// Graft keeps the time of a sandbox started for the session, and names
	// the starter's run as its record (GRF-6007).
	if !box.Timed || box.Run != "run1" {
		t.Fatalf("box timed %v run %q", box.Timed, box.Run)
	}
	if res, err := box.WS.Run(ctx, io.Discard, shell.Cmd{Dir: f.work, Args: []string{"sh", "-c", "echo in the sandbox"}}); err != nil || strings.TrimSpace(res.Output) != "in the sandbox" {
		t.Fatalf("run: %q %v", res.Output, err)
	}
	stranger := workspace.NewClient(f.runs["run1"].srv.URL)
	if _, err := stranger.Run(ctx, io.Discard, shell.Cmd{Dir: f.work, Args: []string{"true"}}); err == nil {
		t.Error("the sandbox ran a command for a caller without its token")
	}
	box.Close(ctx)
	if len(f.ended) != 1 || f.ended[0] != "run1 failed=false the session ended" {
		t.Fatalf("ended %q", f.ended)
	}
}

func TestARunThatEndsBeforeItsSandboxIsReadyFailsTheSession(t *testing.T) {
	s, f := newStarter(t)
	f.fail = true
	if _, err := s.Open(context.Background(), desk.BoxFor{Request: "abc", Stage: "investigate", For: "lead@example.com", Entity: "repository:acme-api"}); err == nil || !strings.Contains(err.Error(), "the pool is empty") {
		t.Fatalf("opened: %v", err)
	}
	if !strings.HasPrefix(f.asked[0], "graft_acme_sandbox repository:acme-api") || len(f.ended) != 1 || !strings.Contains(f.ended[0], "failed=true") {
		t.Fatalf("asked %q ended %q", f.asked, f.ended)
	}
	if _, err := s.Open(context.Background(), desk.BoxFor{Request: "abc", Stage: "investigate"}); err == nil {
		t.Fatal("a session on no entity asked a run")
	}
}

func TestASandboxIsSuspendedAndTheSameOneResumedThroughItsRun(t *testing.T) {
	s, f := newStarter(t)
	ctx := context.Background()
	fo := desk.BoxFor{Request: "abc", Stage: "work", Template: "writer", For: "lead@example.com", Entity: "agent_template:writer"}
	box, err := s.Open(ctx, fo)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Suspend(ctx, box.Held, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if f.runs["run1"].sandbox != "suspended" {
		t.Fatalf("sandbox %s", f.runs["run1"].sandbox)
	}
	again, err := s.Resume(ctx, fo, box.Held)
	if err != nil {
		t.Fatal(err)
	}
	if again.Held["run"] != "run1" || !again.Timed || again.Run != "run1" || len(f.asked) != 1 {
		t.Fatalf("resumed another run: %v, asked %q", again.Held, f.asked)
	}
	if _, err := again.WS.Run(ctx, io.Discard, shell.Cmd{Dir: f.work, Args: []string{"true"}}); err != nil {
		t.Fatalf("the resumed sandbox's workspace: %v", err)
	}
	if err := s.Drop(ctx, box.Held); err != nil {
		t.Fatal(err)
	}
	if len(f.ended) != 1 || !strings.HasPrefix(f.ended[0], "run1 failed=false") {
		t.Fatalf("ended %q", f.ended)
	}
}

func TestAStarterThatCannotSuspendRefuses(t *testing.T) {
	s, f := newStarter(t)
	f.noSuspend = true
	box, err := s.Open(context.Background(), desk.BoxFor{Request: "abc", Stage: "work", Template: "writer", For: "lead@example.com", Entity: "agent_template:writer"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Suspend(context.Background(), box.Held, time.Now()); err == nil {
		t.Fatal("suspended through a starter that cannot")
	}
}

func TestASuspendItsStarterGaveUpEndsTheWaitAtOnce(t *testing.T) {
	s, f := newStarter(t)
	f.snapshotFails = true
	box, err := s.Open(context.Background(), desk.BoxFor{Request: "abc", Stage: "work", Template: "writer", For: "lead@example.com", Entity: "agent_template:writer"})
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if err := s.Suspend(context.Background(), box.Held, time.Now().Add(time.Hour)); err == nil || !strings.Contains(err.Error(), "could not be suspended") {
		t.Fatalf("suspend: %v", err)
	}
	if waited := time.Since(started); waited > s.StartWait/2 {
		t.Fatalf("waited %s", waited)
	}
}

func TestEachSandboxsJobActionIsDeclaredForItsStarter(t *testing.T) {
	s, f := newStarter(t)
	if err := s.Declare(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(f.declared) != 2 {
		t.Fatalf("declared %+v", f.declared)
	}
	own, writer := f.declared[0], f.declared[1]
	if own.ID != "graft_acme_sandbox" || own.Template != "graft" || own.Image != "registry.example.com/graft:10" || own.Starter != "job-starter" || own.Blueprints[0] != "repository" || own.Ceiling != 24*time.Hour {
		t.Errorf("own %+v", own)
	}
	// One action serves every template: the template's entry names the
	// starter's template and the image (GRF-6010).
	if writer.ID != "graft_acme_sandbox_agents" || writer.Template != "{{ entity.fields.sandbox }}" || writer.Image != "{{ entity.fields.sandbox_image }}" ||
		writer.Blueprints[0] != "agent_template" || writer.Ceiling != 27*time.Hour {
		t.Errorf("writer %+v", writer)
	}
}

func TestTheStarterListsGraftsStandingSandboxesAndEndsAStray(t *testing.T) {
	s, f := newStarter(t)
	ctx := context.Background()
	for _, tmpl := range []string{"", "writer"} {
		if _, err := s.Open(ctx, desk.BoxFor{Request: "abc", Stage: "work", Template: tmpl, For: "lead@example.com", Entity: "agent_template:writer"}); err != nil {
			t.Fatal(err)
		}
	}
	f.mu.Lock()
	f.runs["other"] = &fakeRun{action: "someone_elses", state: "running"}
	f.mu.Unlock()
	got, err := s.Standing(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, sb := range got {
		ids[sb.ID] = true
	}
	if len(got) != 2 || !ids["run1"] || !ids["run2"] {
		t.Fatalf("standing %v, want Graft's own two runs and no other action's", got)
	}
	if err := s.EndStray(ctx, "run1", "nobody held it"); err != nil {
		t.Fatal(err)
	}
	if len(f.ended) != 1 || f.ended[0] != "run1 failed=true nobody held it" {
		t.Fatalf("ended %q", f.ended)
	}
	if got, _ := s.Standing(ctx); len(got) != 1 || got[0].ID != "run2" {
		t.Fatalf("standing after the end %v", got)
	}
}

// A sandbox that cannot start for the estate's setup says which piece it
// lacks, at once (GRF-6010): a run held for an approval is withdrawn, never
// awaited.
func TestASandboxThatLacksItsSetupFailsAtOnceAndSaysWhichPiece(t *testing.T) {
	for _, c := range []struct {
		name  string
		set   func(f *fakeStarter)
		lacks string
	}{
		{"held for approval", func(f *fakeStarter) { f.awaits = true }, desk.LacksAccess},
		{"not let ask", func(f *fakeStarter) { f.mayNot = true }, desk.LacksAccess},
		{"no starter template", func(f *fakeStarter) { f.fail = true }, desk.LacksStarter},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, f := newStarter(t)
			c.set(f)
			started := time.Now()
			_, err := s.Open(context.Background(), desk.BoxFor{Request: "test-writer-2", Stage: "test", Template: "writer", For: "lead@example.com", Entity: "agent_template:writer"})
			var unready *desk.Unready
			if !errors.As(err, &unready) || unready.Lacks != c.lacks {
				t.Fatalf("got %v, want it to lack %s", err, c.lacks)
			}
			if waited := time.Since(started); waited > s.StartWait/2 {
				t.Fatalf("waited %s", waited)
			}
			if c.name == "held for approval" && (len(f.withdrawn) != 1 || !strings.HasPrefix(f.withdrawn[0], "run1 ")) {
				t.Fatalf("the run held for approval was not withdrawn: %v", f.withdrawn)
			}
		})
	}
}
