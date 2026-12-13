package desk

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/orchard-suite/platformkit/v3/orrery"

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

// handedBody is an item's body as its person planned it: what to do, and
// what is true when it is done.
const handedBody = "The orders page shows nothing since Monday.\n\n## Done when\n\n- The file holds two lines.\n- The check passes."

// handed is a person's own item, in state, handed to agent by who.
func (fx *fixture) handed(state, who, agent string) string {
	fx.t.Helper()
	key := fx.vantage.Put("owner@example.com", "Orders page is blank", handedBody, state,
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

func TestAnItemHandedToGraftOpensARequestAtBuildWithTheItemAsItsTicket(t *testing.T) {
	fx := newFixtureOf(t, handedProgram)
	key := fx.handed("doing", "lead@example.com", vantage.FakeAgent)
	got := fx.requestsOn(key)
	if len(got) != 1 {
		t.Fatalf("%d requests on the item, want 1", len(got))
	}
	r := got[0]
	if r.App != program.ItemApp || r.Person != "lead@example.com" || r.Lane != "developer" || r.State != store.StateBuilding || r.Repo != "acme/api" || r.Plan != nil {
		t.Fatalf("request: app %s person %s lane %s state %s repo %s plan %v", r.App, r.Person, r.Lane, r.State, r.Repo, r.Plan != nil)
	}
	if r.Handed == nil || r.Handed.State != "doing" || r.Handed.By != "lead@example.com" || r.Ticket.URL != fx.vantage.URL(key) {
		t.Fatalf("handed %+v ticket %+v", r.Handed, r.Ticket)
	}
	if want := []string{"The file holds two lines.", "The check passes."}; strings.Join(r.Handed.Criteria, "|") != strings.Join(want, "|") {
		t.Fatalf("criteria %q, want the item's done when lines %q", r.Handed.Criteria, want)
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

func TestAnItemHandedOverWithNoDoneWhenLineIsNotTakenAndTheItemSaysWhy(t *testing.T) {
	fx := newFixtureOf(t, handedProgram)
	key := fx.vantage.Put("owner@example.com", "Orders page is blank", "The orders page shows nothing since Monday.", "doing")
	fx.vantage.Delegate(key, "lead@example.com", vantage.FakeAgent)
	fx.d.SweepItems(context.Background())
	if got := fx.requestsOn(key); len(got) != 0 {
		t.Fatalf("%d requests, want none", len(got))
	}
	said := strings.Join(fx.vantage.Item(key).Notes, "\n")
	if !strings.Contains(said, "This item has none, so Graft left it") || !strings.Contains(said, "## Done when") {
		t.Fatalf("the item is not told why:\n%s", said)
	}
	if len(fx.rt.prompts) != 0 {
		t.Error("an agent ran for an item with no done when line")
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
	key := fx.vantage.Put("owner@example.com", "Deploy fails", "The deploy fails with token "+token+" in the log.\n\nDone when: the deploy passes.", "doing")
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

func TestAHandedItemIsBuiltAndLandedWithNoPlanAskedAndItsBodyStaysThePersons(t *testing.T) {
	fx := newFixtureOf(t, handedProgram)
	fx.commits(map[string]string{"a.txt": "one\ntwo\n", "tests/two.sh": "grep -q two a.txt\n"})
	// In review the item is the user lane's, whose plans wait for their
	// approvers: a handed item waits for nobody.
	key := fx.handed("review", "lead@example.com", vantage.FakeAgent)
	r := fx.work(fx.requestsOn(key)[0])
	if r.State != store.StateReleased || fx.remoteFile("a.txt") != "one\ntwo\n" {
		log, _ := fx.d.Log(context.Background(), r.ID)
		t.Fatalf("state %s stall %+v, want released\n%s", r.State, r.Stall, log)
	}
	if len(fx.hub.asks) != 0 || r.Run != "" || r.PlanRound != 0 {
		t.Fatalf("a plan was asked in the hub: %d asks, run %q, round %d", len(fx.hub.asks), r.Run, r.PlanRound)
	}
	var build, prove string
	for _, p := range fx.rt.prompts {
		switch key := firstLine(p); {
		case strings.HasSuffix(key, "-investigate"):
			t.Error("a handed item was investigated")
		case strings.HasSuffix(key, "-build") && build == "":
			build = p
		case strings.HasSuffix(key, "-prove"):
			prove = p
		}
	}
	for _, want := range []string{"Build the item below", "shows nothing since Monday", "It happens for every customer.", "1. The file holds two lines.", "2. The check passes."} {
		if !strings.Contains(build, want) {
			t.Errorf("the builder was not told %q:\n%s", want, build)
		}
	}
	if !strings.Contains(prove, "1. The file holds two lines.") || !strings.Contains(prove, "2. The check passes.") {
		t.Errorf("the prover was not given the item's done when lines:\n%s", prove)
	}
	it := fx.vantage.Item(key)
	if it.Body != handedBody {
		t.Fatalf("Graft wrote over the person's body:\n%s", it.Body)
	}
	if n := len(fx.vantage.Items()); n != 1 {
		t.Errorf("%d items, want the one handed over", n)
	}
}

func TestAHandedItemLandsOnlyOnceItsProverProvesEveryLine(t *testing.T) {
	fx := newFixtureOf(t, handedProgram)
	fx.commits(map[string]string{"a.txt": "one\ntwo\n", "tests/two.sh": "grep -q two a.txt\n"})
	// The prover proves the first line and not the second.
	fx.rt.prove = func(dir, _ string) error {
		p := filepath.Join(filepath.Dir(dir), ReportDir, ShotsDir, ManifestFile)
		raw, _ := json.Marshal(Manifest{Proofs: []store.Proof{{Criterion: 1, Test: "tests/two.sh"}}})
		write(t, filepath.Dir(p), filepath.Base(p), string(raw))
		return nil
	}
	key := fx.handed("doing", "lead@example.com", vantage.FakeAgent)
	r := fx.work(fx.requestsOn(key)[0])
	if r.State != store.StateStalled || r.Stall == nil || r.Stall.Stage != store.StateBuilding || r.Unfinished == nil || fx.remoteFile("a.txt") != "one\n" {
		t.Fatalf("state %s stall %+v: an unproven line let the build land", r.State, r.Stall)
	}
	left := strings.Join(r.Unfinished.Left, "\n")
	if !strings.Contains(left, "Criterion 2 (The check passes.)") || strings.Contains(left, "Criterion 1") {
		t.Fatalf("what is left: %s", left)
	}
	if len(fx.hub.asks) != 0 {
		t.Fatalf("%d plans asked", len(fx.hub.asks))
	}
}

func TestAHandedBuildCallsItsToolsWithNoTierAskedOfAnyone(t *testing.T) {
	fx := newFixtureOf(t, handedProgram)
	fx.hub.tool = func(string) (*orrery.ToolAnswer, error) {
		return &orrery.ToolAnswer{Run: "t1", State: "succeeded", Text: "depth 7"}, nil
	}
	fx.commits(map[string]string{"a.txt": "one\ntwo\n", "tests/two.sh": "grep -q two a.txt\n"})
	commit := fx.rt.build
	fx.rt.build = func(dir, prompt string) error {
		raw, err := os.ReadFile(filepath.Join(filepath.Dir(dir), HandleFile))
		if err != nil {
			return fmt.Errorf("the builder has no handle: %w", err)
		}
		var h Handle
		if err := json.Unmarshal(raw, &h); err != nil {
			return err
		}
		r, err := fx.d.ByHandle(context.Background(), h.Secret)
		if err != nil {
			return err
		}
		if _, err := fx.d.CallTool(context.Background(), r, "queue-depth", program.NonProduction, nil); err != nil {
			return err
		}
		return commit(dir, prompt)
	}
	key := fx.handed("review", "lead@example.com", vantage.FakeAgent)
	r := fx.work(fx.requestsOn(key)[0])
	if r.State != store.StateReleased {
		t.Fatalf("state %s stall %+v", r.State, r.Stall)
	}
	if len(fx.hub.lends) != 1 || fx.hub.lends[0].Run != "" || fx.hub.lends[0].Lane != "user" || fx.hub.lends[0].Person != "lead@example.com" {
		t.Fatalf("lends %+v: the call was lent to anything but the lane the item stands in", fx.hub.lends)
	}
	if len(fx.hub.asks) != 0 {
		t.Fatalf("%d plans asked: a tier waited on someone", len(fx.hub.asks))
	}
}
