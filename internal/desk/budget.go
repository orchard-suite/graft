package desk

import (
	"context"
	"errors"
	"fmt"

	"github.com/orchard-suite/graft/internal/hub"
	"github.com/orchard-suite/graft/internal/store"
)

// The gate holds each session to its budget (GRF-4001). As a session
// opens, the desk holds it to the budget the hub gave it, from what the
// gate has counted of it so far; the gate asks Admit before each model
// call, and refuses the call once the session's priced spend reaches its
// budget, or its tokens of models with no price reach the program's
// ceiling. The turn then ends at the refusal, stopped at its budget.

// ErrSpent is a model call the gate refuses: the run's budget is spent.
type ErrSpent struct{ Why string }

func (e *ErrSpent) Error() string { return e.Why }

// holdBudget holds the request's run to usd from now. A prompt with no
// budget is held to nothing.
func (d *Desk) holdBudget(ctx context.Context, request string, usd float64) error {
	if usd <= 0 {
		return nil
	}
	return d.store.HoldBudget(ctx, request, store.Hold{USD: usd, Tokens: d.prog.Limits.Tokens})
}

// releaseBudget stops holding the request's run, and says why the gate
// refused it a call, or empty when it never did.
func (d *Desk) releaseBudget(ctx context.Context, request string) string {
	spent, err := d.store.ReleaseBudget(context.WithoutCancel(ctx), request)
	if err != nil {
		d.log.Warn("run budget not released", "request", request, "error", err)
	}
	return spent
}

// Admit says whether the gate may pass a model call for the request's
// session: an *ErrSpent once the run's budget is spent, any other error
// when that could not be read.
func (d *Desk) Admit(ctx context.Context, request string) error {
	b, err := d.store.Budget(ctx, request)
	if err != nil || b == nil {
		return err
	}
	if b.Spent != "" {
		return &ErrSpent{Why: b.Spent}
	}
	usage, err := d.store.GateUsage(ctx, request)
	if err != nil {
		return err
	}
	usd, unpriced := d.priced(ctx, usage, b.Baseline)
	var why string
	switch {
	case usd >= b.USD:
		why = fmt.Sprintf("Graft: this run's budget is spent: $%.2f of $%.2f.", usd, b.USD)
	case b.Tokens > 0 && unpriced >= b.Tokens:
		why = fmt.Sprintf("Graft: this run's token ceiling is spent: %d of %d tokens on models with no price.", unpriced, b.Tokens)
	default:
		return nil
	}
	if err := d.store.SpendBudget(ctx, request, why); err != nil {
		return err
	}
	d.log.Info("the gate stopped an agent run at its budget", "request", request, "usd", usd, "budget", b.USD, "unpriced_tokens", unpriced, "ceiling", b.Tokens)
	return &ErrSpent{Why: why}
}

// priced is what the gate counted since base, in US dollars at the
// catalog's prices, and the tokens of models it gives no price.
func (d *Desk) priced(ctx context.Context, usage []store.ModelUsage, base map[string]store.Tokens) (usd float64, unpriced int64) {
	for _, u := range usage {
		was := base[u.Model]
		t := store.Tokens{Input: u.Input - was.Input, Output: u.Output - was.Output, CacheRead: u.CacheRead - was.CacheRead, CacheWrite: u.CacheWrite - was.CacheWrite}
		if t.Total() <= 0 {
			continue
		}
		price, err := d.hub.ModelPrice(ctx, u.Model)
		if err != nil {
			// A model the catalog gives no price is held to the ceiling.
			unpriced += t.Total()
			continue
		}
		usd += price.Cost(hub.Tokens{Input: t.Input, Output: t.Output, CacheRead: t.CacheRead, CacheWrite: t.CacheWrite})
	}
	return usd, unpriced
}

// IsSpent says the gate refused a call because the run's budget is spent.
func IsSpent(err error) bool {
	var s *ErrSpent
	return errors.As(err, &s)
}
