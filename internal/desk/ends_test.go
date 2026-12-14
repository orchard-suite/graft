package desk

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/orchard-suite/platformkit/v3/orrery"

	"github.com/orchard-suite/graft/internal/hub"
	"github.com/orchard-suite/graft/internal/runtime"
	"github.com/orchard-suite/graft/internal/store"
)

// A build Graft's own stop ends says so: on its agent run's row, in the
// request's log, and on the stage's open run (GRF-6011).
func TestABuildGraftStopsSaysSoOnItsRecordAndLog(t *testing.T) {
	fx := newFixtureOf(t, testProgram)
	fx.hub.members = map[string]bool{"lead@example.com": true}
	fx.findings(feature(), featurePlan("a.txt"))
	r := fx.work(fx.submit("user", "please add a second line to the orders file"))
	fx.hub.decide(r.Run, orrery.RunQueued, "lead@example.com", "")
	fx.d.SweepItems(context.Background())
	if err := fx.d.Poll(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	fx.rt.build = func(string, string) error {
		stop()
		return context.Canceled
	}
	fx.d.Run(ctx, r.ID)

	runs, err := fx.st.AgentRuns(context.Background(), r.ID)
	if err != nil {
		t.Fatal(err)
	}
	last := runs[len(runs)-1]
	if last.Stage != store.SpendBuild || last.Outcome != store.AgentStopped || !strings.Contains(last.Why, "Graft stopped") {
		t.Fatalf("the stopped build's row: %+v", last)
	}
	log, _ := fx.d.Log(context.Background(), r.ID)
	if !strings.Contains(log, "ended stopped") || !strings.Contains(log, "Graft stopped while building") {
		t.Fatalf("the request's log does not say Graft stopped it:\n%s", log)
	}
	open := fx.runsOf(fx.reread(r))
	said := open[len(open)-1].Steps
	if len(said) == 0 || !strings.HasPrefix(said[len(said)-1].Text, "Graft stopped while building") {
		t.Fatalf("the open run does not say Graft stopped it: %+v", said)
	}
}

// A run the runtime reports nothing of takes what the gate counted of its
// own calls, marked as the gate's; one whose model has no price keeps the
// count and stays unknown, never zero (GRF-6011).
func TestARunWithNoReportTakesTheGatesTokensAndDollars(t *testing.T) {
	for _, tc := range []struct {
		name  string
		price bool
		cost  string
		usd   float64
	}{
		// 3 + 1.5 + 0.15 + 0.75 at a million, a hundred thousand, half a
		// million, and two hundred thousand tokens.
		{"priced", true, store.CostGate, 5.40},
		{"unpriced", false, store.CostUnknown, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newFixtureOf(t, testProgram)
			if tc.price {
				fx.hub.models = map[string]hub.ModelPrice{"claude-sonnet-5-5": sonnet}
			}
			fx.findings(feature(), featurePlan("a.txt"))
			finds := fx.rt.investigate
			var id string
			fx.rt.investigate = func(dir, p string) error {
				if err := fx.d.CountCall(context.Background(), id, ModelCall{Model: "claude-sonnet-5-5", Known: true,
					Tokens: store.Tokens{Input: 1_000_000, Output: 100_000, CacheRead: 500_000, CacheWrite: 200_000}}); err != nil {
					t.Fatal(err)
				}
				return finds(dir, p)
			}
			r := fx.submit("user", "please add a second line to the orders file")
			id = r.ID
			fx.work(r)
			runs, err := fx.st.AgentRuns(context.Background(), r.ID)
			if err != nil {
				t.Fatal(err)
			}
			if len(runs) != 2 {
				t.Fatalf("%d agent runs, want the screen and the investigation", len(runs))
			}
			if screen := runs[0]; screen.Gate != nil {
				t.Errorf("the screen took the investigation's calls: %+v", screen.Gate)
			}
			a := runs[1]
			if a.Gate == nil || a.Gate.Calls != 1 || a.Gate.Input != 1_000_000 || a.InputTokens != 1_000_000 || a.CacheCreationTokens != 200_000 {
				t.Fatalf("the gate's count on the run: %+v, gate %+v", a, a.Gate)
			}
			if a.Cost != tc.cost || !near(a.CostUSD, tc.usd) {
				t.Fatalf("cost %s $%v, want %s $%v", a.Cost, a.CostUSD, tc.cost, tc.usd)
			}
		})
	}
}

// Every end that is not done names its reason.
func TestEveryAgentEndNamesItsReason(t *testing.T) {
	live := context.Background()
	graftStop, stopGraft := context.WithCancel(live)
	stopGraft()
	personStop, stopPerson := context.WithCancelCause(live)
	stopPerson(&Stopped{By: "lead@example.com", Reason: "wrong repository"})
	lost := &Box{Lost: func() bool { return true }}
	box := &Box{}
	for _, tc := range []struct {
		name    string
		ctx     context.Context
		box     *Box
		err     error
		outcome string
		why     string
	}{
		{"done", live, box, nil, store.AgentDone, ""},
		{"graft", graftStop, box, context.Canceled, store.AgentStopped, "Graft stopped"},
		{"person", personStop, box, context.Canceled, store.AgentStoppedByPerson, "lead@example.com stopped the run: wrong repository"},
		{"budget", live, box, runtime.ErrBudget, store.AgentCapped, "budget"},
		{"time", live, box, runtime.ErrTimeout, store.AgentTimeout, "time limit"},
		{"lost", live, lost, errors.New("dial tcp: connection refused"), store.AgentLost, "sandbox stopped answering: dial tcp"},
		{"engine", live, box, errors.New("engine: exit status 2\nmore"), store.AgentFailed, "the engine's error: engine: exit status 2"},
	} {
		outcome, why := agentEnd(tc.ctx, tc.box, tc.err)
		if outcome != tc.outcome || !strings.Contains(why, tc.why) || (tc.why == "" && why != "") || strings.Contains(why, "\n") {
			t.Errorf("%s: %s %q, want %s with %q", tc.name, outcome, why, tc.outcome, tc.why)
		}
	}
}
