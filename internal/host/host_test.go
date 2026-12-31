package host

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

const ada = "ada@example.com"

// bench is the hub's side of a runner in a test: it sends commands, keeps
// every frame that comes back, and waits for the one a test needs.
type bench struct {
	t      *testing.T
	in     io.WriteCloser
	mu     sync.Mutex
	frames []map[string]any
	ids    int
	done   chan struct{}
}

func serve(t *testing.T, h *Host) *bench {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	b := &bench{t: t, in: inW, done: make(chan struct{})}
	go func() {
		_ = h.Serve(inR, outW)
		_ = outW.Close()
	}()
	go func() {
		defer close(b.done)
		sc := bufio.NewScanner(outR)
		sc.Buffer(make([]byte, 64<<10), 16<<20)
		for sc.Scan() {
			var f map[string]any
			if err := json.Unmarshal(sc.Bytes(), &f); err != nil {
				t.Errorf("the runner wrote a line that is no frame: %s", sc.Text())
				continue
			}
			b.mu.Lock()
			b.frames = append(b.frames, f)
			b.mu.Unlock()
		}
	}()
	t.Cleanup(b.close)
	return b
}

func (b *bench) close() {
	_ = b.in.Close()
	select {
	case <-b.done:
	case <-time.After(10 * time.Second):
		b.t.Error("the runner did not end with its input")
	}
}

// wait answers the first frame that fits, from place from on.
func (b *bench) wait(what string, fits func(map[string]any) bool) map[string]any {
	b.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		b.mu.Lock()
		for _, f := range b.frames {
			if fits(f) {
				b.mu.Unlock()
				return f
			}
		}
		b.mu.Unlock()
		if time.Now().After(deadline) {
			b.t.Fatalf("no %s came", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func (b *bench) raw(line string) {
	if _, err := io.WriteString(b.in, line+"\n"); err != nil {
		b.t.Fatal(err)
	}
}

// ask sends a command and answers its reply.
func (b *bench) ask(cmd map[string]any) map[string]any {
	b.t.Helper()
	b.mu.Lock()
	b.ids++
	id := "cmd_" + string(rune('a'+b.ids))
	b.mu.Unlock()
	cmd["id"] = id
	line, _ := json.Marshal(cmd)
	b.raw(string(line))
	return b.wait("reply to "+cmd["do"].(string), func(f map[string]any) bool { return f["re"] == id })
}

// event answers a conversation's first event of a kind that fits.
func (b *bench) event(conversation, kind string, fits func(e map[string]any) bool) map[string]any {
	b.t.Helper()
	f := b.wait(kind+" event", func(f map[string]any) bool {
		e, ok := f["event"].(map[string]any)
		return ok && f["conversation"] == conversation && e["kind"] == kind && (fits == nil || fits(e))
	})
	return f["event"].(map[string]any)
}

func (b *bench) start(conversation string) string {
	b.t.Helper()
	r := b.ask(map[string]any{"do": "start", "conversation": conversation, "person": ada, "name": "A test"})
	if r["ok"] != true {
		b.t.Fatalf("start was refused: %v", r)
	}
	return r["session"].(string)
}

func (b *bench) send(conversation, turn, words string) map[string]any {
	b.t.Helper()
	return b.ask(map[string]any{"do": "send", "conversation": conversation, "turn": turn, "message": "msg_" + turn, "words": words})
}

func scripted(t *testing.T) (*Host, string) {
	dir := t.TempDir()
	return &Host{Person: ada, Kept: &Kept{Dir: dir}, Agent: &Scripted{Dir: dir, Tick: time.Millisecond, Later: 20 * time.Millisecond}}, dir
}

func TestParseCommand(t *testing.T) {
	for line, want := range map[string]bool{
		`{"do":"start","id":"a","conversation":"c","person":"ada@example.com","name":""}`:            true,
		`{"do":"start","id":"a","conversation":"c","person":"","name":"x"}`:                          false,
		`{"do":"resume","id":"a","conversation":"c","person":"ada@example.com","name":"x"}`:          false,
		`{"do":"send","id":"a","conversation":"c","turn":"t","message":"m","words":""}`:              true,
		`{"do":"send","id":"a","conversation":"c","turn":"t","message":"m","words":null}`:            false,
		`{"do":"send","id":"a","conversation":"c","turn":"t","message":"m"}`:                         false,
		`{"do":"stream","id":"a","conversation":"c","after":0}`:                                      true,
		`{"do":"stream","id":"a","conversation":"c","after":-1}`:                                     false,
		`{"do":"stream","id":"a","conversation":"c","after":"2"}`:                                    false,
		`{"do":"stream","id":"a","conversation":"c"}`:                                                false,
		`{"do":"stop","id":"a","conversation":"c"}`:                                                  true,
		`{"do":"stop","id":"","conversation":"c"}`:                                                   false,
		`{"do":"start","id":"a","conversation":"c","person":"ada@example.com","name":"x","mark":""}`: false,
		`{"do":"rename","id":"a","conversation":"c","name":"x","mark":"🌱"}`:                          true,
		`{"do":"rename","id":"a","conversation":"c","name":"","mark":"🌱"}`:                           false,
		`{"do":"dance","id":"a","conversation":"c"}`:                                                 false,
		`["stop"]`:    false,
		`not a frame`: false,
		`{"do":"interrupt","id":"a","conversation":"c","more":{"that":"a later contract may add"}}`: true,
	} {
		if _, _, ok := parseCommand([]byte(line)); ok != want {
			t.Errorf("parseCommand(%s) = %v, want %v", line, ok, want)
		}
	}
	if _, id, _ := parseCommand([]byte(`{"do":"dance","id":"named"}`)); id != "named" {
		t.Errorf("a frame that is no command keeps its id for the refusal, got %q", id)
	}
}

func TestASessionThatRestsTooLongIsEnded(t *testing.T) {
	h, _ := scripted(t)
	h.Idle = 30 * time.Millisecond
	b := serve(t, h)
	session := b.start("cnv_idle")
	b.send("cnv_idle", "trn_1", "Reply with exactly this one word and nothing else: REST")
	b.event("cnv_idle", "turn.ended", nil)
	if e := b.event("cnv_idle", "session.ended", nil); e["why"] != "idle" {
		t.Fatalf("the session ended %v, want idle", e["why"])
	}
	if r := b.send("cnv_idle", "trn_2", "Hello"); r["why"] != "no-conversation" {
		t.Fatalf("a send after the session rested out answered %v", r)
	}
	// The session is kept: the hub resumes it for the next message.
	r := b.ask(map[string]any{"do": "resume", "conversation": "cnv_idle", "person": ada, "name": "A test", "session": session})
	if r["ok"] != true || r["at"] != float64(0) {
		t.Fatalf("the rested session did not resume: %v", r)
	}
}

func TestWorkATurnLeftRunningKeepsItsSessionPastTheIdleTime(t *testing.T) {
	h, dir := scripted(t)
	h.Idle, h.Work = 20*time.Millisecond, time.Hour
	h.Agent = &Scripted{Dir: dir, Tick: time.Millisecond, Later: 150 * time.Millisecond}
	b := serve(t, h)
	b.start("cnv_work")
	b.send("cnv_work", "trn_1", "Run this in the background: sleep 3 && echo WOKE\nThen stop.")
	if e := b.event("cnv_work", "turn.ended", nil); e["running"] != true {
		t.Fatalf("a turn that left a command running ended as %v", e)
	}
	// The command ends, and its turn comes: the session was not rested out under it.
	end := b.event("cnv_work", "turn.ended", func(e map[string]any) bool { return e["turn"] != "trn_1" })
	if end["running"] != nil {
		t.Fatalf("the agent's own turn ended as %v", end)
	}
	if e := b.event("cnv_work", "session.ended", nil); e["error"] != nil {
		t.Fatalf("a session at rest ended with %v", e["error"])
	}
	// Work that does not end is cut at its limit, and the end says so.
	h.Agent = &Scripted{Dir: dir, Tick: time.Millisecond, Later: time.Hour}
	h.Work = 30 * time.Millisecond
	b.start("cnv_stuck")
	b.send("cnv_stuck", "trn_1", "Run this in the background: sleep 3 && echo WOKE\nThen stop.")
	if e := b.event("cnv_stuck", "session.ended", nil); e["why"] != "idle" || e["error"] == nil {
		t.Fatalf("a command past its limit ended the session as %v", e)
	}
}

func TestAConversationIsHeldUntilTheHubSettlesIt(t *testing.T) {
	h, _ := scripted(t)
	b := serve(t, h)
	session := b.start("cnv_held")
	if !h.Kept.Rests(session) {
		t.Error("a conversation the hub never held is held")
	}
	b.ask(map[string]any{"do": "send", "conversation": "cnv_held", "turn": "trn_1", "message": "msg_1", "words": "Reply with exactly this one word and nothing else: REST", "hold": true})
	b.event("cnv_held", "turn.ended", nil)
	if h.Kept.Rests(session) {
		t.Error("a builder's conversation is let go while the hub holds it")
	}
	b.ask(map[string]any{"do": "stop", "conversation": "cnv_held"})
	if r := b.ask(map[string]any{"do": "settle", "conversation": "cnv_held"}); r["ok"] != true {
		t.Fatalf("a settle of a closed conversation was refused: %v", r)
	}
	if !h.Kept.Rests(session) {
		t.Error("a settled conversation is still held")
	}
}

// listing is an agent whose person sees each session in a list by its
// title, as T3 Code's does. closed says its app is not open.
type listing struct {
	*Scripted
	mu     sync.Mutex
	titles map[string]string
	closed bool
	told   chan func(map[string]Titled)
}

func (a *listing) Open(st Start) (Session, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !st.Resume {
		a.titles[st.ID] = marked(st.Mark, st.Name)
	}
	return a.Scripted.Open(st)
}

func (a *listing) Entitle(session, title string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return errors.New("not open")
	}
	a.titles[session] = title
	return nil
}

func (a *listing) Tidy(_ func(string) bool, titled func(map[string]Titled)) { a.told <- titled }
func (a *listing) Settled(string)                                           {}

// shows waits for a session's title to be the one named.
func (a *listing) shows(t *testing.T, session, title string) {
	t.Helper()
	got := ""
	for range 500 {
		a.mu.Lock()
		got = a.titles[session]
		a.mu.Unlock()
		if got == title {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("the person's list shows %q, want %q", got, title)
}

// A conversation has one title on the hub and in its person's list. A
// rename on either side reaches the other, once, and nothing the runner did
// itself is told to the hub as its person's.
func TestAConversationHasOneTitleOnTheHubAndInItsPersonsList(t *testing.T) {
	h, _ := scripted(t)
	a := &listing{Scripted: h.Agent.(*Scripted), titles: map[string]string{}, told: make(chan func(map[string]Titled), 1)}
	h.Agent = a
	b := serve(t, h)
	titled := <-a.told
	start := func(conversation, name, mark string) string {
		cmd := map[string]any{"do": "start", "conversation": conversation, "person": ada, "name": name}
		if mark != "" {
			cmd["mark"] = mark
		}
		return b.ask(cmd)["session"].(string)
	}
	till, old := start("cnv_till", "The till", "🌱"), start("cnv_old", "The door", "")
	a.shows(t, till, "🌱 The till")
	a.shows(t, old, "🤖 The door")
	b.ask(map[string]any{"do": "stop", "conversation": "cnv_till"})

	// The person's title goes to the hub, and its mark comes back. A hub
	// that named no mark is told nothing.
	read := func(session, title string, at time.Time) {
		a.mu.Lock()
		a.titles[session] = title
		a.mu.Unlock()
		titled(map[string]Titled{session: {Title: title, At: at}})
	}
	read(old, "Mine", time.Now())
	read(till, "The counter", time.Now())
	b.wait("the person's name for it", func(f map[string]any) bool {
		n, _ := f["named"].(map[string]any)
		return n["conversation"] == "cnv_till" && n["name"] == "The counter"
	})
	a.shows(t, till, "🌱 The counter")

	// The hub's reaches the list, though the app was closed when it came.
	a.mu.Lock()
	a.closed = true
	a.mu.Unlock()
	before := time.Now()
	if r := b.ask(map[string]any{"do": "rename", "conversation": "cnv_till", "name": "The drawer", "mark": "🌱"}); r["ok"] != true {
		t.Fatalf("a rename of a closed conversation was refused: %v", r)
	}
	a.mu.Lock()
	a.closed = false
	a.mu.Unlock()
	titled(map[string]Titled{till: {Title: "🌱 The counter", At: time.Now()}})
	a.shows(t, till, "🌱 The drawer")
	// What the list said before that is old, and what it says after is the
	// runner's own.
	for range 500 {
		if v, _ := h.Kept.read("cnv_till"); v.Shown == "🌱 The drawer" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	titled(map[string]Titled{till: {Title: "🌱 The counter", At: before}})
	titled(map[string]Titled{till: {Title: "🌱 The drawer", At: time.Now()}})
	b.ask(map[string]any{"do": "settle", "conversation": "cnv_till"})
	b.mu.Lock()
	defer b.mu.Unlock()
	told := 0
	for _, f := range b.frames {
		if f["named"] != nil {
			told++
		}
	}
	if told != 1 {
		t.Errorf("the hub was told %d names, want the person's one", told)
	}
}

func TestATurnKeepsItsSessionFromRestingOut(t *testing.T) {
	h, _ := scripted(t)
	h.Idle = 20 * time.Millisecond
	b := serve(t, h)
	b.start("cnv_long")
	b.send("cnv_long", "trn_1", "Write the whole numbers from 1 to 100 in order, one on each line, and nothing else.")
	end := b.event("cnv_long", "turn.ended", nil)
	if end["outcome"] != "done" {
		t.Fatalf("a turn longer than the idle time ended %v", end["outcome"])
	}
}

// stuck is an agent whose turn never ends, and whose process ends only
// when it is closed.
type stuck struct{ closed chan struct{} }

func (a *stuck) Name() string { return "stuck" }
func (a *stuck) Open(st Start) (Session, error) {
	return &stuckSession{a: a, st: st}, nil
}

type stuckSession struct {
	a  *stuck
	st Start
}

func (s *stuckSession) Send(turn, message, _ string, _ *Runs) error {
	s.st.Emit(TurnStarted{Turn: turn, Message: message})
	return nil
}
func (s *stuckSession) Interrupt() error { return nil }
func (s *stuckSession) Close()           { close(s.a.closed) }

func TestATurnThatDoesNotStopIsEndedWithItsSession(t *testing.T) {
	agent := &stuck{closed: make(chan struct{})}
	h := &Host{Person: ada, Kept: &Kept{Dir: t.TempDir()}, Agent: agent, Halt: 20 * time.Millisecond}
	b := serve(t, h)
	b.start("cnv_stuck")
	b.send("cnv_stuck", "trn_1", "Hello")
	b.event("cnv_stuck", "turn.started", nil)
	if r := b.ask(map[string]any{"do": "interrupt", "conversation": "cnv_stuck"}); r["ok"] != true {
		t.Fatalf("interrupt was refused: %v", r)
	}
	if e := b.event("cnv_stuck", "turn.ended", nil); e["outcome"] != "stopped" {
		t.Fatalf("the turn that would not stop ended %v", e["outcome"])
	}
	if e := b.event("cnv_stuck", "session.ended", nil); e["why"] != "exited" || e["error"] == nil {
		t.Fatalf("the session ended %v", e)
	}
	select {
	case <-agent.closed:
	case <-time.After(time.Second):
		t.Fatal("the agent's process was left running")
	}
}

// falls is an agent whose process ends by itself as its first turn begins.
type falls struct{}

func (falls) Name() string { return "falls" }
func (falls) Open(st Start) (Session, error) {
	return &fallen{st: st}, nil
}

type fallen struct{ st Start }

func (s *fallen) Send(turn, message, _ string, _ *Runs) error {
	go func() {
		s.st.Emit(TurnStarted{Turn: turn, Message: message})
		s.st.Exited("it fell over", false)
	}()
	return nil
}
func (s *fallen) Interrupt() error { return nil }
func (s *fallen) Close()           {}

func TestASessionThatFallsOverFailsItsTurnAndIsNotKept(t *testing.T) {
	h := &Host{Person: ada, Kept: &Kept{Dir: t.TempDir()}, Agent: falls{}}
	b := serve(t, h)
	session := b.start("cnv_falls")
	b.send("cnv_falls", "trn_1", "Hello")
	end := b.event("cnv_falls", "turn.ended", nil)
	if end["outcome"] != "failed" || end["error"] != "it fell over" {
		t.Fatalf("the turn ended %v", end)
	}
	if e := b.event("cnv_falls", "session.ended", nil); e["why"] != "exited" || e["error"] != "it fell over" {
		t.Fatalf("the session ended %v", e)
	}
	// It never answered once, so there is nothing to resume.
	r := b.ask(map[string]any{"do": "resume", "conversation": "cnv_falls", "person": ada, "name": "A test", "session": session})
	if r["why"] != "no-session" {
		t.Fatalf("a resume of a session that never answered: %v", r)
	}
}

func TestAStreamSaysWhenItLetTheOldestGo(t *testing.T) {
	h, _ := scripted(t)
	h.Keep = 3
	b := serve(t, h)
	b.start("cnv_gap")
	b.send("cnv_gap", "trn_1", "Write the whole numbers from 1 to 10 in order, one on each line, and nothing else.")
	b.event("cnv_gap", "turn.ended", nil)
	// 12 events were sent: the start, ten numbers, the end. Three are kept.
	r := b.ask(map[string]any{"do": "stream", "conversation": "cnv_gap", "after": 2})
	if r["ok"] != true || r["at"] != float64(12) || r["gap"] != true {
		t.Fatalf("a stream past what is kept answered %v", r)
	}
	if r := b.ask(map[string]any{"do": "stream", "conversation": "cnv_gap", "after": 9}); r["gap"] != nil {
		t.Fatalf("a stream within what is kept said gap: %v", r)
	}
}

func TestTheRunnerNeedsItsPerson(t *testing.T) {
	if err := Run([]string{"--agent", "scripted"}, os.Stdin, io.Discard); err == nil {
		t.Fatal("a runner with no person started")
	}
}

func TestASendTakenAgainBeginsNothing(t *testing.T) {
	h, _ := scripted(t)
	b := serve(t, h)
	b.start("cnv_twice")
	first := map[string]any{"do": "send", "conversation": "cnv_twice", "turn": "trn_1", "message": "msg_trn_1", "words": "Write the whole numbers from 1 to 400 in order, one on each line, and nothing else."}
	if r := b.ask(first); r["ok"] != true {
		t.Fatalf("the send was refused: %v", r)
	}
	b.event("cnv_twice", "turn.started", nil)
	// The hub did not hear the answer and sends it again while the turn runs: taken, not busy.
	if r := b.ask(first); r["ok"] != true {
		t.Fatalf("the same send, while its turn runs, answered %v", r)
	}
	b.event("cnv_twice", "turn.ended", nil)
	// And again after the turn ended.
	if r := b.ask(first); r["ok"] != true {
		t.Fatalf("the same send, after its turn ended, answered %v", r)
	}
	if r := b.send("cnv_twice", "trn_2", "Reply with exactly this one word and nothing else: ONCE"); r["ok"] != true {
		t.Fatalf("the next send was refused: %v", r)
	}
	b.event("cnv_twice", "turn.ended", func(e map[string]any) bool { return e["turn"] == "trn_2" })
	b.mu.Lock()
	defer b.mu.Unlock()
	began := 0
	for _, f := range b.frames {
		if e, ok := f["event"].(map[string]any); ok && e["kind"] == "turn.started" && e["turn"] == "trn_1" {
			began++
		}
	}
	if began != 1 {
		t.Fatalf("the turn began %d times, want once", began)
	}
}

func TestARunnerWhoseProgramIsReplacedEndsAfterTheTurnUnderWay(t *testing.T) {
	h, _ := scripted(t)
	program := filepath.Join(t.TempDir(), "graft-runner")
	if err := os.WriteFile(program, []byte("the old release"), 0o755); err != nil {
		t.Fatal(err)
	}
	h.Program, h.Look = program, time.Millisecond
	b := serve(t, h)
	b.start("cnv_new")
	b.send("cnv_new", "trn_1", "Write the whole numbers from 1 to 100 in order, one on each line, and nothing else.")
	next := program + ".new"
	if err := os.WriteFile(next, []byte("the new release"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, program); err != nil {
		t.Fatal(err)
	}
	select {
	case <-b.done:
	case <-time.After(10 * time.Second):
		t.Fatal("the runner kept going on a replaced program")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	last := b.frames[len(b.frames)-1]
	if e, _ := last["event"].(map[string]any); e == nil || e["kind"] != "turn.ended" || e["outcome"] != "done" {
		t.Fatalf("the runner ended before the turn under way did; its last frame was %v", last)
	}
}
