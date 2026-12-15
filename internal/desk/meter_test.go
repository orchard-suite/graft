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

// A run's time is its sandboxes' records, from each ask to its end, and
// its model cost the gate's tokens at each model's catalog price
// (GRF-6007, GRF-1007).
func TestARunsRecordCarriesItsSandboxTimeAndTheGatesTokensPricedFromTheCatalog(t *testing.T) {
	fx, boxes, c := ledgerFixture(t)
	ctx := context.Background()
	r := &store.Run{ID: "r1", Template: &store.TemplateRef{Name: "brief-writer", Version: 2}}
	started := c.now()
	// Two sandboxes, ten minutes each, with a day between them; the gate
	// passes one model call in each.
	for i := range 2 {
		box, err := fx.d.newBox(ctx, build)
		if err != nil {
			t.Fatal(err)
		}
		boxes.usage[box.Run] = Usage{MemoryBytes: 805306368, CPUMillicores: 1750}
		fx.d.KeepRecords(ctx)
		c.wait(10 * time.Minute)
		if err := fx.d.CountCall(ctx, r.ID, ModelCall{Model: "claude-sonnet-5-5", Known: true,
			Tokens: store.Tokens{Input: 1_000_000, Output: 100_000, CacheRead: 500_000, CacheWrite: 200_000}}); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			box.Close(ctx)
			c.wait(24 * time.Hour)
		}
	}
	// With no prices, the record has the time and the tokens, and no cost.
	m, run, err := fx.d.meterOf(ctx, r, store.Spend{})
	if err != nil {
		t.Fatal(err)
	}
	if m.SandboxSeconds == nil || *m.SandboxSeconds != 1200 || m.Calls != 2 || m.Input != 2_000_000 || m.ModelUSD != nil || m.SandboxUSD != nil {
		t.Fatalf("without prices: %+v", m)
	}
	fx.hub.models = map[string]hub.ModelPrice{"claude-sonnet-5-5": sonnet}
	fx.d.prog.Prices = program.Prices{Sandbox: program.SandboxPrice{Hour: price(0.6)}}
	m, _, err = fx.d.meterOf(ctx, r, store.Spend{})
	if err != nil {
		t.Fatal(err)
	}
	if m.Calls != 2 || m.UnknownCalls != 0 || m.Output != 200_000 || m.CacheRead != 1_000_000 || m.CacheWrite != 400_000 {
		t.Fatalf("the gate's counts: %+v", m)
	}
	// Each call: 3 + 1.5 + 0.15 + 0.75 = 5.40; two make 10.80. Twenty minutes at 0.6 an hour is 0.20.
	if m.ModelUSD == nil || math.Abs(*m.ModelUSD-10.80) > 1e-9 || m.SandboxUSD == nil || math.Abs(*m.SandboxUSD-0.20) > 1e-9 {
		t.Fatalf("costs: model %v sandbox %v", m.ModelUSD, m.SandboxUSD)
	}
	if !m.StartedAt.Equal(started) || m.PeakMemoryBytes != 805306368 || m.PeakCPUMillicores != 1750 || run != "https://hub.example.com/actions/runs/sbx-run-2" {
		t.Fatalf("started %v, peaks %d %d, run %s", m.StartedAt, m.PeakMemoryBytes, m.PeakCPUMillicores, run)
	}
}

func TestACallWhoseUsageWasNotReadLeavesTheModelCostUnknown(t *testing.T) {
	fx, _ := workFixture(t, true)
	fx.hub.models = map[string]hub.ModelPrice{"claude-sonnet-5-5": sonnet}
	ctx := context.Background()
	r := &store.Run{ID: "r-meter", Template: &store.TemplateRef{Name: "brief-writer", Version: 2}}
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
	r := &store.Run{ID: "r-unpriced", Template: &store.TemplateRef{Name: "brief-writer", Version: 2}}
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
