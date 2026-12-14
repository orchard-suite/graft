package desk

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/orchard-suite/platformkit/v3/orrery"

	"github.com/orchard-suite/graft/internal/config"
	"github.com/orchard-suite/graft/internal/runtime"
	"github.com/orchard-suite/graft/internal/runtime/claude"
	"github.com/orchard-suite/graft/internal/store"
)

// eventLine is one event as the engine writes it among a run's output.
func eventLine(at time.Time, event string) string {
	b, _ := json.Marshal(claude.Event{At: at, Event: json.RawMessage(event)})
	return string(claude.EventMark) + string(b) + "\n"
}

func TestABuildsWholeConversationIsKeptAndTheLogShowsNoneOfIt(t *testing.T) {
	fx := newFixtureOf(t, testProgram)
	fx.findings(feature(), featurePlan("a.txt"))
	r := fx.work(fx.submit("user", "please add a second line to the orders file"))
	fx.hub.decide(r.Run, orrery.RunQueued, "lead@example.com", "")
	fx.d.SweepItems(context.Background())
	if err := fx.d.Poll(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 14, 18, 0, 0, 0, time.UTC)
	fx.rt.print = func(s runtime.Session) string {
		if !strings.HasSuffix(s.Key, "-build") || !s.Events {
			return ""
		}
		return "the builder starts\n" +
			eventLine(at, `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_1","name":"Task","input":{"prompt":"look at the orders file"}}]}}`) +
			eventLine(at.Add(time.Second), `{"type":"assistant","parent_tool_use_id":"toolu_1","message":{"content":[{"type":"text","text":"a subagent's words"}]}}`) +
			eventLine(at.Add(2*time.Second), `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"the file has one line"}]}}`) +
			eventLine(at.Add(3*time.Second), `{"type":"result","subtype":"success","model_usage_since_last_result":{"claude-sonnet-5-5":{"inputTokens":100,"outputTokens":20}}}`) +
			"the builder ends\n"
	}
	fx.rt.build = func(dir, _ string) error { return fx.commitTwo(dir) }
	r = fx.work(r)
	ev, err := fx.st.RunEvents(context.Background(), r.ID, 0, 100, false)
	if err != nil {
		t.Fatal(err)
	}
	var all []string
	for _, e := range ev {
		all = append(all, e.Session+" "+string(e.Event))
	}
	got := strings.Join(all, "\n")
	for _, want := range []string{`"name":"Task"`, "a subagent's words", `"type":"tool_result"`, `"inputTokens":100`} {
		if !strings.Contains(got, want) {
			t.Errorf("the kept conversation lacks %s:\n%s", want, got)
		}
	}
	if len(ev) < 4 || !strings.HasSuffix(ev[0].Session, "-build") || !ev[0].At.Equal(at) {
		t.Errorf("events %+v", ev)
	}
	log, _ := fx.d.Log(context.Background(), r.ID)
	if !strings.Contains(log, "the builder starts\n") || !strings.Contains(log, "the builder ends\n") || strings.ContainsRune(log, claude.EventMark) || strings.Contains(log, "a subagent's words") {
		t.Errorf("the request's log:\n%s", log)
	}
}

// loads is a runtime whose computer used cpu thousandths of a core since
// its last read.
type loads struct {
	runtime.Runtime
	at      time.Time
	used    int64
	cpu     int64
	stopped []string
}

func (l *loads) Load(context.Context) (runtime.Load, error) {
	l.at = l.at.Add(time.Minute)
	l.used += l.cpu * time.Minute.Microseconds() / 1000
	return runtime.Load{At: l.at, CPUMicros: l.used, MemoryBytes: 1 << 30}, nil
}

func (l *loads) Stop(_ context.Context, key string) error {
	l.stopped = append(l.stopped, key)
	return nil
}

// watched is a desk on a clock the test moves, with one run working.
func watched(t *testing.T, waiting string, cpu int64) (*Desk, *time.Time, *live, *loads) {
	t.Helper()
	now := time.Date(2026, 12, 14, 18, 0, 0, 0, time.UTC)
	d := New(config.Config{QuietAfter: 10 * time.Minute, RunCeiling: 4 * time.Hour}, Deps{Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	d.now = func() time.Time { return now }
	rt := &loads{at: now, cpu: cpu}
	sg := &signs{began: now, last: now, waiting: waiting}
	lv := &live{request: "r1"}
	lv.agent = &liveAgent{rt: rt, key: "graft-r1-build", signs: sg}
	d.runs["r1"] = lv
	return d, &now, lv, rt
}

func TestASilentIdleRunIsQuietAndABusyOneIsNot(t *testing.T) {
	for _, tc := range []struct {
		name    string
		waiting string
		cpu     int64
		quiet   bool
	}{
		{"waits on nothing", "", 0, true},
		{"waits on an idle command", "Bash", 10, true},
		{"waits on a busy command", "Bash", 1800, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, now, lv, rt := watched(t, tc.waiting, tc.cpu)
			ctx := context.Background()
			for range 12 {
				*now = now.Add(time.Minute)
				rt.at = now.Add(-time.Minute)
				d.WatchRuns(ctx)
			}
			s, _ := d.RunSigns("r1")
			if got := !s.Quiet.IsZero(); got != tc.quiet {
				t.Fatalf("quiet %v, want %v: %+v", got, tc.quiet, s)
			}
			if s.Memory != 1<<30 || (tc.cpu > 0 && s.CPU != tc.cpu) {
				t.Errorf("computer read as %d millicores and %d bytes", s.CPU, s.Memory)
			}
			steps := fmt.Sprint(lv.run.Steps)
			if tc.quiet != strings.Contains(steps, "The run is quiet") {
				t.Errorf("steps on its item: %s", steps)
			}
			if !tc.quiet {
				return
			}
			// An event wakes it, and the item says so once.
			lv.agent.signs.saw(*now, json.RawMessage(`{"type":"assistant"}`))
			d.WatchRuns(ctx)
			d.WatchRuns(ctx)
			if s, _ := d.RunSigns("r1"); !s.Quiet.IsZero() || strings.Count(fmt.Sprint(lv.run.Steps), "working again") != 1 {
				t.Errorf("after an event: %+v, steps %v", s, lv.run.Steps)
			}
		})
	}
}

func TestAPersonStopsOneRunAndItEndsAsTheirs(t *testing.T) {
	d, _, lv, rt := watched(t, "", 0)
	if err := d.StopRun(context.Background(), "r1", "lead@example.com", "it builds the wrong page"); err != nil {
		t.Fatal(err)
	}
	if len(rt.stopped) != 1 || rt.stopped[0] != "graft-r1-build" {
		t.Errorf("stopped %v", rt.stopped)
	}
	by := lv.agent.signs.stoppedBy()
	outcome, why := agentEnd(context.Background(), &Box{}, by)
	if outcome != store.AgentStoppedByPerson || why != "lead@example.com stopped the run: it builds the wrong page" {
		t.Errorf("ended %s: %s", outcome, why)
	}
	if err := d.StopRun(context.Background(), "r2", "lead@example.com", "no such run"); err != ErrNoRun {
		t.Errorf("a stop of no run: %v", err)
	}
}
