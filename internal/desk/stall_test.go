package desk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/orchard-suite/platformkit/v3/orrery"

	"github.com/orchard-suite/graft/internal/hub"
	"github.com/orchard-suite/graft/internal/runtime"
	"github.com/orchard-suite/graft/internal/store"
)

// widened is an approver's comment that answers round 1 and widens it.
const widened = "Quantities become a number and a unit picked from a list, with a migration for the data there is."

// reread reads the request as it is kept.
func (fx *fixture) reread(r *store.Request) *store.Request {
	fx.t.Helper()
	got, err := fx.st.Get(context.Background(), r.ID)
	if err != nil {
		fx.t.Fatal(err)
	}
	return got
}

// toldThePerson says a notice went to the person who asked.
func (fx *fixture) toldThePerson() bool {
	for _, k := range fx.inc.kinds() {
		if strings.HasSuffix(k, ">a@example.com") {
			return true
		}
	}
	return false
}

func TestARoundThatFailsLeavesTheRoundBeforeStandingAndSaysSoOnTheTicket(t *testing.T) {
	fx, r := waitingFeature(t)
	fx.say(r, "lead", widened)
	runs := 0
	fx.rt.investigate = func(string, string) error {
		// It reaches its budget, and reaches it again winding down, having
		// written nothing.
		runs++
		return runtime.ErrBudget
	}
	r = fx.poll(r)
	if r.State != store.StateAwaitingPlan || r.PlanRound != 1 || r.Run != "run1" || len(fx.hub.asks) != 1 {
		t.Fatalf("state %s round %d run %s asks %d", r.State, r.PlanRound, r.Run, len(fx.hub.asks))
	}
	if run := fx.hub.runs["run1"]; run.State != orrery.RunAwaiting {
		t.Errorf("round 1's run in the hub: %s", run.State)
	}
	if r.Stall == nil || r.Stall.Stage != store.StateInvestigating || r.Stall.Round != 1 || !strings.Contains(r.Stall.Cause, "ran past its budget") {
		t.Fatalf("stall: %+v", r.Stall)
	}
	if open := openNotes(r); len(open) != 1 || open[0].Text != widened {
		t.Errorf("the note the failed round answered stays open for the next try: %+v", r.Thread)
	}
	if runs != 2 || !strings.Contains(fx.rt.prompts[len(fx.rt.prompts)-1], "Graft stopped you: this run has reached its budget") {
		t.Errorf("the investigator is told to write what it has once it reaches its budget: %d runs", runs)
	}
	said := fx.lastComment()
	for _, want := range []string{"**Round 2 of the plan could not be written.** The investigator ran past its budget", "Round 1 stands as it was, and still waits for a decision. [Decide it in the hub](https://hub.example.com/actions/runs/run1)",
		"writes `/graft retry` here", "presses **Retry** on [the request in Graft](https://graft.example.com/#" + r.ID + ")", "raise `limits.budget.revise`"} {
		if !strings.Contains(said, want) {
			t.Errorf("the ticket is not told %q:\n%s", want, said)
		}
	}
	if fx.toldThePerson() {
		t.Errorf("the person who asked was told of a round that failed: %v", fx.inc.kinds())
	}
	if !strings.Contains(strings.Join(fx.inc.kinds(), " "), KindFiled+">platform") {
		t.Errorf("the owner is not told: %v", fx.inc.kinds())
	}
	if fx.hub.shown[r.ID] != store.StateAwaitingPlan {
		t.Errorf("the catalog shows %s", fx.hub.shown[r.ID])
	}

	// Someone the approvers do not let in may not retry it; one of the
	// approvers may.
	fx.say(r, "stakeholder", "/graft retry")
	if err := fx.d.Listen(context.Background(), r.ID); err != nil {
		t.Fatal(err)
	}
	if r = fx.reread(r); r.State != store.StateAwaitingPlan {
		t.Fatalf("a retry by someone off the approvers moved it to %s", r.State)
	}
	fx.findings(feature(), featurePlan("a.txt"))
	fx.say(r, "lead", "  /Graft   Retry ")
	if err := fx.d.Listen(context.Background(), r.ID); err != nil {
		t.Fatal(err)
	}
	r = fx.work(r)
	if r.State != store.StateAwaitingPlan || r.PlanRound != 2 || r.Run != "run2" || fx.hub.asks[1].Revises != "run1" || r.Stall != nil {
		t.Fatalf("retried: state %s round %d run %s revises %q stall %+v", r.State, r.PlanRound, r.Run, fx.hub.asks[1].Revises, r.Stall)
	}
	if n := r.Thread[0]; n.Answered != 2 || n.Text != widened {
		t.Errorf("round 2 answers the note: %+v", n)
	}
}

func TestARetryAsksAboutTheRoundAFailedAskAlreadyWrote(t *testing.T) {
	fx, r := waitingFeature(t)
	fx.say(r, "lead", widened)
	fx.hub.askErr = errors.New("the hub is down")
	r = fx.poll(r)
	if r.State != store.StateAwaitingPlan || r.PlanRound != 1 || r.Run != "run1" || len(r.Earlier) != 0 || len(r.Plan.Brief.Changed) != 0 {
		t.Fatalf("round 1 stands: state %s round %d run %s earlier %d changed %v", r.State, r.PlanRound, r.Run, len(r.Earlier), r.Plan.Brief.Changed)
	}
	s := r.Stall
	if s == nil || s.Stage != store.StatePlanning || s.Draft == nil || s.Draft.N != 2 || len(s.Draft.Plan.Brief.Changed) == 0 || s.Draft.Verdict == nil {
		t.Fatalf("round 2's findings are kept: %+v", s)
	}
	if !strings.Contains(fx.lastComment(), "Graft could not finish asking about the plan: ask about the plan: the hub is down") {
		t.Errorf("the ticket: %s", fx.lastComment())
	}
	fx.hub.askErr = nil
	investigated := len(fx.rt.prompts)
	got, err := fx.d.Retry(context.Background(), r.ID, "lead@example.com")
	if err != nil || got.State != store.StatePlanning {
		t.Fatalf("retry: %v %+v", err, got)
	}
	r = fx.work(r)
	if r.State != store.StateAwaitingPlan || r.PlanRound != 2 || r.Run != "run2" || len(r.Earlier) != 1 || r.Earlier[0].Verdict == nil {
		t.Fatalf("round 2 asked: state %s round %d run %s earlier %+v", r.State, r.PlanRound, r.Run, r.Earlier)
	}
	if len(fx.rt.prompts) != investigated {
		t.Errorf("the retry investigated again: %d prompts, was %d", len(fx.rt.prompts), investigated)
	}
	if !strings.Contains(fx.lastComment(), "**Round 2 of the plan is ready for a decision.**") {
		t.Errorf("the ticket: %s", fx.lastComment())
	}
}

// TestARequestThatFailedBeforeStallsWereKeptIsRetriedFromItsTicket is a
// request that failed writing its second round before Graft kept a stall:
// it holds the approver's open note, round 1's waiting run, and its ticket.
func TestARequestThatFailedBeforeStallsWereKeptIsRetriedFromItsTicket(t *testing.T) {
	fx, r := waitingFeature(t)
	ctx := context.Background()
	r.Thread = append(r.Thread, store.Note{Round: 1, From: store.FromTicket, By: "lead@example.com", At: "2026-11-18T20:00:00Z", Text: widened, Ref: "32"})
	r.State, r.Error, r.Answer = store.StateFailed, "investigator: ion prompt exited 1", fixedFailed+fixedTold+"\n\nTicket: "+r.Ticket.URL
	if err := fx.st.Save(ctx, r); err != nil {
		t.Fatal(err)
	}
	if s := Retryable(fx.reread(r)); s == nil || s.Stage != store.StateInvestigating || s.Round != 1 || s.Cause != "investigator: ion prompt exited 1" {
		t.Fatalf("retryable: %+v", s)
	}
	var prompt string
	fx.findings(feature(), featurePlan("a.txt"))
	write := fx.rt.investigate
	fx.rt.investigate = func(dir, p string) error {
		prompt = p
		return write(dir, p)
	}
	fx.say(r, "lead", RetryCommand)
	said := len(fx.notes())
	if err := fx.d.Listen(ctx, r.ID); err != nil {
		t.Fatal(err)
	}
	if r = fx.reread(r); r.State != store.StateInvestigating || r.Answer != "" || r.Error != "" {
		t.Fatalf("the retry opens it again: state %s answer %q error %q", r.State, r.Answer, r.Error)
	}
	if len(fx.notes()) != said {
		t.Errorf("the retry wrote a comment of its own; the run that tries again says so: %s", fx.lastComment())
	}
	r = fx.work(r)
	if c := fx.lastComment(); !strings.Contains(firstLine(c), ": revise, round 2") || !strings.Contains(c, "done: Tries again what failed, as lead@example.com asked on the ticket.") {
		t.Errorf("the run that tries again: %s", c)
	}
	if r.State != store.StateAwaitingPlan || r.PlanRound != 2 || fx.hub.asks[1].Revises != "run1" || r.Thread[0].Answered != 2 {
		t.Fatalf("round 2: state %s round %d revises %q thread %+v", r.State, r.PlanRound, fx.hub.asks[1].Revises, r.Thread)
	}
	if !strings.Contains(prompt, widened) || !strings.Contains(prompt, "This is round 2: a revision") {
		t.Errorf("round 2 is not planned from the approver's note:\n%s", prompt)
	}
	if rec := fx.hub.records[r.ID]; rec.State != store.StateAwaitingPlan || !rec.EndedAt.IsZero() {
		t.Errorf("the catalog shows %s, ended %v", rec.State, rec.EndedAt)
	}
}

func TestARevisionStartsFromTheRoundBefore(t *testing.T) {
	fx, r := waitingFeature(t)
	fx.say(r, "lead", widened)
	var prompt string
	fx.rt.investigate = func(dir, p string) error {
		prompt = p
		// It keeps the verdict, and writes only the plan.
		plan := featurePlan("a.txt", "b.txt")
		plan.Brief.Changed = []string{"Quantities take a unit, as the note asks."}
		raw, _ := json.Marshal(plan)
		write(t, dir, outDir+"/plan.json", string(raw))
		return nil
	}
	r = fx.poll(r)
	if r.State != store.StateAwaitingPlan || r.PlanRound != 2 {
		t.Fatalf("state %s round %d", r.State, r.PlanRound)
	}
	for _, want := range []string{
		"This is round 2: a revision.", "Do not investigate again from zero: what round 1 found stands unless a note changes it.",
		"Check what the notes change, and every claim of fact a note makes",
		widened,
		"The verdict of round 1:\n<<<\n{\n  \"verdict\": \"feature\",\n  \"summary\": \"The file lacks a line.\"",
		"The brief of round 1:\n<<<\n## What was asked",
		"The build plan of round 1:\n<<<\n",
		"The evidence kept so far, by number:\n<<<\n1: a.txt:1\n>>>",
		"Write `.graft-out/verdict.json` only if the verdict changes: without it, round 1's verdict stands.",
		"## Budget\n\nThis run may spend $2.00. At $1.60 Graft stops you",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the revision's brief lacks %q:\n%s", want, prompt)
		}
	}
	if r.Verdict == nil || r.Verdict.Summary != "The file lacks a line." || len(r.Earlier) != 1 || r.Earlier[0].Verdict == nil {
		t.Errorf("round 1's verdict stands, and is kept with round 1: %+v %+v", r.Verdict, r.Earlier)
	}
	if len(r.Plan.Build.Changes) != 2 {
		t.Errorf("round 2's plan: %+v", r.Plan.Build.Changes)
	}
}

// throughTheGate is an agent that calls the model through the gate until
// the gate refuses it, as Claude Code does: each call is asked of the
// gate, and its answer's tokens counted. A refused call ends its turn in
// the gate's words.
func (fx *fixture) throughTheGate(request *string, tokens store.Tokens) func() error {
	return func() error {
		ctx := context.Background()
		for range 100 {
			if err := fx.d.Admit(ctx, *request); err != nil {
				return fmt.Errorf("claude code: API Error: 400 %v", err)
			}
			if err := fx.d.CountCall(ctx, *request, ModelCall{Model: "claude-sonnet-5-5", Known: true, Tokens: tokens}); err != nil {
				return err
			}
		}
		return nil
	}
}

func TestTheGateStopsARunAtItsBudgetAndTheRunKeepsWhatItWrote(t *testing.T) {
	fx := newFixtureOf(t, testProgram)
	fx.hub.models = map[string]hub.ModelPrice{"claude-sonnet-5-5": sonnet}
	fx.findings(feature(), featurePlan("a.txt"))
	var id string
	// Each call is 100k input tokens: $0.30 at its catalog price.
	call := fx.throughTheGate(&id, store.Tokens{Input: 100_000})
	write := fx.rt.investigate
	fx.rt.investigate = func(dir, p string) error {
		// Its files are whole, and it reached its budget all the same.
		if err := write(dir, p); err != nil {
			return err
		}
		return call()
	}
	r := fx.submit("user", "please add a second line to the orders file")
	id = r.ID
	r = fx.work(r)
	if r.State != store.StateAwaitingPlan || r.PlanRound != 1 {
		t.Fatalf("state %s round %d", r.State, r.PlanRound)
	}
	if !strings.Contains(fx.rt.prompts[0], "## Budget\n\nThis run may spend $2.00. At $1.60 Graft stops you and asks for what you must write, at once.") {
		t.Errorf("the investigator is not told its budget:\n%s", fx.rt.prompts[0])
	}
	if len(fx.rt.prompts) != 2 || !strings.Contains(fx.rt.prompts[1], "Write `.graft-out/verdict.json`, and `.graft-out/plan.json` where the verdict needs a plan.") {
		t.Errorf("the wind-down: %d prompts", len(fx.rt.prompts))
	}
	if b := fx.rt.budgets["graft-"+r.ID+"-investigate"]; b < 0.39 || b > 0.41 {
		t.Errorf("the wind-down runs on the fifth held back: %v", b)
	}
	usage, err := fx.st.GateUsage(context.Background(), r.ID)
	if err != nil {
		t.Fatal(err)
	}
	// $1.60 is reached at the sixth call, and the seventh is refused; the
	// wind-down's $0.40 at its second, and its third refused.
	if len(usage) != 1 || usage[0].Calls != 8 {
		t.Fatalf("the gate passed %+v; want 6 calls, then 2", usage)
	}
	runs, err := fx.st.AgentRuns(context.Background(), r.ID)
	if err != nil {
		t.Fatal(err)
	}
	runs = runs[1:] // the screen's, then the investigator's
	if len(runs) != 2 || runs[0].Outcome != store.AgentCapped || runs[1].Outcome != store.AgentCapped || !runs[1].WindDown {
		t.Fatalf("the runs: %+v", runs)
	}
	if b, _ := fx.st.Budget(context.Background(), r.ID); b != nil {
		t.Errorf("the gate still holds a run that ended: %+v", b)
	}
}

func TestAModelWithNoPriceIsHeldToTheTokenCeiling(t *testing.T) {
	fx := newFixtureOf(t, strings.Replace(testProgram, "limits:\n", "limits:\n  budget: { tokens: 250000 }\n", 1))
	fx.findings(feature(), featurePlan("a.txt"))
	var id string
	call := fx.throughTheGate(&id, store.Tokens{Input: 60_000, Output: 40_000})
	write := fx.rt.investigate
	fx.rt.investigate = func(dir, p string) error {
		if err := write(dir, p); err != nil {
			return err
		}
		return call()
	}
	r := fx.submit("user", "please add a second line to the orders file")
	id = r.ID
	fx.work(r)
	usage, err := fx.st.GateUsage(context.Background(), r.ID)
	if err != nil {
		t.Fatal(err)
	}
	// 250k tokens is reached at the third call of 100k, in the run and in
	// its wind-down alike.
	if len(usage) != 1 || usage[0].Calls != 6 {
		t.Fatalf("the gate passed %+v; want 3 calls, then 3", usage)
	}
	runs, _ := fx.st.AgentRuns(context.Background(), r.ID)
	if runs = runs[1:]; len(runs) != 2 || runs[0].Outcome != store.AgentCapped {
		t.Fatalf("the runs: %+v", runs)
	}
}

func TestAFailedInvestigationStallsOnItsTicketAndAnApproverRetriesIt(t *testing.T) {
	fx := newFixtureOf(t, testProgram)
	fx.rt.investigate = func(string, string) error { return errors.New("the engine went away") }
	r := fx.work(fx.submit("user", "please add a second line to the orders file"))
	if r.State != store.StateStalled || r.Ticket == nil || r.Stall == nil || r.Stall.Stage != store.StateInvestigating {
		t.Fatalf("state %s ticket %+v stall %+v", r.State, r.Ticket, r.Stall)
	}
	if said := fx.lastComment(); !strings.Contains(said, "**Graft stopped while investigating.** Graft could not finish investigating: investigator: the engine went away") ||
		!strings.Contains(said, "`/graft retry`") || strings.Contains(said, "limits.budget") {
		t.Errorf("the ticket: %s", said)
	}
	if fx.toldThePerson() || r.Answer != "" {
		t.Errorf("the person who asked was answered while it waits for a retry: %q %v", r.Answer, fx.inc.kinds())
	}
	if _, err := fx.d.Retry(context.Background(), r.ID, "stakeholder@example.com"); !errors.Is(err, ErrMayNotRetry) {
		t.Errorf("someone off the approvers retries: %v", err)
	}
	fx.findings(feature(), featurePlan("a.txt"))
	if _, err := fx.d.Retry(context.Background(), r.ID, "lead@example.com"); err != nil {
		t.Fatal(err)
	}
	r = fx.work(r)
	if r.State != store.StateAwaitingPlan || r.PlanRound != 1 || r.Stall != nil || len(fx.vantage.Items()) != 1 {
		t.Fatalf("state %s round %d stall %+v items %d", r.State, r.PlanRound, r.Stall, len(fx.vantage.Items()))
	}
	if _, err := fx.d.Retry(context.Background(), r.ID, "lead@example.com"); !errors.Is(err, ErrNothingToRetry) {
		t.Errorf("a second retry: %v", err)
	}
}

func TestTheAnswerSaysAPersonWasToldOnlyWhenOneWas(t *testing.T) {
	for _, c := range []struct {
		name, program, want string
	}{
		{"notices held", strings.Replace(testProgram, "program: acme", "program: acme\nnotices: hold", 1), fixedFailed + fixedUntold},
		{"notices sent", testProgram, fixedFailed + fixedTold},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx := newFixtureOf(t, c.program)
			// The hub takes no item, so no approver can be told there.
			fx.vantage.Down = true
			fx.rt.investigate = func(string, string) error { return errors.New("the engine went away") }
			r := fx.submit("user", "please add a second line to the orders file")
			fx.d.Run(context.Background(), r.ID)
			r = fx.reread(r)
			if r.State != store.StateFailed || r.Answer != c.want {
				t.Fatalf("state %s answer %q", r.State, r.Answer)
			}
			if s := Retryable(r); s == nil || s.Stage != store.StateInvestigating {
				t.Errorf("a failed stage stays retryable from the page: %+v", s)
			}
		})
	}
}
