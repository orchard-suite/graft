package store

import (
	"context"
	"database/sql"
	"log/slog"
	"sync"
	"time"
)

// leadLock is the advisory lock the copy that runs background work holds.
const leadLock = 0x67726166740002

// leadEvery is how often a copy without the lead tries for it, and how
// often the copy with it checks it still holds it.
var leadEvery = 5 * time.Second

// Lead runs work while this copy holds the lead, and waits for it
// otherwise (ORC-3002). The lead is an advisory lock on one connection: a
// copy that stops, or whose connection drops, lets it go, and the next
// copy to ask takes it. work must return once its context ends; Lead
// returns once ctx ends and work has returned.
func (s *Store) Lead(ctx context.Context, log *slog.Logger, work func(context.Context)) {
	for ctx.Err() == nil {
		conn, held := s.tryLead(ctx)
		if !held {
			select {
			case <-ctx.Done():
			case <-time.After(leadEvery):
			}
			continue
		}
		log.Info("leading: this copy runs the background work")
		wctx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); work(wctx) }()
		for wctx.Err() == nil {
			select {
			case <-wctx.Done():
			case <-done:
				cancel()
			case <-time.After(leadEvery):
				if err := conn.PingContext(wctx); err != nil && wctx.Err() == nil {
					log.Warn("lead lost: its connection dropped", "error", err)
					cancel()
				}
			}
		}
		cancel()
		<-done
		_, _ = conn.ExecContext(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock($1)`, leadLock)
		conn.Close()
		log.Info("lead let go")
	}
}

func (s *Store) tryLead(ctx context.Context) (*sql.Conn, bool) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return nil, false
	}
	var held bool
	if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock($1)`, leadLock).Scan(&held); err != nil || !held {
		conn.Close()
		return nil, false
	}
	return conn, true
}

// Hold takes the lock called name across every copy, waiting for it, and
// answers what lets it go. Two hands on one request, the sweep's and a
// person's on the page, take turns whichever copy each is on.
func (s *Store) Hold(ctx context.Context, name string) (func(), error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock(hashtextextended($1, 0))`, text(name)); err != nil {
		conn.Close()
		return nil, err
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			_, _ = conn.ExecContext(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, text(name))
			conn.Close()
		})
	}, nil
}
