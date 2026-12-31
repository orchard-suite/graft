package host

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"
)

// An Agent runs sessions for the runner: Claude Code, or the scripted
// agent the contract's suite runs against with no model.
type Agent interface {
	// Name is the agent, as the hello says it.
	Name() string
	// Open starts a session's process.
	Open(Start) (Session, error)
}

// Start is what an agent opens a session with.
type Start struct {
	// ID is the session's id. Resume says it ran before, and goes on
	// knowing what was said.
	ID     string
	Resume bool
	// At is the entry of the session a resume goes on from, where its
	// person went back to; empty is its end.
	At string
	// Fork is the session a new one goes on from, a copy of it from At:
	// another conversation's, which stays as it was.
	Fork string
	// Name is what the session is called where its person sees it, and Mark
	// the emoji that leads it there; empty where the hub named none.
	Name string
	Mark string
	// Repository is the repository the session builds in, as
	// host/owner/name, when the hub named one: an agent that can gives a
	// new session a worktree of it, made for that session alone.
	Repository string
	// Model and Effort are what the hub says the session runs on; empty is
	// the agent's own. An agent that cannot run the model named refuses the
	// start with why, and never runs another in its place.
	Model  string
	Effort string
	// Stack is every instruction the session reads, when the hub worked them
	// out for it: the agent reads them after its own words, and none of its
	// person's own instruction files.
	Stack string
	// Emit takes each thing the session does, in order. Every turn the
	// agent begins ends with a TurnEnded.
	Emit func(Event)
	// Exited says the session's process ended by itself, why, and whether
	// it was killed for want of memory.
	Exited func(why string, ceiling bool)
	// Stands is where the session stood when an older runner let go of it, as
	// its Laster handed it: the session goes on from there, and tells what
	// it did since.
	Stands json.RawMessage
	// Keep writes down where the session stands. A Laster calls it once it
	// changed in a way it told no one, and never while it tells something.
	Keep func()
	// Refuse says why the agent may call no tool now, empty where it may; a
	// Refuser asks it once the call was told with its ToolStarted.
	Refuse func() string
}

// A Session is one conversation's agent, while its process lives.
type Session interface {
	// Send hands the agent one message. The turn it begins is told with a
	// TurnStarted that names turn and message. It runs on runs, nil for what
	// the session runs on already. A turn that cannot run on them fails; it
	// never runs on another model unsaid.
	Send(turn, message, words string, runs *Runs) error
	// Interrupt stops the turn under way.
	Interrupt() error
	// Close ends the process, and answers once it is gone. Nothing is
	// emitted after it answers.
	Close()
}

// A Steerer is a session that takes a message of its person's into the
// turn under way, which the agent reads between its steps (ORC-0077
// point 12). It tells each steer it read with a Steered that is Taken; the
// runner tells the rest as not taken when the turn ends.
type Steerer interface {
	Steer(turn, message, words string) error
}

// An Answerer is a session whose agent puts a question to its person, as
// an Asked, and goes on with the person's answer to the call it waits in.
// It answers an error when no question waits on that call.
type Answerer interface {
	Answer(call string, a Answer) error
}

// A Refuser is a session that asks its Start's Refuse before each tool
// call, and hands the agent why where one is refused: a turn at its limit
// then ends in the agent's own words. The turn of a session that is not
// one is interrupted there.
type Refuser interface {
	Refuses()
}

// A Questioner is an agent whose sessions are Answerers; the hello of a
// runner whose agent is not says it cannot answer.
type Questioner interface {
	Questions()
}

// An Abler is an agent that can do more than the contract's verbs: what
// Can names (the contract's own list: files, limits, rewind, fork,
// background, secrets, model, effort, switch, persona, worktree) goes in the
// runner's hello, and the hub asks it only for those.
type Abler interface {
	Can() []string
}

// A Leaver is a session that tells work it left running from beside its
// own stream. Left has it tell what runs now; it is asked once the
// conversation is open.
type Leaver interface {
	Left()
}

// A Tidier is an agent that keeps the runner's conversations in its
// person's list, and puts one away once it is through. Tidy reads that
// list for as long as the runner runs: ours says whether a session is one
// the runner started and the hub does not hold, and titled is told what the
// list calls sessions. Settled says the hub no longer holds the session, so
// it looks at it again.
type Tidier interface {
	Tidy(ours func(session string) bool, titled func(map[string]Titled))
	Settled(session string)
}

// Host runs one person's conversations.
type Host struct {
	// Person is who the runner runs for, by sign-in address.
	Person string
	Agent  Agent
	// Kept remembers each conversation's session past the runner's process.
	Kept *Kept
	// Idle ends a session no turn has run in for this long; 0 never does.
	Idle time.Duration
	// Work is how long work a turn left running keeps its session from
	// resting out; 0 has no limit. The session of an agent that works on
	// without the runner (a Laster) has none.
	Work time.Duration
	// Halt is how long an interrupted turn may take to stop before its
	// session is ended under it.
	Halt time.Duration
	// Keep is how many of a conversation's newest events a stream can send
	// again.
	Keep int
	// Program is the runner's own program on disk. When a new release
	// replaces it, the runner ends once no turn is under way, as if its
	// input had ended, so whatever starts it again starts the new release.
	// Empty watches nothing.
	Program string
	// Look is how often the runner looks at its program; 30s when 0.
	Look time.Duration
	// Quit ends the runner as if its input had ended. Nil never does.
	Quit <-chan struct{}
	// Pushes finds what the agent's shell pushed, told after each command
	// that ends. Nil tells none: a person's machine reports its own.
	Pushes *Pushes

	out  sync.Mutex
	w    io.Writer
	mu   sync.Mutex
	open map[string]*conversation
	// naming has one title at a time put on a session, and put says when
	// each session last took one.
	naming sync.Mutex
	put    sync.Map
}

// conversation is one conversation open in this process.
type conversation struct {
	h       *Host
	id      string
	session string

	mu sync.Mutex
	// n is the place of the newest event; log holds the newest Keep.
	n   int
	log []frame
	s   Session
	// sent is the turn a send began that the agent has not started yet;
	// running is the turn under way.
	sent, sentMessage string
	running           string
	// took holds the turns sent since the conversation was opened: one sent
	// again begins nothing.
	took map[string]bool
	// steered holds the steers taken since the conversation was opened: one
	// sent again is answered as taken. untold are those whose Steered is
	// not said yet.
	steered, untold map[string]bool
	// done says a turn ended in this process: the session is the agent's to
	// resume.
	done bool
	// over says the conversation is closed: what its agent says now is
	// dropped.
	over  bool
	idle  *time.Timer
	halt  *time.Timer
	began time.Time
	// limits are what the turn sent may take. steps counts the answers of
	// the agent's that called tools, and newest is the last of them. wind is the
	// step past which the turn may take no more, once it neared its cost.
	// cut names the limit the turn went past, and cutAt the step that did.
	// calls are the turn's newest calls of its own, which say whether it is
	// still getting somewhere.
	limits *TurnLimits
	steps  int
	newest string
	wind   *int
	cut    string
	cutAt  int
	calls  []did
	// tasks are the work the agent set going that has not ended: what is
	// left of them when a turn ends still runs.
	tasks map[string]bool
	// shells are the shell calls under way: one that ends may have pushed.
	shells map[string]bool
	// saving is when the conversation is next written down, where its agent
	// works on without the runner. lost is the place before which an older
	// runner may have told events nobody wrote down; 0 is none.
	saving *time.Timer
	lost   int
}

// Serve speaks the contract on in and out until in ends, or its program is
// replaced and it may go, then lets go of every session it holds: one whose
// agent works on without it goes on, and any other ends.
func (h *Host) Serve(in io.Reader, out io.Writer) error {
	if h.Person == "" || h.Agent == nil || h.Kept == nil {
		return errors.New("host: a runner needs its person, an agent, and a place to keep sessions")
	}
	if h.Keep <= 0 {
		h.Keep = 20000
	}
	if h.Halt <= 0 {
		h.Halt = 20 * time.Second
	}
	h.w, h.open = out, map[string]*conversation{}
	var cannot []string
	if _, asks := h.Agent.(Questioner); !asks {
		cannot = append(cannot, "answer")
	}
	var can []string
	if a, ok := h.Agent.(Abler); ok {
		can = a.Can()
	}
	// The runner itself holds a conversation for the hub, whatever its agent.
	can = append(append([]string{}, can...), "hold")
	stood := h.Kept.stood(h.Agent.Name())
	holds := make([]string, 0, len(stood))
	for _, s := range stood {
		holds = append(holds, s.Conversation)
	}
	h.write(hello{Hello: Contract, Agent: h.Agent.Name(), Person: h.Person, Can: can, Cannot: cannot, Holds: holds})
	for _, s := range stood {
		h.goesOn(s)
	}
	if t, tidies := h.Agent.(Tidier); tidies {
		go t.Tidy(h.Kept.Rests, h.titled)
	}
	lines, failed := make(chan string), make(chan error, 1)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(in)
		sc.Buffer(make([]byte, 64<<10), 64<<20)
		for sc.Scan() {
			lines <- sc.Text()
		}
		failed <- sc.Err()
	}()
	var err error
	replaced, look := h.watch()
	defer look.Stop()
serving:
	for {
		select {
		case text, ok := <-lines:
			if !ok {
				err = <-failed
				break serving
			}
			if line := strings.TrimSpace(text); line != "" {
				h.handle([]byte(line))
			}
		case <-h.Quit:
			break serving
		case <-look.C:
			if replaced() && h.still() {
				break serving
			}
		}
	}
	h.mu.Lock()
	all := make([]*conversation, 0, len(h.open))
	for _, c := range h.open {
		all = append(all, c)
	}
	h.open = map[string]*conversation{}
	h.mu.Unlock()
	h.leave(all)
	return err
}

// write puts one frame on the wire, whole.
func (h *Host) write(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	h.out.Lock()
	defer h.out.Unlock()
	_, _ = h.w.Write(append(b, '\n'))
}

func (h *Host) refuse(re string, why Refusal, says string) {
	h.write(reply{Re: re, Why: why, Says: says})
}

func (h *Host) handle(line []byte) {
	c, id, ok := parseCommand(line)
	if !ok {
		h.refuse(id, BadFrame, "That frame is not a command of this contract.")
		return
	}
	if c.Do == "start" || c.Do == "resume" {
		h.opens(c)
		return
	}
	if c.Do == "settle" {
		h.settle(c)
		return
	}
	if c.Do == "rename" {
		h.rename(c)
		return
	}
	h.mu.Lock()
	at := h.open[c.Conversation]
	h.mu.Unlock()
	if at == nil {
		h.refuse(c.ID, NoConversation, "That conversation is not open on this host.")
		return
	}
	switch c.Do {
	case "send":
		at.send(c)
	case "steer":
		at.steer(c)
	case "answer":
		at.answer(c)
	case "wind-down":
		at.windDown(c)
	case "interrupt":
		at.interrupt(c)
	case "stream":
		at.stream(c)
	case "stop":
		at.stop(c)
	}
}

// settle lets go of a conversation the hub held, open or not: the agent
// may put it away as any other that rests.
func (h *Host) settle(c Command) {
	session, err := h.Kept.Hold(c.Conversation, false)
	if err != nil {
		h.refuse(c.ID, Cannot, "This host could not let go of that conversation: "+err.Error())
		return
	}
	h.write(reply{Re: c.ID, OK: true})
	if t, can := h.Agent.(Tidier); can && session != "" {
		go t.Settled(session)
	}
}

// opens answers a start or a resume. It holds the host's lock while the
// agent's process starts, so two opens of one conversation never race.
func (h *Host) opens(c Command) {
	if !strings.EqualFold(c.Person, h.Person) {
		h.refuse(c.ID, NotYours, "This host runs only its own person's conversations.")
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if at := h.open[c.Conversation]; at != nil && (c.Do == "start" || at.session == c.Session) {
		at.mu.Lock()
		n := at.n
		at.mu.Unlock()
		h.write(reply{Re: c.ID, OK: true, Session: at.session, At: &n})
		return
	}
	session, ran, from := c.Session, false, Start{}
	switch {
	case c.Do == "resume" && c.From != nil && c.From.Fork != "":
		// A copy of another conversation: its session goes on, from the
		// point, in a session of this conversation's own.
		held, begun, err := h.Kept.Get(c.From.Fork)
		if err != nil || held == "" || held != c.Session || !begun || c.From.At == "" {
			h.refuse(c.ID, NoSession, "This host does not hold the session that conversation was copied from.")
			return
		}
		id, err := newID()
		if err == nil {
			err = h.Kept.Put(c.Conversation, id, false)
		}
		if err != nil {
			h.refuse(c.ID, NoSession, "This host could not keep a new session: "+err.Error())
			return
		}
		session, from.Fork, from.At = id, c.Session, c.From.At
	case c.Do == "resume":
		held, begun, err := h.Kept.Get(c.Conversation)
		if err != nil || held == "" || held != c.Session {
			h.refuse(c.ID, NoSession, "This host does not hold that session.")
			return
		}
		ran = begun
		if c.From != nil && c.From.At != "" {
			if !begun {
				h.refuse(c.ID, NoSession, "That session has no point to go back to.")
				return
			}
			from.At = c.From.At
		}
	default:
		id, err := newID()
		if err == nil {
			err = h.Kept.Put(c.Conversation, id, false)
		}
		if err != nil {
			h.refuse(c.ID, NoSession, "This host could not keep a new session: "+err.Error())
			return
		}
		session = id
	}
	at := &conversation{h: h, id: c.Conversation, session: session}
	from.ID, from.Resume, from.Name, from.Emit, from.Exited, from.Refuse, from.Keep = session, ran, c.Name, at.emit, at.exited, at.refuse, at.keep
	from.Mark, from.Repository, from.Model, from.Effort, from.Stack = c.Mark, c.Repository, c.Model, c.Effort, c.Stack
	if c.Mark != "" && c.Name != "" {
		_ = h.Kept.Named(c.Conversation, c.Name, c.Mark)
	}
	s, err := h.Agent.Open(from)
	if err != nil {
		h.refuse(c.ID, NoSession, "The agent did not start: "+err.Error())
		return
	}
	if c.Mark != "" && c.Do == "start" {
		_ = h.Kept.Shows(c.Conversation, marked(c.Mark, c.Name))
	} else if c.Mark != "" {
		go h.entitle(c.Conversation)
	}
	at.mu.Lock()
	at.s = s
	at.rest()
	at.mu.Unlock()
	h.open[c.Conversation] = at
	zero := 0
	h.write(reply{Re: c.ID, OK: true, Session: session, At: &zero})
	go func() {
		if l, can := s.(Leaver); can {
			l.Left()
		}
		at.keep()
	}()
}

// forget takes a conversation out of the open ones, if it is still the one
// open under its id.
func (h *Host) forget(at *conversation) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.open[at.id] == at {
		delete(h.open, at.id)
	}
}

// put numbers one event, keeps it, and writes it. The caller holds mu.
func (c *conversation) put(e Event) {
	c.n++
	f := frame{Conversation: c.id, N: c.n, Event: e}
	c.log = append(c.log, f)
	if len(c.log) > c.h.Keep {
		c.log = append(c.log[:0:0], c.log[len(c.log)-c.h.Keep:]...)
	}
	c.h.write(f)
	c.changed(e)
}

// pushes looks for what the shell pushed, once a command of it ended: a
// call, work it left running, or the turn. It reads the disk, so it runs
// before mu is taken.
func (c *conversation) pushes(said Event) []Pushed {
	if c.h.Pushes == nil {
		return nil
	}
	c.mu.Lock()
	look := false
	switch e := said.(type) {
	case ToolStarted:
		if e.Name == "Bash" {
			if c.shells == nil {
				c.shells = map[string]bool{}
			}
			c.shells[e.Call] = true
		}
	case ToolEnded:
		look = c.shells[e.Call]
		delete(c.shells, e.Call)
	case TaskEnded, TurnEnded:
		look = true
	}
	c.mu.Unlock()
	if !look {
		return nil
	}
	return c.h.Pushes.Look()
}

// emit takes what the agent's session does.
func (c *conversation) emit(said Event) {
	pushed := c.pushes(said)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.over {
		return
	}
	switch e := said.(type) {
	case TurnStarted:
		if e.Turn == c.sent {
			c.sent, c.sentMessage = "", ""
		}
		c.running, c.began = e.Turn, time.Now()
		c.resting(false)
	case Steered:
		if !c.untold[e.Message] {
			return
		}
		delete(c.untold, e.Message)
	case ToolStarted:
		c.counted(e)
	case ToolEnded:
		c.answered(e)
	case TaskStarted:
		if c.tasks == nil {
			c.tasks = map[string]bool{}
		}
		c.tasks[e.Task] = true
	case TaskEnded:
		if c.tasks[e.Task] {
			delete(c.tasks, e.Task)
			// The session rests from here, where no turn follows.
			defer c.rest()
		}
	case TurnEnded:
		if c.cut != "" {
			// A limit stopped it: its person may go on with it.
			e.Outcome, e.Limit, e.Resumable, e.Error = Stopped, c.cut, true, c.cutWhy()
		}
		e.Running = len(c.tasks) > 0
		said = e
		c.unlimited(nil)
		c.tellUntold()
		if c.running == e.Turn {
			c.running = ""
		}
		if c.halt != nil {
			c.halt.Stop()
			c.halt = nil
		}
		if !c.done {
			c.done = true
			_ = c.h.Kept.Put(c.id, c.session, true)
		}
		defer c.rest()
	}
	// A push is told while its turn still runs: the hub gives the work to
	// the conversation that is at it.
	if _, ends := said.(TurnEnded); !ends {
		c.put(said)
	}
	for _, p := range pushed {
		c.put(p)
	}
	if _, ends := said.(TurnEnded); ends {
		c.put(said)
	}
}

// stepsToEnd are the steps a turn at its limit has to end in its own
// words, every tool refused, before it is interrupted.
const stepsToEnd = 3

// unlimited starts the count over for a turn held to limits, nil for none.
// The caller holds mu.
func (c *conversation) unlimited(limits *TurnLimits) {
	c.limits, c.steps, c.newest, c.wind, c.cut, c.cutAt, c.calls = limits, 0, "", nil, "", 0, nil
}

// did is one call the turn made of its own: what it asked, and whether it
// failed.
type did struct {
	call, what string
	failed     bool
}

// callsKept is how many of a turn's newest calls say whether it goes in
// circles: it does when they are fewSame calls or fewer said over again,
// or the last allFailed of them failed.
const (
	callsKept = 12
	fewSame   = 4
	allFailed = 8
)

// answered keeps whether a call of the turn's own failed. The caller holds
// mu.
func (c *conversation) answered(e ToolEnded) {
	for i := range c.calls {
		if c.calls[i].call == e.Call {
			c.calls[i].failed = e.Error
		}
	}
}

// circling says the turn makes no progress: it makes the same few calls
// over and over, or every call it makes fails. The caller holds mu.
func (c *conversation) circling() bool {
	same, failed := map[string]bool{}, 0
	for _, d := range c.calls {
		same[d.what] = true
		failed++
		if !d.failed {
			failed = 0
		}
	}
	return failed >= allFailed || (len(c.calls) == callsKept && len(same) <= fewSame)
}

// grow moves the turn to the bigger budget its send allowed, once, where
// it gives more of what the turn nears and the turn is still getting
// somewhere. The caller holds mu.
func (c *conversation) grow(why string) bool {
	if c.limits == nil || c.limits.More == nil || c.running == "" {
		return false
	}
	more := *c.limits.More
	if (why == LimitCost && more.USD <= c.limits.USD) || (why == LimitSteps && more.Steps <= c.limits.Steps) || c.circling() {
		return false
	}
	c.limits = &more
	c.put(TurnGrew{Turn: c.running, Why: why, USD: more.USD, Steps: more.Steps})
	return true
}

// counted counts the turn's steps: a step is one answer of the agent's
// own, with every tool it calls. The step past a limit has its tools
// refused, so the agent ends the turn with what it did and what is left;
// one that calls on past stepsToEnd is interrupted. The caller holds mu.
func (c *conversation) counted(e ToolStarted) {
	if e.Parent != "" {
		return
	}
	defer c.made(e)
	if e.Answer != "" && e.Answer == c.newest {
		return
	}
	c.newest = e.Answer
	c.steps++
	if c.cut == "" {
		switch {
		case c.limits != nil && c.limits.Steps > 0 && c.steps > c.limits.Steps:
			if c.grow(LimitSteps) {
				return
			}
			c.cut = LimitSteps
		case c.wind != nil && c.steps > *c.wind:
			c.cut = LimitCost
		default:
			return
		}
		c.cutAt = c.steps
		if _, can := c.s.(Refuser); can {
			return
		}
	} else if c.steps != c.cutAt+stepsToEnd {
		return
	}
	s := c.s
	go func() { _ = s.Interrupt() }()
}

// made keeps a call of the turn's own among its newest. The caller holds
// mu.
func (c *conversation) made(e ToolStarted) {
	c.calls = append(c.calls, did{call: e.Call, what: e.Name + " " + string(e.Input)})
	if over := len(c.calls) - callsKept; over > 0 {
		c.calls = append(c.calls[:0:0], c.calls[over:]...)
	}
}

// refuse says why a tool may not run now, empty where it may.
func (c *conversation) refuse() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cut == "" {
		return ""
	}
	return c.cutWhy() + " No tool runs in it any more, so call none. End the turn now with your answer: say what you did and found, and what is left to do. Your person can have you go on from there."
}

// windDown is the turn named nearing what it may cost: it goes on with the
// bigger budget its send allowed, or ends with the step under way, the
// next step's tools refused.
func (c *conversation) windDown(cmd Command) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.over || c.running == "" || c.running != cmd.Turn {
		c.h.refuse(cmd.ID, NoTurn, "That turn is not running.")
		return
	}
	if c.wind == nil && !c.grow(LimitCost) {
		at := c.steps
		c.wind = &at
	}
	c.h.write(reply{Re: cmd.ID, OK: true})
}

// cutWhy says which limit stopped the turn. The caller holds mu.
func (c *conversation) cutWhy() string {
	if c.cut == LimitCost {
		return "It reached its cost limit for one turn."
	}
	return "It reached its limit of " + strconv.Itoa(c.limits.Steps) + " steps for one turn."
}

// tellUntold says every steer the agent did not read: the hub sends each
// as the next turn. The caller holds mu.
func (c *conversation) tellUntold() {
	for message := range c.untold {
		c.put(Steered{Message: message})
	}
	c.untold = nil
}

// busy says a turn runs, or was sent and has not started. The caller
// holds mu.
func (c *conversation) busy() bool { return c.sent != "" || c.running != "" }

// rest starts the idle clock over. The caller holds mu, or the
// conversation is not shared yet.
func (c *conversation) rest() { c.resting(true) }

func (c *conversation) resting(on bool) {
	if c.idle != nil {
		c.idle.Stop()
		c.idle = nil
	}
	if !on || c.busy() {
		return
	}
	// Work a turn left running is the agent at work: it has the time work
	// may take, not the time a session may rest.
	last, why := c.h.Idle, ending{why: WhyIdle, outcome: Stopped, resting: true}
	if _, lasts := c.lasts(); lasts && len(c.tasks) > 0 {
		// Its agent goes on with no runner, and says itself when it is over.
		return
	}
	if len(c.tasks) > 0 {
		last, why.err = c.h.Work, "a command it left running did not end in "+c.h.Work.String()
	}
	if last > 0 {
		c.idle = time.AfterFunc(last, func() { c.end(why) })
	}
}

func (c *conversation) send(cmd Command) {
	c.mu.Lock()
	if c.over {
		c.mu.Unlock()
		c.h.refuse(cmd.ID, NoConversation, "That conversation is not open on this host.")
		return
	}
	if c.took[cmd.Turn] {
		c.mu.Unlock()
		c.h.write(reply{Re: cmd.ID, OK: true})
		return
	}
	if c.busy() {
		c.mu.Unlock()
		c.h.refuse(cmd.ID, Busy, "A turn of this conversation runs already.")
		return
	}
	if c.took == nil {
		c.took = map[string]bool{}
	}
	c.took[cmd.Turn] = true
	if cmd.Hold {
		_, _ = c.h.Kept.Hold(c.id, true)
	}
	c.sent, c.sentMessage = cmd.Turn, cmd.Message
	c.unlimited(cmd.Limits)
	c.resting(false)
	c.h.write(reply{Re: cmd.ID, OK: true})
	c.mu.Unlock()
	if err := c.s.Send(cmd.Turn, cmd.Message, cmd.Words, cmd.Runs); err != nil {
		c.end(ending{why: WhyExited, err: "the agent took no message: " + err.Error(), outcome: Failed})
	}
}

func (c *conversation) steer(cmd Command) {
	c.mu.Lock()
	if c.over {
		c.mu.Unlock()
		c.h.refuse(cmd.ID, NoConversation, "That conversation is not open on this host.")
		return
	}
	if c.steered[cmd.Message] {
		c.mu.Unlock()
		c.h.write(reply{Re: cmd.ID, OK: true})
		return
	}
	s, can := c.s.(Steerer)
	if !can {
		c.mu.Unlock()
		c.h.refuse(cmd.ID, Cannot, "This agent cannot take a message into a turn under way.")
		return
	}
	if c.running == "" || c.running != cmd.Turn {
		c.mu.Unlock()
		c.h.refuse(cmd.ID, NoTurn, "That turn is not running.")
		return
	}
	if c.steered == nil {
		c.steered = map[string]bool{}
	}
	if c.untold == nil {
		c.untold = map[string]bool{}
	}
	c.steered[cmd.Message], c.untold[cmd.Message] = true, true
	c.h.write(reply{Re: cmd.ID, OK: true})
	c.mu.Unlock()
	if s.Steer(cmd.Turn, cmd.Message, cmd.Words) != nil {
		// The agent never had it: the hub sends it as the next turn.
		c.emit(Steered{Message: cmd.Message})
	}
}

func (c *conversation) answer(cmd Command) {
	c.mu.Lock()
	if c.over {
		c.mu.Unlock()
		c.h.refuse(cmd.ID, NoConversation, "That conversation is not open on this host.")
		return
	}
	s, can := c.s.(Answerer)
	c.mu.Unlock()
	if !can {
		c.h.refuse(cmd.ID, Cannot, "This agent cannot put a question to its person.")
		return
	}
	var a Answer
	_ = json.Unmarshal(cmd.Answer, &a)
	if err := s.Answer(cmd.Call, a); err != nil {
		c.h.refuse(cmd.ID, NoTurn, "No question waits on that call.")
		return
	}
	c.h.write(reply{Re: cmd.ID, OK: true})
}

func (c *conversation) interrupt(cmd Command) {
	c.mu.Lock()
	busy, s := c.busy(), c.s
	if busy && c.halt == nil {
		// A turn that does not stop is ended with its session.
		c.halt = time.AfterFunc(c.h.Halt, func() {
			c.end(ending{why: WhyExited, err: "the agent did not stop its turn", outcome: Stopped})
		})
	}
	c.h.write(reply{Re: cmd.ID, OK: true})
	c.mu.Unlock()
	if busy {
		_ = s.Interrupt()
	}
}

func (c *conversation) stream(cmd Command) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := c.n
	first := n + 1
	if len(c.log) > 0 {
		first = c.log[0].N
	}
	c.h.write(reply{Re: cmd.ID, OK: true, At: &n, Gap: cmd.After+1 < first || cmd.After < c.lost})
	for _, f := range c.log {
		if f.N > cmd.After {
			c.h.write(f)
		}
	}
}

func (c *conversation) stop(cmd Command) {
	if !c.end(ending{why: WhyStopped, outcome: Stopped}) {
		c.h.refuse(cmd.ID, NoConversation, "That conversation is not open on this host.")
		return
	}
	c.h.write(reply{Re: cmd.ID, OK: true})
}

// exited is the agent saying its process ended by itself.
func (c *conversation) exited(why string, ceiling bool) {
	c.end(ending{why: WhyExited, err: why, outcome: Failed, gone: true, ceiling: ceiling})
}

// ending is how a conversation closes.
type ending struct {
	// why the session ended, and what went wrong when something did.
	why, err string
	// outcome is how the turn under way is said to have ended.
	outcome string
	// gone says the agent's process ended already.
	gone bool
	// ceiling says it was killed for want of memory.
	ceiling bool
	// resting closes the conversation only while no turn runs.
	resting bool
}

// end closes the conversation once: it ends the agent's process, tells
// the turn under way as ended, and says the session is gone. It answers
// false when it closed nothing.
func (c *conversation) end(e ending) bool {
	c.mu.Lock()
	if c.over || (e.resting && c.busy()) {
		c.mu.Unlock()
		return false
	}
	c.over = true
	c.resting(false)
	if c.halt != nil {
		c.halt.Stop()
		c.halt = nil
	}
	s, done := c.s, c.done
	c.mu.Unlock()
	c.h.Kept.fell(c.id)
	c.h.forget(c)
	// The process is gone before the session is said to be: a resume that
	// follows finds no process holding it.
	if l, lasts := s.(Laster); lasts && e.why == WhyIdle {
		l.Leave()
	} else if !e.gone {
		s.Close()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	turn := TurnEnded{Outcome: e.outcome, Ms: time.Since(c.began).Milliseconds()}
	if e.outcome == Failed {
		turn.Error = e.err
	}
	c.tellUntold()
	if c.sent != "" {
		c.put(TurnStarted{Turn: c.sent, Message: c.sentMessage})
		turn.Turn, turn.Ms = c.sent, 0
		c.put(turn)
	} else if c.running != "" {
		turn.Turn = c.running
		// A turn its agent's process took with it is its person's to go on with.
		turn.Resumable = e.why == WhyExited
		c.put(turn)
	}
	if e.why == WhyExited && !done {
		// A session that ended before it answered once is not one to
		// resume: the hub starts a new one.
		_ = c.h.Kept.Drop(c.id)
	}
	c.put(SessionEnded{Why: e.why, Error: e.err, Ceiling: e.ceiling})
	return true
}

// shut lets go of the conversation with nothing said: the hub's line is
// gone. An agent that works on without the runner is left to it.
func (c *conversation) shut() {
	if l, lasts := c.laster(); lasts {
		c.write(true)
		l.Leave()
		return
	}
	c.mu.Lock()
	over := c.over
	c.over = true
	c.resting(false)
	if c.halt != nil {
		c.halt.Stop()
	}
	s := c.s
	c.mu.Unlock()
	if !over {
		s.Close()
	}
}
