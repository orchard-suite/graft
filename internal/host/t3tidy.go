package host

import (
	"encoding/json"
	"sync"
	"time"
)

// A hand-out the runner started closes when it is through: its last run
// ended done, nothing it left running is still under way, and nothing
// waits on its person in T3 Code. The runner reads every thread from T3
// Code's list as it changes, not from the sessions it holds, so a run the
// agent began by itself, or one that ended while no runner followed the
// thread, closes the same way. The hub keeps the conversation; T3 Code
// brings the thread back with the next message sent to it.

// t3Listed is what T3 Code's list says of one thread.
type t3Listed struct {
	ID                 string          `json:"id"`
	Status             string          `json:"status"`
	LatestRunID        string          `json:"latestRunId"`
	LatestRunCompleted string          `json:"latestRunCompletedAt"`
	ActiveRunID        *string         `json:"activeRunId"`
	Background         []t3Task        `json:"pendingBackgroundTasks"`
	PendingRequest     json.RawMessage `json:"pendingRuntimeRequest"`
	PendingGuests      int             `json:"pendingGuestMessageCount"`
	Settled            *string         `json:"settledOverride"`
	Unsettled          string          `json:"unsettledAt"`
	Archived           *string         `json:"archivedAt"`
	Deleted            *string         `json:"deletedAt"`
}

// t3Task is a command, a monitor, or a subagent a thread left running.
type t3Task struct {
	ID          string `json:"taskId"`
	Description string `json:"description"`
}

// through is the run to settle a thread at, when the thread is through.
// A thread its person brought back after its last run ended stays.
func (t t3Listed) through() string {
	waits := len(t.PendingRequest) > 0 && string(t.PendingRequest) != "null"
	if t.Status != "completed" || t.LatestRunID == "" || t.ActiveRunID != nil ||
		len(t.Background) > 0 || waits || t.PendingGuests > 0 ||
		(t.Settled != nil && *t.Settled == "settled") || t.Archived != nil || t.Deleted != nil {
		return ""
	}
	if t.Unsettled != "" && !later(t.LatestRunCompleted, t.Unsettled) {
		return ""
	}
	return t.LatestRunID
}

func later(a, b string) bool {
	ta, errA := time.Parse(time.RFC3339Nano, a)
	tb, errB := time.Parse(time.RFC3339Nano, b)
	return errA == nil && errB == nil && ta.After(tb)
}

// tidyAgain is how soon the runner reads T3 Code's list again after the
// line to it closed, or T3 Code was not running.
const tidyAgain = 30 * time.Second

// t3Watched is what the runner last read of T3 Code's list, by thread.
type t3Watched struct {
	mu      sync.Mutex
	threads map[string]t3Listed
	// follows are the sessions told what their threads left running.
	follows map[string]*t3Session
	// next is closed when the list is read again.
	next chan struct{}
	// look settles a thread that is through, while the list is read.
	look func(t3Listed)
}

// saw keeps what the list says of a thread, and tells the session that
// follows it what it left running.
func (w *t3Watched) saw(t t3Listed) {
	w.mu.Lock()
	if w.threads == nil {
		w.threads = map[string]t3Listed{}
	}
	w.threads[t.ID] = t
	if w.next != nil {
		close(w.next)
		w.next = nil
	}
	s := w.follows[t.ID]
	w.mu.Unlock()
	if s != nil {
		s.left(t)
	}
}

// at is what the list says of a thread, once it has the end of the run
// named; and false when it does not come to say it.
func (w *t3Watched) at(thread, run string, last time.Duration) (t3Listed, bool) {
	over := time.After(last)
	for {
		w.mu.Lock()
		t, ok := w.threads[thread]
		if ok && t.LatestRunID == run && t.ActiveRunID == nil && t.LatestRunCompleted != "" {
			w.mu.Unlock()
			return t, true
		}
		if w.next == nil {
			w.next = make(chan struct{})
		}
		next := w.next
		w.mu.Unlock()
		select {
		case <-next:
		case <-over:
			return t, false
		}
	}
}

func (w *t3Watched) follow(s *t3Session, on bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.follows == nil {
		w.follows = map[string]*t3Session{}
	}
	if on {
		w.follows[s.st.ID] = s
	} else if w.follows[s.st.ID] == s {
		delete(w.follows, s.st.ID)
	}
}

// Settled looks again at a thread the hub no longer holds.
func (a *T3Code) Settled(thread string) {
	a.list.mu.Lock()
	t, ok := a.list.threads[thread]
	look := a.list.look
	a.list.mu.Unlock()
	if ok && look != nil {
		look(t)
	}
}

// Tidy keeps the runner's hand-outs closed once they are through, for as
// long as the runner runs. Ours says whether a thread is one the runner
// started and the hub does not hold.
func (a *T3Code) Tidy(ours func(thread string) bool) {
	for {
		a.mu.Lock()
		l, err := a.dial()
		a.mu.Unlock()
		if err == nil {
			a.tidy(l, ours)
		}
		time.Sleep(tidyAgain)
	}
}

// tidy settles each of the runner's threads that is through, from the
// list as it stands and then as it changes, until the line closes.
func (a *T3Code) tidy(l *t3Line, ours func(string) bool) {
	var one sync.Mutex
	sent := map[string]string{}
	look := func(t t3Listed) {
		run := t.through()
		one.Lock()
		if run == "" || sent[t.ID] == run || !ours(t.ID) {
			one.Unlock()
			return
		}
		sent[t.ID] = run
		one.Unlock()
		_ = l.call("orchestration.dispatchCommand", t3Command("thread.settle", t.ID, map[string]any{"expectedLatestRunId": run}), nil)
	}
	a.list.mu.Lock()
	a.list.look = look
	a.list.mu.Unlock()
	defer func() {
		a.list.mu.Lock()
		a.list.look = nil
		a.list.mu.Unlock()
	}()
	items, over, quit := make(chan json.RawMessage, 64), make(chan struct{}), make(chan struct{})
	defer close(quit)
	id, err := l.subscribe("orchestration.subscribeShell", map[string]any{}, func(item json.RawMessage, ended error) {
		if ended != nil {
			close(over)
			return
		}
		select {
		case items <- item:
		case <-quit:
		}
	})
	if err != nil {
		return
	}
	defer l.drop(id)
	for {
		select {
		case <-l.gone:
			return
		case <-over:
			return
		case raw := <-items:
			var item struct {
				Kind     string `json:"kind"`
				Snapshot struct {
					Threads []t3Listed `json:"threads"`
				} `json:"snapshot"`
				Thread *t3Listed `json:"thread"`
			}
			if json.Unmarshal(raw, &item) != nil {
				continue
			}
			for _, t := range item.Snapshot.Threads {
				a.list.saw(t)
				look(t)
			}
			if item.Thread != nil {
				a.list.saw(*item.Thread)
				look(*item.Thread)
			}
		}
	}
}
