package desk

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/orchard-suite/platformkit/v3/orrery"

	"github.com/orchard-suite/graft/internal/store"
)

// retriesProgram gives the user lane's agents one attempt on their own and
// two more they may ask for, each waiting two days for an answer.
var retriesProgram = strings.Replace(testProgram, "- id: user\n  outside: true\n  fallback: true\n", "- id: user\n  outside: true\n  fallback: true\n  retries: { unasked: 1, asked: 2, waits: 2d }\n", 1)

// selfProgram lets the user lane's requester decide their own plan.
var selfProgram = strings.Replace(testProgram, "- id: user\n  outside: true\n  fallback: true\n", "- id: user\n  outside: true\n  fallback: true\n  self_approve: true\n", 1)

// failingInvestigator fails every investigation, saying what it would do
// differently next time, and counts its attempts.
func (fx *fixture) failingInvestigator(next string) *int {
	n := 0
	fx.rt.investigate = func(dir, _ string) error {
		n++
		p := filepath.Join(filepath.Dir(dir), ReportDir, ProgressFile)
		raw, _ := json.Marshal(Entry{Kind: store.StepNext, Text: next})
		f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		_, _ = f.Write(append(raw, '\n'))
		f.Close()
		return errors.New("the engine went away")
	}
	return &n
}

// later moves the desk's clock on.
func (fx *fixture) later(d time.Duration) {
	at := time.Now().Add(d)
	fx.d.now = func() time.Time { return at }
}

func TestAPersonRetriesTheirOwnStalledRequestInALaneWithNoRetries(t *testing.T) {
	fx := newFixtureOf(t, testProgram)
	fx.rt.investigate = func(string, string) error { return errors.New("the engine went away") }
	r := fx.work(fx.submit("user", "please add a second line to the orders file"))
	if r.State != store.StateStalled {
		t.Fatalf("state %s", r.State)
	}
	if may, err := fx.d.MayRetry(context.Background(), r, "A@example.com"); err != nil || !may {
		t.Errorf("the page does not offer the person who asked a retry: %v %v", may, err)
	}
	// From the ticket, though the approvers do not let them in.
	fx.findings(feature(), featurePlan("a.txt"))
	fx.say(r, "a", "/graft retry")
	r = fx.work(fx.listen(r))
	if r.State != store.StateAwaitingPlan || r.Stall != nil {
		t.Fatalf("a retry by the person who asked: state %s stall %+v", r.State, r.Stall)
	}
}

func TestASelfApproveLaneLetsTheRequesterDecideTheirOwnPlanAndALaneWithoutRefusesIt(t *testing.T) {
	for _, c := range []struct {
		name, program string
		builds        bool
	}{
		{"self_approve", selfProgram, true},
		{"without", testProgram, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx, r := waitingFeatureOf(t, c.program)
			// The hub lets the requester decide only where the approvers let them in.
			fx.hub.members["a@example.com"] = true
			if got := fx.hub.asks[0].RequesterDecides; got != c.builds {
				t.Errorf("the plan's run says the requester decides: %v", got)
			}
			fx.commits(map[string]string{"a.txt": "one\ntwo\n", "tests/two.sh": "grep -q two a.txt\n"})
			fx.hub.decide(r.Run, orrery.RunQueued, "A@Example.com", "")
			r = fx.poll(r)
			if built := r.State != store.StateAwaitingPlan; built != c.builds {
				t.Fatalf("after the requester approved: state %s", r.State)
			}
			if c.builds && (r.Decision != store.DecisionApproved || r.DecidedBy != "A@Example.com") {
				t.Errorf("decision kept: %q %q", r.Decision, r.DecidedBy)
			}
		})
	}
}

func TestAnAgentStartsItsUnaskedAttemptsThenAsksAndStopsAskingAfterAsked(t *testing.T) {
	fx := newFixtureOf(t, retriesProgram)
	tries := fx.failingInvestigator("Read the orders file before the engine starts")
	r := fx.work(fx.submit("user", "please add a second line to the orders file"))
	// The first stall: the agent tries again on its own, once.
	if r.State != store.StateInvestigating || r.AgentRetries.Unasked != 1 || len(fx.hub.retries) != 0 {
		t.Fatalf("after the first stall: state %s retries %+v asks %d", r.State, r.AgentRetries, len(fx.hub.retries))
	}
	r = fx.work(r)
	// The second: it asks, with what it will do differently.
	if r.State != store.StateStalled || *tries != 2 || len(fx.hub.retries) != 1 || r.Stall.Ask == nil || r.Stall.Ask.Run != "retry1" {
		t.Fatalf("after the second stall: state %s tries %d asks %d stall %+v", r.State, *tries, len(fx.hub.retries), r.Stall)
	}
	ask := fx.hub.retries[0]
	if ask.Person != "a@example.com" || len(ask.Approvers) != 1 || ask.Approvers[0].Values[0] != "platform" || !strings.Contains(ask.Inputs["brief"].(string), "Read the orders file before the engine starts") {
		t.Errorf("the retry run: %+v", ask)
	}
	if said := fx.lastComment(); !strings.Contains(said, "asks to try again") || !strings.Contains(said, "https://hub.example.com/actions/runs/retry1") {
		t.Errorf("the ticket: %s", said)
	}
	// An approver approves it in the hub: the stage runs again.
	fx.hub.decide("retry1", orrery.RunQueued, "lead@example.com", "")
	r = fx.poll(r)
	if *tries != 3 || len(fx.hub.retries) != 2 || r.State != store.StateStalled || fx.hub.runs["retry1"].State != orrery.RunSucceeded {
		t.Fatalf("after the first ask was approved: tries %d asks %d state %s retry1 %s", *tries, len(fx.hub.retries), r.State, fx.hub.runs["retry1"].State)
	}
	fx.hub.decide("retry2", orrery.RunQueued, "lead@example.com", "")
	r = fx.poll(r)
	// Two asks were all it had: the request waits for a person, as before.
	if *tries != 4 || len(fx.hub.retries) != 2 || r.State != store.StateStalled || r.Stall.Ask != nil || r.AgentRetries.Asked != 2 {
		t.Fatalf("past asked: tries %d asks %d state %s stall %+v", *tries, len(fx.hub.retries), r.State, r.Stall)
	}
	if said := fx.lastComment(); !strings.Contains(said, "`/graft retry`") {
		t.Errorf("the ticket does not say how a person retries: %s", said)
	}
}

func TestADeclinedRetryRunEndsTheRequestDeclined(t *testing.T) {
	fx := newFixtureOf(t, strings.Replace(retriesProgram, "unasked: 1", "unasked: 0", 1))
	fx.failingInvestigator("Try the other engine")
	r := fx.work(fx.submit("user", "please add a second line to the orders file"))
	if r.State != store.StateStalled || r.Stall.Ask == nil {
		t.Fatalf("state %s stall %+v", r.State, r.Stall)
	}
	fx.hub.decide(r.Stall.Ask.Run, orrery.RunDeclined, "lead@example.com", "Not worth it.")
	r = fx.poll(r)
	if r.State != store.StateDeclined || !strings.Contains(r.Answer, "Not worth it.") {
		t.Fatalf("state %s answer %q", r.State, r.Answer)
	}
}

func TestALaneWithNoRetriesGivesTheAgentNone(t *testing.T) {
	fx := newFixtureOf(t, testProgram)
	tries := fx.failingInvestigator("Try the other engine")
	r := fx.work(fx.submit("user", "please add a second line to the orders file"))
	if r.State != store.StateStalled || *tries != 1 || len(fx.hub.retries) != 0 || r.AgentRetries != (store.AgentRetries{}) {
		t.Fatalf("state %s tries %d asks %d retries %+v", r.State, *tries, len(fx.hub.retries), r.AgentRetries)
	}
}

func TestARetryRunNobodyAnswersEndsTheRequestAfterItsWait(t *testing.T) {
	fx := newFixtureOf(t, strings.Replace(retriesProgram, "unasked: 1", "unasked: 0", 1))
	fx.failingInvestigator("Try the other engine")
	r := fx.work(fx.submit("user", "please add a second line to the orders file"))
	run := r.Stall.Ask.Run
	fx.later(47 * time.Hour)
	if r = fx.poll(r); r.State != store.StateStalled {
		t.Fatalf("before its wait: %s", r.State)
	}
	fx.later(49 * time.Hour)
	r = fx.poll(r)
	if r.State != store.StateDeclined || !r.Stall.Expired || fx.hub.runs[run].State != orrery.RunCancelled {
		t.Fatalf("after its wait: state %s stall %+v run %s", r.State, r.Stall, fx.hub.runs[run].State)
	}
	if said := fx.lastComment(); !strings.Contains(said, "Nobody answered") || !strings.Contains(said, "`/graft retry`") {
		t.Errorf("the ticket: %s", said)
	}
	// A person may still retry it.
	fx.findings(feature(), featurePlan("a.txt"))
	fx.say(r, "a", "/graft retry")
	if r = fx.work(fx.listen(r)); r.State != store.StateAwaitingPlan {
		t.Errorf("a retry after it ended: %s", r.State)
	}
}

func TestAStallNobodyAnswersEndsAfterSevenDaysWhereTheLaneNamesNoWait(t *testing.T) {
	fx := newFixtureOf(t, testProgram)
	fx.rt.investigate = func(string, string) error { return errors.New("the engine went away") }
	r := fx.work(fx.submit("user", "please add a second line to the orders file"))
	fx.later(6 * 24 * time.Hour)
	if r = fx.poll(r); r.State != store.StateStalled {
		t.Fatalf("after six days: %s", r.State)
	}
	fx.later(7*24*time.Hour + time.Minute)
	if r = fx.poll(r); r.State != store.StateDeclined || !r.Stall.Expired {
		t.Fatalf("after seven days: %s %+v", r.State, r.Stall)
	}
}

func TestTheRequesterWithdrawsAWaitingRequestAndItsHubRunIsWithdrawn(t *testing.T) {
	fx, r := waitingFeature(t)
	if _, err := fx.d.Withdraw(context.Background(), r.ID, "lead@example.com", "the page"); !errors.Is(err, ErrMayNotWithdraw) {
		t.Errorf("an approver withdraws someone else's request: %v", err)
	}
	fx.say(r, "a", "/graft withdraw")
	r = fx.listen(r)
	if r.State != store.StateDeclined || len(fx.hub.withdrawn) != 1 || fx.hub.withdrawn[0] != "run1" {
		t.Fatalf("state %s withdrawn %v", r.State, fx.hub.withdrawn)
	}
	if said := fx.lastComment(); !strings.Contains(said, "withdrew this request") {
		t.Errorf("the ticket: %s", said)
	}
	if _, err := fx.d.Withdraw(context.Background(), r.ID, "a@example.com", "the page"); !errors.Is(err, ErrNothingToWithdraw) {
		t.Errorf("a second withdraw: %v", err)
	}
}

func TestTheRequesterWithdrawsAStallWithItsRetryRun(t *testing.T) {
	fx := newFixtureOf(t, strings.Replace(retriesProgram, "unasked: 1", "unasked: 0", 1))
	fx.failingInvestigator("Try the other engine")
	r := fx.work(fx.submit("user", "please add a second line to the orders file"))
	run := r.Stall.Ask.Run
	got, err := fx.d.Withdraw(context.Background(), r.ID, "A@example.com", "the page")
	if err != nil {
		t.Fatal(err)
	}
	if got.State != store.StateDeclined || fx.hub.runs[run].State != orrery.RunCancelled {
		t.Fatalf("state %s run %s", got.State, fx.hub.runs[run].State)
	}
}

// A person's retry and withdraw are written on the item, read by the
// items' sweep alone, and act as the page's buttons do: on a stall, on a
// request that ended because nobody answered its stall, and on a plan
// that waits (GRF-5007, GRF-2008).
func TestAPersonsRetryAndWithdrawOnTheItemActAsOnThePage(t *testing.T) {
	fx := newFixtureOf(t, testProgram)
	ctx := context.Background()
	fx.rt.investigate = func(string, string) error { return errors.New("the engine went away") }
	r := fx.work(fx.submit("user", "please add a second line to the orders file"))
	it := fx.item(r)
	if r.State != store.StateStalled || it.State != "waiting" || it.Claimed || !strings.Contains(last(it.Asked), "Retry, refine, or withdraw its run here, or note `/graft retry` to try again") {
		t.Fatalf("a stall asks on its item: state %s, item %s claimed %v asked %q", r.State, it.State, it.Claimed, it.Asked)
	}
	// Nobody answers; the request ends, and may still be tried again.
	fx.later(7*24*time.Hour + time.Minute)
	if r = fx.poll(r); r.State != store.StateDeclined || !r.Stall.Expired {
		t.Fatalf("after seven days: %s %+v", r.State, r.Stall)
	}
	fx.findings(feature(), featurePlan("a.txt"))
	fx.say(r, "a", "/graft retry")
	fx.d.SweepItems(ctx)
	if r = fx.work(r); r.State != store.StateAwaitingPlan || r.Stall != nil {
		t.Fatalf("a retry on the item of a request that ended: state %s stall %+v", r.State, r.Stall)
	}
	if it = fx.item(r); it.State != "waiting" || !strings.Contains(last(it.Asked), "Round 1 of the plan waits for its decision") {
		t.Errorf("the item: %s, asked %q", it.State, it.Asked)
	}
	// Someone else's withdraw changes nothing; the person who asked ends it.
	fx.say(r, "stranger", "/graft withdraw")
	fx.d.SweepItems(ctx)
	if r = fx.reread(r); r.State != store.StateAwaitingPlan {
		t.Fatalf("a stranger withdrew someone else's request: %s", r.State)
	}
	fx.say(r, "a", "/graft withdraw")
	fx.d.SweepItems(ctx)
	if r = fx.reread(r); r.State != store.StateDeclined || len(fx.hub.withdrawn) != 1 {
		t.Fatalf("a withdraw on the item: state %s withdrawn %v", r.State, fx.hub.withdrawn)
	}
	if it = fx.item(r); it.State != "dropped" || it.Claimed {
		t.Errorf("a withdrawn request's item: %s claimed %v", it.State, it.Claimed)
	}
	// Each was read once: the sweep's mark moved past them.
	if mark, err := fx.st.Mark(ctx, itemsMark); err != nil || mark == 0 {
		t.Errorf("the items' mark: %d %v", mark, err)
	}
}
