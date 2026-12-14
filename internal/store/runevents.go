package store

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"
)

// RunEvent is one kept event of an agent run (GRF-6011): its place in the
// request's conversation, the session it came from, when the engine read
// it, and the event as Claude Code wrote it, swept of secrets.
type RunEvent struct {
	ID      int64           `json:"id"`
	Session string          `json:"session"`
	At      time.Time       `json:"at"`
	Fenced  bool            `json:"fenced,omitempty"`
	Event   json.RawMessage `json:"event"`
}

// runEventsFlush is how many events a writer keeps before it writes, and
// how long, so a page reading the conversation live is a moment behind.
const (
	runEventsFlushCount = 64
	runEventsFlushEvery = time.Second
	runEventsKeepCount  = 4096
)

// RunEvents is the request's kept events after the one numbered after,
// at most limit of them, oldest first. fenced reads a fenced run's events
// too; only its person may.
func (s *Store) RunEvents(ctx context.Context, request string, after int64, limit int, fenced bool) ([]RunEvent, error) {
	rows, err := s.query(ctx, `SELECT id, session, at, fenced, event FROM run_events
WHERE request=$1 AND id > $2 AND (fenced = false OR $3) ORDER BY id LIMIT $4`, request, after, fenced, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RunEvent
	for rows.Next() {
		var e RunEvent
		var text string
		if err := rows.Scan(&e.ID, &e.Session, &e.At, &e.Fenced, &text); err != nil {
			return nil, err
		}
		e.At, e.Event = e.At.UTC(), json.RawMessage(text)
		out = append(out, e)
	}
	return out, rows.Err()
}

// RunEventWriter keeps a session's events as they come, a moment behind,
// and the rest when it is closed.
func (s *Store) RunEventWriter(ctx context.Context, request, session string, fenced bool) *RunEventWriter {
	return &RunEventWriter{s: s, ctx: context.WithoutCancel(ctx), request: request, session: session, fenced: fenced, flushed: time.Now()}
}

// RunEventWriter is a session's kept events on their way to the store.
type RunEventWriter struct {
	mu      sync.Mutex
	s       *Store
	ctx     context.Context
	request string
	session string
	fenced  bool
	buf     []pendingEvent
	flushed time.Time
}

type pendingEvent struct {
	at    time.Time
	event string
}

// Keep holds one event to write. An event is never worth failing a run
// over: what could not be written is tried again at the next, up to a
// limit.
func (w *RunEventWriter) Keep(at time.Time, event []byte) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, pendingEvent{at: at.UTC(), event: strings.ToValidUTF8(string(event), "")})
	if len(w.buf) >= runEventsFlushCount || time.Since(w.flushed) >= runEventsFlushEvery {
		if w.flush() != nil && len(w.buf) > runEventsKeepCount {
			w.buf = append(w.buf[:0], w.buf[len(w.buf)-runEventsKeepCount:]...)
		}
	}
}

// Close writes what is held.
func (w *RunEventWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.flush()
}

func (w *RunEventWriter) flush() error {
	w.flushed = time.Now()
	if len(w.buf) == 0 {
		return nil
	}
	ats := make([]time.Time, len(w.buf))
	events := make([]string, len(w.buf))
	for i, e := range w.buf {
		ats[i], events[i] = e.at, e.event
	}
	if _, err := w.s.exec(w.ctx, `INSERT INTO run_events (request, session, at, fenced, event)
SELECT $1, $2, x.at, $3, x.event FROM unnest($4::timestamptz[], $5::text[]) WITH ORDINALITY AS x(at, event, n) ORDER BY x.n`,
		w.request, w.session, w.fenced, ats, events); err != nil {
		return err
	}
	w.buf = w.buf[:0]
	return nil
}
