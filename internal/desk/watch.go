package desk

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"

	"github.com/orchard-suite/graft/internal/runtime"
	"github.com/orchard-suite/graft/internal/store"
)

// A run that works is watched (GRF-6011 points 4 and 5). Each minute the
// leader reads the computer of every agent run working: the CPU it used
// since the last read, and the memory it holds. A run with no event past
// the quiet limit is quiet when it waits on no tool, or waits on one while
// its computer does almost nothing; Graft says so on its item and counts
// it. A run whose agent waits on a busy command is busy, not quiet. A
// person who may read the request stops one run, or gives it more time up
// to the ceiling.

// runWatchEvery is how often the leader reads the runs that work.
const runWatchEvery = time.Minute

// quietCPU is the most CPU, in thousandths of a core, a quiet run's
// computer uses: a command that waits on nothing.
const quietCPU = 50

// ErrNoRun is a stop or more time asked of a request no agent run works now.
var ErrNoRun = errors.New("no agent run works on this request now")

// ErrPastCeiling is more time than a run may have in all.
var ErrPastCeiling = errors.New("that is more time than one run may have")

// The runs gauges, with no run or person in any label.
var (
	meter          = otel.Meter("graft")
	runsWorking, _ = meter.Int64ObservableGauge("graft.runs.working",
		metric.WithDescription("Agent runs working now on this copy of Graft."))
	runsQuiet, _ = meter.Int64ObservableGauge("graft.runs.quiet",
		metric.WithDescription("Agent runs working now that are quiet: no event past the quiet limit, and almost no CPU."))
	runsQuietened, _ = meter.Int64Counter("graft.runs.quietened",
		metric.WithDescription("Times an agent run was found quiet."))
)

// load is a run's computer's last read, for the CPU used between reads.
type load struct {
	at  time.Time
	cpu int64
}

// agentsWorking are the agent runs working now: their request and their signs.
func (d *Desk) agentsWorking() map[string]*liveAgent {
	d.mu.Lock()
	lives := make(map[string]*live, len(d.runs))
	for id, lv := range d.runs {
		lives[id] = lv
	}
	d.mu.Unlock()
	out := map[string]*liveAgent{}
	for id, lv := range lives {
		lv.mu.Lock()
		if a := lv.agent; a != nil && a.signs != nil {
			out[id] = a
		}
		lv.mu.Unlock()
	}
	return out
}

// countRuns reports the runs gauges.
func (d *Desk) countRuns(_ context.Context, o metric.Observer) error {
	working, quiet := int64(0), int64(0)
	for _, a := range d.agentsWorking() {
		working++
		if !a.signs.now().Quiet.IsZero() {
			quiet++
		}
	}
	o.ObserveInt64(runsWorking, working)
	o.ObserveInt64(runsQuiet, quiet)
	return nil
}

// WatchRuns reads every run that works, once.
func (d *Desk) WatchRuns(ctx context.Context) {
	for id, a := range d.agentsWorking() {
		d.watchRun(ctx, id, a)
	}
}

func (d *Desk) watchRun(ctx context.Context, id string, a *liveAgent) {
	sg := a.signs
	now := d.now()
	cpu, known := int64(0), false
	if l, ok := a.rt.(runtime.Loads); ok {
		got, err := l.Load(ctx)
		if err == nil {
			sg.mu.Lock()
			if !sg.load.at.IsZero() && got.At.After(sg.load.at) {
				cpu = (got.CPUMicros - sg.load.cpu) * 1000 / got.At.Sub(sg.load.at).Microseconds()
				sg.cpu, known = cpu, true
			}
			sg.load = load{at: got.At, cpu: got.CPUMicros}
			sg.memory = got.MemoryBytes
			sg.mu.Unlock()
		} else {
			d.log.Debug("a run's computer not read", "request", id, "error", err)
		}
	}
	s := sg.now()
	last := s.Last
	if last.IsZero() {
		last = s.Began
	}
	silent := now.Sub(last)
	quiet := silent >= d.cfg.QuietAfter && (s.Waiting == "" || (known && cpu < quietCPU))
	lv := d.running(id)
	switch {
	case quiet && s.Quiet.IsZero():
		sg.mu.Lock()
		sg.quiet = now
		sg.mu.Unlock()
		runsQuietened.Add(ctx, 1)
		text := fmt.Sprintf("The run is quiet: no event for %s, and its computer does almost nothing.", minutes(silent))
		if s.Waiting != "" {
			text = fmt.Sprintf("The run is quiet: it has waited %s on %s, and its computer does almost nothing.", minutes(silent), s.Waiting)
		}
		d.log.Warn("agent run quiet", "request", id, "silent", silent.Round(time.Second), "waiting", s.Waiting, "cpu_millicores", cpu)
		if lv != nil {
			lv.add(store.Step{At: now, By: store.ByGraft, Kind: store.StepStuck, Text: text})
		}
	case !quiet && !s.Quiet.IsZero():
		sg.mu.Lock()
		sg.quiet = time.Time{}
		sg.mu.Unlock()
		d.log.Info("agent run working again", "request", id)
		if lv != nil {
			lv.add(store.Step{At: now, By: store.ByGraft, Kind: store.StepDid, Text: "The run is working again."})
		}
	}
}

func minutes(d time.Duration) string {
	m := int(d.Round(time.Minute) / time.Minute)
	if m == 1 {
		return "1 minute"
	}
	return fmt.Sprintf("%d minutes", m)
}

// StopRun stops the agent run working the request now, for a reason. The
// run ends as stopped by its person, and its stage waits to be tried again.
func (d *Desk) StopRun(ctx context.Context, id, by, reason string) error {
	a := d.agentsWorking()[id]
	if a == nil {
		return ErrNoRun
	}
	if reason = strings.TrimSpace(reason); reason == "" {
		reason = "no reason given"
	}
	stop := &Stopped{By: by, Reason: clip(reason, 300)}
	a.signs.mu.Lock()
	a.signs.stopped = stop
	a.signs.mu.Unlock()
	d.log.Warn("agent run stopped by a person", "request", id, "reason", stop.Reason)
	if lv := d.running(id); lv != nil {
		lv.add(store.Step{At: d.now(), By: by, Kind: store.StepStuck, Text: sentence(stop.Error()) + "."})
	}
	return a.rt.Stop(context.WithoutCancel(ctx), a.key)
}

// ExtendRun gives the agent run working the request now more time, up to
// the ceiling in all, and answers its new end.
func (d *Desk) ExtendRun(ctx context.Context, id, by string, more time.Duration) (time.Time, error) {
	a := d.agentsWorking()[id]
	if a == nil || a.key == "" {
		return time.Time{}, ErrNoRun
	}
	x, ok := a.rt.(runtime.Extends)
	if !ok {
		return time.Time{}, fmt.Errorf("this run's runtime cannot give it more time")
	}
	s := a.signs.now()
	if s.Until.IsZero() {
		return time.Time{}, fmt.Errorf("this run has no time limit to move")
	}
	if more <= 0 || s.Until.Add(more).Sub(s.Began) > d.cfg.RunCeiling {
		return time.Time{}, fmt.Errorf("%w: at most %s in all, and it has %s", ErrPastCeiling, d.cfg.RunCeiling, s.Until.Sub(s.Began).Round(time.Minute))
	}
	until, err := x.Extend(ctx, a.key, more)
	if err != nil {
		return time.Time{}, err
	}
	a.signs.mu.Lock()
	a.signs.until = until
	a.signs.mu.Unlock()
	d.log.Info("agent run given more time", "request", id, "more", more, "until", until)
	if lv := d.running(id); lv != nil {
		lv.add(store.Step{At: d.now(), By: by, Kind: store.StepDid, Text: fmt.Sprintf("%s gave the run %s more.", by, minutes(more))})
	}
	return until, nil
}
