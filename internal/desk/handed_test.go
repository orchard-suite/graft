package desk

import (
	"context"
	"strings"
	"testing"

	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/store"
	"github.com/orchard-suite/graft/internal/vantage"
)

// handedProgram takes the items of WORK handed to Graft's agent: in doing
// for the developer lane, in review for the user lane.
var handedProgram = testProgram + `items:
- kind: WORK
  repository: acme/api
  lanes: { doing: developer, review: user }
`

// handed is a person's own item, in state, handed to agent by who.
func (fx *fixture) handed(state, who, agent string) string {
	fx.t.Helper()
	key := fx.vantage.Put("owner@example.com", "Orders page is blank", "The orders page shows nothing since Monday.", state,
		"It happens for every customer.")
	fx.vantage.Delegate(key, who, agent)
	fx.d.SweepItems(context.Background())
	return key
}

func (fx *fixture) requestsOn(key string) []*store.Request {
	fx.t.Helper()
	all, err := fx.st.List(context.Background(), store.Filter{})
	if err != nil {
		fx.t.Fatal(err)
	}
	var out []*store.Request
	for _, r := range all {
		if r.Ticket != nil && r.Ticket.Item == key {
			out = append(out, r)
		}
	}
	return out
}

func TestAnItemHandedToGraftOpensARequestWithTheItemAsItsTicket(t *testing.T) {
	fx := newFixtureOf(t, handedProgram)
	key := fx.handed("doing", "lead@example.com", vantage.FakeAgent)
	got := fx.requestsOn(key)
	if len(got) != 1 {
		t.Fatalf("%d requests on the item, want 1", len(got))
	}
	r := got[0]
	if r.App != program.ItemApp || r.Person != "lead@example.com" || r.Lane != "developer" || r.State != store.StateInvestigating || r.Repo != "acme/api" {
		t.Fatalf("request: app %s person %s lane %s state %s repo %s", r.App, r.Person, r.Lane, r.State, r.Repo)
	}
	if r.Handed == nil || r.Handed.State != "doing" || r.Handed.By != "lead@example.com" || r.Ticket.URL != fx.vantage.URL(key) {
		t.Fatalf("handed %+v ticket %+v", r.Handed, r.Ticket)
	}
	for _, want := range []string{"Orders page is blank", "shows nothing since Monday", "It happens for every customer."} {
		if !strings.Contains(r.Text, want) {
			t.Errorf("the request's words lack %q:\n%s", want, r.Text)
		}
	}
	if n := len(fx.vantage.Items()); n != 1 {
		t.Errorf("%d items, want the one handed over and no second", n)
	}
	// The sweep reads the same handoff again: still one request.
	fx.d.SweepItems(context.Background())
	if err := fx.d.Take(context.Background(), Handoff{Item: key, Kind: "WORK", By: "lead@example.com", Position: r.Handed.Position}); err != nil {
		t.Fatal(err)
	}
	if n := len(fx.requestsOn(key)); n != 1 {
		t.Fatalf("%d requests after the same handoff twice", n)
	}
}

func TestTheLaneComesFromTheStateTheItemMovedIntoNotWhoMovedIt(t *testing.T) {
	fx := newFixtureOf(t, handedProgram)
	// A developer hands over an item in review: it is review work, the
	// user lane's, whoever moved it.
	key := fx.handed("review", "lead@example.com", vantage.FakeAgent)
	if got := fx.requestsOn(key); len(got) != 1 || got[0].Lane != "user" {
		t.Fatalf("requests %+v", got)
	}
}

func TestAnItemInAStateNoLaneIsMappedToIsLeftAndTheItemSaysWhy(t *testing.T) {
	fx := newFixtureOf(t, handedProgram)
	key := fx.handed("open", "lead@example.com", vantage.FakeAgent)
	if got := fx.requestsOn(key); len(got) != 0 {
		t.Fatalf("%d requests", len(got))
	}
	said := strings.Join(fx.vantage.Item(key).Notes, "\n")
	if !strings.Contains(said, "only in `doing`, `review`") || !strings.Contains(said, "This one is in `open`") {
		t.Fatalf("the item is not told why:\n%s", said)
	}
}

func TestAnItemHandedToAnotherAgentIsNotGrafts(t *testing.T) {
	fx := newFixtureOf(t, handedProgram)
	key := fx.handed("doing", "lead@example.com", "agt_someone_else")
	if got := fx.requestsOn(key); len(got) != 0 {
		t.Fatalf("%d requests", len(got))
	}
}

func TestAKindTheProgramTakesNoItemsFromIsLeftAlone(t *testing.T) {
	fx := newFixture(t)
	key := fx.handed("doing", "lead@example.com", vantage.FakeAgent)
	if got := fx.requestsOn(key); len(got) != 0 {
		t.Fatalf("%d requests", len(got))
	}
}

func TestASecretInAnItemHandedOverIsCutOutBeforeAnyModelReadsIt(t *testing.T) {
	fx := newFixtureOf(t, handedProgram)
	token := "glpat-" + strings.Repeat("d", 24)
	key := fx.vantage.Put("owner@example.com", "Deploy fails", "The deploy fails with token "+token+" in the log.", "doing")
	fx.vantage.Delegate(key, "lead@example.com", vantage.FakeAgent)
	fx.d.SweepItems(context.Background())
	got := fx.requestsOn(key)
	if len(got) != 1 {
		t.Fatalf("%d requests", len(got))
	}
	if strings.Contains(got[0].Text, token) || len(got[0].Secrets) == 0 {
		t.Fatalf("the secret is in the request's words: %q %v", got[0].Text, got[0].Secrets)
	}
	said := strings.Join(fx.vantage.Item(key).Notes, "\n")
	if strings.Contains(said, token) || !strings.Contains(said, "looked like they held a secret") {
		t.Fatalf("the item is told the secret, or nothing:\n%s", said)
	}
}

func TestAHandedItemIsInvestigatedOnItsOwnItemAndItsBodyStaysThePersons(t *testing.T) {
	fx := newFixtureOf(t, handedProgram)
	fx.hub.members = map[string]bool{"lead@example.com": true}
	fx.findings(feature(), featurePlan("a.txt"))
	key := fx.handed("doing", "lead@example.com", vantage.FakeAgent)
	r := fx.work(fx.requestsOn(key)[0])
	if r.State != store.StateAwaitingPlan || r.PlanRound != 1 {
		log, _ := fx.d.Log(context.Background(), r.ID)
		t.Fatalf("state %s round %d stall %+v error %s\n%s", r.State, r.PlanRound, r.Stall, r.Error, log)
	}
	it := fx.vantage.Item(key)
	if it.Body != "The orders page shows nothing since Monday." {
		t.Fatalf("Graft wrote over the person's body:\n%s", it.Body)
	}
	if !strings.Contains(strings.Join(it.Notes, "\n"), "Round 1 of the plan") {
		t.Fatalf("the plan is not a note on the item:\n%s", strings.Join(it.Notes, "\n---\n"))
	}
	if n := len(fx.vantage.Items()); n != 1 {
		t.Errorf("%d items, want the one handed over", n)
	}
	for _, p := range fx.rt.prompts {
		if strings.Contains(p, "screen") && strings.Contains(p, "Sort the message") {
			t.Error("a handed item was screened")
		}
	}
}

func TestAnItemWhosePlanWasApprovedUnderGraftsRulesEntersAtBuild(t *testing.T) {
	fx := newFixtureOf(t, handedProgram)
	key := fx.vantage.Put("owner@example.com", "Add a line", "Add a second line.", "doing")
	// Graft planned this item before, and its plan was approved; the
	// request then ended before anything shipped.
	v := feature()
	before := &store.Request{Person: "lead@example.com", Repo: "acme/api", App: program.ItemApp, Doc: store.Doc{Lane: "developer", Text: "Add a line",
		Ticket: &store.Ticket{Item: key}, Verdict: &v, Plan: featurePlan("a.txt"), PlanRound: 1,
		Decision: store.DecisionApproved, DecidedBy: "lead@example.com", Handed: &store.Handed{Kind: "WORK", State: "doing", Position: 1}}}
	ctx := context.Background()
	if err := fx.st.Create(ctx, before); err != nil {
		t.Fatal(err)
	}
	before.State = store.StateFailed
	if err := fx.st.Save(ctx, before); err != nil {
		t.Fatal(err)
	}
	fx.vantage.Delegate(key, "lead@example.com", vantage.FakeAgent)
	fx.d.SweepItems(ctx)
	got := fx.requestsOn(key)
	var r *store.Request
	for _, g := range got {
		if g.ID != before.ID {
			r = g
		}
	}
	if r == nil || r.State != store.StateBuilding || r.Plan == nil || r.Decision != store.DecisionApproved || r.PlanRound != 1 {
		t.Fatalf("the new request: %+v", r)
	}
}
