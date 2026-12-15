package desk

import (
	"context"
	"errors"
	"fmt"
	"io"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/orchard-suite/graft/internal/hub"
	"github.com/orchard-suite/graft/internal/runtime"
	"github.com/orchard-suite/graft/internal/store"
)

// Every prompt Graft sends an agent runtime is one agent run, and is kept
// with what the runtime said it consumed (GRF-6004): its spend, model,
// tokens, turns, time, and how it ended. A run that failed, timed out, or
// was stopped at its budget is kept too. Graft never estimates a figure
// the runtime did not give.

// The spend counters, sent wherever the platform kit sends the server's
// telemetry. Their labels are fixed sets: the program, the lane, the stage,
// how a run ended, and where its spend came from; never a request or a
// person.
var (
	spendUSD, _ = otel.Meter("graft").Float64Counter("graft.agent.spend",
		metric.WithUnit("USD"),
		metric.WithDescription("US dollars Graft's agent runs spent, as the agent runtime reported, by program, lane, and stage."))
	agentRuns, _ = otel.Meter("graft").Int64Counter("graft.agent.runs",
		metric.WithDescription("Agent runs Graft made, by program, lane, stage, how each ended, and whether the runtime reported its spend."))
)

// agentPart is what one agent prompt serves: its stage and plan round, its
// try within its run, and whether it is the wind-down of a run that reached
// its budget.
type agentPart struct {
	stage    string
	round    int
	try      int
	windDown bool
}

// prompt runs one prompt of an agent and keeps what it consumed. The run
// ends with its session: whatever the agent left running is stopped before
// Graft reads anything it did, so no command of its own changes its clone
// under the gate. The agent is told so in the prompt. A later prompt with
// the same key continues the conversation. The prompt carries what people
// wrote to the request's run that no prompt read yet, and while it works,
// a note a person writes to the run reaches it (VAN-3065).
func (d *Desk) prompt(ctx context.Context, r *store.Request, p agentPart, s runtime.Session, log io.Writer) error {
	s.Prompt += d.toldNow(r) + sessionEnds
	s.Token = d.secret(r)
	s.Env = d.forgeEnv(d.secret(r), d.servedEnv(r))
	rt := d.box(r).RT
	// A run a stopping Graft left going is read on, and its budget is still
	// held from when it started.
	attach := attachTo(r, &s)
	if !attach {
		if err := d.holdBudget(ctx, r.ID, s.Budget); err != nil {
			return fmt.Errorf("the run's budget could not be held at the gate: %w", err)
		}
	}
	// A round that may go on without Graft is kept on the request from its
	// start, so a Graft that dies with it leaves it to the next.
	going := d.mayLetGo(r, s.Key)
	if going && !attach {
		if err := d.keepGoing(ctx, r, s.Key, s.From); err != nil {
			d.log.Warn("the round was not kept as going; a Graft that dies with it starts its stage again", "request", r.ID, "error", err)
			going = false
		}
	}
	sg := &signs{began: d.now().UTC()}
	if s.Timeout > 0 {
		sg.limit, sg.until = s.Timeout, sg.began.Add(s.Timeout)
	}
	lv := d.running(r.ID)
	if lv != nil {
		lv.mu.Lock()
		lv.agent = &liveAgent{rt: rt, key: s.Key, signs: sg}
		lv.mu.Unlock()
	}
	before := d.gateCounted(ctx, r.ID)
	s.Events = true
	out, kept := d.keepEvents(ctx, r, p, s.Key, log, sg)
	read := &countWriter{w: out}
	if going || attach {
		read.mark = func(n int64) {
			if err := d.store.KeepRead(context.WithoutCancel(ctx), r.ID, s.Key, s.From+n); err != nil {
				d.log.Warn("the round's read mark not moved", "request", r.ID, "error", err)
			}
		}
	}
	use, err := rt.Run(ctx, s, read)
	kept()
	if by := sg.stoppedBy(); by != nil {
		err = by
	}
	if graftStopping(ctx) && d.mayLetGo(r, s.Key) {
		// The run goes on in its sandbox; the next Graft reads it on.
		if lv != nil {
			lv.mu.Lock()
			lv.agent = nil
			lv.mu.Unlock()
		}
		d.letGo(ctx, r, s.Key, s.From+read.n)
		return ctx.Err()
	}
	if going || attach {
		d.attached(ctx, r)
	}
	if spent := d.releaseBudget(ctx, r.ID); spent != "" {
		// The gate refused the run's next model call, and so it ended.
		fmt.Fprintf(log, "the gate stopped the run: %s\n", spent)
		err = runtime.ErrBudget
	}
	if lv != nil {
		lv.mu.Lock()
		lv.agent = nil
		lv.mu.Unlock()
	}
	if stopErr := d.endSession(ctx, r, s.Key); stopErr != nil {
		fmt.Fprintf(log, "the agent's session did not end: %v\n", stopErr)
		if err == nil {
			err = fmt.Errorf("the agent's session did not end, so what it left running may still be: %w", stopErr)
		}
	}
	d.spent(ctx, r, p, s, use, err, before, log)
	return err
}

// endSession stops an agent's keyed session and what it left running.
func (d *Desk) endSession(ctx context.Context, r *store.Request, key string) error {
	if key == "" {
		return nil
	}
	return d.box(r).RT.Stop(context.WithoutCancel(ctx), key)
}

// sessionEnds is what every agent is told of how its run ends.
const sessionEnds = `

## When you stop

Your run ends when you stop. Graft then ends your session, and every command still running in it ends with it, before Graft reads anything you did. So never stop while a command you started is still running: wait for it to finish, in the foreground or until it reports back, and read what it says first.
`

// askModel asks a model one question and keeps what it consumed.
func (d *Desk) askModel(ctx context.Context, r *store.Request, p agentPart, s runtime.Session, log io.Writer) (string, error) {
	s.Token = d.secret(r)
	if err := d.holdBudget(ctx, r.ID, s.Budget); err != nil {
		return "", fmt.Errorf("the run's budget could not be held at the gate: %w", err)
	}
	before := d.gateCounted(ctx, r.ID)
	out, use, err := d.box(r).RT.Ask(ctx, s)
	if spent := d.releaseBudget(ctx, r.ID); spent != "" {
		fmt.Fprintf(log, "the gate stopped the run: %s\n", spent)
		err = runtime.ErrBudget
	}
	d.spent(ctx, r, p, s, use, err, before, log)
	return out, err
}

// spent keeps one agent run: in the store, on the open run's tally, in the
// counters, and on the catalog record, which shows the request's spend as
// each run ends. before is what the gate had counted of the request when
// the run started; the difference is the run's own calls.
func (d *Desk) spent(ctx context.Context, r *store.Request, p agentPart, s runtime.Session, use runtime.Usage, runErr error, before []store.ModelUsage, log io.Writer) {
	outcome, why := agentEnd(ctx, d.box(r), runErr)
	ctx = context.WithoutCancel(ctx)
	a := agentRunOf(r.ID, p, s, use, outcome, why)
	d.byGate(ctx, &a, before, d.gateCounted(ctx, r.ID))
	if lv := d.running(r.ID); lv != nil {
		lv.change(func(run *store.Run) {
			a.Run, a.Attempt = run.N, run.Attempt
			if run.Agents == nil {
				run.Agents = &store.Tally{}
			}
			run.Agents.Add(a)
		})
	}
	if err := d.store.AddAgentRun(ctx, &a); err != nil {
		d.log.Error("agent run not kept", "request", r.ID, "stage", a.Stage, "error", err)
	}
	d.log.Info("agent run kept", "request", r.ID, "stage", a.Stage, "round", a.Round, "run", a.Run, "try", a.Try, "wind_down", a.WindDown,
		"model", a.Model, "cost", a.Cost, "usd", a.CostUSD, "turns", a.Turns, "input_tokens", a.InputTokens, "output_tokens", a.OutputTokens,
		"cache_read_tokens", a.CacheReadTokens, "cache_creation_tokens", a.CacheCreationTokens, "ms", a.DurationMs, "outcome", a.Outcome, "why", a.Why)
	fmt.Fprintf(log, "agent run: %s, %s, %d turns, %s, ended %s, spend %s\n", a.Stage, a.Model, a.Turns, took(use.Duration), a.Outcome, spendWords(a))
	if a.Why != "" {
		fmt.Fprintf(log, "why it ended: %s\n", a.Why)
	}
	attrs := []attribute.KeyValue{attribute.String("program", d.prog.Name), attribute.String("lane", r.Lane), attribute.String("stage", a.Stage)}
	spendUSD.Add(ctx, a.CostUSD, metric.WithAttributes(attrs...))
	agentRuns.Add(ctx, 1, metric.WithAttributes(append(attrs, attribute.String("outcome", a.Outcome), attribute.String("cost", a.Cost))...))
	d.show(ctx, r)
}

// agentRunOf is one agent prompt as it is kept, from what the runtime
// reported.
func agentRunOf(request string, p agentPart, s runtime.Session, use runtime.Usage, outcome, why string) store.AgentRun {
	a := store.AgentRun{Request: request, Stage: p.stage, Round: p.round, Try: p.try, WindDown: p.windDown, Session: s.Key,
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

// Stopped is the cause a person's stop cancels one run with.
type Stopped struct{ By, Reason string }

func (s *Stopped) Error() string { return s.By + " stopped the run: " + s.Reason }

// agentEnd is how an agent run ended, and why in words (GRF-6011): a stop
// reads its context's cause, a sandbox that stopped answering is lost,
// and every other error is the engine's own, in its words.
func agentEnd(ctx context.Context, box *Box, err error) (outcome, why string) {
	var by *Stopped
	switch {
	case err == nil:
		return store.AgentDone, ""
	case errors.As(err, &by), errors.As(context.Cause(ctx), &by):
		return store.AgentStoppedByPerson, by.Error()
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

// gateCounted is what the gate has counted of the request's calls so far,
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

// spendWords says what an agent run spent, and where the figure came from,
// for the request's own log.
func spendWords(a store.AgentRun) string {
	switch a.Cost {
	case store.CostUnknown:
		return "not reported"
	case store.CostGate:
		return fmt.Sprintf("$%.4f (counted at the gate; the runtime reported none)", a.CostUSD)
	case store.CostStopped:
		return fmt.Sprintf("$%.4f (from the runtime's stop at its budget)", a.CostUSD)
	}
	return fmt.Sprintf("$%.4f", a.CostUSD)
}
