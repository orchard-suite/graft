package desk

import (
	"context"
	"time"
)

// A sandbox outlives its session only when the Graft that held it stopped
// before the session did: a rollout, a crash, a lost lead. Nothing then
// hands it work, and only the end of its life would end it. The leading
// Graft ends each one that no session of its own holds, once it has stood
// past the idle limit (GRF-1004).

// Standing is a sandbox Graft asked for that still stands: its id at the
// sandbox service, and when it was asked for, or handed to a session when it
// stood ready before one took it.
type Standing struct {
	ID    string
	Asked time.Time
}

// Strays is a sandbox service that can list the sandboxes Graft asked it
// for that still stand, and end one. A service that cannot leaves this
// out, and what it leaves behind ends when the service ends it.
type Strays interface {
	Standing(ctx context.Context) ([]Standing, error)
	EndStray(ctx context.Context, id, why string) error
}

// Spares is a sandbox service that keeps sandboxes ready for a start to
// take (GRF-1008). The leading Graft keeps their number.
type Spares interface {
	KeepSpares(ctx context.Context)
	// WarmSpares makes the spares this Graft's starts take, and waits until
	// they are ready or ctx ends.
	WarmSpares(ctx context.Context) error
}

// keepSpares keeps the ready sandboxes the estate asks for.
func (d *Desk) keepSpares(ctx context.Context) {
	if s, ok := d.boxes.(Spares); ok {
		s.KeepSpares(ctx)
	}
}

// warmWait is the longest a copy waits for its spares before it says it is
// ready: a cluster with no room for them must not hold a release back.
const warmWait = 3 * time.Minute

// WarmSpares waits until the sandboxes this copy's conversations start on
// stand ready, so a release that takes over from the last one starts the
// next conversation as fast as any other. It returns at once where the
// sandbox service keeps none, and when ctx ends.
func (d *Desk) WarmSpares(ctx context.Context) {
	s, ok := d.boxes.(Spares)
	if !ok {
		return
	}
	asked := d.now()
	wait, cancel := context.WithTimeout(ctx, warmWait)
	defer cancel()
	err := s.WarmSpares(wait)
	switch {
	case ctx.Err() != nil:
	case err != nil:
		d.log.Warn("spare sandboxes not all ready; saying this copy is ready without them", "error", err)
	default:
		d.log.Info("spare sandboxes ready", "ms", d.now().Sub(asked).Milliseconds())
	}
}

// strayWhy is what a sandbox's record says when Graft ends it as a stray.
const strayWhy = "no session held it: the Graft that asked for it stopped before handing it work or ending it"

// held are the sandboxes this Graft holds now, by their id at the sandbox
// service.
func (d *Desk) held() map[string]bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := map[string]bool{}
	for id := range d.holding {
		out[id] = true
	}
	return out
}

// holdBox holds a box from the moment it opens until it is shut, so the
// stray sweep leaves it alone while its files come in and while they go out.
func (d *Desk) holdBox(box *Box) {
	d.hold(box.Run)
	shut := box.Close
	box.Close = func(ctx context.Context) {
		defer d.letGo(box.Run)
		shut(ctx)
	}
}

func (d *Desk) hold(id string) {
	if id == "" {
		return
	}
	d.mu.Lock()
	d.holding[id] = true
	d.mu.Unlock()
}

func (d *Desk) letGo(id string) {
	d.mu.Lock()
	delete(d.holding, id)
	d.mu.Unlock()
}

// EndStrays ends every sandbox Graft asked for that nothing holds: no
// conversation or template test of this Graft. One younger than the idle limit is left, since a session may
// still be opening it. It answers how many it ended.
func (d *Desk) EndStrays(ctx context.Context) int {
	s, ok := d.boxes.(Strays)
	if !ok {
		return 0
	}
	// Read before the sandboxes that stand: a record whose sandbox is not
	// among them was ended by its service (GRF-1007).
	open, oerr := d.store.OpenSandboxRecords(ctx)
	if oerr != nil {
		d.log.Warn("open sandbox records not read; reading again on the next pass", "error", oerr)
	}
	standing, err := s.Standing(ctx)
	if err != nil {
		d.log.Warn("standing sandboxes not read; reading again on the next pass", "error", err)
		return 0
	}
	if oerr == nil {
		d.endGone(ctx, open, standing)
	}
	if len(standing) == 0 {
		return 0
	}
	// A conversation a stopping Graft left going holds its sandbox until
	// this one picks it up (GRF-1005). Read before what this one holds: a
	// pick-up holds the sandbox before it takes the conversation.
	kept, err := d.store.KeptConversations(ctx)
	if err != nil {
		d.log.Warn("conversations left going not read; ending no stray until they are", "error", err)
		return 0
	}
	held := d.held()
	for _, k := range kept {
		held[k.Box["run"]] = true
	}
	before := d.now().Add(-d.cfg.SandboxIdle)
	ended := 0
	for _, sb := range standing {
		if held[sb.ID] || sb.Asked.After(before) {
			continue
		}
		if err := s.EndStray(ctx, sb.ID, strayWhy); err != nil {
			d.log.Error("stray sandbox not ended", "sandbox", sb.ID, "error", err)
			continue
		}
		ended++
		d.endRecord(ctx, sb.ID, true, strayWhy)
		d.log.Warn("stray sandbox ended", "sandbox", sb.ID, "asked", sb.Asked, "idle", d.cfg.SandboxIdle)
	}
	return ended
}
