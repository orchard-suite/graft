package desk

import (
	"context"

	"github.com/orchard-suite/graft/internal/hub"
	"github.com/orchard-suite/graft/internal/store"
)

// Graft counts what a session costs where it can see it (GRF-6007): the
// gate counts each model call's tokens against the session, and each of
// its sandboxes has a record from its ask to its end. A run's catalog
// entry prices the tokens from each model's catalog entry and the time
// from the program's sheet.

// ModelCall is one model call the gate passed, and the usage its answer
// carried. Known false is a call whose usage could not be read: it counts
// as a call, and adds no tokens.
type ModelCall struct {
	Model  string
	Tokens store.Tokens
	Known  bool
}

// CountCall keeps a model call the gate passed for a session's request.
func (d *Desk) CountCall(ctx context.Context, request string, c ModelCall) error {
	return d.store.CountCall(ctx, request, c.Model, c.Tokens, c.Known)
}

// meterOf is what Graft counted of a request, priced: the gate's calls and
// tokens at each model's prices on its catalog entry, its sandbox's time
// until now at the program's sheet, and each cost where every part of it
// has a price. A model whose entry is missing, unpriced, or not read leaves
// the model cost unknown; the hub logs which.
func (d *Desk) meterOf(ctx context.Context, r *store.Run, spend store.Spend) (hub.Meter, string, error) {
	var m hub.Meter
	for _, a := range spend.AgentRuns {
		m.RuntimeTokens += int64(a.InputTokens + a.OutputTokens + a.CacheReadTokens + a.CacheCreationTokens)
	}
	usage, err := d.store.GateUsage(ctx, r.ID)
	if err != nil {
		return m, "", err
	}
	model, priced := 0.0, true
	for _, u := range usage {
		m.Calls += u.Calls
		m.UnknownCalls += u.Unknown
		m.Input, m.Output, m.CacheRead, m.CacheWrite = m.Input+u.Input, m.Output+u.Output, m.CacheRead+u.CacheRead, m.CacheWrite+u.CacheWrite
		price, err := d.hub.ModelPrice(ctx, u.Model)
		priced = priced && err == nil && u.Unknown == 0
		model += price.Cost(hub.Tokens{Input: u.Input, Output: u.Output, CacheRead: u.CacheRead, CacheWrite: u.CacheWrite})
	}
	if m.Calls > 0 && priced {
		m.ModelUSD = &model
	}
	// The time, the peaks, and the run are its sandboxes' records'
	// (GRF-1007): a sandbox runs from when it is asked for until it ends.
	use := d.recordsOf(ctx, r.ID, d.now())
	m.PeakMemoryBytes, m.PeakCPUMillicores = use.memory, use.cpu
	if !use.first.IsZero() {
		seconds := use.ran.Seconds()
		m.SandboxSeconds = &seconds
		template := ""
		if r.Template != nil {
			template = r.Template.Name
		}
		if usd, ok := d.prog.Prices.SandboxCost(template, use.ran); ok {
			m.SandboxUSD = &usd
		}
		m.StartedAt = use.first
	}
	return m, d.hub.RunURL(use.run), nil
}
