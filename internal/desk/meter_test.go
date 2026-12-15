package desk

import (
	"context"
	"errors"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/orchard-suite/graft/internal/hub"
	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/store"
)

// timedSuspending is a sandbox service that suspends and whose boxes are
// sandboxes of their own, each a run in the hub, so Graft keeps their time.
type timedSuspending struct{ *suspending }

func (s timedSuspending) Open(ctx context.Context, f BoxFor) (*Box, error) {
	box, err := s.suspending.Open(ctx, f)
	if err == nil {
		box.Timed, box.Run = true, "sbx-1"
	}
	return box, err
}

func (s timedSuspending) Resume(ctx context.Context, f BoxFor, held map[string]string) (*Box, error) {
	box, err := s.suspending.Resume(ctx, f, held)
	if err == nil {
		box.Timed, box.Run = true, "sbx-1"
	}
	return box, err
}

// clock is a time the test moves on.
type clock struct {
	mu sync.Mutex
	at time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *clock) wait(d time.Duration) {
	c.mu.Lock()
	c.at = c.at.Add(d)
	c.mu.Unlock()
}

func price(v float64) *float64 { return &v }

// sonnet is a model's prices as its catalog entry gives them.
var sonnet = hub.ModelPrice{Input: 3, Output: 15, CacheRead: 0.3, CacheWrite: 3.75}

func TestARunsRecordCarriesItsSandboxTimeAndTheGatesTokensPricedFromTheCatalog(t *testing.T) {
	fx, s := suspendFixture(t)
	fx.d.boxes = timedSuspending{s}
	c := &clock{at: time.Now().UTC().Add(-48 * time.Hour)}
	fx.d.now = c.now
	var id string
	round := 0
	fx.rt.work = func(dir, prompt string) error {
		round++
		// Each round the agent works ten minutes and calls the model once,
		// through the gate.
		c.wait(10 * time.Minute)
		if err := fx.d.CountCall(context.Background(), id, ModelCall{Model: "claude-sonnet-5-5", Known: true,
			Tokens: store.Tokens{Input: 1_000_000, Output: 100_000, CacheRead: 500_000, CacheWrite: 200_000}}); err != nil {
			t.Fatal(err)
		}
		write(t, dir, "out/brief.md", "# Acme\n")
		lines := []workLine{{Line: 1, Kind: "file", Ref: "brief.md"}}
		if round == 2 {
			lines = append(lines, workLine{Line: 2, Kind: "yes"})
		}
		writeEvidence(t, dir, workOut{Finished: true, Summary: "Wrote the brief.", Lines: lines})
		return nil
	}
	key, r := fx.hand("lead@example.com")
	id = r.ID
	r = fx.work(r)
	if r.Work.Suspended == nil {
		t.Fatal("the run did not suspend its sandbox")
	}
	// Its sandbox was read at most at 768 MiB and 1.75 cores, and the
	// catalog took its record.
	if err := fx.st.RaiseSandboxPeaks(context.Background(), "sbx-1", 805306368, 1750); err != nil {
		t.Fatal(err)
	}
	fx.d.KeepRecords(context.Background())

	// With no prices, the record has the time and the tokens, and no cost.
	first := fx.hub.runEntries[len(fx.hub.runEntries)-1]
	if len(first.Tasks) != 2 || !first.Tasks[0].Proven || first.Tasks[1].Proven || first.Tasks[0].Text != "A brief is in a file" {
		t.Fatalf("round 1's tasks: %+v", first.Tasks)
	}
	if m := first.Meter; m.SandboxSeconds == nil || *m.SandboxSeconds != 600 || m.Calls != 1 || m.Input != 1_000_000 || m.ModelUSD != nil || m.SandboxUSD != nil {
		t.Fatalf("round 1 without prices: %+v", first.Meter)
	}

	// A day suspended, a second round, an hour waiting again, then accepted.
	c.wait(24 * time.Hour)
	fx.hub.models = map[string]hub.ModelPrice{"claude-sonnet-5-5": sonnet}
	fx.d.prog.Prices = program.Prices{Sandbox: program.SandboxPrice{Hour: price(0.6)}}
	fx.vantage.Say(key, "lead@example.com", "Shorter, please.")
	fx.d.SweepItems(context.Background())
	r = fx.work(fx.reread(r))
	c.wait(time.Hour)
	fx.vantage.Say(key, "lead@example.com", AcceptCommand)
	fx.d.SweepItems(context.Background())
	if r = fx.reread(r); r.State != store.StateAccepted || len(s.resumed) != 1 {
		t.Fatalf("state %s, resumed %v", r.State, s.resumed)
	}

	events, err := fx.st.SandboxEvents(context.Background(), r.ID)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, e := range events {
		kinds = append(kinds, e.Event)
	}
	if want := []string{"start", "suspend", "resume", "suspend", "end"}; len(kinds) != len(want) || kinds[0] != want[0] || kinds[1] != want[1] || kinds[2] != want[2] || kinds[3] != want[3] || kinds[4] != want[4] {
		t.Fatalf("sandbox events %v, want %v", kinds, want)
	}

	last := fx.hub.runEntries[len(fx.hub.runEntries)-1]
	m := last.Meter
	// Two rounds of ten minutes ran; the day and the hour suspended did not.
	if m.SandboxSeconds == nil || *m.SandboxSeconds != 1200 {
		t.Fatalf("sandbox seconds %v, want 1200", m.SandboxSeconds)
	}
	if m.Calls != 2 || m.UnknownCalls != 0 || m.Input != 2_000_000 || m.Output != 200_000 || m.CacheRead != 1_000_000 || m.CacheWrite != 400_000 {
		t.Fatalf("the gate's counts: %+v", m)
	}
	// Each round: 3 + 1.5 + 0.15 + 0.75 = 5.40; two rounds 10.80. Twenty minutes at 0.6 an hour is 0.20.
	if m.ModelUSD == nil || math.Abs(*m.ModelUSD-10.80) > 1e-9 || m.SandboxUSD == nil || math.Abs(*m.SandboxUSD-0.20) > 1e-9 {
		t.Fatalf("costs: model %v sandbox %v", m.ModelUSD, m.SandboxUSD)
	}
	// It started when its first sandbox did, and its record's peaks ride along.
	if !m.StartedAt.Equal(events[0].At) || m.PeakMemoryBytes != 805306368 || m.PeakCPUMillicores != 1750 {
		t.Fatalf("started %v, peaks %d %d", m.StartedAt, m.PeakMemoryBytes, m.PeakCPUMillicores)
	}
	if last.SandboxRun != "https://hub.example.com/actions/runs/sbx-run-1" || last.LogURL == "" || last.Summary != "Wrote the brief." || last.OutputURL == "" {
		t.Fatalf("links and words: %+v", last)
	}
	if len(last.Tasks) != 2 || !last.Tasks[0].Proven || !last.Tasks[1].Proven {
		t.Fatalf("tasks: %+v", last.Tasks)
	}
}

func TestACallWhoseUsageWasNotReadLeavesTheModelCostUnknown(t *testing.T) {
	fx, _ := workFixture(t, true)
	fx.hub.models = map[string]hub.ModelPrice{"claude-sonnet-5-5": sonnet}
	ctx := context.Background()
	r := &store.Request{ID: "r-meter", Template: &store.TemplateRef{Name: "brief-writer", Version: 2}}
	if err := fx.d.CountCall(ctx, r.ID, ModelCall{Model: "claude-sonnet-5-5", Known: true, Tokens: store.Tokens{Input: 100, Output: 10}}); err != nil {
		t.Fatal(err)
	}
	if err := fx.d.CountCall(ctx, r.ID, ModelCall{Model: "claude-sonnet-5-5", Known: false, Tokens: store.Tokens{Input: 999}}); err != nil {
		t.Fatal(err)
	}
	m, _, err := fx.d.meterOf(ctx, r, store.Spend{AgentRuns: []store.AgentRun{{InputTokens: 500, OutputTokens: 50}}})
	if err != nil {
		t.Fatal(err)
	}
	if m.Calls != 2 || m.UnknownCalls != 1 || m.Input != 100 || m.Output != 10 {
		t.Fatalf("the counts: %+v", m)
	}
	if m.ModelUSD != nil {
		t.Fatalf("a call with unknown usage was priced as if it were free: %v", *m.ModelUSD)
	}
	if m.SandboxSeconds != nil {
		t.Fatal("a run no sandbox was counted for shows sandbox time")
	}
	if m.RuntimeTokens != 550 {
		t.Fatalf("runtime tokens %d", m.RuntimeTokens)
	}
}

func TestAModelWithNoCatalogEntryOrAFailedReadLeavesTheModelCostUnknownNeverZero(t *testing.T) {
	fx, _ := workFixture(t, true)
	ctx := context.Background()
	r := &store.Request{ID: "r-unpriced", Template: &store.TemplateRef{Name: "brief-writer", Version: 2}}
	if err := fx.d.CountCall(ctx, r.ID, ModelCall{Model: "claude-sonnet-5-5", Known: true, Tokens: store.Tokens{Input: 1_000_000, Output: 10}}); err != nil {
		t.Fatal(err)
	}
	if err := fx.d.CountCall(ctx, r.ID, ModelCall{Model: "model-elsewhere", Known: true, Tokens: store.Tokens{Input: 1_000_000}}); err != nil {
		t.Fatal(err)
	}
	cost := func() *float64 {
		m, _, err := fx.d.meterOf(ctx, r, store.Spend{})
		if err != nil {
			t.Fatal(err)
		}
		if m.Calls != 2 || m.Input != 2_000_000 {
			t.Fatalf("the counts: %+v", m)
		}
		return m.ModelUSD
	}
	// One model is in the catalog, the other is not: the run's model cost is unknown.
	fx.hub.models = map[string]hub.ModelPrice{"claude-sonnet-5-5": sonnet}
	if usd := cost(); usd != nil {
		t.Fatalf("a model with no catalog entry was priced: %v", *usd)
	}
	// Both are in the catalog, and it cannot be read.
	fx.hub.models["model-elsewhere"] = sonnet
	fx.hub.modelErr = errors.New("hub: 503")
	if usd := cost(); usd != nil {
		t.Fatalf("a failed read was priced: %v", *usd)
	}
	// Read, both are priced from their entries.
	fx.hub.modelErr = nil
	if usd := cost(); usd == nil || math.Abs(*usd-(3+0.00015+3)) > 1e-9 {
		t.Fatalf("priced from the catalog: %v", usd)
	}
}
