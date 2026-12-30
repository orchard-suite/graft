package host

import (
	"encoding/json"
	"fmt"
	"os"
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
	Title              string          `json:"title"`
	Status             string          `json:"status"`
	LatestRunID        string          `json:"latestRunId"`
	LatestRunCompleted string          `json:"latestRunCompletedAt"`
	ActiveRunID        *string         `json:"activeRunId"`
	Background         []t3Task        `json:"pendingBackgroundTasks"`
	PendingRequest     json.RawMessage `json:"pendingRuntimeRequest"`
	PendingGuests      int             `json:"pendingGuestMessageCount"`
	Settled            *string         `json:"settledOverride"`
	Unsettled          string          `json:"unsettledAt"`
	Updated            string          `json:"updatedAt"`
	Archived           *string         `json:"archivedAt"`
	Deleted            *string         `json:"deletedAt"`
}

// t3Task is a command, a monitor, or a subagent a thread left running.
type t3Task struct {
	ID          string `json:"taskId"`
	Description string `json:"description"`
	// Child is a subagent's own thread, where it has one on this machine.
	Child string `json:"childThreadId"`
}

// through says whether a thread is done and may close. A thread its
// person brought back after its last run ended stays.
func (t t3Listed) through() bool {
	waits := len(t.PendingRequest) > 0 && string(t.PendingRequest) != "null"
	if t.Status != "completed" || t.LatestRunID == "" || t.ActiveRunID != nil ||
		len(t.Background) > 0 || waits || t.PendingGuests > 0 ||
		(t.Settled != nil && *t.Settled == "settled") || t.Archived != nil || t.Deleted != nil {
		return false
	}
	return t.Unsettled == "" || later(t.LatestRunCompleted, t.Unsettled)
}

func later(a, b string) bool {
	ta, errA := time.Parse(time.RFC3339Nano, a)
	tb, errB := time.Parse(time.RFC3339Nano, b)
	return errA == nil && errB == nil && ta.After(tb)
}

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
// follows it what it left running. It answers whether the thread's title is
// another than it was; a change that names none leaves it as it was.
func (w *t3Watched) saw(t t3Listed) bool {
	w.mu.Lock()
	if w.threads == nil {
		w.threads = map[string]t3Listed{}
	}
	was := w.threads[t.ID].Title
	if t.Title == "" {
		t.Title = was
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
	return t.Title != was
}

// titled is a thread's title, as the list says it.
func (t t3Listed) titled() Titled {
	at, _ := time.Parse(time.RFC3339Nano, t.Updated)
	return Titled{Title: t.Title, At: at}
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
// started and the hub does not hold, and titled is told the title of each
// thread when the list is first read, and then of each that is renamed.
func (a *T3Code) Tidy(ours func(thread string) bool, titled func(map[string]Titled)) {
	for try := 0; ; try++ {
		time.Sleep(t3Tries[min(try, len(t3Tries)-1)])
		a.mu.Lock()
		l, err := a.dial()
		a.mu.Unlock()
		if err == nil {
			a.tidy(l, ours, titled)
			try = 0
		}
	}
}

// tidy settles each of the runner's threads that is through, from the
// list as it stands and then as it changes, until the line closes.
//
// It settles a thread as the list read it, by the time the thread last
// changed, and T3 Code refuses when the thread changed since. The run the
// list names is no guard: T3 Code compacts an idle thread in a run of its
// own, which the list leaves out. A refused thread is tried again when it
// changes.
func (a *T3Code) tidy(l *t3Line, ours func(string) bool, titled func(map[string]Titled)) {
	var one sync.Mutex
	sent := map[string]string{}
	look := func(t t3Listed) {
		one.Lock()
		if !t.through() || sent[t.ID] == t.Updated || !ours(t.ID) {
			one.Unlock()
			return
		}
		sent[t.ID] = t.Updated
		one.Unlock()
		err := l.call("orchestration.dispatchCommand", t3Command("thread.auto-settle", t.ID, map[string]any{"snapshotAt": t.Updated}), nil)
		if err == nil {
			return
		}
		fmt.Fprintf(os.Stderr, "T3 Code did not close thread %s: %v\n", t.ID, err)
		one.Lock()
		if sent[t.ID] == t.Updated {
			delete(sent, t.ID)
		}
		one.Unlock()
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
			if len(item.Snapshot.Threads) > 0 {
				titles := make(map[string]Titled, len(item.Snapshot.Threads))
				for _, t := range item.Snapshot.Threads {
					a.list.saw(t)
					titles[t.ID] = t.titled()
				}
				titled(titles)
				for _, t := range item.Snapshot.Threads {
					look(t)
				}
			}
			if t := item.Thread; t != nil {
				if a.list.saw(*t) {
					titled(map[string]Titled{t.ID: t.titled()})
				}
				look(*t)
			}
		}
	}
}
