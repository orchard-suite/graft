package desk

import (
	"context"
	"fmt"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/orchard-suite/graft/internal/hub"
	"github.com/orchard-suite/graft/internal/store"
)

// Graft counts what a run costs where it can see it (GRF-6007): the gate
// counts each model call's tokens against the session's request, and the
// desk keeps each start, suspend, resume, and end of the request's
// sandbox. The run's catalog record prices the tokens from each model's
// catalog entry and the time from the program's sheet.

var sandboxSeconds, _ = otel.Meter("graft").Float64Counter("graft.sandbox.seconds",
	metric.WithDescription("Seconds agent sandboxes ran, counted as each span ends at a suspend or an end, by program and template."),
	metric.WithUnit("s"))

// ModelCall is one model call the gate passed, and the usage its answer
// carried. Known false is a call whose usage could not be read: it counts
// as a call, and adds no tokens.
type ModelCall struct {
	Model  string
	Tokens store.Tokens
	Known  bool
}

// CountCall keeps a model call the gate passed for a request's session, and
// writes the run's record again, at most every editEvery while the calls
// come; the stage's own save writes the last of them.
func (d *Desk) CountCall(ctx context.Context, request string, c ModelCall) error {
	if err := d.store.CountCall(ctx, request, c.Model, c.Tokens, c.Known); err != nil {
		return err
	}
	now := d.now()
	d.mu.Lock()
	due := now.Sub(d.metered[request]) >= editEvery
	if due {
		d.metered[request] = now
	}
	d.mu.Unlock()
	if !due {
		return nil
	}
	r, err := d.store.Get(ctx, request)
	if err != nil || r.Template == nil {
		// A template's test task, or a request's own session: no run entry.
		return nil
	}
	spend, err := d.store.Spend(ctx, r.ID)
	if err != nil {
		return err
	}
	d.showRun(ctx, r, spend)
	return nil
}

// sandboxEvent keeps one thing that happened to the request's sandbox, at
// at, and writes the run's record again. A box that is no sandbox of its
// own, the one engine beside Graft, keeps no time.
func (d *Desk) sandboxEvent(ctx context.Context, r *store.Request, event string, at time.Time, run string) {
	ctx = context.WithoutCancel(ctx)
	if event == store.SandboxSuspend || event == store.SandboxEnd {
		d.countSandboxSpan(ctx, r, at)
	}
	if err := d.store.AddSandboxEvent(ctx, r.ID, store.SandboxEvent{At: at, Event: event, Run: run}); err != nil {
		d.log.Warn("sandbox event not kept", "request", r.ID, "event", event, "error", err)
		return
	}
	if r.Template == nil {
		return
	}
	if spend, err := d.store.Spend(ctx, r.ID); err == nil {
		d.showRun(ctx, r, spend)
	}
}

// countSandboxSpan adds the span that ends at at to the metric.
func (d *Desk) countSandboxSpan(ctx context.Context, r *store.Request, at time.Time) {
	events, err := d.store.SandboxEvents(ctx, r.ID)
	if err != nil || len(events) == 0 {
		return
	}
	last := events[len(events)-1]
	if last.Event != store.SandboxStart && last.Event != store.SandboxResume {
		return
	}
	template := "none"
	if r.Template != nil {
		template = r.Template.Name
	}
	sandboxSeconds.Add(ctx, at.Sub(last.At).Seconds(), metric.WithAttributes(attribute.String("program", d.prog.Name), attribute.String("template", template)))
}

// meterOf is what Graft counted of a request, priced: the gate's calls and
// tokens at each model's prices on its catalog entry, its sandbox's time
// until now at the program's sheet, and each cost where every part of it
// has a price. A model whose entry is missing, unpriced, or not read leaves
// the model cost unknown; the hub logs which.
func (d *Desk) meterOf(ctx context.Context, r *store.Request, spend store.Spend) (hub.Meter, string, error) {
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
	events, err := d.store.SandboxEvents(ctx, r.ID)
	if err != nil {
		return m, "", err
	}
	if len(events) > 0 {
		until := d.now()
		if store.Ended(r.State) && r.UpdatedAt.Before(until) {
			until = r.UpdatedAt
		}
		ran := store.SandboxTime(events, until)
		seconds := ran.Seconds()
		m.SandboxSeconds = &seconds
		template := ""
		if r.Template != nil {
			template = r.Template.Name
		}
		if usd, ok := d.prog.Prices.SandboxCost(template, ran); ok {
			m.SandboxUSD = &usd
		}
		m.StartedAt = store.FirstStart(events)
		m.PeakMemoryBytes, m.PeakCPUMillicores = d.peaks(ctx, r, events)
	}
	return m, d.hub.RunURL(store.SandboxRunOf(events)), nil
}

// peaks is the most memory and CPU any of a request's sandboxes used, as
// the job starter that ran each measured it. A run not read adds nothing,
// and is logged: the record is a view, and its peaks show the next time.
func (d *Desk) peaks(ctx context.Context, r *store.Request, events []store.SandboxEvent) (memory, cpu int64) {
	read := map[string]bool{}
	for _, e := range events {
		if e.Run == "" || read[e.Run] {
			continue
		}
		read[e.Run] = true
		run, err := d.hub.SandboxRun(ctx, e.Run)
		if err != nil {
			d.log.Debug("sandbox run not read for its peaks", "request", r.ID, "run", e.Run, "error", err)
			continue
		}
		memory, cpu = max(memory, run.PeakMemoryBytes), max(cpu, run.PeakCPUMillicores)
	}
	return memory, cpu
}

// showRun writes a template's run as its catalog entry (ORC-0060,
// GRF-6007). The entry is a view: a hub that refuses it is logged.
func (d *Desk) showRun(ctx context.Context, r *store.Request, spend store.Spend) {
	ctx = context.WithoutCancel(ctx)
	// What this entry shows is the run as it stands now; a write of an
	// older reading that lands later loses to it.
	seen := d.now()
	meter, sandboxRun, err := d.meterOf(ctx, r, spend)
	if err != nil {
		// A record without its counts would show less than it did.
		d.log.Warn("run not shown in the catalog: its counts were not read", "request", r.ID, "error", err)
		return
	}
	run := hub.Run{ID: r.ID, Template: r.Template.Name, Version: r.Template.Version, State: r.State, Person: r.Person, URL: d.requestURL(r),
		RequestedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, Spend: hub.Spend{TotalUSD: spend.TotalUSD, AgentRuns: spend.Runs},
		LogURL: d.logURL(r), SandboxRun: sandboxRun, Meter: meter, Refused: d.refusals(ctx, r), ObservedAt: seen}
	if r.State == store.StateQueued {
		run.Held = r.Held
	}
	if r.Ticket != nil {
		run.Item = r.Ticket.URL
		run.Workspace = d.tracker(r).Workspace()
	}
	if t := d.prog.Template(r.Template.Name); t != nil {
		run.Model = d.modelOf(r, t)
	}
	if j := r.Job; j != nil {
		run.Workspace, run.Install, run.JobPerson, run.RunID, run.Trigger = j.Workspace, j.Install, j.Person, j.Run, j.Trigger
	}
	if store.Ended(r.State) {
		run.EndedAt = r.UpdatedAt
	}
	if w := r.Work; w != nil {
		for _, l := range w.Lines {
			run.Tasks = append(run.Tasks, hub.Task{Text: l.Text, Proven: l.Evidence != nil})
		}
		run.Summary = w.Summary
		if len(w.Review) > 0 {
			var b strings.Builder
			b.WriteString(w.Summary)
			b.WriteString("\n\n### For you to look at\n\n")
			for _, l := range w.Review {
				fmt.Fprintf(&b, "- %s\n", l)
			}
			run.Summary = strings.TrimSpace(b.String())
		}
		if n := len(w.Files); n > 0 {
			run.OutputURL = w.Files[n-1].URL
		}
	}
	if err := d.hub.PutRun(ctx, run); err != nil {
		d.log.Debug("run not shown in the catalog", "request", r.ID, "error", err)
	}
}

// logURL is where a reader of the request opens its log, or empty when
// Graft was not told where people open it.
// refusals are the run's tool calls that Graft or the hub refused, each as
// its tool and the first line of why, so whoever reads the run's entry
// sees why without its log.
func (d *Desk) refusals(ctx context.Context, r *store.Request) []string {
	evidence, err := d.store.Evidence(ctx, r.ID)
	if err != nil {
		d.log.Warn("run's refusals not read", "request", r.ID, "error", err)
		return nil
	}
	var out []string
	for _, e := range evidence {
		tool, ok := strings.CutSuffix(e.Title, ": refused")
		if e.Kind != evidenceToolFailed || !ok {
			continue
		}
		out = append(out, tool+": "+clip(firstLine(e.Body), 300))
	}
	return out
}

func (d *Desk) logURL(r *store.Request) string {
	if d.cfg.PublicURL == "" {
		return ""
	}
	return d.cfg.PublicURL + "/api/requests/" + r.ID + "/log"
}
