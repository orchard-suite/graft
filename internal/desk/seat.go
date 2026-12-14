package desk

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/orchard-suite/graft/internal/runtime/claude"
	"github.com/orchard-suite/graft/internal/vantage"
)

// A Sprout seat's turn runs in Graft (ORC-0071). The hub keeps the whole
// conversation and its tools; for each turn its Agent SDK starts Claude
// Code here, across one pipe, and Graft runs it in its conversation's own
// sandbox, from the seats' template (ORC-0077, conversation.go), or on
// the seats' engine: in a folder of its own, with no credential, its
// model reached through the gate under a secret made for the turn and
// held to the turn's budget.
// Graft reads the seat back from the hub with its own token before it
// runs anything, so the pipe never decides who a turn acts for or what it
// may spend. Nothing of the turn is kept here once it ends.

// SeatEngine runs one seat's turn: the seats' engine, over the network.
type SeatEngine interface {
	Seat(ctx context.Context, l claude.Launch, in io.Reader, out io.Writer) (int, error)
}

// seatID is the hub's id for a seat: its folder is /tmp/seat-<id>.
var seatID = regexp.MustCompile(`^[A-Za-z0-9_-]{6,64}$`)

// SeatHome is the folder a seat's turn runs in, on the seats' engine.
func SeatHome(seat string) string { return "/tmp/seat-" + seat }

// RunSeat runs one turn of the seat the hub names, with l as the hub's
// SDK launched it, copying in to the process and its output to out, and
// answers its exit code. An ErrLiveRefused is a turn Graft does not run,
// with why.
func (d *Desk) RunSeat(ctx context.Context, seat string, l claude.Launch, in io.Reader, out io.Writer) (int, error) {
	if d.seats == nil && d.cfg.SeatTemplate == "" {
		return -1, ErrLiveRefused("this Graft runs no Sprout seats")
	}
	if !seatID.MatchString(seat) {
		return -1, ErrLiveRefused("seat is the hub's id for the seat")
	}
	if l.Home != SeatHome(seat) {
		return -1, ErrLiveRefused("a seat's turn runs in " + SeatHome(seat))
	}
	got, err := d.vantage.Seat(ctx, seat)
	switch {
	case errors.Is(err, vantage.ErrNoSeat):
		return -1, ErrLiveRefused("the hub holds no seat " + seat)
	case err != nil:
		return -1, fmt.Errorf("read the seat back: %w", err)
	case !got.Running:
		return -1, ErrLiveRefused("the hub runs no turn of seat " + seat + " now")
	case got.BudgetUSD <= 0:
		return -1, ErrLiveRefused("the seat's person has no budget left for a turn")
	}
	owner := "seat:" + seat
	secret, err := d.openSession(ctx, owner)
	if err != nil {
		return -1, err
	}
	done := context.WithoutCancel(ctx)
	defer func() {
		_ = d.store.CloseSession(done, HashSecret(secret))
		d.releaseBudget(done, owner)
		if err := d.store.ForgetUsage(done, owner); err != nil {
			d.log.Warn("a seat's usage was not forgotten", "seat", seat, "error", err)
		}
	}()
	if err := d.store.HoldBudget(ctx, owner, got.BudgetUSD, d.prog.Limits.Budget.Tokens); err != nil {
		return -1, err
	}
	// Graft holds the process to the seat's budget: its money at the gate,
	// and its steps, when the hub sent its turn to the background.
	l.Gate, l.Token, l.Computer, l.MaxTurns = d.cfg.SeatGate, secret, "", got.Steps
	if d.cfg.SeatTemplate != "" {
		// The turn runs in its conversation's own sandbox, which reaches
		// the gate the sandbox was given (ORC-0077).
		l.Gate = ""
		d.log.Info("seat turn started", "seat", seat, "conversation", conversationOf(got), "budget_usd", got.BudgetUSD, "steps", got.Steps)
		code, err := d.seatInSandbox(ctx, got, l, in, out)
		d.log.Info("seat turn ended", "seat", seat, "exit", code, "error", err)
		return code, err
	}
	if err := d.seatSlot(ctx); err != nil {
		return -1, err
	}
	defer d.seatFree()
	// Where the estate gives seats a scratch sandbox, the seat's computer
	// is Graft's tools at the gate, under the same secret, until its
	// process ends (GRF-1004).
	if d.cfg.SandboxScratchTemplate != "" {
		l.Computer = strings.TrimSuffix(d.cfg.SeatGate, "/model") + "/computer"
		defer d.holdComputer(seat, got.Person)()
	}
	d.log.Info("seat turn started", "seat", seat, "budget_usd", got.BudgetUSD, "steps", got.Steps)
	code, err := d.seats.Seat(ctx, l, in, out)
	var refused claude.ErrLaunch
	if errors.As(err, &refused) {
		return -1, ErrLiveRefused(refused.Error())
	}
	d.log.Info("seat turn ended", "seat", seat, "exit", code, "error", err)
	return code, err
}

// seatSlot waits for one of the seats' slots, or for ctx to end.
func (d *Desk) seatSlot(ctx context.Context) error {
	select {
	case d.seatSlots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (d *Desk) seatFree() { <-d.seatSlots }
