package host

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"
)

// stepper is an agent whose turn calls a tool every few milliseconds until
// it is interrupted, and ends at a point of its session. It keeps every
// start it was opened with.
type stepper struct {
	mu     sync.Mutex
	starts []Start
}

func (a *stepper) Name() string { return "stepper" }
func (a *stepper) Open(st Start) (Session, error) {
	a.mu.Lock()
	a.starts = append(a.starts, st)
	a.mu.Unlock()
	return &stepSession{st: st, stop: make(chan struct{}, 1)}, nil
}

func (a *stepper) opened() []Start {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]Start(nil), a.starts...)
}

type stepSession struct {
	st   Start
	stop chan struct{}
}

func (s *stepSession) Send(turn, message, words string, _ *Runs) error {
	go func() {
		s.st.Emit(TurnStarted{Turn: turn, Message: message})
		calls := 1
		if words == "MANY" || words == "WIDE" || words == "FAILS" {
			calls = 50
		}
		if words == "TWO" {
			calls = 2
		}
		for i := 0; i < calls; i++ {
			select {
			case <-s.stop:
				s.st.Emit(TurnEnded{Turn: turn, Outcome: Stopped})
				return
			case <-time.After(2 * time.Millisecond):
			}
			call := "call_" + string(rune('a'+i%26))
			// MANY says one call over again; the others get on with new ones.
			var input json.RawMessage
			if words != "MANY" {
				input = json.RawMessage(strconv.Itoa(i))
			}
			s.st.Emit(ToolStarted{Turn: turn, Call: call, Name: "Bash", Input: input})
			s.st.Emit(ToolStarted{Turn: turn, Call: call + "_sub", Name: "Read", Parent: call})
			s.st.Emit(ToolEnded{Call: call, Output: "ok", Error: words == "FAILS"})
		}
		s.st.Emit(TurnEnded{Turn: turn, Outcome: Done, Point: "pt_" + turn})
	}()
	return nil
}
func (s *stepSession) Interrupt() error {
	select {
	case s.stop <- struct{}{}:
	default:
	}
	return nil
}
func (s *stepSession) Close() {}

// refuser is a stepper whose sessions ask before each tool call, and whose
// agent calls on whatever it is told.
type refuser struct{ stepper }
type refuserSession struct{ Session }

func (refuserSession) Refuses() {}
func (a *refuser) Open(st Start) (Session, error) {
	s, err := a.stepper.Open(st)
	return refuserSession{s}, err
}

// An agent that calls tools on past its limit, each refused, is stopped a
// few steps on: a turn at its limit always ends. One told to wind down as
// it nears its cost ends at that limit, and one that was done by then
// ends as done.
func TestATurnToldToWindDownEndsAtItsLimit(t *testing.T) {
	b := serve(t, &Host{Person: ada, Kept: &Kept{Dir: t.TempDir()}, Agent: &refuser{}})
	b.start("cnv_1")
	send := func(turn, words string, limits map[string]any) {
		if r := b.ask(map[string]any{"do": "send", "conversation": "cnv_1", "turn": turn, "message": "msg_" + turn, "words": words, "limits": limits}); r["ok"] != true {
			t.Fatalf("the send was refused: %v", r)
		}
	}
	send("trn_steps", "MANY", map[string]any{"usd": 1, "steps": 3})
	if end := b.event("cnv_1", "turn.ended", turnOf("trn_steps")); end["limit"] != "steps" || end["resumable"] != true {
		t.Fatalf("a turn that called on past its steps ended %v", end)
	}
	send("trn_cost", "MANY", map[string]any{"usd": 1, "steps": 40})
	b.event("cnv_1", "tool.started", turnOf("trn_cost"))
	if r := b.ask(map[string]any{"do": "wind-down", "conversation": "cnv_1", "turn": "trn_cost"}); r["ok"] != true {
		t.Fatalf("the turn was not told to wind down: %v", r)
	}
	if end := b.event("cnv_1", "turn.ended", turnOf("trn_cost")); end["limit"] != "cost" || end["resumable"] != true || end["error"] != "It reached its cost limit for one turn." {
		t.Fatalf("a turn at its cost ended %v", end)
	}
	if r := b.ask(map[string]any{"do": "wind-down", "conversation": "cnv_1", "turn": "trn_cost"}); r["why"] != "no-turn" {
		t.Fatalf("a turn that ended was told to wind down: %v", r)
	}
	send("trn_two", "TWO", map[string]any{"usd": 1, "steps": 2})
	if end := b.event("cnv_1", "turn.ended", turnOf("trn_two")); end["outcome"] != "done" || end["limit"] != nil {
		t.Fatalf("a turn that was done at its last step ended %v", end)
	}
}

// A turn that nears a limit and still gets somewhere moves to the bigger
// budget its send allowed, once, and is held to that one; a turn that says
// the same call over again, or whose every call fails, ends at the first.
func TestATurnStillGettingSomewhereMovesToItsBiggerBudget(t *testing.T) {
	b := serve(t, &Host{Person: ada, Kept: &Kept{Dir: t.TempDir()}, Agent: &refuser{}})
	b.start("cnv_1")
	send := func(turn, words string, more map[string]any) {
		limits := map[string]any{"usd": 1, "steps": 14, "more": more}
		if r := b.ask(map[string]any{"do": "send", "conversation": "cnv_1", "turn": turn, "message": "msg_" + turn, "words": words, "limits": limits}); r["ok"] != true {
			t.Fatalf("the send was refused: %v", r)
		}
	}
	windDown := func(turn string) {
		if r := b.ask(map[string]any{"do": "wind-down", "conversation": "cnv_1", "turn": turn}); r["ok"] != true {
			t.Fatalf("the turn was not told it nears its cost: %v", r)
		}
	}
	send("trn_big", "WIDE", map[string]any{"usd": 4, "steps": 400})
	if grew := b.event("cnv_1", "turn.grew", turnOf("trn_big")); grew["why"] != "steps" || grew["usd"] != 4.0 || grew["steps"] != 400.0 {
		t.Fatalf("a big job grew as %v", grew)
	}
	if end := b.event("cnv_1", "turn.ended", turnOf("trn_big")); end["outcome"] != "done" || end["limit"] != nil {
		t.Fatalf("a big job on its bigger budget ended %v", end)
	}
	send("trn_bigger", "WIDE", map[string]any{"usd": 4, "steps": 20})
	if end := b.event("cnv_1", "turn.ended", turnOf("trn_bigger")); end["limit"] != "steps" || end["error"] != "It reached its limit of 20 steps for one turn." {
		t.Fatalf("a turn past its bigger budget ended %v", end)
	}
	send("trn_cost", "WIDE", map[string]any{"usd": 4, "steps": 400})
	b.event("cnv_1", "tool.started", turnOf("trn_cost"))
	windDown("trn_cost")
	if grew := b.event("cnv_1", "turn.grew", turnOf("trn_cost")); grew["why"] != "cost" {
		t.Fatalf("a turn near its cost grew as %v", grew)
	}
	windDown("trn_cost")
	if end := b.event("cnv_1", "turn.ended", turnOf("trn_cost")); end["limit"] != "cost" {
		t.Fatalf("a turn near its bigger cost ended %v", end)
	}
	for turn, words := range map[string]string{"trn_same": "MANY", "trn_fails": "FAILS"} {
		send(turn, words, map[string]any{"usd": 4, "steps": 400})
		if end := b.event("cnv_1", "turn.ended", turnOf(turn)); end["limit"] != "steps" || end["error"] != "It reached its limit of 14 steps for one turn." {
			t.Fatalf("a turn that goes in circles ended %v", end)
		}
	}
	// One with nothing more to give on what it nears ends there.
	send("trn_left", "WIDE", map[string]any{"usd": 1, "steps": 400})
	b.event("cnv_1", "tool.started", turnOf("trn_left"))
	windDown("trn_left")
	if end := b.event("cnv_1", "turn.ended", turnOf("trn_left")); end["limit"] != "cost" {
		t.Fatalf("a turn with no more to spend ended %v", end)
	}
}

// A turn that calls more of its own tools than its limit of steps is
// stopped there, and ends at that limit for its person to go on with; a
// subagent's calls are its call's, and count for nothing more. The next
// send is held to its own limits, and one that names none to none.
func TestATurnPastItsStepsStopsAtThatLimit(t *testing.T) {
	h := &Host{Person: ada, Kept: &Kept{Dir: t.TempDir()}, Agent: &stepper{}}
	b := serve(t, h)
	b.start("cnv_steps")
	limited := func(turn string, limits map[string]any) {
		cmd := map[string]any{"do": "send", "conversation": "cnv_steps", "turn": turn, "message": "msg_" + turn, "words": "MANY"}
		if limits != nil {
			cmd["limits"] = limits
		}
		if r := b.ask(cmd); r["ok"] != true {
			t.Fatalf("the send was refused: %v", r)
		}
	}
	limited("trn_1", map[string]any{"usd": 1, "steps": 3})
	end := b.event("cnv_steps", "turn.ended", turnOf("trn_1"))
	if end["outcome"] != "stopped" || end["limit"] != "steps" || end["resumable"] != true || end["error"] != "It reached its limit of 3 steps for one turn." {
		t.Fatalf("the turn past its steps ended %v", end)
	}
	b.mu.Lock()
	own := 0
	for _, f := range b.frames {
		if e, ok := f["event"].(map[string]any); ok && e["kind"] == "tool.started" && e["parent"] == nil {
			own++
		}
	}
	b.mu.Unlock()
	if own < 4 || own > 5 {
		t.Fatalf("the turn ran %d of its own calls on a limit of 3: it stops at the one past", own)
	}
	limited("trn_2", nil)
	if end := b.event("cnv_steps", "turn.ended", turnOf("trn_2")); end["outcome"] != "done" || end["limit"] != nil || end["resumable"] != nil || end["point"] != "pt_trn_2" {
		t.Fatalf("a send with no limits of the hub's ended %v", end)
	}
}

// A resume goes on from the point its person went back to, in the same
// session; a fork goes on from another conversation's session at its
// point, in a session of its own, and leaves that one as it was. A point
// in a session that never answered, and a fork of a session this host
// does not hold, are refused.
func TestAResumeGoesOnFromAPointAndAForkFromAnothersSession(t *testing.T) {
	agent := &stepper{}
	h := &Host{Person: ada, Kept: &Kept{Dir: t.TempDir()}, Agent: agent}
	b := serve(t, h)
	fresh := b.start("cnv_fresh")
	b.ask(map[string]any{"do": "stop", "conversation": "cnv_fresh"})
	b.event("cnv_fresh", "session.ended", nil)
	if r := b.ask(map[string]any{"do": "resume", "conversation": "cnv_fresh", "person": ada, "name": "", "session": fresh, "from": map[string]any{"at": "pt_x"}}); r["why"] != "no-session" {
		t.Fatalf("a point in a session that never answered was taken: %v", r)
	}

	session := b.start("cnv_src")
	b.send("cnv_src", "trn_1", "once")
	b.event("cnv_src", "turn.ended", turnOf("trn_1"))
	b.ask(map[string]any{"do": "stop", "conversation": "cnv_src"})
	b.event("cnv_src", "session.ended", nil)

	if r := b.ask(map[string]any{"do": "resume", "conversation": "cnv_src", "person": ada, "name": "", "session": session, "from": map[string]any{"at": "pt_trn_1"}}); r["ok"] != true || r["session"] != session {
		t.Fatalf("the resume from a point was not taken in its own session: %v", r)
	}
	if st := agent.opened()[len(agent.opened())-1]; st.ID != session || !st.Resume || st.At != "pt_trn_1" || st.Fork != "" {
		t.Fatalf("the agent was not opened at the point: %+v", st)
	}

	if r := b.ask(map[string]any{"do": "resume", "conversation": "cnv_copy", "person": ada, "name": "", "session": "ses_unheld", "from": map[string]any{"at": "pt_trn_1", "fork": "cnv_src"}}); r["why"] != "no-session" {
		t.Fatalf("a fork of a session this host does not hold was taken: %v", r)
	}
	r := b.ask(map[string]any{"do": "resume", "conversation": "cnv_copy", "person": ada, "name": "", "session": session, "from": map[string]any{"at": "pt_trn_1", "fork": "cnv_src"}})
	if r["ok"] != true || r["session"] == session || r["session"] == "" {
		t.Fatalf("the fork did not go on in a session of its own: %v", r)
	}
	if st := agent.opened()[len(agent.opened())-1]; st.ID != r["session"] || st.Resume || st.Fork != session || st.At != "pt_trn_1" {
		t.Fatalf("the agent was not opened as a copy from the point: %+v", st)
	}
	if held, _, _ := h.Kept.Get("cnv_src"); held != session {
		t.Fatalf("the fork moved its source's session to %q", held)
	}
}

func TestParseCommandReadsWhereAResumeGoesOnFromAndWhatATurnMayTake(t *testing.T) {
	for line, want := range map[string]bool{
		`{"do":"resume","id":"a","conversation":"c","person":"ada@example.com","name":"","session":"s","from":{"at":"p"}}`:                       true,
		`{"do":"resume","id":"a","conversation":"c","person":"ada@example.com","name":"","session":"s","from":{"at":null,"fork":"c0"}}`:          true,
		`{"do":"resume","id":"a","conversation":"c","person":"ada@example.com","name":"","session":"s","from":"p"}`:                              false,
		`{"do":"send","id":"a","conversation":"c","turn":"t","message":"m","words":"","limits":{"usd":0.5,"steps":40}}`:                          true,
		`{"do":"send","id":"a","conversation":"c","turn":"t","message":"m","words":"","limits":{"usd":-1,"steps":40}}`:                           false,
		`{"do":"send","id":"a","conversation":"c","turn":"t","message":"m","words":"","limits":[1]}`:                                             false,
		`{"do":"send","id":"a","conversation":"c","turn":"t","message":"m","words":"","limits":{"usd":1,"steps":4,"more":{"usd":2,"steps":-1}}}`: false,
	} {
		if _, _, ok := parseCommand([]byte(line)); ok != want {
			t.Errorf("parseCommand(%s) = %v, want %v", line, ok, want)
		}
	}
	c, _, _ := parseCommand([]byte(`{"do":"send","id":"a","conversation":"c","turn":"t","message":"m","words":"","limits":{"usd":0.5,"steps":40}}`))
	if c.Limits == nil || c.Limits.USD != 0.5 || c.Limits.Steps != 40 {
		t.Fatalf("the send's limits read as %+v", c.Limits)
	}
}

func TestAStartNamesTheRepositoryItsSessionBuildsIn(t *testing.T) {
	for _, do := range []string{`"do":"start"`, `"do":"resume","session":"s"`} {
		c, _, ok := parseCommand([]byte(`{` + do + `,"id":"a","conversation":"c","person":"ada@example.com","name":"","repository":"github.com/acme/shop"}`))
		if !ok || c.Repository != "github.com/acme/shop" {
			t.Fatalf("the command read as %+v, and its repository was named", c)
		}
	}
	// A remote's address is the repository as the hub names it, whichever way git writes it.
	for remote, want := range map[string]string{
		"git@github.com:acme/shop.git":             "github.com/acme/shop",
		"https://github.com/acme/shop":             "github.com/acme/shop",
		"https://GitHub.com/acme/shop.git/":        "github.com/acme/shop",
		"ssh://git@git.example.com:2222/acme/shop": "git.example.com/acme/shop",
		"https://git.example.com/acme/floor/shop":  "git.example.com/acme/floor/shop",
		"../shop": "",
		"":        "",
	} {
		if got := repositoryOf(remote); got != want {
			t.Errorf("repositoryOf(%q) = %q, want %q", remote, got, want)
		}
	}
	// A project T3 Code set aside is never built in, and one it names no repository for is known by its remote.
	gone := "2026-01-01T00:00:00Z"
	origin := func(string) string { return "git@github.com:acme/shop.git" }
	for _, p := range []struct {
		raw  string
		want bool
	}{
		{`{"id":"p","workspaceRoot":"/src/shop","repositoryIdentity":{"canonicalKey":"github.com/acme/shop"}}`, true},
		{`{"id":"p","workspaceRoot":"/src/shop","repositoryIdentity":{"canonicalKey":"github.com/ada/shop","origin":{"canonicalKey":"github.com/acme/shop"}}}`, true},
		{`{"id":"p","workspaceRoot":"/src/shop","repositoryIdentity":{"canonicalKey":"github.com/acme/till"}}`, false},
		{`{"id":"p","workspaceRoot":"/src/shop","repositoryIdentity":null}`, true},
		{`{"id":"p","workspaceRoot":"/src/shop","repositoryIdentity":{"canonicalKey":"github.com/acme/shop"},"archivedAt":"` + gone + `"}`, false},
	} {
		var project t3Project
		if err := json.Unmarshal([]byte(p.raw), &project); err != nil {
			t.Fatal(err)
		}
		if got := project.names("github.com/acme/shop", origin); got != p.want {
			t.Errorf("%s names the repository: %v, want %v", p.raw, got, p.want)
		}
	}
}

// The model and the effort the hub names on a start and a resume reach the
// agent.
func TestAStartRunsOnTheModelTheHubNames(t *testing.T) {
	agent := &stepper{}
	b := serve(t, &Host{Person: ada, Kept: &Kept{Dir: t.TempDir()}, Agent: agent})
	r := b.ask(map[string]any{"do": "start", "conversation": "cnv_model", "person": ada, "name": "", "model": "sonnet", "effort": "low"})
	b.ask(map[string]any{"do": "stop", "conversation": "cnv_model"})
	b.event("cnv_model", "session.ended", nil)
	b.ask(map[string]any{"do": "resume", "conversation": "cnv_model", "person": ada, "name": "", "session": r["session"], "model": "opus"})
	got := agent.opened()
	if len(got) != 2 || got[0].Model != "sonnet" || got[0].Effort != "low" || got[1].Model != "opus" || got[1].Effort != "" {
		t.Fatalf("the hub named sonnet at low, then opus, and the agent was opened with %+v", got)
	}
}

// A thread starts on the model the hub names, found by its id or another of
// its names, and never on another in its place. With none named it takes
// T3 Code's default, with that default's settings.
func TestAThreadStartsOnTheModelTheHubNames(t *testing.T) {
	var c t3Config
	if err := json.Unmarshal([]byte(`{
		"settings":{"defaultModelSelection":{"instanceId":"team","model":"claude-opus-9-1","options":[{"id":"effort","value":"medium"},{"id":"fastMode","value":true}]}},
		"providers":[
			{"instanceId":"off","enabled":false,"models":[{"slug":"claude-haiku-9","aliases":["haiku"]}]},
			{"instanceId":"own","enabled":true,"models":[{"slug":"claude-opus-9-1","aliases":["opus"]},{"slug":"claude-fable-9","aliases":["fable"]}]},
			{"instanceId":"team","enabled":true,"models":[{"slug":"claude-opus-9-1","aliases":["opus"]},{"slug":"claude-opus-9","aliases":["opus-9"]},{"slug":"claude-sonnet-9","aliases":["sonnet"]}]}
		]}`), &c); err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct{ model, effort, want string }{
		{"", "", `{"instanceId":"team","model":"claude-opus-9-1","options":[{"id":"effort","value":"medium"},{"id":"fastMode","value":true}]}`},
		{"default", "", `{"instanceId":"team","model":"claude-opus-9-1","options":[{"id":"effort","value":"medium"},{"id":"fastMode","value":true}]}`},
		{"opus", "high", `{"instanceId":"team","model":"claude-opus-9-1","options":[{"id":"effort","value":"high"},{"id":"fastMode","value":true}]}`},
		{"sonnet", "", `{"instanceId":"team","model":"claude-sonnet-9"}`},
		{"claude-opus-9", "low", `{"instanceId":"team","model":"claude-opus-9","options":[{"id":"effort","value":"low"}]}`},
		{"fable", "", `{"instanceId":"own","model":"claude-fable-9"}`},
	} {
		pick, err := c.starts(nil, x.model, x.effort)
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := json.Marshal(pick); string(got) != x.want {
			t.Errorf("a start that names %q at %q runs on %s, want %s", x.model, x.effort, got, x.want)
		}
	}
	if pick, err := c.starts(nil, "haiku", ""); err == nil {
		t.Fatalf("a model T3 Code does not offer started %+v in its place", pick)
	}
	// A thread that goes on moves to the hub's model on the account it is
	// on, and keeps its own settings only for the model they were for.
	old := &t3Model{InstanceID: "own", Model: "claude-fable-9", Options: []t3Option{{ID: "effort", Value: json.RawMessage(`"max"`)}}}
	for _, x := range []struct{ model, effort, want string }{
		{"opus", "", `{"instanceId":"own","model":"claude-opus-9-1"}`},
		{"fable", "", `{"instanceId":"own","model":"claude-fable-9","options":[{"id":"effort","value":"max"}]}`},
		{"", "low", `{"instanceId":"own","model":"claude-fable-9","options":[{"id":"effort","value":"low"}]}`},
	} {
		pick, err := c.starts(old, x.model, x.effort)
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := json.Marshal(pick); string(got) != x.want {
			t.Errorf("a thread that goes on with %q at %q runs on %s, want %s", x.model, x.effort, got, x.want)
		}
	}
}

// An estate whose gateway serves an older Opus says so in Claude Code's
// settings; a thread sent to the newest one there never ends.
func TestAFamilysNameIsTheModelThisMachineIsServed(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	t.Setenv("ANTHROPIC_DEFAULT_OPUS_MODEL", "")
	t.Setenv("ANTHROPIC_DEFAULT_SONNET_MODEL", "claude-sonnet-8")
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"env":{"ANTHROPIC_DEFAULT_OPUS_MODEL":"claude-opus-9"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for named, want := range map[string]string{"opus": "claude-opus-9", "sonnet": "claude-sonnet-8", "haiku": "haiku", "claude-opus-9-1": "claude-opus-9-1", "": ""} {
		if got := claudeMeans(named); got != want {
			t.Errorf("%q means %q on this machine, want %q", named, got, want)
		}
	}
}
