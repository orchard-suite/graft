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
// sandbox service, and when it was asked for.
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
}

// keepSpares keeps the ready sandboxes the estate asks for.
func (d *Desk) keepSpares(ctx context.Context) {
	if s, ok := d.boxes.(Spares); ok {
		s.KeepSpares(ctx)
	}
}

// strayWhy is what a sandbox's record says when Graft ends it as a stray.
const strayWhy = "no session held it: the Graft that asked for it stopped before handing it work or ending it"

// held are the sandboxes this Graft's sessions hold now, by their id at the
// sandbox service: a template test's, each seat's computer, and each
// conversation's.
func (d *Desk) held() map[string]bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := map[string]bool{}
	for id := range d.loose {
		out[id] = true
	}
	d.heldComputers(out)
	d.heldConversations(out)
	return out
}

// holdLoose and letGoLoose keep a sandbox held for no request: a
// template's tests.
func (d *Desk) holdLoose(id string) {
	if id == "" {
		return
	}
	d.mu.Lock()
	d.loose[id] = true
	d.mu.Unlock()
}

func (d *Desk) letGoLoose(id string) {
	d.mu.Lock()
	delete(d.loose, id)
	d.mu.Unlock()
}

// EndStrays ends every sandbox Graft asked for that nothing holds: no
// conversation, seat, or template test of this Graft. One younger than the idle limit is left, since a session may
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
	held := d.held()
	// A conversation a stopping Graft left going holds its sandbox until
	// this one picks it up (GRF-1005).
	kept, err := d.store.KeptConversations(ctx)
	if err != nil {
		d.log.Warn("conversations left going not read; ending no stray until they are", "error", err)
		return 0
	}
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
