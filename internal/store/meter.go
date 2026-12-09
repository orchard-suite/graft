package store

import (
	"context"
	"sort"
	"time"
)

// What Graft counts itself of a run (GRF-6007): each model call its gate
// passed, with the usage the answer carried, and each start, suspend,
// resume, and end of the run's sandbox.

// Tokens are a model call's usage, by kind.
type Tokens struct {
	Input      int64 `json:"input"`
	Output     int64 `json:"output"`
	CacheRead  int64 `json:"cacheRead"`
	CacheWrite int64 `json:"cacheWrite"`
}

// Total is every kind together.
func (t Tokens) Total() int64 { return t.Input + t.Output + t.CacheRead + t.CacheWrite }

// Add is t and u together.
func (t Tokens) Add(u Tokens) Tokens {
	return Tokens{Input: t.Input + u.Input, Output: t.Output + u.Output, CacheRead: t.CacheRead + u.CacheRead, CacheWrite: t.CacheWrite + u.CacheWrite}
}

// ModelUsage is what the gate counted of one model's calls for a request.
// Calls counts every call; Unknown those whose usage could not be read,
// which add no tokens: their usage is not known, never zero.
type ModelUsage struct {
	Model   string `json:"model"`
	Calls   int64  `json:"calls"`
	Unknown int64  `json:"unknown"`
	Tokens
}

// CountCall adds one model call the gate passed for a request. known false
// is a call whose usage could not be read: it counts as a call, and adds
// no tokens.
func (s *Store) CountCall(ctx context.Context, request, model string, t Tokens, known bool) error {
	unknown := 0
	if !known {
		unknown, t = 1, Tokens{}
	}
	_, err := s.exec(ctx, `INSERT INTO gate_usage (request, model, calls, unknown, input, output, cache_read, cache_write)
VALUES ($1, $2, 1, $3, $4, $5, $6, $7)
ON CONFLICT (request, model) DO UPDATE SET calls = gate_usage.calls + 1, unknown = gate_usage.unknown + EXCLUDED.unknown,
  input = gate_usage.input + EXCLUDED.input, output = gate_usage.output + EXCLUDED.output,
  cache_read = gate_usage.cache_read + EXCLUDED.cache_read, cache_write = gate_usage.cache_write + EXCLUDED.cache_write`,
		request, model, unknown, t.Input, t.Output, t.CacheRead, t.CacheWrite)
	return err
}

// GateUsage is what the gate counted for a request, one entry a model, by
// model's name.
func (s *Store) GateUsage(ctx context.Context, request string) ([]ModelUsage, error) {
	rows, err := s.query(ctx, `SELECT model, calls, unknown, input, output, cache_read, cache_write FROM gate_usage WHERE request = $1 ORDER BY model`, request)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ModelUsage
	for rows.Next() {
		var u ModelUsage
		if err := rows.Scan(&u.Model, &u.Calls, &u.Unknown, &u.Input, &u.Output, &u.CacheRead, &u.CacheWrite); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// What happened to a run's sandbox.
const (
	SandboxStart   = "start"
	SandboxSuspend = "suspend"
	SandboxResume  = "resume"
	SandboxEnd     = "end"
)

// SandboxEvent is one start, suspend, resume, or end of a request's
// sandbox. Run is the sandbox service's own record of it, where it keeps
// one: the run of the hub's job starter.
type SandboxEvent struct {
	At    time.Time `json:"at"`
	Event string    `json:"event"`
	Run   string    `json:"run,omitempty"`
}

// AddSandboxEvent keeps one thing that happened to a request's sandbox.
func (s *Store) AddSandboxEvent(ctx context.Context, request string, e SandboxEvent) error {
	_, err := s.exec(ctx, `INSERT INTO sandbox_events (request, at, event, run) VALUES ($1, $2, $3, $4)`, request, e.At.UTC(), e.Event, e.Run)
	return err
}

// SandboxEvents are a request's sandbox events, oldest first.
func (s *Store) SandboxEvents(ctx context.Context, request string) ([]SandboxEvent, error) {
	rows, err := s.query(ctx, `SELECT at, event, run FROM sandbox_events WHERE request = $1 ORDER BY at, id`, request)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SandboxEvent
	for rows.Next() {
		var e SandboxEvent
		if err := rows.Scan(&e.At, &e.Event, &e.Run); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// SandboxTime is how long a request's sandboxes ran: the sum of every span
// from a start or a resume to the suspend or end after it. A span nothing
// closed (Graft stopped while it ran) ends at the next event; the last one
// still open runs until until.
func SandboxTime(events []SandboxEvent, until time.Time) time.Duration {
	events = append([]SandboxEvent(nil), events...)
	sort.SliceStable(events, func(i, j int) bool { return events[i].At.Before(events[j].At) })
	var total time.Duration
	var since time.Time
	running := false
	for _, e := range events {
		if running && e.At.After(since) {
			total += e.At.Sub(since)
		}
		switch e.Event {
		case SandboxStart, SandboxResume:
			running, since = true, e.At
		default:
			running = false
		}
	}
	if running && until.After(since) {
		total += until.Sub(since)
	}
	return total
}

// FirstStart is when the request's first sandbox started, or zero.
func FirstStart(events []SandboxEvent) time.Time {
	var first time.Time
	for _, e := range events {
		if e.Event == SandboxStart && (first.IsZero() || e.At.Before(first)) {
			first = e.At
		}
	}
	return first
}

// SandboxRunOf is the sandbox service's record of the request's newest
// sandbox, or empty.
func SandboxRunOf(events []SandboxEvent) string {
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Run != "" {
			return events[i].Run
		}
	}
	return ""
}

// ForgetUsage drops what the gate counted for a request whose run keeps
// no record of its own, once the run is over.
func (s *Store) ForgetUsage(ctx context.Context, request string) error {
	_, err := s.exec(ctx, `DELETE FROM gate_usage WHERE request = $1`, request)
	return err
}
