package desk

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/orchard-suite/graft/internal/host"
	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/runtime/claude"
	"github.com/orchard-suite/graft/internal/store"
	"github.com/orchard-suite/graft/internal/vantage"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// The shared host (ORC-0077 point 4). Graft holds one line to its hub for
// every person's conversation on the shared host, and runs each one in a
// sandbox of its own (GRAFT_SHARED_HOST), on the estate's own sandbox
// image, so the engine that runs it is always this Graft's: the same runner a person's machine runs, inside the sandbox's engine,
// where Claude Code reaches the model only through the gate under the
// conversation's own secret. A start or a resume opens the sandbox; the
// session's end closes it, and with it everything the conversation kept.
// Graft reads each conversation back from the hub before it opens one, so
// the line never decides who it runs for or what it may spend.

// SharedLine is the shared host's line to its hub: the hub's commands
// down, and what the conversations said up.
type SharedLine interface {
	Commands(ctx context.Context, each func(frame string)) error
	// Say sends lines up and answers what the hub said it takes.
	Say(ctx context.Context, lines []string) (takes []string, err error)
}

// ConversationRunner is a sandbox whose engine runs a conversation's
// runner, and unpacks the files it kept.
type ConversationRunner interface {
	Runner(ctx context.Context, s claude.RunnerStart, in io.Reader, out io.Writer) error
	Unpack(ctx context.Context, dir string, pack io.Reader) error
}

// sharedAgent is the agent the shared host says it runs: Graft's own,
// on no template. The hub keeps it as a conversation's template when none
// was picked.
const sharedAgent = "claude-code"

// sharedCan is what a conversation on the shared host can do beyond the
// contract's verbs (ORC-0063 point 11): it takes the files its person sent
// into its sandbox, holds a turn to the limits the hub sets, goes back to
// a point of its session or on from another conversation's, moves
// a turn that nears its limits to the bigger budget its send allowed, asks
// its person for a secret, runs on the model, the level of thought, and the persona its
// person picked, which it reads back from the hub, moves to another model or
// level between two turns, and says at a turn's end
// whether work the turn left still runs. The last is the host's own: it
// takes the hub's word that someone looks at the room.
var sharedCan = []string{"files", "limits", "rewind", "fork", "grow", "secrets", "model", "effort", "switch", "persona", "hold", "watched"}

// sharedHello is the shared host's hello: it runs every person's
// conversations, so it names no person; it names what they can do, and the
// conversations it still holds, which a stopping Graft left going
// (GRF-1005).
func sharedHello(holds []string) string {
	b, _ := json.Marshal(struct {
		Hello  int      `json:"hello"`
		Agent  string   `json:"agent"`
		Person string   `json:"person"`
		Can    []string `json:"can"`
		Holds  []string `json:"holds,omitempty"`
	}{1, sharedAgent, "", sharedCan, holds})
	return string(b)
}

// sharedBeat is how often the shared host says it is here when nothing
// else goes up.
const sharedBeat = 15 * time.Second

// watchedMost is the longest one word that someone looks at the room holds.
const watchedMost = 5 * time.Minute

// hosted is one conversation on the shared host while its sandbox lives.
type hosted struct {
	id  string
	in  chan string
	box *Box
	// person is who it runs for, and template the agent template it runs
	// on, nil for none: the gate lends its tools to them alone.
	person   string
	template *program.Template
	// name is its person's name, which its commits carry.
	name string
	// model is the model its runs use: see hostedModel.
	model string
	// effort is how hard the model thinks, as its person picked it.
	effort string
	// sprout says the hub's chat holds Sprout's own tools for it; web is
	// the web it may read, nil for a job's.
	sprout bool
	web    *store.Web
	// holds keeps its Claude Code to the plugins and skills its person's
	// packs hold, nil where none were read.
	holds *claude.Holds
	// chat is what the hub's chat that draws its words is, as the hub gave it.
	chat string
	// stack is its person's stack of instructions as the hub gave it.
	stack string
	// skills are those its person's spaces wrote, none for a job.
	skills []claude.SpaceSkill
	// job is the install's run it is, nil for a person's own conversation:
	// the gate lends a job's tools its install's authority, and each turn
	// that ends is the run's entry in the catalog.
	job *store.Job
	// over says it took its last command: one that comes now is refused.
	over bool
	// keeps packs its files at its turns' ends, one pack at a time.
	keeps keeping
}

// command is the part of a command the shared host reads itself: the rest
// is the runner's.
type command struct {
	ID           string `json:"id"`
	Do           string `json:"do"`
	Conversation string `json:"conversation"`
	Person       string `json:"person"`
	// Template is the agent template the conversation runs on, which the
	// hub held to one its person may use; empty for none.
	Template string `json:"template"`
	// Words are a send's or a steer's words from its person, whose web
	// addresses the conversation then holds.
	Words string `json:"words"`
	// Watched is no command: someone looks at the room, for so many seconds
	// more unless the hub says it again.
	Watched *struct {
		Room int `json:"room"`
	} `json:"watched"`
	// From.Fork is the conversation a resume copies, whose files the copy
	// starts from.
	From *struct {
		Fork string `json:"fork"`
	} `json:"from"`
}

// HostShared holds the hub's shared line until ctx ends. Its hello goes
// once, as it starts, after it picked up each conversation a stopping
// Graft left going: the hub then takes every other conversation it
// thought was open here as gone, which it is.
func (d *Desk) HostShared(ctx context.Context) {
	if d.line == nil || !d.cfg.SharedHost {
		return
	}
	up := make(chan string, 4096)
	said := make(chan struct{})
	u := newUpLine(d.isJob)
	d.mu.Lock()
	d.up = u
	d.mu.Unlock()
	go func() {
		defer close(said)
		d.sayUp(ctx, up, u)
	}()
	defer func() { <-said }()
	go d.tellRoom(ctx, up, u)
	picked := d.pickUp(ctx)
	holds := make([]string, 0, len(picked))
	for _, p := range picked {
		holds = append(holds, p.h.id)
	}
	send(ctx, up, sharedHello(holds))
	for _, p := range picked {
		d.workers.Add(1)
		go func() {
			defer d.workers.Done()
			d.hostRunner(ctx, p.h, p.start, p.session, p.from, up)
		}()
	}
	back := time.Second
	for ctx.Err() == nil {
		opened := d.now()
		// A hub that comes back may be a newer one, which wants the list of
		// templates at once.
		d.announce(ctx)
		err := d.line.Commands(ctx, func(f string) { d.shared(ctx, f, up) })
		if ctx.Err() != nil {
			return
		}
		if d.now().Sub(opened) > time.Minute {
			back = time.Second
		}
		d.log.Warn("the shared line dropped", "error", err, "again_in", back.String())
		select {
		case <-ctx.Done():
			return
		case <-time.After(back):
		}
		back = min(back*2, time.Minute)
	}
}

// shared takes one command off the line: to its conversation's runner, or,
// where none runs, a start or a resume opens one.
func (d *Desk) shared(ctx context.Context, frame string, up chan<- string) {
	var c command
	err := json.Unmarshal([]byte(frame), &c)
	if err == nil && c.ID == "" && c.Watched != nil {
		d.lookers.look(min(time.Duration(c.Watched.Room)*time.Second, watchedMost))
		return
	}
	if err != nil || c.ID == "" || c.Conversation == "" {
		send(ctx, up, refusal(c.ID, "bad-frame", "That frame is not a command of this contract."))
		return
	}
	d.mu.Lock()
	u := d.up
	d.mu.Unlock()
	if u != nil {
		u.expect(c.ID, c.Conversation)
	}
	d.mu.Lock()
	h := d.hosted[c.Conversation]
	if h != nil && !h.over {
		if c.Do == "send" || c.Do == "steer" {
			d.holdAddresses(ctx, c.Conversation, addresses(c.Words))
		}
		select {
		case h.in <- frame:
		default:
			send(ctx, up, refusal(c.ID, "busy", "That conversation has more commands waiting than it takes."))
		}
		d.mu.Unlock()
		return
	}
	if h == nil && (c.Do == "start" || c.Do == "resume") {
		h = &hosted{id: c.Conversation, in: make(chan string, 256)}
		h.in <- frame
		d.hosted[c.Conversation] = h
		d.mu.Unlock()
		d.workers.Add(1)
		go func() {
			defer d.workers.Done()
			d.runHosted(ctx, h, c, up)
		}()
		return
	}
	d.mu.Unlock()
	send(ctx, up, unopened(c))
}

// isJob says whether a conversation open here is an install's job.
func (d *Desk) isJob(conversation string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	h := d.hosted[conversation]
	return h != nil && h.job != nil
}

// unopened answers a command for a conversation no sandbox here holds.
func unopened(c command) string {
	if c.Do == "stop" || c.Do == "settle" {
		return `{"re":` + jsonString(c.ID) + `,"ok":true}`
	}
	return refusal(c.ID, "no-conversation", "That conversation is not open on this host.")
}

// send puts one line on its way up, unless ctx ended.
func send(ctx context.Context, up chan<- string, line string) {
	select {
	case up <- line:
	case <-ctx.Done():
	}
}

func refusal(id, why, says string) string {
	return `{"re":` + jsonString(id) + `,"ok":false,"why":` + jsonString(why) + `,"says":` + jsonString(says) + `}`
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// runHosted opens a conversation's sandbox, runs its runner there until
// its session ends, and closes it all.
func (d *Desk) runHosted(ctx context.Context, h *hosted, open command, up chan<- string) {
	owner := "conversation:" + h.id
	defer func() {
		d.mu.Lock()
		h.over = true
		if d.hosted[h.id] == h {
			delete(d.hosted, h.id)
		}
		d.mu.Unlock()
		// A Graft that stops answers nothing it holds: the hub sends it
		// again to the next one.
		for ctx.Err() == nil {
			select {
			case f := <-h.in:
				var c command
				_ = json.Unmarshal([]byte(f), &c)
				send(ctx, up, unopened(c))
			default:
				return
			}
		}
	}()
	secret, err := d.openHosted(ctx, h, open, owner)
	if err != nil {
		d.log.Warn("a shared conversation did not open", "conversation", h.id, "error", err)
		<-h.in
		send(ctx, up, refusal(open.ID, "failed", "Its sandbox did not open: "+err.Error()))
		return
	}
	d.mu.Lock()
	job := h.job != nil
	d.mu.Unlock()
	start := d.runnerStart(h.id, open.Person, h.name, secret, h.template, h.model, h.effort, h.chat, h.stack, h.holds, job)
	if h.sprout {
		start.MCP = withSprout(start.MCP, d.cfg.HandleURL, secret)
	}
	start.Skills = h.skills
	d.hostRunner(ctx, h, start, HashSecret(secret), &session{id: h.id}, up)
}

// hostRunner runs a conversation's runner in its sandbox from start, its
// events read on from where from left them, until its session ends, and
// closes it all. Where Graft stops first and its sandbox can be found
// again, it leaves the runner going for the next Graft (GRF-1005).
func (d *Desk) hostRunner(ctx context.Context, h *hosted, start claude.RunnerStart, session string, from *session, up chan<- string) {
	owner := "conversation:" + h.id
	done := context.WithoutCancel(ctx)
	left := false
	defer func() {
		d.mu.Lock()
		h.over = true
		if d.hosted[h.id] == h {
			delete(d.hosted, h.id)
		}
		d.mu.Unlock()
		if left {
			d.letGo(h.box.Run)
			return
		}
		// The gate lends it nothing more, on any copy, and forgets what it
		// counted and the hold on its person's spend, at once: a newer session
		// that takes the conversation later counts from nothing. One that took
		// it already keeps all of it.
		if _, err := d.store.EndHosted(done, h.id, session, owner); err != nil {
			d.log.Warn("a shared conversation's gate view not forgotten; its session's end takes it", "conversation", h.id, "error", err)
		}
		// The sandbox ends; the conversation's files go to the hub first, for
		// the next one (ORC-0077 point 9).
		if h.box.Lost == nil || !h.box.Lost() {
			h.keeps.packing.Lock()
			if err := d.keepFiles(done, h.id, h.box.WS); err != nil {
				d.log.Warn("a shared conversation's files were not kept", "conversation", h.id, "error", err)
			}
			h.keeps.packing.Unlock()
		}
		// Its secret ends before its sandbox does: a quiet conversation holds none.
		_ = d.store.CloseSession(done, session)
		h.box.Close(done)
		d.log.Info("shared conversation ended", "conversation", h.id, "run", h.box.Run)
	}()
	runner := h.box.RT.(ConversationRunner)
	if _, ok := d.boxes.(Rejoins); ok && h.box.Held != nil {
		start.Key = h.id
	}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ran := make(chan error, 1)
	go func() {
		err := runner.Runner(ctx, start, inR, outW)
		_ = outW.CloseWithError(err)
		ran <- err
	}()
	stop, fed := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(fed)
		for {
			select {
			case <-stop:
				return
			case f := <-h.in:
				f = d.handIn(ctx, h, f)
				if _, err := io.WriteString(inW, f+"\n"); err != nil {
					return
				}
			}
		}
	}()
	mend := func(kind, line string) string {
		switch kind {
		case "tool.started":
			d.nearCost(ctx, h)
		case "tool.ended":
			return d.shown(ctx, h, line)
		case "turn.grew":
			return d.grew(ctx, h, line)
		case "turn.ended":
			line = d.costed(ctx, h, line)
			if why := d.spentTurn(ctx, h); why != "" {
				return limited(line, why)
			}
		case "session.ended":
			d.toldCeiling(ctx, h, line)
		}
		return line
	}
	ended := relay(ctx, from, outR, up, func() { _ = inW.Close() }, func(outcome string, costUSD float64) { d.turnEnded(done, h, outcome, costUSD); d.keepTurn(done, h) }, mend)
	_ = inW.Close()
	err := <-ran
	close(stop)
	<-fed
	if ctx.Err() != nil && start.Key != "" && !ended.over && (h.box.Lost == nil || !h.box.Lost()) {
		// Graft stops: the runner goes on in its sandbox, and the next Graft
		// picks it up from here (GRF-1005).
		if err := d.leave(done, h, session, ended); err == nil {
			left = true
			return
		} else {
			d.countRestart(done, "lost")
			d.log.Warn("a shared conversation could not be left going; it ends", "conversation", h.id, "error", err)
		}
	}
	if !ended.over {
		why := "its sandbox stopped"
		if c := d.prog.Ceiling(h.template); d.killedAtCeiling(done, h, c) {
			most, _ := program.Quantity(c.Memory)
			why = host.CeilingWhy(most)
		} else if err != nil {
			why += ": " + err.Error()
		}
		if ended.turn != "" {
			d.turnEnded(done, h, host.Failed, 0)
		}
		ended.close(ctx, up, why)
	}
}

// testsWaitMost is how long a job's open waits for its version's tests
// to run.
const testsWaitMost = 30 * time.Minute

// awaitTests holds a job's open while its template's version has no test
// that ran: a new version is tested soon after Graft starts, and a run
// fired in that window waits for its result rather than fail. A version
// whose tests ran is judged at once, and the wait ends at testsWaitMost.
func (d *Desk) awaitTests(ctx context.Context, id string, t *program.Template) {
	if t.Live() {
		return
	}
	until := d.now().Add(testsWaitMost)
	for told := false; ; told = true {
		res, err := d.store.TemplateTest(ctx, t.Name, t.Version)
		if err != nil || (res != nil && res.Unstarted == "") || d.now().After(until) {
			return
		}
		if !told {
			d.log.Info("a job waits for its version's tests", "conversation", id, "template", t.Key())
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(d.testsWait):
		}
	}
}

// hostedCopy is the copy of a conversation's template that runs: the one
// the hub names (ORC-2008), once its tests let it serve the person
// (GRF-5009).
func (d *Desk) hostedCopy(ctx context.Context, id string, t *program.Template, got vantage.Shared) (*program.Template, error) {
	run, why, err := d.named(ctx, t, got.Template)
	if err == nil && why == "" {
		if jobOf(got) != nil {
			d.awaitTests(ctx, id, run)
		}
		why, err = d.serves(ctx, run, got.Person)
	}
	if err != nil {
		return nil, fmt.Errorf("read whether %s serves its person: %w", t.Name, err)
	}
	if why != "" {
		return nil, errors.New(why)
	}
	return run, nil
}

// openHosted reads the conversation back, and opens its sandbox, held to
// its person's budget at the gate.
func (d *Desk) openHosted(ctx context.Context, h *hosted, c command, owner string) (string, error) {
	t, err := d.hostedTemplate(c.Template)
	if err != nil {
		return "", err
	}
	got, err := d.vantage.Opening(ctx, h.id)
	switch {
	case errors.Is(err, vantage.ErrNoShared):
		return "", errors.New("the hub holds no such conversation on the shared host")
	case err != nil:
		return "", fmt.Errorf("read the conversation back: %w", err)
	case !got.Open:
		return "", errors.New("the hub runs that conversation elsewhere now")
	case !strings.EqualFold(got.Person, c.Person):
		return "", errors.New("the hub says that conversation is another person's")
	case got.BudgetUSD <= 0:
		return "", errors.New("its person has no budget left")
	}
	if t != nil {
		run, err := d.hostedCopy(ctx, h.id, t, got)
		if err != nil {
			return "", err
		}
		t = run
	}
	model, err := d.hostedModel(ctx, t, got)
	if err != nil {
		return "", err
	}
	var skills []claude.SpaceSkill
	if jobOf(got) == nil {
		for _, s := range got.Skills {
			skills = append(skills, claude.SpaceSkill(s))
		}
	}
	t, holds := d.equip(ctx, owner, holderOf(got), t, got.Stack, got.Apps)
	stack := ""
	if got.Stack != nil {
		stack = got.Stack.Text
	}
	secret, err := d.openSession(ctx, owner)
	if err != nil {
		return "", err
	}
	// A copy of another conversation starts from that one's files, its
	// session with them; one open here keeps them first, as they stand.
	files := h.id
	if c.From != nil && c.From.Fork != "" {
		files = c.From.Fork
		d.keepOpen(ctx, files)
	}
	box, err := d.openSandbox(ctx, h.id, files, got.Person, secret, t)
	if err != nil {
		_ = d.store.CloseSession(context.WithoutCancel(ctx), HashSecret(secret))
		return "", err
	}
	d.mu.Lock()
	h.box, h.person, h.name, h.template, h.model, h.effort, h.job, h.holds, h.chat, h.stack = box, got.Person, got.PersonName, t, model, got.Effort, jobOf(got), holds, got.Chat, stack
	h.sprout, h.web, h.skills = got.Sprout && jobOf(got) == nil, webOf(got), skills
	d.mu.Unlock()
	// The session takes the conversation before it holds its person's
	// spend, so the end of a session it replaces forgets nothing of its own.
	err = d.keepGateView(ctx, h, HashSecret(secret))
	if err != nil {
		err = fmt.Errorf("keep what the gate lends it: %w", err)
	} else if err = d.store.HoldBudget(ctx, owner, store.Hold{USD: got.BudgetUSD, Tokens: d.prog.Limits.Tokens}); err != nil {
		_, _ = d.store.EndHosted(context.WithoutCancel(ctx), h.id, HashSecret(secret), owner)
	}
	if err != nil {
		done := context.WithoutCancel(ctx)
		_ = d.store.CloseSession(done, HashSecret(secret))
		box.Close(done)
		return "", err
	}
	d.log.Info("shared conversation started", "conversation", h.id, "run", box.Run, "budget_usd", got.BudgetUSD, "template", c.Template)
	return secret, nil
}

// openSandbox starts a conversation's sandbox under its session's secret,
// bound to the sandbox's address, held to its ceiling, with an engine that
// runs the runner. On a template it is the template's own sandbox and
// image (ORC-0075), whose engine runs this Graft's binary, so a template
// built on an older Graft still runs the runner Graft asks for.
func (d *Desk) openSandbox(ctx context.Context, id, files, person, secret string, t *program.Template) (*Box, error) {
	f := onTemplate(BoxFor{Request: "conversation:" + id, Stage: "conversation", Key: "conversation-" + id, Home: d.cfg.WorkDir, For: person, Secret: secret, Ceiling: d.prog.Ceiling(t)}, t)
	box, err := d.startConversation(ctx, f, t)
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*Box, error) {
		box.Close(context.WithoutCancel(ctx))
		return nil, err
	}
	engine, ok := box.RT.(ConversationRunner)
	if !ok {
		return fail(errors.New("this Graft's sandboxes cannot run a conversation's runner"))
	}
	if box.Address != "" {
		if err := d.store.BindSession(ctx, HashSecret(secret), box.Address); err != nil {
			return fail(err)
		}
	}
	if err := d.restoreFiles(ctx, files, engine); err != nil {
		return fail(err)
	}
	return box, nil
}

// session is what the shared host saw of a conversation's events on their
// way up: their place, the turn under way, and whether the session ended.
type session struct {
	id   string
	n    int
	turn string
	over bool
}

// relay sends a runner's frames up as they come, past its own hello, until
// its output ends, and calls ended once its session ends. mend is each
// event as the hub hears it, by its kind.
func relay(ctx context.Context, s *session, out io.Reader, up chan<- string, ended func(), turned func(outcome string, costUSD float64), mend func(kind, line string) string) *session {
	id := s.id
	lines := bufio.NewScanner(out)
	lines.Buffer(make([]byte, 64<<10), 64<<20)
	for lines.Scan() {
		line := strings.TrimSpace(lines.Text())
		var f struct {
			Hello        *int   `json:"hello"`
			Re           string `json:"re"`
			Conversation string `json:"conversation"`
			N            int    `json:"n"`
			Event        struct {
				Kind    string  `json:"kind"`
				Turn    string  `json:"turn"`
				Outcome string  `json:"outcome"`
				CostUSD float64 `json:"costUsd"`
			} `json:"event"`
		}
		if line == "" || json.Unmarshal([]byte(line), &f) != nil || f.Hello != nil || strings.HasPrefix(f.Re, windID) {
			continue
		}
		if f.Conversation == id && f.N > 0 {
			s.n = f.N
			line = mend(f.Event.Kind, line)
			// The turn ends as it was mended: its cost is the gate's.
			_ = json.Unmarshal([]byte(line), &f)
			switch f.Event.Kind {
			case "turn.started":
				s.turn = f.Event.Turn
			case "turn.ended":
				s.turn = ""
				turned(f.Event.Outcome, f.Event.CostUSD)
			case "session.ended":
				s.over = true
			}
		}
		send(ctx, up, line)
		if s.over {
			ended()
		}
	}
	return s
}

// close says the session ended, with the turn under way failed, where its
// runner stopped before it said so.
func (s *session) close(ctx context.Context, up chan<- string, why string) {
	put := func(e map[string]any) {
		s.n++
		b, _ := json.Marshal(map[string]any{"conversation": s.id, "n": s.n, "event": e})
		send(ctx, up, string(b))
	}
	if s.turn != "" {
		// Its sandbox took the turn with it: its person may go on with it.
		put(map[string]any{"kind": "turn.ended", "turn": s.turn, "outcome": "failed", "model": "", "tokens": map[string]int{"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0}, "costUsd": 0, "ms": 0, "error": why, "resumable": true})
	}
	put(map[string]any{"kind": "session.ended", "why": "exited", "error": why})
	s.over = true
}

// restarts counts the conversations a Graft's stop crossed (GRF-1005).
var restarts, _ = otel.Meter("graft").Int64Counter("graft.conversation.restarts",
	metric.WithDescription("Shared conversations a Graft stop crossed, by program and outcome: left going by the stopping Graft, picked up by the next, or lost."))

func (d *Desk) countRestart(ctx context.Context, outcome string) {
	restarts.Add(context.WithoutCancel(ctx), 1, metric.WithAttributes(attribute.String("program", d.prog.Name), attribute.String("outcome", outcome)))
}

// leave keeps what the next Graft needs to pick a conversation up, and
// lets go of it here with its sandbox, its session, and its budget left
// standing (GRF-1005).
func (d *Desk) leave(ctx context.Context, h *hosted, session string, at *session) error {
	d.mu.Lock()
	k := store.KeptConversation{ID: h.id, Person: h.person, Model: h.model, Job: h.job, Box: h.box.Held, Session: session, N: at.n, Turn: at.turn, At: d.now(), Sprout: h.sprout, Web: h.web}
	if h.template != nil {
		k.Template = h.template.Name
	}
	d.mu.Unlock()
	if err := d.store.KeepConversation(ctx, k); err != nil {
		return err
	}
	d.countRestart(ctx, "left")
	d.log.Info("shared conversation left going", "conversation", h.id, "run", h.box.Run, "turn", at.turn != "")
	return nil
}

// pickedUp is a conversation a stopping Graft left going, found again
// here: its runner is attached to once the hub hears this host holds it.
type pickedUp struct {
	h       *hosted
	start   claude.RunnerStart
	session string
	from    *session
}

// pickUp finds again each conversation a stopping Graft left going, and
// ends each one whose sandbox it cannot find (GRF-1005).
func (d *Desk) pickUp(ctx context.Context) []pickedUp {
	kept, err := d.store.KeptConversations(ctx)
	if err != nil {
		d.log.Warn("conversations left going not read; the hub ends them", "error", err)
		return nil
	}
	var picked []pickedUp
	for _, k := range kept {
		d.hold(k.Box["run"])
		if err := d.store.DropKeptConversation(ctx, k.ID); err != nil {
			d.log.Warn("a conversation left going not taken; the next Graft takes it", "conversation", k.ID, "error", err)
			d.letGo(k.Box["run"])
			continue
		}
		p, err := d.rejoin(ctx, k)
		if err != nil {
			d.letGo(k.Box["run"])
			d.countRestart(ctx, "lost")
			d.log.Warn("a conversation left going could not be picked up; it ends", "conversation", k.ID, "error", err)
			owner := "conversation:" + k.ID
			done := context.WithoutCancel(ctx)
			_, _ = d.store.EndHosted(done, k.ID, k.Session, owner)
			_ = d.store.CloseSession(done, k.Session)
			continue
		}
		d.countRestart(ctx, "picked_up")
		picked = append(picked, p)
	}
	return picked
}

// rejoin finds one kept conversation's sandbox again and holds it here.
func (d *Desk) rejoin(ctx context.Context, k store.KeptConversation) (pickedUp, error) {
	rejoins, ok := d.boxes.(Rejoins)
	if !ok {
		return pickedUp{}, errors.New("this Graft's sandboxes cannot be found again")
	}
	t, err := d.hostedTemplate(k.Template)
	if err != nil {
		return pickedUp{}, err
	}
	f := onTemplate(BoxFor{Request: "conversation:" + k.ID, Stage: "conversation", Key: "conversation-" + k.ID, Home: d.cfg.WorkDir, For: k.Person, Ceiling: d.prog.Ceiling(t)}, t)
	box, err := rejoins.Rejoin(ctx, f, k.Box)
	if err != nil {
		return pickedUp{}, err
	}
	d.holdBox(box)
	if box.Timed && box.Run != "" {
		d.recorded(box)
	}
	if box.Address != "" {
		if err := d.store.BindSession(ctx, k.Session, box.Address); err != nil {
			box.Close(context.WithoutCancel(ctx))
			return pickedUp{}, err
		}
	}
	// Its tools are the ones its session opened with, whatever its person's
	// packs or its template hold by now (ORC-1023 point 6).
	view, err := d.gateViewOf(ctx, k.ID)
	if err != nil {
		box.Close(context.WithoutCancel(ctx))
		return pickedUp{}, fmt.Errorf("read what the gate lends it: %w", err)
	}
	h := &hosted{id: k.ID, in: make(chan string, 256), box: box, person: k.Person, template: view.template, model: k.Model, job: k.Job, sprout: k.Sprout, web: k.Web}
	if err := d.keepGateView(ctx, h, k.Session); err != nil {
		box.Close(context.WithoutCancel(ctx))
		return pickedUp{}, fmt.Errorf("keep what the gate lends it: %w", err)
	}
	d.mu.Lock()
	d.hosted[k.ID] = h
	d.mu.Unlock()
	d.log.Info("shared conversation picked up", "conversation", k.ID, "run", box.Run)
	return pickedUp{
		h:       h,
		start:   claude.RunnerStart{Person: k.Person, Dir: d.cfg.WorkDir, Key: k.ID, Attach: true},
		session: k.Session,
		from:    &session{id: k.ID, n: k.N, turn: k.Turn},
	}, nil
}
