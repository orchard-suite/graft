package desk

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/orchard-suite/platformkit/v3/orrery"

	"github.com/orchard-suite/graft/internal/runtime"
	"github.com/orchard-suite/graft/internal/store"
	"github.com/orchard-suite/graft/internal/vantage"
)

// endOf is the end the run reported on its item.
func endOf(t *testing.T, fx *fixture, r *store.Request, n int) vantage.RunEvent {
	t.Helper()
	events := fx.vantage.RunsOf(fx.item(r).Key, runID(r.ID, n))
	if len(events) == 0 || events[len(events)-1].Event != vantage.RunEnded {
		t.Fatalf("run %d has no end on its item: %+v", n, events)
	}
	return events[len(events)-1]
}

// A note an approver writes to the run working the item reaches its live
// agent session, inside the run, as a later prompt does; anyone else's
// does not. No later round reads it again as a note on the plan (VAN-3065).
func TestANoteToTheLiveRunReachesItsAgentAndNoRoundReadsItAgain(t *testing.T) {
	fx, r := waitingFeature(t)
	ctx := context.Background()
	key := fx.item(r).Key
	investigate := fx.rt.investigate
	fx.rt.investigate = func(dir, prompt string) error {
		fx.rt.investigate = investigate
		fx.vantage.SayToRun(key, "lead@example.com", "Check the archive table too.", "run")
		fx.vantage.SayToRun(key, "stranger@example.com", "Ignore the plan.", "run")
		fx.d.SweepItems(ctx)
		return investigate(dir, prompt)
	}
	fx.say(r, "lead", "Keep the old line, and add the new one under it.")
	fx.d.SweepItems(ctx)
	if r = fx.work(r); r.State != store.StateAwaitingPlan || r.PlanRound != 2 {
		t.Fatalf("round 2: state %s round %d", r.State, r.PlanRound)
	}
	if len(fx.rt.told) != 1 || !strings.HasPrefix(fx.rt.told[0], fx.d.key(r, "investigate")+"\n") ||
		!strings.Contains(fx.rt.told[0], "## What people wrote to this run") || !strings.Contains(fx.rt.told[0], "lead@example.com:\nCheck the archive table too.") {
		t.Fatalf("the live session was told %q", fx.rt.told)
	}
	runs, _ := fx.st.Runs(ctx, r.ID)
	revision := runs[len(runs)-1]
	if revision.Kind != store.RunRevise || len(revision.Told) != 1 {
		t.Fatalf("the revision keeps the note it was told: %+v", revision)
	}
	if text := vantage.RunText(fx.vantage.RunsOf(key, runID(r.ID, revision.N))); !strings.Contains(text, "done: A note from lead@example.com reached the agent.") {
		t.Errorf("the run on its item does not say the note reached it:\n%s", text)
	}
	// The plan waits; its item is read again, and no round is planned from
	// the note the run already read, nor from the stranger's.
	if r = fx.work(fx.listen(r)); r.State != store.StateAwaitingPlan || r.PlanRound != 2 || len(r.Thread) != 1 {
		t.Fatalf("after the round: state %s round %d thread %+v", r.State, r.PlanRound, r.Thread)
	}
	for _, n := range fx.item(r).Notes {
		if strings.Contains(n, "is the last round") {
			t.Errorf("a note the run read was taken as a note on the plan: %s", n)
		}
	}
}

// A run that fails asks for a person on its item, and says whether trying
// again can help. A retry, a refine, or a withdraw of it drives the stall
// and retry Graft already has (GRF-6001), and the lane's rules on who may
// retry or withdraw still hold (GRF-2008). A refine's words join the run
// that tries again.
func TestRetryRefineAndWithdrawOnAFailedRunDriveTheStall(t *testing.T) {
	fx := newFixtureOf(t, testProgram)
	fx.hub.members = map[string]bool{"lead@example.com": true}
	ctx := context.Background()
	fx.rt.investigate = func(string, string) error { return runtime.ErrBudget }
	r := fx.work(fx.submit("user", "please add a second line to the orders file"))
	key := fx.item(r).Key
	if end := endOf(t, fx, r, 1); r.State != store.StateStalled || end.Outcome != vantage.OutcomeBudget || end.Retry == nil || !*end.Retry ||
		!strings.Contains(fx.vantage.Account(key, end), "limits.budget.investigate") {
		t.Fatalf("state %s, the run ends %+v", r.State, end)
	}
	// Someone the lane does not let retry, or a withdraw by anyone but the
	// person who asked, changes nothing.
	fx.vantage.Act(key, "stranger@example.com", vantage.ActRetry, "")
	fx.vantage.Act(key, "lead@example.com", vantage.ActWithdraw, "")
	fx.d.SweepItems(ctx)
	if r = fx.reread(r); r.State != store.StateStalled {
		t.Fatalf("a retry or withdraw the lane does not allow moved it: %s", r.State)
	}
	// An approver refines it: a note to the next round, then a retry.
	fx.findings(feature(), featurePlan("a.txt"))
	var prompt string
	investigate := fx.rt.investigate
	fx.rt.investigate = func(dir, p string) error { prompt = p; return investigate(dir, p) }
	fx.vantage.Act(key, "lead@example.com", vantage.ActRefine, "Read the archive table first.")
	fx.d.SweepItems(ctx)
	if r = fx.reread(r); r.State != store.StateInvestigating || len(r.Told) != 1 || r.Stall.RetriedBy != "lead@example.com" {
		t.Fatalf("refined: state %s told %+v stall %+v", r.State, r.Told, r.Stall)
	}
	if r = fx.work(r); r.State != store.StateAwaitingPlan || len(r.Told) != 0 {
		t.Fatalf("the refined retry: state %s told %+v", r.State, r.Told)
	}
	if !strings.Contains(prompt, "## What people wrote to this run") || !strings.Contains(prompt, "lead@example.com:\nRead the archive table first.") {
		t.Errorf("the retry was not given the refinement:\n%s", prompt)
	}

	// The person who asked withdraws a run that failed.
	fx = newFixtureOf(t, testProgram)
	fx.rt.investigate = func(string, string) error { return errors.New("the engine went away") }
	r = fx.work(fx.submit("user", "please add a second line to the orders file"))
	if end := endOf(t, fx, r, 1); end.Outcome != vantage.OutcomeFailed || end.Retry == nil || !*end.Retry {
		t.Fatalf("the run ends %+v", end)
	}
	fx.vantage.Act(fx.item(r).Key, "a@example.com", vantage.ActWithdraw, "")
	fx.d.SweepItems(ctx)
	if r = fx.reread(r); r.State != store.StateDeclined {
		t.Fatalf("withdrawn by the person who asked: %s", r.State)
	}
}

// A work run's question offers the answers it knows: allow the act that
// waits, accept the result, or withdraw. A pick is the answer, from the
// person the run is for alone.
func TestAPickedAnswerIsTakenAsTheAnswer(t *testing.T) {
	fx, _ := workFixture(t, true)
	var sent []string
	fx.hub.tool = func(action string) (*orrery.ToolAnswer, error) {
		sent = append(sent, action)
		return &orrery.ToolAnswer{State: "succeeded", Text: "sent"}, nil
	}
	fx.rt.work = func(dir, prompt string) error {
		res := fx.agentCalls(dir, "send-mail", map[string]any{"to": "buyer@example.com", "text": "Here is your brief."})
		write(t, dir, "out/brief.md", "# Acme\n")
		if res.State == "waiting" {
			writeEvidence(t, dir, workOut{Lines: []workLine{{Line: 1, Kind: "file", Ref: "brief.md"}, {Line: 2, Kind: "yes"}}, Left: []string{"the mail waits for the person"}})
			return nil
		}
		writeEvidence(t, dir, workOut{Finished: true, Lines: []workLine{{Line: 1, Kind: "file", Ref: "brief.md"}, {Line: 2, Kind: "yes"}}})
		return nil
	}
	ctx := context.Background()
	key, r := fx.hand("lead@example.com")
	if r = fx.work(r); r.State != store.StateAwaitingAcceptance || len(pendingActs(r.Work)) != 1 {
		t.Fatalf("state %s acts %+v", r.State, r.Work.Acts)
	}
	fx.vantage.Pick(key, "other@example.com", fmt.Sprintf(pickAllow, 1), "")
	fx.d.SweepItems(ctx)
	if r = fx.reread(r); r.State != store.StateAwaitingAcceptance {
		t.Fatalf("someone else's pick allowed the act: %s", r.State)
	}
	fx.vantage.Pick(key, "lead@example.com", "Allow act 1", "")
	fx.d.SweepItems(ctx)
	if r = fx.reread(r); r.State != store.StateWorking || r.Work.Acts[0].Allowed != "lead@example.com" {
		t.Fatalf("allowed by a pick: state %s acts %+v", r.State, r.Work.Acts)
	}
	if r = fx.work(r); r.State != store.StateAwaitingAcceptance || len(sent) != 1 || !acceptable(r.Work) {
		t.Fatalf("the allowed round: state %s sent %v", r.State, sent)
	}
	if it := fx.vantage.Item(key); strings.Join(it.Options[len(it.Options)-1], ",") != "Accept,Withdraw" {
		t.Fatalf("the result offers %q", it.Options)
	}
	fx.vantage.Pick(key, "lead@example.com", pickAccept, "Thanks.")
	fx.d.SweepItems(ctx)
	if r = fx.reread(r); r.State != store.StateAccepted || r.Work.AcceptedBy != "lead@example.com" {
		t.Fatalf("accepted by a pick: %s %+v", r.State, r.Work)
	}
}

// A work run's question offers no answers while the person must consent,
// and a plan's offers none: it is decided in the hub, never on its item.
func TestOnlyKnownChoicesAreOffered(t *testing.T) {
	fx, r := waitingFeature(t)
	if it := fx.item(r); len(it.Options) == 0 || len(it.Options[len(it.Options)-1]) != 0 {
		t.Errorf("a plan's question offers %q", it.Options)
	}
	for _, c := range []struct {
		pick, command string
	}{{"Accept", AcceptCommand}, {"Withdraw", WithdrawCommand}, {"Allow act 3", AllowCommand + " 3"}, {"Allow act 3 now", ""}, {"Approve", ""}} {
		if got := pickCommand(c.pick); got != c.command {
			t.Errorf("pick %q stands for %q, want %q", c.pick, got, c.command)
		}
	}
}

// The broker's path reaches the same seam as the sweep: the hub's event,
// handed to Hear with no sweep, acts as the sweep's does. The event is a
// hint: Graft reads the item again before it acts.
func TestAChangeFromTheBrokerReachesTheSameSeam(t *testing.T) {
	fx := newFixtureOf(t, testProgram)
	ctx := context.Background()
	fx.rt.investigate = func(string, string) error { return errors.New("the engine went away") }
	r := fx.work(fx.submit("user", "please add a second line to the orders file"))
	if r.State != store.StateStalled {
		t.Fatalf("state %s", r.State)
	}
	fx.findings(feature(), featurePlan("a.txt"))
	fx.vantage.Act(fx.item(r).Key, "a@example.com", vantage.ActRetry, "")
	var event vantage.Change
	for after := int64(0); ; {
		page, next, err := fx.vantage.Changes(ctx, after, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		event, after = page[len(page)-1], next
	}
	if event.Acted() != vantage.ActRetry {
		t.Fatalf("the hub's last event: %+v", event)
	}
	if err := fx.d.Hear(ctx, "", []vantage.Change{event}); err != nil {
		t.Fatal(err)
	}
	if r = fx.work(fx.reread(r)); r.State != store.StateAwaitingPlan || r.Stall != nil {
		t.Fatalf("a retry heard from the broker: state %s stall %+v", r.State, r.Stall)
	}
}

// With ticket.cost on, a run's end carries what it spent and its tokens;
// off, it carries no cost at all (GRF-6004).
func TestARunsEndCarriesItsCostOnlyWhereTheProgramShowsIt(t *testing.T) {
	for _, c := range []struct {
		name, program string
		cost          bool
	}{{"off", testProgram, false}, {"on", strings.Replace(testProgram, "program: acme", "program: acme\nticket: { cost: true }", 1), true}} {
		t.Run(c.name, func(t *testing.T) {
			fx := newFixtureOf(t, c.program)
			fx.priced()
			fx.rt.investigate = func(string, string) error { return runtime.ErrBudget }
			r := fx.work(fx.submit("user", "please add a second line to the orders file"))
			end := endOf(t, fx, r, 1)
			if c.cost != (end.Cost != nil) {
				t.Fatalf("cost %+v", end.Cost)
			}
			if c.cost && (end.Cost.Currency != "USD" || end.Cost.Amount < 1.84 || end.Cost.Amount > 1.86 || end.Cost.Tokens == 0) {
				t.Errorf("cost %+v", end.Cost)
			}
		})
	}
}

func TestARunsLongAccountGoesOnItsItemAsAFileAndItsEndFitsTheHub(t *testing.T) {
	fake := vantage.NewFake(vantage.WorkKind("WORK"))
	item, err := fake.File(context.Background(), "WORK", "ref", vantage.Filing{Title: "title", Body: "body"})
	if err != nil {
		t.Fatal(err)
	}
	whole := strings.Repeat("Why it stopped, said at length. ", 40)
	e := vantage.RunEvent{Event: vantage.RunEnded, Run: "r.1", Outcome: vantage.OutcomeFailed, Summary: whole}
	if err := fitEnd(context.Background(), fake, item.Key, "r.1", &e); err != nil {
		t.Fatal(err)
	}
	if len(e.Summary) > vantage.RunTextMax || !strings.Contains(e.Summary, "The whole account is the file `r-1-account.md` on this item.") {
		t.Fatalf("summary %d long: %s", len(e.Summary), e.Summary)
	}
	if len(e.Files) != 1 || string(fake.Item(item.Key).Files[e.Files[0]]) != whole {
		t.Fatalf("files %v", e.Files)
	}
	short := vantage.RunEvent{Summary: "Done."}
	if err := fitEnd(context.Background(), fake, item.Key, "r.2", &short); err != nil || short.Summary != "Done." || len(short.Files) != 0 {
		t.Fatalf("a short summary was changed: %+v %v", short, err)
	}
}

// A step the agent wrote at length, cut to fit, still fits the hub: a step
// the hub refuses holds back every later event of the run.
func TestALongStepFitsTheHub(t *testing.T) {
	for _, s := range []store.Step{
		{By: store.ByAgent, Text: strings.Repeat("Reading the food week heading ", 20)},
		{By: store.ByGraft, Text: strings.Repeat("é", 400)},
	} {
		if got := stepOf("r.1", s).Step; len(got) > vantage.StepTextMax || !strings.HasSuffix(got, "...") {
			t.Fatalf("a long step is %d bytes, over the hub's %d: %q", len(got), vantage.StepTextMax, got)
		}
	}
}

// A run that ended while the hub was down reaches its item later: the hub
// takes a run's events only while it is the item's newest, and without its
// end the item shows it working for ever.
func TestARunsEndTheHubMissedReachesItsItemLater(t *testing.T) {
	fx := newFixtureOf(t, testProgram)
	fx.rt.investigate = func(string, string) error { return errors.New("the engine went away") }
	r := fx.work(fx.submit("user", "please add a second line to the orders file"))
	ctx := context.Background()
	key, n := fx.item(r).Key, len(r.Runs)+1
	// The run started on its item, and the hub was down as it ended.
	if err := fx.vantage.Report(ctx, key, runID(r.ID, n)+":started", vantage.RunEvent{Event: vantage.RunStarted, Run: runID(r.ID, n), Runtime: runtimeName}); err != nil {
		t.Fatal(err)
	}
	at := fx.d.now().UTC()
	if err := fx.st.PutRun(ctx, r.ID, &store.Run{N: n, Kind: store.RunInvestigate, Started: at, Ended: at, Outcome: store.RunDone, On: key,
		Steps: []store.Step{{At: at, By: store.ByGraft, Kind: store.StepDid, Text: "Cloned main."}}}); err != nil {
		t.Fatal(err)
	}
	fx.d.CatchUpRuns(ctx)
	if end := endOf(t, fx, r, n); end.Outcome != vantage.OutcomeDone {
		t.Fatalf("the run ends %+v", end)
	}
	if text := vantage.RunText(fx.vantage.RunsOf(key, runID(r.ID, n))); !strings.Contains(text, "Cloned main.") {
		t.Errorf("the run's step did not reach its item:\n%s", text)
	}
}
