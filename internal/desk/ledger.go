package desk

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/orchard-suite/platformkit/v3/orrery"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"

	"github.com/orchard-suite/graft/internal/hub"
	"github.com/orchard-suite/graft/internal/store"
)

// Graft starts its own sandboxes, and the catalog gets the record of each
// (GRF-1007). A sandbox's record is a row in Graft's own store from the
// moment it was asked for. The leading Graft sends each row to the catalog
// as a run it asks and reports into, after the sandbox stands, so a
// catalog that does not answer delays a record and never a start.

// recordsEvery is how many records one pass sends at most.
const recordsEvery = 200

// recordKept is how long a record stays in Graft's store after its sandbox
// ended, sent or not.
const recordKept = 30 * 24 * time.Hour

// askAgainAfter is how long Graft leaves a sandbox action the catalog
// refused it before it asks one again.
const askAgainAfter = 10 * time.Minute

// How the newest ask of a sandbox action went, as its mark keeps it: an
// agent template's setup reads it (GRF-6010).
const (
	recordTaken   int64 = 1
	recordRefused int64 = 2
)

// recordMark names the mark of how the newest ask of a sandbox action went.
func recordMark(action string) string { return "sandbox-record:" + action }

var recordsWaiting, _ = otel.Meter("graft").Int64ObservableGauge("graft.sandbox.records.waiting",
	metric.WithDescription("Records of ended sandboxes the catalog has not taken yet."))

// countRecords reports the records gauge.
func (d *Desk) countRecords(ctx context.Context, o metric.Observer) error {
	n, err := d.store.CountUnsentSandboxRecords(ctx)
	if err != nil {
		return err
	}
	o.ObserveInt64(recordsWaiting, n)
	return nil
}

// recordAs is the catalog action a session's sandbox is a run of, and
// whether it has one: a sandbox on no catalog entry that is no seat's
// computer has nothing in the catalog to be a run on.
func (d *Desk) recordAs(f BoxFor) (string, bool) {
	switch {
	case f.Scratch:
		return d.prog.ScratchSandboxAction(), true
	case f.Template != "" && f.Entity != "":
		return d.prog.AgentSandboxAction(), true
	}
	return "", false
}

// newBox opens a session's box and keeps its record. Nothing here calls
// the catalog.
func (d *Desk) newBox(ctx context.Context, f BoxFor) (*Box, error) {
	asked := d.now().UTC()
	box, err := d.boxes.Open(ctx, f)
	action, ok := d.recordAs(f)
	if !ok {
		return box, err
	}
	rec := store.SandboxRecord{Action: action, Entity: f.Entity, Person: f.For, Request: f.Request, Stage: f.Stage, Asked: asked}
	if err != nil {
		if errors.Is(err, ErrNoScratch) || errors.Is(err, ErrOneImage) {
			// This Graft starts no such sandbox: nothing was asked for.
			return nil, err
		}
		rec.Ended, rec.Failed, rec.Summary = d.now().UTC(), true, clip(firstLine(err.Error()), 500)
		d.keepRecord(ctx, rec)
		return nil, err
	}
	if !box.Timed || box.Run == "" {
		return box, nil
	}
	rec.Sandbox, rec.Ready = box.Run, d.now().UTC()
	d.keepRecord(ctx, rec)
	d.recorded(box)
	return box, nil
}

func (d *Desk) keepRecord(ctx context.Context, rec store.SandboxRecord) {
	if err := d.store.AddSandboxRecord(context.WithoutCancel(ctx), rec); err != nil {
		d.log.Error("sandbox record not kept; the catalog will not show this sandbox", "sandbox", rec.Sandbox, "request", rec.Request, "error", err)
	}
}

// recorded makes shutting the box end its record.
func (d *Desk) recorded(box *Box) {
	shut := box.Close
	var once sync.Once
	box.Close = func(ctx context.Context) {
		shut(ctx)
		once.Do(func() {
			if box.Lost != nil && box.Lost() {
				d.endRecord(ctx, box.Run, true, "the sandbox stopped answering")
				return
			}
			d.endRecord(ctx, box.Run, false, "the session ended")
		})
	}
}

// endRecord ends the open record of a sandbox, where one is open.
func (d *Desk) endRecord(ctx context.Context, sandbox string, failed bool, summary string) {
	if sandbox == "" {
		return
	}
	if _, err := d.store.EndSandboxRecord(context.WithoutCancel(ctx), sandbox, d.now().UTC(), failed, summary); err != nil {
		d.log.Error("sandbox record not ended; the stray pass ends it", "sandbox", sandbox, "error", err)
	}
}

// goneWhy is what a record says of a sandbox its service ended.
const goneWhy = "the sandbox was gone when Graft looked: it reached the end of its life, or its cluster removed it"

// endGone ends each record in open whose sandbox no longer stands. open
// was read before standing was, so a sandbox that started between the two
// reads is in neither.
func (d *Desk) endGone(ctx context.Context, open []store.SandboxRecord, standing []Standing) {
	stands := make(map[string]bool, len(standing))
	for _, s := range standing {
		stands[s.ID] = true
	}
	for _, rec := range open {
		if !stands[rec.Sandbox] {
			d.endRecord(ctx, rec.Sandbox, true, goneWhy)
		}
	}
}

// KeepRecords raises each standing sandbox's record to what it uses now,
// and sends the catalog every record it has not heard the end of. A
// catalog that does not answer leaves them for the next pass.
func (d *Desk) KeepRecords(ctx context.Context) {
	d.raisePeaks(ctx)
	unsent, err := d.store.UnsentSandboxRecords(ctx, recordsEvery)
	if err != nil {
		d.log.Warn("sandbox records not read; sending on the next pass", "error", err)
		return
	}
	for _, rec := range unsent {
		if d.refusedLately(rec.Action) {
			continue
		}
		if err := d.sendRecord(ctx, rec); err != nil {
			if errors.Is(err, hub.ErrMayNotAsk) {
				d.recordAsked(ctx, rec.Action, recordRefused)
				d.log.Warn("the catalog does not take a sandbox's record: its action does not let this Graft ask it with no approval", "action", rec.Action, "error", err)
				continue
			}
			d.log.Warn("sandbox record not sent; sending on the next pass", "sandbox", rec.Sandbox, "error", err)
			return
		}
	}
}

func (d *Desk) raisePeaks(ctx context.Context) {
	m, ok := d.boxes.(Measures)
	if !ok {
		return
	}
	usage, err := m.Usage(ctx)
	if err != nil {
		d.log.Debug("sandbox usage not read", "error", err)
		return
	}
	for id, u := range usage {
		if err := d.store.RaiseSandboxPeaks(ctx, id, u.MemoryBytes, u.CPUMillicores); err != nil {
			d.log.Debug("sandbox peaks not kept", "sandbox", id, "error", err)
		}
	}
}

// refusedLately says the catalog refused Graft the action a short while
// ago, so this pass asks no run of it.
func (d *Desk) refusedLately(action string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	at, ok := d.unasked[action]
	return ok && d.now().Sub(at) < askAgainAfter
}

// recordAsked keeps how the newest ask of a sandbox action went.
func (d *Desk) recordAsked(ctx context.Context, action string, went int64) {
	d.mu.Lock()
	was, known := d.askWent[action]
	d.askWent[action] = went
	if went == recordRefused {
		d.unasked[action] = d.now()
	} else {
		delete(d.unasked, action)
	}
	d.mu.Unlock()
	if known && was == went {
		return
	}
	if err := d.store.SetMark(ctx, recordMark(action), went); err != nil {
		d.log.Warn("how a sandbox action's ask went not kept", "action", action, "error", err)
	}
}

// sendRecord sends the catalog what it has not heard of one record: its
// run, that it runs, and how it ended.
func (d *Desk) sendRecord(ctx context.Context, rec store.SandboxRecord) error {
	if rec.Run == "" {
		run, err := d.hub.AskSandbox(ctx, rec.Action, rec.Entity, rec.Person, map[string]any{"request": rec.Request, "stage": rec.Stage})
		if err != nil {
			return err
		}
		d.recordAsked(ctx, rec.Action, recordTaken)
		rec.Run = run
		if err := d.store.SetSandboxRecordSent(ctx, rec.ID, rec.Run, rec.Told); err != nil {
			return err
		}
	}
	ended := !rec.Ended.IsZero()
	if rec.Told == store.ToldNothing && !ended {
		if err := d.report(ctx, rec, orrery.ActionReport{State: "running", Outputs: recordOutputs(rec)}); err != nil {
			return err
		}
		rec.Told = store.ToldRunning
		return d.store.SetSandboxRecordSent(ctx, rec.ID, rec.Run, rec.Told)
	}
	if !ended {
		return nil
	}
	state := "succeeded"
	if rec.Failed {
		state = "failed"
	}
	if err := d.report(ctx, rec, orrery.ActionReport{State: state, Summary: rec.Summary, Outputs: recordOutputs(rec)}); err != nil {
		return err
	}
	return d.store.SetSandboxRecordSent(ctx, rec.ID, rec.Run, store.ToldEnded)
}

// report reports into a record's run. A run the catalog already closed
// takes no more, and that is no failure: it gave the run up unheard.
func (d *Desk) report(ctx context.Context, rec store.SandboxRecord, report orrery.ActionReport) error {
	err := d.hub.Report(ctx, rec.Run, report)
	if hub.RunClosed(err) {
		d.log.Warn("the catalog closed a sandbox's run before Graft reported its end", "sandbox", rec.Sandbox, "run", rec.Run, "error", err)
		return d.store.SetSandboxRecordSent(ctx, rec.ID, rec.Run, store.ToldEnded)
	}
	return err
}

// recordOutputs are a record's real times and peaks, as its run's outputs:
// the catalog stamps a run when it hears of it, which is after the fact.
func recordOutputs(rec store.SandboxRecord) map[string]any {
	out := map[string]any{"asked_at": rec.Asked.UTC().Format(time.RFC3339)}
	if rec.Sandbox != "" {
		out["sandbox"] = rec.Sandbox
	}
	if !rec.Ready.IsZero() {
		out["ready_at"] = rec.Ready.UTC().Format(time.RFC3339)
		out["ready_seconds"] = int64(rec.Ready.Sub(rec.Asked).Seconds())
	}
	if !rec.Ended.IsZero() {
		out["ended_at"] = rec.Ended.UTC().Format(time.RFC3339)
		if !rec.Ready.IsZero() {
			out["ran_seconds"] = int64(rec.Ended.Sub(rec.Ready).Seconds())
		}
	}
	if rec.PeakMemoryBytes > 0 {
		out["peak_memory_bytes"] = rec.PeakMemoryBytes
	}
	if rec.PeakCPUMillicores > 0 {
		out["peak_cpu_millicores"] = rec.PeakCPUMillicores
	}
	return out
}

// dropOldRecords drops the records of sandboxes that ended long ago.
func (d *Desk) dropOldRecords(ctx context.Context) {
	n, err := d.store.DropSandboxRecords(ctx, d.now().Add(-recordKept))
	if err != nil {
		d.log.Error("old sandbox records not dropped", "error", err)
		return
	}
	if n > 0 {
		d.log.Info("old sandbox records dropped", "records", n)
	}
}

// sandboxUse is what a run's sandboxes used, by their records: the
// highest memory and processor peaks, the time they ran, when the
// first was asked for, and the sandbox run the last one names.
type sandboxUse struct {
	memory, cpu int64
	ran         time.Duration
	first       time.Time
	run         string
}

// recordsOf reads a run's sandbox records into what they used, counting a
// sandbox that has not ended until until.
func (d *Desk) recordsOf(ctx context.Context, request string, until time.Time) sandboxUse {
	var u sandboxUse
	recs, err := d.store.SandboxRecordsOf(ctx, request)
	if err != nil {
		d.log.Debug("sandbox records not read for a run's use", "request", request, "error", err)
		return u
	}
	for _, rec := range recs {
		u.memory, u.cpu = max(u.memory, rec.PeakMemoryBytes), max(u.cpu, rec.PeakCPUMillicores)
		if rec.Run != "" {
			u.run = rec.Run
		}
		end := rec.Ended
		if end.IsZero() {
			end = until
		}
		if end.After(rec.Asked) {
			u.ran += end.Sub(rec.Asked)
		}
		if u.first.IsZero() || rec.Asked.Before(u.first) {
			u.first = rec.Asked
		}
	}
	return u
}
