package claude

import (
	"sync"
	"time"
)

// limit is a run's time limit: it stops the run when it passes, and a
// person may move it while the run works.
type limit struct {
	mu    sync.Mutex
	timer *time.Timer
	until time.Time
	hit   bool
}

func (l *limit) start(d time.Duration, stop func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.until = time.Now().Add(d)
	l.timer = time.AfterFunc(d, func() {
		l.mu.Lock()
		l.hit = true
		l.mu.Unlock()
		stop()
	})
}

func (l *limit) end() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.timer != nil {
		l.timer.Stop()
	}
}

// passed says the run ended because its limit passed.
func (l *limit) passed() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.hit
}

// extend moves the limit by more, unless it has passed already.
func (l *limit) extend(more time.Duration) (time.Time, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.timer == nil || l.hit {
		return time.Time{}, ErrNoLimit
	}
	l.until = l.until.Add(more)
	l.timer.Reset(time.Until(l.until))
	return l.until, nil
}
