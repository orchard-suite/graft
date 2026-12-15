package desk

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/orchard-suite/graft/internal/runtime"
	"github.com/orchard-suite/graft/internal/store"
)

// A release never stops a build (GRF-1005). The sandbox's engine runs a
// keyed prompt to its end with no Graft connected. As a builder round
// starts, Graft keeps on the request its sandbox, its session, and how
// much of its output it has read, and moves that mark as it reads. A
// round that ends clears it. A Graft that stops, crashes, or hangs while
// the builder works ends neither the sandbox nor the session: the next
// Graft finds the sandbox again, reads the run on from the mark, and goes
// on as if it never left. A sandbox that is gone starts the stage again
// from the work kept, as before.

// Rejoins is a sandbox service that finds a sandbox still running by what
// it holds, and answers its box without starting or resuming anything.
type Rejoins interface {
	Rejoin(ctx context.Context, f BoxFor, held map[string]string) (*Box, error)
}

// countWriter counts the bytes that pass, and hands the count to mark at
// most once each markEvery.
type countWriter struct {
	w      io.Writer
	n      int64
	mark   func(n int64)
	marked time.Time
}

// markEvery is how often a round that goes on without Graft moves its
// mark: the most of its output a crashed Graft's successor reads twice.
const markEvery = 15 * time.Second

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	if c.mark != nil && time.Since(c.marked) >= markEvery {
		c.marked = time.Now()
		c.mark(c.n)
	}
	return n, err
}

// graftStopping says ctx ended because Graft stops, not by a person's stop.
func graftStopping(ctx context.Context) bool {
	var by *Stopped
	return ctx.Err() != nil && !errors.As(context.Cause(ctx), &by)
}

// mayLetGo says the run of session key may go on without Graft: a builder
// round, in a sandbox the service can find again.
func (d *Desk) mayLetGo(r *store.Request, key string) bool {
	box := d.box(r)
	_, ok := d.boxes.(Rejoins)
	return ok && box.Timed && box.Held != nil && r.State == store.StateBuilding && key == d.key(r, "build")
}

// keepGoing keeps on the request the run of key that goes on without
// Graft, read to byte read: as the round starts, and again as a stopping
// Graft lets go of it.
func (d *Desk) keepGoing(ctx context.Context, r *store.Request, key string, read int64) error {
	ctx = context.WithoutCancel(ctx)
	session := HashSecret(d.secret(r))
	if was := r.LetGo; was != nil && was.Session != session {
		d.closeSession(ctx, r, was.Session)
	}
	r.LetGo = &store.LetGo{Stage: r.State, Box: d.box(r).Held, Session: session, Key: key, Read: read, At: d.now().UTC()}
	if err := d.store.Save(ctx, r); err != nil {
		r.LetGo = nil
		return err
	}
	return nil
}

// letGo keeps on the request the run it leaves going, read to byte read.
func (d *Desk) letGo(ctx context.Context, r *store.Request, key string, read int64) {
	if err := d.keepGoing(ctx, r, key, read); err != nil {
		d.log.Error("the run left going was not kept; the next Graft reads it on from its last mark", "request", r.ID, "error", err)
		return
	}
	d.log.Info("left a run going in its sandbox for the next Graft", "request", r.ID, "stage", r.State, "read", read)
}

// leaving says the request's box stays up for the next Graft: Graft stops,
// and a run goes on in it.
func leaving(ctx context.Context, r *store.Request) bool {
	return r.LetGo != nil && graftStopping(ctx)
}

// rejoin picks up the run a stopping Graft left going in the stage: it
// finds the run's sandbox and gives it a session of this Graft's, and
// leaves r.LetGo for the run's prompt to read on from. It says whether it
// did. A sandbox that is gone, or a run of another stage, is dropped, and
// the stage starts again from the work kept.
func (d *Desk) rejoin(ctx context.Context, r *store.Request, stage string) bool {
	lg := r.LetGo
	if lg == nil {
		return false
	}
	rj, ok := d.boxes.(Rejoins)
	if !ok || lg.Stage != r.State {
		d.dropLetGo(ctx, r, "the request moved on from the stage that ran it")
		return false
	}
	secret, err := d.openSession(ctx, r.ID)
	if err != nil {
		d.log.Warn("no session for the run left going", "request", r.ID, "error", err)
		return false
	}
	box, err := rj.Rejoin(ctx, d.boxFor(r, stage, nil, secret), lg.Box)
	if err == nil {
		// Its record stayed open with the Graft that left it going.
		d.recorded(box)
		err = d.install(ctx, r, box, secret)
	} else {
		d.closeSession(ctx, r, HashSecret(secret))
	}
	if err != nil {
		d.log.Warn("the run left going is gone; its stage starts again from the work kept", "request", r.ID, "error", err)
		d.dropLetGo(ctx, r, "its sandbox is gone: "+firstLine(err.Error()))
		return false
	}
	d.log.Info("picked up the run a stopping Graft left going", "request", r.ID, "stage", stage, "from", lg.Read)
	return true
}

// attached clears the round kept as going once its prompt read it to its
// end: a session a stopping Graft held closes, and the request holds the
// round no more.
func (d *Desk) attached(ctx context.Context, r *store.Request) {
	lg := r.LetGo
	if lg == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	r.LetGo = nil
	if lg.Session != HashSecret(d.secret(r)) {
		d.closeSession(ctx, r, lg.Session)
	}
	if err := d.store.Save(ctx, r); err != nil {
		d.log.Warn("the run picked up not marked read", "request", r.ID, "error", err)
	}
}

// dropLetGo lets a run left going end: its sandbox is ended where the
// service can, its session closes, and the request holds it no more.
func (d *Desk) dropLetGo(ctx context.Context, r *store.Request, why string) {
	lg := r.LetGo
	if lg == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	if s, ok := d.boxes.(Strays); ok && lg.Box["run"] != "" {
		if err := s.EndStray(ctx, lg.Box["run"], "the run left going is not picked up: "+why); err != nil {
			d.log.Warn("the sandbox of a run left going not ended; the stray sweep takes it", "request", r.ID, "error", err)
		} else {
			d.endRecord(ctx, lg.Box["run"], true, "the run left going was not picked up: "+why)
		}
	}
	d.closeSession(ctx, r, lg.Session)
	r.LetGo = nil
	if err := d.store.Save(ctx, r); err != nil {
		d.log.Warn("the run left going not dropped", "request", r.ID, "error", err)
	}
}

// closeSession closes a session by its secret's hash.
func (d *Desk) closeSession(ctx context.Context, r *store.Request, hash string) {
	if hash == "" {
		return
	}
	if err := d.store.CloseSession(ctx, hash); err != nil {
		d.log.Warn("session not closed", "request", r.ID, "error", err)
	}
}

// attachTo makes s read on the run left going under its key, when there
// is one.
func attachTo(r *store.Request, s *runtime.Session) bool {
	if r.LetGo == nil || r.LetGo.Key != s.Key {
		return false
	}
	s.Attach, s.From = true, r.LetGo.Read
	return true
}
