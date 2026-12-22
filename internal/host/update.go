package host

import (
	"os"
	"time"
)

// watch answers whether the runner's program on disk was replaced since
// Serve began, and the ticker that says when to look. With no program, the
// ticker never fires.
func (h *Host) watch() (func() bool, *time.Ticker) {
	was, err := os.Stat(h.Program)
	if h.Program == "" || err != nil {
		t := time.NewTicker(time.Hour)
		t.Stop()
		return func() bool { return false }, t
	}
	every := h.Look
	if every <= 0 {
		every = 30 * time.Second
	}
	return func() bool {
		now, err := os.Stat(h.Program)
		// Gone for a moment is an install under way: look again later.
		return err == nil && (!os.SameFile(was, now) || !now.ModTime().Equal(was.ModTime()) || now.Size() != was.Size())
	}, time.NewTicker(every)
}

// still says no conversation has a turn under way, so the runner may end
// and leave each session to be resumed.
func (h *Host) still() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, c := range h.open {
		c.mu.Lock()
		busy := c.running != "" || c.sent != ""
		c.mu.Unlock()
		if busy {
			return false
		}
	}
	return true
}
