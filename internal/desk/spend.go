package desk

import (
	"context"
	"errors"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/orchard-suite/graft/internal/hub"
	"github.com/orchard-suite/graft/internal/runtime"
	"github.com/orchard-suite/graft/internal/store"
)

// What the agent runtime says a turn consumed is counted (GRF-6004): its
// spend, by template and how the turn ended. Graft never estimates a
// figure the runtime did not give.

// The spend counters, sent wherever the platform kit sends the server's
// telemetry. Their labels are fixed sets: the program, the template, and
// how a turn ended; never a conversation or a person.
var (
	spendUSD, _ = otel.Meter("graft").Float64Counter("graft.agent.spend",
		metric.WithUnit("USD"),
		metric.WithDescription("US dollars the shared host's conversations spent, as the runner reported each turn, by program and template."))
	agentRuns, _ = otel.Meter("graft").Int64Counter("graft.agent.runs",
		metric.WithDescription("Turns the shared host's conversations took, by program, template, and how each ended."))
)

// countTurn counts one hosted conversation's turn that ended.
func (d *Desk) countTurn(ctx context.Context, template, outcome string, costUSD float64) {
	attrs := []attribute.KeyValue{attribute.String("program", d.prog.Name), attribute.String("template", template)}
	spendUSD.Add(ctx, costUSD, metric.WithAttributes(attrs...))
	agentRuns.Add(ctx, 1, metric.WithAttributes(append(attrs, attribute.String("outcome", outcome))...))
}

// agentPart is what one agent prompt serves: a template test's stage, the
// version as its round, and the task as its try.
type agentPart struct {
	stage string
	round int
	try   int
}

// sessionEnds is what every agent is told of how its run ends.
const sessionEnds = `

## When you stop

Your run ends when you stop. Graft then ends your session, and every command still running in it ends with it, before Graft reads anything you did. So never stop while a command you started is still running: wait for it to finish, in the foreground or until it reports back, and read what it says first.
`

// agentRunOf is one agent prompt as it is kept, from what the runtime
// reported.
func agentRunOf(request string, p agentPart, s runtime.Session, use runtime.Usage, outcome, why string) store.AgentRun {
	a := store.AgentRun{Request: request, Stage: p.stage, Round: p.round, Try: p.try, Session: s.Key,
		Model: use.Model, CostUSD: use.CostUSD, InputTokens: use.InputTokens, OutputTokens: use.OutputTokens,
		CacheReadTokens: use.CacheReadTokens, CacheCreationTokens: use.CacheCreationTokens, Turns: use.Turns,
		DurationMs: use.Duration.Milliseconds(), Outcome: outcome, Why: why}
	if a.Model == "" {
		// The runtime runs the model it is asked for; it named none.
		a.Model = s.Model
	}
	switch use.From {
	case runtime.FromRun:
		a.Cost = store.CostReported
	default:
		a.Cost, a.CostUSD = store.CostUnknown, 0
	}
	return a
}

// agentEnd is how an agent run ended, and why in words (GRF-6011): a
// sandbox that stopped answering is lost, and every other error is the
// engine's own, in its words.
func agentEnd(ctx context.Context, box *Box, err error) (outcome, why string) {
	switch {
	case err == nil:
		return store.AgentDone, ""
	case ctx.Err() != nil:
		return store.AgentStopped, "Graft stopped while the run worked, for a release or a restart"
	case errors.Is(err, runtime.ErrBudget):
		return store.AgentCapped, "it reached its budget"
	case errors.Is(err, runtime.ErrTimeout):
		return store.AgentTimeout, "it reached its time limit"
	}
	words := clip(firstLine(err.Error()), 300)
	if box.Lost != nil && box.Lost() {
		return store.AgentLost, "its sandbox stopped answering: " + words
	}
	return store.AgentFailed, "the engine's error: " + words
}

// gateCounted is what the gate has counted of a session's calls so far,
// or nothing when it could not be read.
func (d *Desk) gateCounted(ctx context.Context, request string) []store.ModelUsage {
	usage, err := d.store.GateUsage(context.WithoutCancel(ctx), request)
	if err != nil {
		d.log.Warn("the gate's count not read", "request", request, "error", err)
	}
	return usage
}

// byGate keeps on the run what the gate counted of its calls, the change
// from before to after, and gives a run the runtime reported nothing of
// the gate's tokens, and its dollars where every model it called has a
// price (GRF-6011).
func (d *Desk) byGate(ctx context.Context, a *store.AgentRun, before, after []store.ModelUsage) {
	was := map[string]store.ModelUsage{}
	for _, u := range before {
		was[u.Model] = u
	}
	var g store.GateCount
	usd, priced := 0.0, true
	for _, u := range after {
		b := was[u.Model]
		t := store.Tokens{Input: u.Input - b.Input, Output: u.Output - b.Output, CacheRead: u.CacheRead - b.CacheRead, CacheWrite: u.CacheWrite - b.CacheWrite}
		calls, unknown := u.Calls-b.Calls, u.Unknown-b.Unknown
		if calls == 0 {
			continue
		}
		g.Calls, g.Unknown, g.Tokens = g.Calls+calls, g.Unknown+unknown, g.Tokens.Add(t)
		price, err := d.hub.ModelPrice(ctx, u.Model)
		priced = priced && err == nil && unknown == 0
		usd += price.Cost(hub.Tokens{Input: t.Input, Output: t.Output, CacheRead: t.CacheRead, CacheWrite: t.CacheWrite})
	}
	if g.Calls == 0 {
		return
	}
	a.Gate = &g
	if a.Cost != store.CostUnknown {
		return
	}
	a.InputTokens, a.OutputTokens, a.CacheReadTokens, a.CacheCreationTokens = int(g.Input), int(g.Output), int(g.CacheRead), int(g.CacheWrite)
	if priced {
		a.Cost, a.CostUSD = store.CostGate, usd
	}
}
