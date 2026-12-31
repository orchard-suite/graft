package host

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// The runner's own link to a conversation is not the conversation. Where
// an agent works on with no runner beside it, as T3 Code does, a runner
// that ends leaves every session as it is, and writes down where each
// stands. The next one names them in its hello (`holds`), goes on from
// there, and tells what was done while no runner looked (ORC-0077).

// A Laster is a session whose agent works on whether or not a runner
// follows it. The runner lets go of one, and stops it only when told to.
type Laster interface {
	// Still holds the session between two things it does and hands where it
	// stands, which is what Start.Stands takes to go on from there.
	Still(func(stands json.RawMessage))
	// Leave stops following the session, and nothing of the agent's.
	Leave()
	// Follow begins to follow a session opened where it stood, once its
	// conversation is there to be told.
	Follow()
}

// stand is one open conversation, as it is written down.
type stand struct {
	Agent        string `json:"agent"`
	Conversation string `json:"conversation"`
	Session      string `json:"session"`
	// Clean says the runner that wrote it ended there: nothing was told
	// after it.
	Clean bool `json:"clean"`
	// N is the place of the newest event, and Log the newest of them.
	N   int       `json:"n"`
	Log []oldTold `json:"log"`

	Sent        string    `json:"sent,omitempty"`
	SentMessage string    `json:"sentMessage,omitempty"`
	Running     string    `json:"running,omitempty"`
	Began       time.Time `json:"began"`
	Took        []string  `json:"took,omitempty"`
	Steered     []string  `json:"steered,omitempty"`
	Untold      []string  `json:"untold,omitempty"`
	Tasks       []string  `json:"tasks,omitempty"`
	Done        bool      `json:"done"`
	// Stands is the session's own part, which only its agent reads.
	Stands json.RawMessage `json:"stands"`
}

// oldTold is an event told before, as it went on the wire.
type oldTold struct {
	N     int             `json:"n"`
	Event json.RawMessage `json:"event"`
}

// told is an event of an older runner's, told again as it was.
type told json.RawMessage

func (told) kind() string { return "" }

// onWire is an event as it goes on the wire, a told one as it went before.
func onWire(e Event) any {
	if old, ok := e.(told); ok {
		return json.RawMessage(old)
	}
	return wire(e)
}

const (
	// keptFrames and keptBytes bound what is written of a conversation's log:
	// a listener that ended lost no more than its last few batches.
	keptFrames = 500
	keptBytes  = 1 << 20
	// keepEvery is how often a conversation at work is written down between
	// the things that begin and end in it.
	keepEvery = time.Second
	// lostPlaces is how far the count goes on after a runner that was killed:
	// past anything it can have told since it last wrote.
	lostPlaces = 1 << 20
	// shutLast is how long a runner that ends waits for a session that is
	// still telling something. The listener gives the whole runner ten seconds.
	shutLast = 7 * time.Second
)

func (k *Kept) stands() string { return filepath.Join(k.Dir, "open") }

// stand writes down where an open conversation stands.
func (k *Kept) stand(s stand) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return writeWhole(k.standing(s.Conversation), b)
}

func (k *Kept) standing(conversation string) string {
	return filepath.Join(k.stands(), filepath.Base(k.file(conversation)))
}

// fell forgets where a conversation stood: it is open no more.
func (k *Kept) fell(conversation string) {
	if err := os.Remove(k.standing(conversation)); err != nil && !errors.Is(err, os.ErrNotExist) {
		complain("the runner could not forget an ended conversation", err)
	}
}

// stood is every conversation the last runner left open, of an agent. What
// another agent left, or no one can read, is forgotten.
func (k *Kept) stood(agent string) []stand {
	files, _ := filepath.Glob(filepath.Join(k.stands(), "*.json"))
	var all []stand
	for _, f := range files {
		b, err := os.ReadFile(f)
		var s stand
		if err == nil && json.Unmarshal(b, &s) == nil && s.Agent == agent && s.Conversation != "" && s.Session != "" {
			all = append(all, s)
			continue
		}
		_ = os.Remove(f)
	}
	return all
}

// goesOn opens a conversation the last runner left open, where it stood.
func (h *Host) goesOn(s stand) {
	c := &conversation{
		h: h, id: s.Conversation, session: s.Session, n: s.N, done: s.Done,
		sent: s.Sent, sentMessage: s.SentMessage, running: s.Running, began: s.Began,
		took: setOf(s.Took), steered: setOf(s.Steered), untold: setOf(s.Untold), tasks: setOf(s.Tasks),
	}
	for _, f := range s.Log {
		c.log = append(c.log, frame{Conversation: c.id, N: f.N, Event: told(f.Event)})
	}
	if !s.Clean {
		// It was killed, and may have told more than it wrote down.
		c.n += lostPlaces
		c.lost = c.n
	}
	at, err := h.Agent.Open(Start{ID: s.Session, Resume: true, Stands: s.Stands, Emit: c.emit, Exited: c.exited, Refuse: c.refuse, Keep: c.keep})
	h.mu.Lock()
	h.open[c.id] = c
	h.mu.Unlock()
	if err != nil {
		c.s = nobody{}
		c.exited("the runner could not go on with it: "+err.Error(), false)
		return
	}
	c.mu.Lock()
	c.s = at
	c.rest()
	c.mu.Unlock()
	c.keep()
	if l, ok := at.(Laster); ok {
		l.Follow()
	}
}

// nobody is the session of a conversation that could not be opened again.
type nobody struct{}

func (nobody) Send(string, string, string, *Runs) error { return errors.New("the session is gone") }
func (nobody) Interrupt() error                         { return nil }
func (nobody) Close()                                   {}

// lasts answers the conversation's session where its agent works on
// without the runner. The caller holds mu.
func (c *conversation) lasts() (Laster, bool) {
	l, ok := c.s.(Laster)
	return l, ok
}

// laster is lasts, for a caller that does not hold mu.
func (c *conversation) laster() (Laster, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lasts()
}

// keep writes down where the conversation stands now. It waits for what
// the session is telling, so nothing that tells may call it.
func (c *conversation) keep() { c.write(false) }

func (c *conversation) write(clean bool) {
	l, ok := c.laster()
	if !ok {
		return
	}
	l.Still(func(stands json.RawMessage) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.saving != nil {
			c.saving.Stop()
			c.saving = nil
		}
		if c.over {
			return
		}
		s := stand{
			Agent: c.h.Agent.Name(), Conversation: c.id, Session: c.session, Clean: clean, N: c.n, Log: c.tail(),
			Sent: c.sent, SentMessage: c.sentMessage, Running: c.running, Began: c.began, Done: c.done,
			Took: namesOf(c.took), Steered: namesOf(c.steered), Untold: namesOf(c.untold), Tasks: namesOf(c.tasks),
			Stands: stands,
		}
		if err := c.h.Kept.stand(s); err != nil {
			complain("the runner could not write down where a conversation stands", err)
		}
		if clean {
			// What it does from here is the next runner's to tell.
			c.over = true
		}
	})
}

// tail is the newest of the log, as far as it is written down. The caller
// holds mu.
func (c *conversation) tail() []oldTold {
	var newest []oldTold
	size := 0
	for i := len(c.log) - 1; i >= 0 && len(newest) < keptFrames; i-- {
		b, err := json.Marshal(onWire(c.log[i].Event))
		if err != nil {
			break
		}
		if size += len(b); size > keptBytes {
			break
		}
		newest = append(newest, oldTold{N: c.log[i].N, Event: b})
	}
	for i, j := 0, len(newest)-1; i < j; i, j = i+1, j-1 {
		newest[i], newest[j] = newest[j], newest[i]
	}
	return newest
}

// changed has the conversation written down soon: at once where something
// began or ended in it. The caller holds mu.
func (c *conversation) changed(e Event) {
	if _, ok := c.lasts(); !ok {
		return
	}
	wait := keepEvery
	switch e.(type) {
	case TurnStarted, TurnEnded, TaskStarted, TaskEnded, Steered:
		wait = 0
		if c.saving != nil {
			c.saving.Stop()
			c.saving = nil
		}
	}
	if c.saving == nil {
		c.saving = time.AfterFunc(wait, c.keep)
	}
}

// leave lets go of every conversation as the runner ends: one whose agent
// works on is written down as it stands, and any other ends.
func (h *Host) leave(all []*conversation) {
	var left sync.WaitGroup
	for _, c := range all {
		left.Add(1)
		go func() {
			defer left.Done()
			c.shut()
		}()
	}
	gone := make(chan struct{})
	go func() {
		left.Wait()
		close(gone)
	}()
	select {
	case <-gone:
	case <-time.After(shutLast):
		// One still telling was written down a moment ago: the next runner
		// goes on from there.
		if !h.lasting(all) {
			<-gone
		}
	}
}

// lasting says every session's agent works on without the runner.
func (h *Host) lasting(all []*conversation) bool {
	for _, c := range all {
		if _, ok := c.laster(); !ok {
			return false
		}
	}
	return true
}

func setOf(names []string) map[string]bool {
	if len(names) == 0 {
		return nil
	}
	set := make(map[string]bool, len(names))
	for _, n := range names {
		set[n] = true
	}
	return set
}

func namesOf(set map[string]bool) []string {
	names := make([]string, 0, len(set))
	for n := range set {
		names = append(names, n)
	}
	return names
}
