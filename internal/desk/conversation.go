package desk

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/runtime/claude"
	"github.com/orchard-suite/graft/internal/vantage"
)

// Every agent conversation is one kind of thing (ORC-0077 points 1 and 2):
// a person's conversation, a job, and a Sprout chat each start from a template,
// in a sandbox of their own, through startConversation. The agent runs
// inside it with a shell and files; no two conversations share a process
// or a disk.

// startConversation opens one conversation's sandbox, from its template
// where it runs on one, and times the start.
func (d *Desk) startConversation(ctx context.Context, f BoxFor, t *program.Template) (*Box, error) {
	asked := d.now()
	box, err := d.openBox(ctx, f, t)
	outcome := "started"
	if err != nil {
		outcome = "failed"
	}
	scratchStart.Record(ctx, d.now().Sub(asked).Seconds(), metric.WithAttributes(attribute.String("outcome", outcome), attribute.String("stage", f.Stage)))
	return box, err
}

// conversation is one Sprout conversation's sandbox while its turns run
// here: opened by its first turn, kept between turns, and ended once no
// turn used it for GRAFT_SANDBOX_IDLE. Its files last while it does.
type conversation struct {
	id, person string
	// opening holds a second turn while the first opens the sandbox.
	opening sync.Mutex
	box     *Box
	busy    int
	idle    *time.Timer
}

// conversationOf is the key a seat's sandbox is kept by: its
// conversation's, or the seat's own where the hub names none.
func conversationOf(seat vantage.Seat) string {
	if seat.Conversation != "" {
		return seat.Conversation
	}
	return "seat-" + seat.ID
}

// ErrNoSeatSandbox is a Graft whose sandboxes cannot run a seat's turn.
var ErrNoSeatSandbox = errors.New("this Graft's sandboxes cannot run a Sprout turn: it needs a sandbox service that starts one per conversation")

// seatInSandbox runs one seat's turn in its conversation's own sandbox,
// from the seats' template (GRAFT_SEAT_TEMPLATE).
func (d *Desk) seatInSandbox(ctx context.Context, seat vantage.Seat, l claude.Launch, in io.Reader, out io.Writer) (int, error) {
	t := d.prog.Template(d.cfg.SeatTemplate)
	switch {
	case t == nil:
		return -1, ErrLiveRefused("the seats' template " + d.cfg.SeatTemplate + " is not in the program")
	case t.Live() || t.Base:
		return -1, ErrLiveRefused("the seats' template " + d.cfg.SeatTemplate + " has no agent of its own to run")
	}
	c, box, done, err := d.takeConversation(ctx, conversationOf(seat), seat.Person, t)
	if err != nil {
		return -1, err
	}
	defer done()
	runner, ok := box.RT.(SeatEngine)
	if !ok {
		d.endConversation(c, box, "its sandbox cannot run a seat")
		return -1, ErrNoSeatSandbox
	}
	code, err := runner.Seat(ctx, l, in, out)
	var refused claude.ErrLaunch
	switch {
	case errors.As(err, &refused):
		return -1, ErrLiveRefused(refused.Error())
	case err != nil && code < 0 && ctx.Err() == nil:
		// The sandbox did not answer: the next turn opens another.
		d.endConversation(c, box, "its sandbox stopped answering")
	}
	return code, err
}

// takeConversation is a conversation's sandbox, opened on its first turn,
// held for this one until done.
func (d *Desk) takeConversation(ctx context.Context, id, person string, t *program.Template) (*conversation, *Box, func(), error) {
	d.mu.Lock()
	c := d.conversations[id]
	if c == nil {
		c = &conversation{id: id, person: person}
		d.conversations[id] = c
	}
	d.mu.Unlock()
	c.opening.Lock()
	defer c.opening.Unlock()
	d.mu.Lock()
	box := c.box
	d.mu.Unlock()
	if box == nil {
		f := onTemplate(BoxFor{Request: "conversation:" + id, Stage: "seat", Key: "conversation-" + id, Home: d.cfg.WorkDir, For: person}, t)
		opened, err := d.startConversation(ctx, f, t)
		if err != nil {
			return nil, nil, nil, err
		}
		d.log.Info("conversation sandbox started", "conversation", id, "template", t.Key(), "run", opened.Run)
		d.mu.Lock()
		c.box, box = opened, opened
		d.mu.Unlock()
	}
	d.mu.Lock()
	d.conversations[id] = c
	c.busy++
	if c.idle != nil {
		c.idle.Stop()
	}
	d.mu.Unlock()
	return c, box, func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		if c.busy--; c.busy == 0 && c.box == box {
			c.idle = time.AfterFunc(d.cfg.SandboxIdle, func() { d.endConversation(c, box, "idle") })
		}
	}, nil
}

// endConversation ends a conversation's sandbox, if box is still the one
// it holds; its next turn opens another.
func (d *Desk) endConversation(c *conversation, box *Box, why string) {
	d.mu.Lock()
	if c.box != box {
		d.mu.Unlock()
		return
	}
	c.box = nil
	if c.idle != nil {
		c.idle.Stop()
	}
	if c.busy == 0 && d.conversations[c.id] == c {
		delete(d.conversations, c.id)
	}
	d.mu.Unlock()
	box.Close(context.Background())
	d.log.Info("conversation sandbox ended", "conversation", c.id, "why", why, "run", box.Run)
}

// heldConversations are the sandboxes Sprout conversations hold now, on
// a seat or on the shared host, by
// their id at the sandbox service, for the stray sweep. The caller holds
// d.mu.
func (d *Desk) heldConversations(out map[string]bool) {
	for _, c := range d.conversations {
		if c.box != nil && c.box.Run != "" {
			out[c.box.Run] = true
		}
	}
	for _, h := range d.hosted {
		if h.box != nil && h.box.Run != "" {
			out[h.box.Run] = true
		}
	}
}
