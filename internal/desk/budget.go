package desk

import (
	"context"
	"errors"
	"fmt"

	"github.com/orchard-suite/graft/internal/hub"
	"github.com/orchard-suite/graft/internal/store"
)

// The gate holds each agent run to its budget (GRF-4001). Before a prompt
// runs, the desk holds the request's run to the prompt's budget, from what
// the gate has counted of the request so far; the gate asks Admit before
// each model call, and refuses the call once the run's priced spend
// reaches its budget, or its tokens of models with no price reach the
// program's ceiling. The run then ends at the refusal, stopped at its
// budget.

// ErrSpent is a model call the gate refuses: the run's budget is spent.
type ErrSpent struct{ Why string }

func (e *ErrSpent) Error() string { return e.Why }

// holdBudget holds the request's run to usd from now. A prompt with no
// budget is held to nothing.
func (d *Desk) holdBudget(ctx context.Context, request string, usd float64) error {
	if usd <= 0 {
		return nil
	}
	return d.store.HoldBudget(ctx, request, usd, d.prog.Limits.Budget.Tokens)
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
	var usd float64
	var unpriced int64
	for _, u := range usage {
		base := b.Baseline[u.Model]
		t := store.Tokens{Input: u.Input - base.Input, Output: u.Output - base.Output, CacheRead: u.CacheRead - base.CacheRead, CacheWrite: u.CacheWrite - base.CacheWrite}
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

// IsSpent says the gate refused a call because the run's budget is spent.
func IsSpent(err error) bool {
	var s *ErrSpent
	return errors.As(err, &s)
}
