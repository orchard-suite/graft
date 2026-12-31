package host

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// A thread of T3 Code works on whether or not a runner follows it. So the
// line to T3 Code, the runner's process, and T3 Code's own may each go
// away and come back: a session goes on from the place it had read to, and
// tells what its thread did since. Only a stop of the hub's stops a thread.

type t3Session struct {
	a  *T3Code
	st Start

	// taking is held while an item of the thread is read and told, so where
	// the session stands is always a place between two of them.
	taking sync.Mutex

	mu     sync.Mutex
	reader *t3Reader
	line   *t3Line
	// sub is the subscription to the thread, and seq the place read to.
	sub string
	seq int
	// begun says the thread was read once: one read whole again is read for
	// what is new in it.
	begun bool
	// current says it was read on the line it is on now: until then, what
	// T3 Code's list says of it may be ahead of what was told.
	current bool
	// on is what the thread ran on when it was read.
	on *t3Model
	// told is what the hub last said the thread runs on, nil where the
	// runner before did not write it down. A model its person picks in T3
	// Code itself stays until the hub says another.
	told *Runs
	// stopping says an interrupt came before the sent message's run did, or
	// while T3 Code was away.
	stopping bool
	// sending says a message is still on its way to T3 Code.
	sending bool
	// took says T3 Code said it has the message: a thread read before that
	// may not hold it yet, and that is no loss.
	took    bool
	closing bool
	// words are what the hub sent the session to read, until its folder
	// holds them: no message goes before.
	words string

	// telling keeps what the thread left running told in order; tasks is
	// what of it was told and has not ended.
	telling sync.Mutex
	tasks   map[string]bool
}

// t3Stands is where a session stands, as the next runner takes it.
type t3Stands struct {
	On       *t3Model `json:"on,omitempty"`
	Told     *Runs    `json:"told,omitempty"`
	Stopping bool     `json:"stopping,omitempty"`
	Words    string   `json:"words,omitempty"`
	Tasks    []string `json:"tasks,omitempty"`
	t3Place
}

const (
	// t3Lag is how long the runner waits for T3 Code's list to say what a run
	// that ended left running.
	t3Lag = 5 * time.Second
	// t3Restart is how long a message waits for T3 Code to come back, as when
	// it updates itself, before its turn is said to have failed.
	t3Restart = 45 * time.Second
	// t3StopLast is how long a stop is tried where T3 Code is away.
	t3StopLast = 10 * time.Minute
)

// t3Tries are the waits between tries to reach T3 Code again; the last goes
// on for as long as it takes.
var t3Tries = []time.Duration{0, time.Second, 3 * time.Second, 10 * time.Second}

// goesOn takes up a session where an older runner let go of it. T3 Code
// need not be there: the session follows its thread once it is.
func (a *T3Code) goesOn(st Start) (Session, error) {
	var at t3Stands
	if err := json.Unmarshal(st.Stands, &at); err != nil {
		return nil, err
	}
	s := &t3Session{a: a, st: st, begun: true, on: at.On, told: at.Told, stopping: at.Stopping, words: at.Words, tasks: setOf(at.Tasks)}
	s.reader = &t3Reader{now: time.Now, output: s.output, t3Place: at.t3Place}
	return s, nil
}

// Follow begins to follow a thread that was read before.
func (s *t3Session) Follow() {
	s.a.mu.Lock()
	if s.a.open == nil {
		s.a.open = map[string]*t3Session{}
	}
	s.a.open[s.st.ID] = s
	s.a.mu.Unlock()
	s.a.list.follow(s, true)
	go s.a.follow()
	go s.Left()
}

// watch waits for a line to close, then puts every open session on the
// next one.
func (a *T3Code) watch(l *t3Line) {
	<-l.gone
	a.mu.Lock()
	if a.line == l {
		a.line = nil
	}
	a.mu.Unlock()
	a.follow()
}

// follow puts every open session that has no line on one, from the place
// it had read to, and tries for as long as T3 Code is away. A session whose
// thread T3 Code no longer has is told as gone.
func (a *T3Code) follow() {
	a.mu.Lock()
	if a.following {
		a.mu.Unlock()
		return
	}
	a.following = true
	for try := 0; ; try++ {
		var away []*t3Session
		for _, s := range a.open {
			if s.away() {
				away = append(away, s)
			}
		}
		if len(away) == 0 {
			a.following = false
			a.mu.Unlock()
			return
		}
		a.mu.Unlock()
		time.Sleep(t3Tries[min(try, len(t3Tries)-1)])
		a.mu.Lock()
		l, err := a.dial()
		a.mu.Unlock()
		if err == nil {
			for _, s := range away {
				if err := s.subscribe(l); refused(err) {
					s.exit(err.Error())
				}
			}
		}
		a.mu.Lock()
	}
}

func (s *t3Session) away() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.line == nil || s.line.closed()
}

// surely asks T3 Code one thing, such as a command, on another line where the one it went
// on closed before its answer, for as long as it may take. T3 Code does a
// command of one id once.
func (a *T3Code) surely(method string, ask, answer any, last time.Duration) error {
	for until := time.Now().Add(last); ; time.Sleep(2 * time.Second) {
		a.mu.Lock()
		l, err := a.dial()
		a.mu.Unlock()
		if err == nil {
			err = l.call(method, ask, answer)
		}
		if err == nil || refused(err) || time.Now().After(until) {
			return err
		}
	}
}

// environment is what T3 Code calls this machine in a link to a thread.
func (a *T3Code) environment() string {
	b, err := os.ReadFile(filepath.Join(a.Home, "userdata", "environment-id"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// link opens a subagent's own thread in T3 Code, on this machine or on a
// linked one; empty for one that has none.
func (a *T3Code) link(of t3Agent) string {
	env := of.Environment
	if env == "" {
		env = a.environment()
	}
	if env == "" || of.Thread == "" {
		return ""
	}
	return "t3code://threads/" + url.PathEscape(env) + "/" + url.PathEscape(of.Thread)
}

// t3Rests are the states of a thread in which its list says what it left
// running. While a run is under way it says nothing of it.
var t3Rests = map[string]bool{"completed": true, "interrupted": true, "failed": true, "cancelled": true, "rolled_back": true, "waiting": true, "idle": true}

// left tells what the thread set running, and what of it has ended.
func (s *t3Session) left(t t3Listed) {
	if t.ActiveRunID != nil || !t3Rests[t.Status] {
		return
	}
	s.telling.Lock()
	defer s.telling.Unlock()
	s.mu.Lock()
	current := s.current
	s.mu.Unlock()
	if !current {
		return
	}
	now := map[string]bool{}
	for _, task := range t.Background {
		if task.ID == "" {
			continue
		}
		s.mu.Lock()
		agent := s.reader.Agents[task.ID]
		s.mu.Unlock()
		if agent.Over != "" {
			// The thread said its end, which the list has yet to.
			continue
		}
		now[task.ID] = true
		if !s.tasks[task.ID] {
			if agent.Thread == "" {
				agent.Thread = task.Child
			}
			s.st.Emit(TaskStarted{Task: task.ID, Description: task.Description, Background: true, Link: s.a.link(agent)})
		}
	}
	for task := range s.tasks {
		if !now[task] {
			s.st.Emit(TaskEnded{Task: task, Status: "completed"})
		}
	}
	s.tasks = now
}

// over tells each subagent that ended, how it ended, as the thread says it.
func (s *t3Session) over() {
	s.telling.Lock()
	defer s.telling.Unlock()
	for task := range s.tasks {
		s.mu.Lock()
		how := s.reader.Agents[task].Over
		s.mu.Unlock()
		if how != "" {
			delete(s.tasks, task)
			s.st.Emit(TaskEnded{Task: task, Status: how})
		}
	}
}

// Left tells what the thread left running before the session followed it.
func (s *t3Session) Left() {
	s.a.list.mu.Lock()
	t, ok := s.a.list.threads[s.st.ID]
	s.a.list.mu.Unlock()
	if ok {
		s.left(t)
	}
}

// subscribe follows the thread on a line. The thread comes whole, and then
// as it changes: one that was read before is read for what it did since.
func (s *t3Session) subscribe(l *t3Line) error {
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return nil
	}
	begun := s.begun
	s.line, s.current = l, false
	s.mu.Unlock()
	opened, first := make(chan error, 1), true
	id, err := l.subscribe("orchestration.subscribeThread", map[string]any{"threadId": s.st.ID}, func(item json.RawMessage, ended error) {
		if first {
			first = false
			if ended != nil || begun {
				opened <- ended
			}
			if ended == nil {
				s.take(item)
				if !begun {
					opened <- nil
				}
			}
			return
		}
		if ended != nil {
			s.dropped(l, ended)
			return
		}
		s.take(item)
	})
	if err == nil {
		// The thread as it stands comes first, or why it cannot be read.
		select {
		case err = <-opened:
		case <-time.After(30 * time.Second):
			l.drop(id)
			err = errors.New("T3 Code did not open the thread")
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.line = nil
		return err
	}
	s.sub = id
	if s.closing {
		go l.drop(id)
	}
	return nil
}

// dropped is a subscription that ended by itself. A line that closed is
// opened again by the agent's watch; on one that stands, the thread is read
// once more, and is gone where T3 Code will not have it read.
func (s *t3Session) dropped(l *t3Line, why error) {
	select {
	case <-l.gone:
		return
	case <-time.After(3 * time.Second):
	}
	err := s.subscribe(l)
	switch {
	case refused(err):
		s.exit(err.Error())
	case err != nil:
		go s.a.follow()
	}
}

// take reads one item of the thread's stream.
func (s *t3Session) take(raw json.RawMessage) {
	var item struct {
		Kind       string   `json:"kind"`
		Snapshot   int      `json:"snapshotSequence"`
		Projection t3Thread `json:"projection"`
		Sequence   int      `json:"sequence"`
		Event      t3Event  `json:"event"`
	}
	if json.Unmarshal(raw, &item) != nil {
		return
	}
	s.taking.Lock()
	defer s.taking.Unlock()
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return
	}
	var events []Event
	begun := s.begun
	switch item.Kind {
	case "snapshot":
		s.seq, s.on, s.current = item.Snapshot, item.Projection.Thread.Model, true
		if !s.begun {
			s.begun = true
			s.reader.from(item.Projection)
			break
		}
		events = s.reader.catch(item.Projection)
		if !s.sending && !s.took && !s.reader.reached(item.Projection) {
			events = append(events, s.reader.lost("the runner ended before T3 Code took the message")...)
		}
	case "event":
		if item.Sequence > 0 && item.Sequence <= s.seq {
			s.mu.Unlock()
			return
		}
		s.seq = item.Sequence
		events = s.reader.take(item.Event)
	}
	// While another run is under way, the list says nothing of what one left.
	ended, rests := s.reader.ended, len(s.reader.under()) == 0 && s.reader.ended != ""
	stop := s.stopping && len(s.reader.under()) > 0
	if stop {
		s.stopping = false
	}
	s.mu.Unlock()
	for _, e := range events {
		if _, end := e.(TurnEnded); end {
			s.over()
			// What the run left running is said before its end, so its end says it.
			if rests {
				if t, ok := s.a.list.at(s.st.ID, ended, t3Lag); ok {
					s.left(t)
				}
			}
		}
		s.st.Emit(e)
	}
	s.over()
	if item.Kind == "snapshot" && begun {
		s.Left()
	}
	if item.Kind == "event" && item.Event.Type == "thread.removed" {
		s.exit("its thread was deleted in T3 Code")
		return
	}
	if stop {
		go func() { _ = s.Interrupt() }()
	}
}

// output reads a finished call's answer from T3 Code. The reader calls it
// while the session's lock is held.
func (s *t3Session) output(item string) string {
	var got struct {
		Item *t3Item `json:"item"`
	}
	if s.line == nil || s.line.call("orchestration.getTurnItem", map[string]string{"threadId": s.st.ID, "itemId": item}, &got) != nil || got.Item == nil {
		return ""
	}
	if got.Item.Result != nil {
		return *got.Item.Result
	}
	return t3Text(got.Item.Output)
}

// Send hands T3 Code the message. One T3 Code does not take is told as its
// turn's failure, and the session goes on.
func (s *t3Session) Send(turn, message, words string, runs *Runs) error {
	id, err := newID()
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.reader.begin(turn, message, id)
	s.stopping, s.sending, s.took = false, true, false
	s.mu.Unlock()
	// The run is known by the message's id, so the id is written down first.
	if s.st.Keep != nil {
		s.st.Keep()
	}
	cmd := t3Command("message.dispatch", s.st.ID, map[string]any{
		"messageId": id, "text": words, "attachments": []string{}, "dispatchMode": map[string]string{"type": "start_immediately"},
		"createdBy": "user", "creationSource": "server",
	})
	err = errT3Away
	s.mu.Lock()
	l, words := s.line, s.words
	if runs != nil && s.told != nil && *s.told == *runs {
		runs = nil
	}
	s.mu.Unlock()
	if words != "" || runs != nil {
		// Its folder may take T3 Code a while, and the hub's line waits for
		// nobody.
		go func() { s.sent(s.readies(cmd, words, runs)) }()
		return nil
	}
	if l != nil {
		err = l.call("orchestration.dispatchCommand", cmd, nil)
	}
	if err == nil || refused(err) {
		s.sent(err)
		return nil
	}
	go func() { s.sent(s.a.surely("orchestration.dispatchCommand", cmd, nil, t3Restart)) }()
	return nil
}

// readies sends a message that something goes before: the hub's words into
// the thread's folder, or the model and the level its turn moves to.
func (s *t3Session) readies(cmd map[string]any, words string, runs *Runs) error {
	if words != "" {
		if err := s.hands(words); err != nil {
			return fmt.Errorf("it could not be handed its instructions: %w", err)
		}
		s.mu.Lock()
		s.words = ""
		s.mu.Unlock()
	}
	var model t3Model
	if runs != nil {
		var err error
		if model, err = s.picks(*runs); err != nil {
			return fmt.Errorf("the model could not be changed: %w", err)
		}
		cmd["modelSelection"] = model
	}
	if err := s.a.surely("orchestration.dispatchCommand", cmd, nil, t3Restart); err != nil {
		return err
	}
	if runs != nil {
		s.mu.Lock()
		s.told, s.on = runs, &model
		s.mu.Unlock()
	}
	return nil
}

// sent is what became of the message on its way.
func (s *t3Session) sent(err error) {
	s.taking.Lock()
	defer s.taking.Unlock()
	s.mu.Lock()
	s.sending, s.took = false, err == nil
	var events []Event
	if err != nil {
		events = s.reader.lost("the agent took no message: " + err.Error())
	}
	s.mu.Unlock()
	for _, e := range events {
		s.st.Emit(e)
	}
}

// Still holds the thread's stream and hands where the session stands.
func (s *t3Session) Still(keep func(json.RawMessage)) {
	s.taking.Lock()
	defer s.taking.Unlock()
	s.telling.Lock()
	defer s.telling.Unlock()
	s.mu.Lock()
	b, err := json.Marshal(t3Stands{On: s.on, Told: s.told, Stopping: s.stopping, Words: s.words, Tasks: namesOf(s.tasks), t3Place: s.reader.t3Place})
	s.mu.Unlock()
	if err != nil {
		complain("the runner could not write down where a thread stands", err)
		return
	}
	keep(b)
}

// let stops following the thread, and answers the line it was on; false
// when it was let go of already.
func (s *t3Session) let() (*t3Line, bool) {
	s.mu.Lock()
	was := s.closing
	s.closing = true
	l, sub := s.line, s.sub
	s.mu.Unlock()
	if was {
		return nil, false
	}
	s.a.forget(s)
	if l != nil && sub != "" {
		l.drop(sub)
	}
	return l, true
}

// Leave stops following the thread, and leaves what runs in it.
func (s *t3Session) Leave() { s.let() }

// Close stops following the thread, and stops what runs in it. The thread
// stays in T3 Code, for its person and for a resume.
func (s *t3Session) Close() {
	l, held := s.let()
	if !held {
		return
	}
	cmd := t3Command("thread.stop", s.st.ID, nil)
	if l != nil {
		if err := l.call("orchestration.dispatchCommand", cmd, nil); err == nil || refused(err) {
			return
		}
	}
	// T3 Code is away: a stop is said once it is back.
	go func() { _ = s.a.surely("orchestration.dispatchCommand", cmd, nil, t3StopLast) }()
}

// exit says the session is gone by itself, with its thread.
func (s *t3Session) exit(why string) {
	if _, held := s.let(); held {
		s.st.Exited(why, false)
	}
}
