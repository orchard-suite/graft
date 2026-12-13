package desk

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/orchard-suite/graft/internal/hub"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/orchard-suite/platformkit/v3/orrery"

	"github.com/orchard-suite/graft/internal/config"
	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/store"
	"github.com/orchard-suite/graft/internal/vantage"
)

const briefWriter = `
name: brief-writer
version: 2
owner: lead@example.com
discipline: work
image: registry.example.com/agents/brief-writer:1.0.0
model: claude-sonnet-5-5
instructions: Write briefs from what the person gives you.
budget: { run: 2, window: 10, per: 7d }
runs_per_person: 1
lives: 1h
waits: 3d
tools:
- { id: lookup, authority: machine, action: acme_lookup, description: Looks a customer up. }
- { id: send-mail, authority: machine, action: acme_send, changes: true, sends_out: true, description: Sends a mail. }
risks: { acts: true }
waits_for: [send-mail]
handed_by: [{ path: teams, values: [relations] }]
offered: { kinds: [WORK] }
release: [{ values: [first@example.com] }]
tests:
- { task: Say hello., expect: [hello] }
`

// briefAgent is the brief writer's own agent in the hub.
const briefAgent = "agt_brief"

// agentAs is the fake hub as a template's own agent signs in to it.
type agentAs struct {
	*vantage.Fake
	id string
}

func (a agentAs) Agent() string { return a.id }

// anyImage opens every box in the shared sandbox, whatever image it asks
// for, and keeps the images asked.
type anyImage struct {
	Sandboxes
	images *[]string
}

func (a anyImage) Open(ctx context.Context, f BoxFor) (*Box, error) {
	*a.images = append(*a.images, f.Image)
	f.Image = ""
	return a.Sandboxes.Open(ctx, f)
}

// workFixture is a desk whose program keeps the brief writer, its version
// tested unless untested, with lead@example.com among those who may hand
// it work.
func workFixture(t *testing.T, tested bool) (*fixture, *[]string) {
	t.Helper()
	fx := newFixtureOf(t, handedProgram)
	tmpl, err := program.ParseTemplate([]byte(briefWriter))
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.d.prog.UseTemplates([]*program.Template{tmpl}); err != nil {
		t.Fatal(err)
	}
	fx.d.agents = map[string]vantage.Tracker{"brief-writer": agentAs{fx.vantage, briefAgent}}
	images := &[]string{}
	fx.d.boxes = anyImage{fx.d.boxes, images}
	fx.hub.members = map[string]bool{"lead@example.com": true, "first@example.com": true}
	fx.hub.byValues = true
	if tested {
		if err := fx.st.PutTemplateTest(context.Background(), store.TemplateTest{Name: "brief-writer", Version: 2, Passed: true}); err != nil {
			t.Fatal(err)
		}
	}
	return fx, images
}

const briefItem = "Write a brief for the Acme account.\n\nDone when:\n- A brief is in a file\n- The customer is looked up\n"

// hand puts a person's item in doing and hands it to the brief writer.
func (fx *fixture) hand(who string) (string, *store.Request) {
	fx.t.Helper()
	key := fx.vantage.Put("owner@example.com", "Acme brief", briefItem, "doing")
	fx.vantage.Delegate(key, who, briefAgent)
	fx.d.SweepItems(context.Background())
	got := fx.requestsOn(key)
	if len(got) == 0 {
		return key, nil
	}
	return key, got[0]
}

// agentCalls is what a work run's agent does with its handle: call a tool.
func (fx *fixture) agentCalls(dir, tool string, inputs map[string]any) *ToolResult {
	fx.t.Helper()
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(dir), HandleFile))
	if err != nil {
		fx.t.Fatalf("the agent has no handle: %v", err)
	}
	var h Handle
	_ = json.Unmarshal(raw, &h)
	r, err := fx.d.ByHandle(context.Background(), h.Secret)
	if err != nil {
		fx.t.Fatal(err)
	}
	res, err := fx.d.CallTool(context.Background(), r, tool, "", inputs)
	if err != nil {
		fx.t.Fatal(err)
	}
	return res
}

func writeEvidence(t *testing.T, dir string, out workOut) {
	t.Helper()
	raw, _ := json.Marshal(out)
	write(t, dir, outDir+"/evidence.json", string(raw))
}

func TestAWorkRunBringsEvidenceForEachLineAndOnlyThePersonAcceptsIt(t *testing.T) {
	fx, images := workFixture(t, true)
	fx.hub.tool = func(string) (*orrery.ToolAnswer, error) {
		return &orrery.ToolAnswer{State: "succeeded", Text: "Acme: active since 2019"}, nil
	}
	fx.rt.work = func(dir, prompt string) error {
		for _, want := range []string{"Write briefs from what the person gives you.", "1. A brief is in a file", "2. The customer is looked up", "Acme account"} {
			if !strings.Contains(prompt, want) {
				return fmt.Errorf("the brief lacks %q", want)
			}
		}
		res := fx.agentCalls(dir, "lookup", map[string]any{"customer": "acme"})
		write(t, dir, "out/brief.md", "# Acme\n\nActive since 2019.\n")
		writeEvidence(t, dir, workOut{Finished: true, Summary: "Wrote the brief.", Lines: []workLine{
			{Line: 1, Kind: "file", Ref: "brief.md"}, {Line: 2, Kind: "answer", Ref: fmt.Sprint(res.Evidence)}}})
		return nil
	}
	key, r := fx.hand("lead@example.com")
	if r == nil || r.State != store.StateWorking || r.Template == nil || r.Template.Name != "brief-writer" || r.Repo != "" || len(r.Work.Lines) != 2 {
		t.Fatalf("taken: %+v", r)
	}
	r = fx.work(r)
	if r.State != store.StateAwaitingAcceptance || proven(r.Work) != 2 || !acceptable(r.Work) {
		log, _ := fx.d.Log(context.Background(), r.ID)
		t.Fatalf("state %s work %+v\n%s", r.State, r.Work, log)
	}
	if len(*images) != 1 || (*images)[0] != "registry.example.com/agents/brief-writer:1.0.0" {
		t.Errorf("sandbox images %v", *images)
	}
	if fx.rt.budgets[fx.d.key(r, "work")] != 2*(1-windDownShare) {
		t.Errorf("the run's budget %v", fx.rt.budgets)
	}
	lend := fx.hub.lends[0]
	if lend.Person != "lead@example.com" || lend.Action != "graft_acme_agent_brief_writer" || lend.Entity != "agent_template:brief-writer" {
		t.Errorf("the tool was lent as %+v", lend)
	}
	// The run is on its item, with evidence for each line, in place of a note.
	it := fx.vantage.Item(key)
	run := vantage.RunText(fx.vantage.RunsOf(key, runID(r.ID, 1)))
	for _, want := range []string{": work, round 1,", "agent brief-writer", "ended done", "Wrote the brief.", "evidence: A brief is in a file: ", "evidence: The customer is looked up: answer: "} {
		if !strings.Contains(run, want) {
			t.Errorf("the run on its item lacks %q:\n%s", want, run)
		}
	}
	if len(it.Notes) != 0 {
		t.Errorf("a work run wrote notes as well: %q", it.Notes)
	}
	if len(it.Files) != 1 || len(it.Asked) == 0 || strings.Join(it.Options[len(it.Options)-1], ",") != "Accept,Withdraw" {
		t.Fatalf("files %d asked %q offering %q", len(it.Files), it.Asked, it.Options)
	}
	// Somebody else's acceptance, or an agent's, counts for nothing.
	fx.vantage.Say(key, "other@example.com", AcceptCommand)
	fx.vantage.SayAsAgent(key, "lead@example.com", AcceptCommand)
	fx.d.SweepItems(context.Background())
	if r = fx.reread(r); r.State != store.StateAwaitingAcceptance {
		t.Fatalf("accepted by someone else: %s", r.State)
	}
	fx.vantage.Say(key, "lead@example.com", AcceptCommand)
	fx.d.SweepItems(context.Background())
	if r = fx.reread(r); r.State != store.StateAccepted || r.Work.AcceptedBy != "lead@example.com" {
		t.Fatalf("not accepted: %s %+v", r.State, r.Work)
	}
	if fx.vantage.Item(key).State != "done" {
		t.Errorf("the item is %s", fx.vantage.Item(key).State)
	}
}

func TestAnActThatSendsSomethingOutWaitsForThePersonAndGoesAheadOnceAllowed(t *testing.T) {
	fx, _ := workFixture(t, true)
	var sent []string
	fx.hub.tool = func(action string) (*orrery.ToolAnswer, error) {
		sent = append(sent, action)
		return &orrery.ToolAnswer{State: "succeeded", Text: "sent"}, nil
	}
	round := 0
	fx.rt.work = func(dir, prompt string) error {
		round++
		res := fx.agentCalls(dir, "send-mail", map[string]any{"to": "buyer@example.com", "text": "Here is your brief."})
		write(t, dir, "out/brief.md", "# Acme\n")
		if res.State == "waiting" {
			if !strings.Contains(res.Text, "holds every act of this tool") {
				return fmt.Errorf("the act's answer: %s", res.Text)
			}
			writeEvidence(t, dir, workOut{Lines: []workLine{{Line: 1, Kind: "file", Ref: "brief.md"}, {Line: 2, Kind: "yes"}}, Left: []string{"the mail waits for the person"}})
			return nil
		}
		if again := fx.agentCalls(dir, "send-mail", map[string]any{"to": "someone@example.com"}); again.State != "waiting" {
			return fmt.Errorf("an act with other inputs went ahead: %+v", again)
		}
		writeEvidence(t, dir, workOut{Finished: true, Lines: []workLine{{Line: 1, Kind: "file", Ref: "brief.md"}, {Line: 2, Kind: "yes"}}})
		return nil
	}
	key, r := fx.hand("lead@example.com")
	r = fx.work(r)
	if r.State != store.StateAwaitingAcceptance || len(pendingActs(r.Work)) != 1 || len(sent) != 0 || acceptable(r.Work) {
		t.Fatalf("state %s acts %+v sent %v", r.State, r.Work.Acts, sent)
	}
	if it := fx.vantage.Item(key); !strings.Contains(last(it.Asked), "Act 1: I want to run `send-mail`") || strings.Join(it.Options[len(it.Options)-1], ",") != "Allow act 1,Withdraw" {
		t.Fatalf("the item asks %q offering %q", it.Asked, it.Options)
	}
	fx.vantage.Say(key, "lead@example.com", AcceptCommand)
	fx.d.SweepItems(context.Background())
	if r = fx.reread(r); r.State != store.StateAwaitingAcceptance {
		t.Fatalf("accepted while an act waits: %s", r.State)
	}
	fx.vantage.Say(key, "lead@example.com", AllowCommand+" 1")
	fx.d.SweepItems(context.Background())
	if r = fx.reread(r); r.State != store.StateWorking {
		t.Fatalf("allowed, the run is %s", r.State)
	}
	r = fx.work(r)
	if round != 2 || len(sent) != 1 || sent[0] != "acme_send" || r.State != store.StateAwaitingAcceptance {
		t.Fatalf("round %d sent %v state %s acts %+v", round, sent, r.State, r.Work.Acts)
	}
	if !strings.Contains(fx.rt.prompts[len(fx.rt.prompts)-1], "allowed by lead@example.com") {
		t.Error("the agent is not told the act was allowed")
	}
}

func TestAPersonsWordsSendTheResultBack(t *testing.T) {
	fx, _ := workFixture(t, true)
	fx.rt.work = func(dir, prompt string) error {
		write(t, dir, "out/brief.md", "# Acme\n")
		writeEvidence(t, dir, workOut{Finished: true, Lines: []workLine{{Line: 1, Kind: "file", Ref: "brief.md"}, {Line: 2, Kind: "link", Ref: "https://crm.example.com/acme"}}})
		return nil
	}
	key, r := fx.hand("lead@example.com")
	r = fx.work(r)
	fx.vantage.Say(key, "lead@example.com", "Make it shorter, one page.")
	fx.d.SweepItems(context.Background())
	if r = fx.reread(r); r.State != store.StateWorking || len(r.Work.Asked) != 1 {
		t.Fatalf("state %s asked %+v", r.State, r.Work.Asked)
	}
	r = fx.work(r)
	if r.Work.Round != 2 || !strings.Contains(fx.rt.prompts[len(fx.rt.prompts)-1], "Make it shorter, one page.") {
		t.Fatalf("round %d", r.Work.Round)
	}
}

func TestEvidenceThatDoesNotStandLeavesTheLineUnproven(t *testing.T) {
	fx, _ := workFixture(t, true)
	token := "glpat-" + strings.Repeat("e", 24)
	fx.rt.work = func(dir, prompt string) error {
		write(t, dir, "out/brief.md", "the key is "+token)
		writeEvidence(t, dir, workOut{Finished: true, Lines: []workLine{{Line: 1, Kind: "file", Ref: "brief.md"}, {Line: 2, Kind: "answer", Ref: "7"}}})
		return nil
	}
	key, r := fx.hand("lead@example.com")
	r = fx.work(r)
	if proven(r.Work) != 0 || acceptable(r.Work) || len(fx.vantage.Item(key).Files) != 0 {
		t.Fatalf("lines %+v files %d", r.Work.Lines, len(fx.vantage.Item(key).Files))
	}
	left := strings.Join(r.Work.Left, "\n")
	for _, want := range []string{"brief.md looked like it held a secret", "7 is not a tool's answer"} {
		if !strings.Contains(left, want) {
			t.Errorf("left lacks %q:\n%s", want, left)
		}
	}
	if strings.Contains(strings.Join(fx.vantage.Item(key).Notes, "\n"), token) {
		t.Error("the secret reached the item")
	}
}

func TestTheCapsHoldARunAndTheItemSaysWhy(t *testing.T) {
	fx, _ := workFixture(t, true)
	fx.rt.work = func(dir, prompt string) error {
		writeEvidence(t, dir, workOut{Lines: []workLine{{Line: 1, Kind: "yes"}}, Left: []string{"more to do"}})
		return nil
	}
	_, first := fx.hand("lead@example.com")
	first = fx.work(first)
	// A run that waits for its person holds no place.
	_, waiting := fx.hand("lead@example.com")
	waiting = fx.work(waiting)
	if waiting.Held != "" || waiting.State != store.StateAwaitingAcceptance {
		t.Fatalf("held behind a run that waits: %s held %q", waiting.State, waiting.Held)
	}
	// One run at work is all one person may have.
	first.State = store.StateWorking
	if err := fx.st.Save(context.Background(), first); err != nil {
		t.Fatal(err)
	}
	key, second := fx.hand("lead@example.com")
	second = fx.work(second)
	if second.State != store.StateQueued || !strings.Contains(second.Held, "you have 1 runs of brief-writer at work") {
		t.Fatalf("second: %s held %q", second.State, second.Held)
	}
	if !strings.Contains(strings.Join(fx.vantage.Item(key).Notes, "\n"), "This run waits: you have 1 runs") {
		t.Error("the item is not told why it waits")
	}
	// Once the first waits again, the window's budget holds it.
	first.State = store.StateAwaitingAcceptance
	if err := fx.st.Save(context.Background(), first); err != nil {
		t.Fatal(err)
	}
	a := store.AgentRun{Request: store.TemplateRequest("brief-writer"), Stage: store.SpendWork, Cost: store.CostReported, CostUSD: 11}
	if err := fx.st.AddAgentRun(context.Background(), &a); err != nil {
		t.Fatal(err)
	}
	if err := fx.d.Poll(context.Background(), second); err != nil {
		t.Fatal(err)
	}
	second = fx.reread(second)
	if second.State != store.StateQueued || !strings.Contains(second.Held, "spent its budget for this window") {
		t.Fatalf("held %q", second.Held)
	}
}

func TestAVersionServesItsFirstGroupUntilItsTestsPass(t *testing.T) {
	fx, _ := workFixture(t, false)
	key, r := fx.hand("lead@example.com")
	if r != nil {
		t.Fatalf("an untested version served someone outside its first group: %+v", r)
	}
	if !strings.Contains(strings.Join(fx.vantage.Item(key).Notes, "\n"), "serves only its first group until its test tasks pass") {
		t.Fatal("the item is not told why")
	}
	if _, r = fx.hand("first@example.com"); r == nil {
		t.Fatal("its first group was not served")
	}
	fx.rt.work = func(dir, prompt string) error {
		if !strings.Contains(prompt, "Say hello.") {
			return fmt.Errorf("not the test task: %s", prompt)
		}
		write(t, dir, outDir+"/answer.md", "Hello there.")
		return nil
	}
	fx.d.KeepTemplates(context.Background())
	res, err := fx.st.TemplateTest(context.Background(), "brief-writer", 2)
	if err != nil || res == nil || !res.Passed {
		t.Fatalf("tests %+v %v", res, err)
	}
	if _, r = fx.hand("lead@example.com"); r == nil {
		t.Fatal("a tested version does not serve everyone it lets hand it work")
	}
	if spend, _ := fx.st.TemplateSpend(context.Background(), "brief-writer", fx.d.now().Add(-1e12)); spend < 0 {
		t.Fatal(spend)
	}
}

func TestATestWhoseAnswerLacksAWordFails(t *testing.T) {
	fx, _ := workFixture(t, false)
	fx.rt.work = func(dir, prompt string) error {
		write(t, dir, outDir+"/answer.md", "Good day.")
		return nil
	}
	fx.d.KeepTemplates(context.Background())
	res, _ := fx.st.TemplateTest(context.Background(), "brief-writer", 2)
	if res == nil || res.Passed || len(res.Tasks) != 1 || res.Tasks[0].Missing[0] != "hello" {
		t.Fatalf("tests %+v", res)
	}
}

func TestATemplateTakesOnlyWhatItIsOfferedFromWhomItLetsIn(t *testing.T) {
	fx, _ := workFixture(t, true)
	key, r := fx.hand("stranger@example.com")
	if r != nil || !strings.Contains(strings.Join(fx.vantage.Item(key).Notes, "\n"), "only the people its template names may hand it work") {
		t.Fatalf("taken from someone it does not let in: %+v", r)
	}
}

func TestAChangeTemplateRunsTheDeskAsItStandsUnderItsOwnModelAndInstructions(t *testing.T) {
	fx := newFixtureOf(t, handedProgram)
	src := strings.NewReplacer("name: brief-writer", "name: fixer", "discipline: work", "discipline: change", "model: claude-sonnet-5-5", "model: claude-opus-5-5",
		"instructions: Write briefs from what the person gives you.", "instructions: Fix the smallest thing that works.").Replace(briefWriter)
	tmpl, err := program.ParseTemplate([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.d.prog.UseTemplates([]*program.Template{tmpl}); err != nil {
		t.Fatal(err)
	}
	fx.d.agents = map[string]vantage.Tracker{"fixer": agentAs{fx.vantage, "agt_fixer"}}
	fx.hub.members = map[string]bool{"lead@example.com": true}
	if err := fx.st.PutTemplateTest(context.Background(), store.TemplateTest{Name: "fixer", Version: 2, Passed: true}); err != nil {
		t.Fatal(err)
	}
	fx.commits(map[string]string{"a.txt": "one\ntwo\n", "tests/two.sh": "grep -q two a.txt\n"})
	key := fx.vantage.Put("owner@example.com", "Orders page is blank", "Nothing shows.\n\n## Done when\n\n- The file holds two lines.", "doing")
	fx.vantage.Delegate(key, "lead@example.com", "agt_fixer")
	fx.d.SweepItems(context.Background())
	got := fx.requestsOn(key)
	if len(got) != 1 || got[0].Template == nil || got[0].Template.Discipline != "change" || got[0].Lane != "developer" || got[0].Repo != "acme/api" || got[0].Work != nil {
		t.Fatalf("taken: %+v", got)
	}
	// The item is its plan: it is built and lands, with nothing asked.
	r := fx.work(got[0])
	if r.State != store.StateReleased || len(fx.hub.asks) != 0 {
		t.Fatalf("state %s, %d plans asked", r.State, len(fx.hub.asks))
	}
	var prompt string
	for _, p := range fx.rt.prompts {
		if strings.Contains(p, "-build\n") {
			prompt = p
		}
	}
	if !strings.Contains(prompt, "## From your template, fixer@2\n\nFix the smallest thing that works.") {
		t.Fatalf("the builder is not told its template's instructions:\n%.400s", prompt)
	}
	runs, _ := fx.st.AgentRuns(context.Background(), r.ID)
	if len(runs) == 0 || runs[0].Model != "claude-opus-5-5" {
		t.Fatalf("agent runs %+v", runs)
	}
}

func TestEachTemplateAndRunIsACatalogEntryAndANewReachIsVettedAgain(t *testing.T) {
	fx, _ := workFixture(t, true)
	ctx := context.Background()
	if err := fx.d.DeclareTemplates(ctx); err != nil {
		t.Fatal(err)
	}
	if err := fx.d.DeclareTemplates(ctx); err != nil {
		t.Fatal(err)
	}
	// A version that changes only its words is not vetted again; one that
	// reaches more is (GRF-5016).
	tmpl := fx.d.prog.Agents[0]
	tmpl.Version, tmpl.Instructions = 3, tmpl.Instructions+"\nBe brief."
	if err := fx.d.DeclareTemplates(ctx); err != nil {
		t.Fatal(err)
	}
	tmpl.Version, tmpl.Reach = 4, append(tmpl.Reach, "registry.npmjs.org")
	if err := fx.d.DeclareTemplates(ctx); err != nil {
		t.Fatal(err)
	}
	want := []string{"brief-writer@2 tested=passed vet=true", "brief-writer@2 tested=passed vet=false", "brief-writer@3 tested=not yet run vet=false", "brief-writer@4 tested=not yet run vet=true"}
	if strings.Join(fx.hub.templates, "\n") != strings.Join(want, "\n") {
		t.Fatalf("entries written:\n%s", strings.Join(fx.hub.templates, "\n"))
	}
	fx.d.prog.Agents[0].Version = 2
	fx.rt.work = func(dir, prompt string) error {
		writeEvidence(t, dir, workOut{Lines: []workLine{{Line: 1, Kind: "yes"}}})
		return nil
	}
	_, r := fx.hand("lead@example.com")
	fx.work(r)
	last := fx.hub.runEntries[len(fx.hub.runEntries)-1]
	if last.ID != r.ID || last.Template != "brief-writer" || last.Version != 2 || last.Person != "lead@example.com" || last.State != store.StateAwaitingAcceptance || last.Item == "" {
		t.Fatalf("run entry %+v", last)
	}
}

func TestATemplateTheCatalogHoldsFromAPersonIsNotOfferedToThem(t *testing.T) {
	fx, _ := workFixture(t, true)
	fx.hub.hidden = map[string]bool{"agent_template:brief-writer": true}
	key, r := fx.hand("lead@example.com")
	if r != nil || !strings.Contains(strings.Join(fx.vantage.Item(key).Notes, "\n"), "the catalog does not offer it to you yet") {
		t.Fatalf("a held template took the item: %+v", r)
	}
}

func TestEachPassWritesEveryTemplateOnceWhenNoneWasTested(t *testing.T) {
	fx, _ := workFixture(t, true)
	ctx := context.Background()
	fx.d.KeepTemplates(ctx)
	fx.d.KeepTemplates(ctx)
	// Each pass writes every entry before its tests, and again only after
	// a test it tried.
	want := []string{"brief-writer@2 tested=passed vet=true", "brief-writer@2 tested=passed vet=false"}
	if strings.Join(fx.hub.templates, "\n") != strings.Join(want, "\n") {
		t.Fatalf("entries written:\n%s", strings.Join(fx.hub.templates, "\n"))
	}
}

func TestAFailedTestSaysWhyOnItsCatalogEntry(t *testing.T) {
	fx, _ := workFixture(t, false)
	fx.rt.work = func(dir, prompt string) error {
		write(t, dir, outDir+"/answer.md", "Good day.")
		return nil
	}
	fx.d.KeepTemplates(context.Background())
	last := fx.hub.templates[len(fx.hub.templates)-1]
	want := `brief-writer@2 tested=failed: Task 1 lacked hello; it answered: "Good day."; A test lends no tool, so it had none of lookup, send-mail: its tasks must ask what the agent would do, never what a tool answers vet=false`
	if last != want {
		t.Fatalf("entry written: %s", last)
	}
}

func TestATestLendsNoToolAndTellsItsAgentWhichItWouldHave(t *testing.T) {
	fx, _ := workFixture(t, false)
	var told string
	fx.rt.work = func(dir, prompt string) error {
		told = prompt
		write(t, dir, outDir+"/answer.md", "I would call lookup.\n\nThen   I would stop.")
		return nil
	}
	fx.d.KeepTemplates(context.Background())
	for _, want := range []string{"it lends you no tool", "do not call `graft tool`", "- `lookup`: Looks a customer up.", "- `send-mail`: ", "say which tool you would call"} {
		if !strings.Contains(told, want) {
			t.Fatalf("the test's agent is not told %q:\n%s", want, told)
		}
	}
	res, _ := fx.st.TemplateTest(context.Background(), "brief-writer", 2)
	if res == nil || res.Passed || res.Tasks[0].Answer != "I would call lookup. Then I would stop." || strings.Join(res.Unlent, ",") != "lookup,send-mail" {
		t.Fatalf("tests %+v", res)
	}
}

// A run carries the files its agent leaves in out/, beside its clone, and
// names the one it calls its summary page (GRF-6008). A page with pictures
// packed in it passes the sweep; a file that holds a secret is left off,
// and the run's end says why.
func TestARunCarriesItsOutFilesAndNamesItsSummaryPage(t *testing.T) {
	fx, _ := workFixture(t, true)
	rng := rand.New(rand.NewPCG(7, 7))
	picture := make([]byte, 300<<10)
	for i := range picture {
		picture[i] = byte(rng.Uint32())
	}
	page := `<!doctype html><title>Brief</title><style>p{color:teal}</style><p>Done.</p><img src="data:image/webp;base64,` + base64.StdEncoding.EncodeToString(picture) + `">`
	fx.rt.work = func(dir, prompt string) error {
		write(t, dir, "out/brief.md", "# Acme\n")
		report := filepath.Join(dir, "..", ReportDir)
		write(t, report, OutDir+"/summary.html", page)
		write(t, report, OutDir+"/notes.txt", "token: ghp_"+strings.Repeat("a", 36)+"\n")
		write(t, report, PageFile, "summary.html\n")
		writeEvidence(t, dir, workOut{Finished: true, Summary: "Wrote the brief.", Lines: []workLine{{Line: 1, Kind: "file", Ref: "brief.md"}, {Line: 2, Kind: "yes"}}})
		return nil
	}
	key, r := fx.hand("lead@example.com")
	r = fx.work(r)
	events := fx.vantage.RunsOf(key, runID(r.ID, 1))
	end := events[len(events)-1]
	if end.Event != vantage.RunEnded || end.Report == "" || !slices.Contains(end.Files, end.Report) {
		t.Fatalf("the run's end names no summary page: %+v", end)
	}
	if got := string(fx.vantage.Item(key).Files[end.Report]); got != page {
		t.Fatalf("the summary page on the item is %d bytes, want %d", len(got), len(page))
	}
	for _, id := range end.Files {
		if strings.Contains(string(fx.vantage.Item(key).Files[id]), "ghp_") {
			t.Fatal("a file that held a secret went on the item")
		}
	}
	if text := vantage.RunText(events); !strings.Contains(text, "notes.txt looked like it held a secret") {
		t.Errorf("the run's end does not say why a file was left off:\n%s", text)
	}
}

func TestATemplateWrittenBeforeGraftKeptItsReachIsNotVettedAgain(t *testing.T) {
	fx, _ := workFixture(t, true)
	ctx := context.Background()
	if err := fx.st.SetMark(ctx, catalogMark("brief-writer"), 2); err != nil {
		t.Fatal(err)
	}
	if err := fx.d.DeclareTemplates(ctx); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(fx.hub.templates, "\n"); got != "brief-writer@2 tested=passed vet=false" {
		t.Fatalf("entries written:\n%s", got)
	}
}

// failingOpen fails to open a sandbox until told otherwise.
type failingOpen struct {
	Sandboxes
	fail bool
}

func (f *failingOpen) Open(ctx context.Context, b BoxFor) (*Box, error) {
	if f.fail {
		return nil, errors.New("ask the sandbox's run: orrery: 404 Unknown action")
	}
	return f.Sandboxes.Open(ctx, b)
}

func TestATestTheSandboxCouldNotRunIsNoResultAndRunsAgain(t *testing.T) {
	fx, _ := workFixture(t, false)
	boxes := &failingOpen{Sandboxes: fx.d.boxes, fail: true}
	fx.d.boxes = boxes
	fx.rt.work = func(dir, prompt string) error {
		write(t, dir, outDir+"/answer.md", "Hello there.")
		return nil
	}
	ctx := context.Background()
	fx.d.KeepTemplates(ctx)
	// Why it could not start is kept for every copy, as no result.
	if res, err := fx.st.TemplateTest(ctx, "brief-writer", 2); err != nil || res.Ran() || res.Passed || !strings.Contains(res.Unstarted, "404 Unknown action") {
		t.Fatalf("a sandbox that would not open was kept as the version's test: %+v %v", res, err)
	}
	if last := fx.hub.templates[len(fx.hub.templates)-1]; !strings.Contains(last, "tested=not yet run: the last try could not start: ask the sandbox's run: orrery: 404") {
		t.Fatalf("entry written: %s", last)
	}
	boxes.fail = false
	fx.d.KeepTemplates(ctx)
	if res, err := fx.st.TemplateTest(ctx, "brief-writer", 2); err != nil || res == nil || !res.Passed {
		t.Fatalf("the next pass did not test it again: %+v %v", res, err)
	}
}

func TestARunThatDidNotFinishSaysWhatIsLeftAndTryAgainSendsItBack(t *testing.T) {
	fx, _ := workFixture(t, true)
	fx.rt.work = func(dir, prompt string) error {
		writeEvidence(t, dir, workOut{Lines: []workLine{{Line: 1, Kind: "yes"}}, Left: []string{"write the two-sentence answer"}})
		return nil
	}
	key, r := fx.hand("lead@example.com")
	r = fx.work(r)
	it := fx.vantage.Item(key)
	if r.State != store.StateAwaitingAcceptance || !strings.HasPrefix(last(it.Asked), "I didn't finish. Left:\n\n- write the two-sentence answer") || strings.Join(it.Options[len(it.Options)-1], ",") != "Try again,Withdraw" {
		t.Fatalf("state %s, the item asks %q offering %q", r.State, it.Asked, it.Options)
	}
	fx.vantage.Pick(key, "lead@example.com", "Try again", "")
	fx.d.SweepItems(context.Background())
	if r = fx.reread(r); r.State != store.StateWorking || len(r.Work.Asked) != 1 || r.Work.Asked[0].Text != "Try again." {
		t.Fatalf("after Try again: %s asked %+v", r.State, r.Work.Asked)
	}
}

func TestAFailedCallProvesNoLine(t *testing.T) {
	fx, _ := workFixture(t, true)
	fx.hub.tool = func(string) (*orrery.ToolAnswer, error) {
		return &orrery.ToolAnswer{State: "failed", Text: "401 Unauthorized"}, nil
	}
	fx.rt.work = func(dir, prompt string) error {
		if !strings.Contains(prompt, "A call that failed or was refused proves nothing") {
			return fmt.Errorf("the brief does not say a failed call proves nothing")
		}
		res := fx.agentCalls(dir, "lookup", map[string]any{"customer": "acme"})
		write(t, dir, "out/brief.md", "# Acme\n")
		writeEvidence(t, dir, workOut{Summary: "The lookup failed.", Lines: []workLine{
			{Line: 1, Kind: "file", Ref: "brief.md"}, {Line: 2, Kind: "answer", Ref: fmt.Sprint(res.Evidence), Note: "lookup refused with 401"}},
			Left: []string{"the customer is not looked up"}})
		return nil
	}
	_, r := fx.hand("lead@example.com")
	r = fx.work(r)
	if proven(r.Work) != 1 || r.Work.Lines[1].Evidence != nil || acceptable(r.Work) {
		t.Fatalf("a failed call proved a line: %+v", r.Work)
	}
	if !slices.ContainsFunc(r.Work.Left, func(l string) bool { return strings.Contains(l, "a failed call proves nothing") }) {
		t.Errorf("left does not say why: %q", r.Work.Left)
	}
}

func TestAnAnswerTheFeedNeverBroughtIsReadOnTheWaitingRunsPoll(t *testing.T) {
	fx, _ := workFixture(t, true)
	fx.rt.work = func(dir, prompt string) error {
		writeEvidence(t, dir, workOut{Lines: []workLine{{Line: 1, Kind: "yes"}}, Left: []string{"ask which word"}})
		return nil
	}
	key, r := fx.hand("lead@example.com")
	r = fx.work(r)
	if r.State != store.StateAwaitingAcceptance {
		t.Fatalf("state %s", r.State)
	}
	ctx := context.Background()
	fx.vantage.Pick(key, "lead@example.com", "Try again: sandbox", "")
	// The feed's mark passed the answer without bringing it.
	if err := fx.st.SetMark(ctx, itemsMark+":brief-writer", 1<<40); err != nil {
		t.Fatal(err)
	}
	fx.d.SweepItems(ctx)
	if r = fx.reread(r); r.State != store.StateAwaitingAcceptance {
		t.Fatalf("the sweep read past its mark: %s", r.State)
	}
	later := time.Now().Add(listenEvery + time.Second)
	fx.d.now = func() time.Time { return later }
	fx.d.PollAll(ctx)
	if r = fx.reread(r); r.State != store.StateWorking || len(r.Work.Asked) != 1 || r.Work.Asked[0].Text != "Try again: sandbox" {
		t.Fatalf("after its poll: %s asked %+v", r.State, r.Work.Asked)
	}
}

func TestAnAnswerToAQuestionGraftDidNotAskSendsTheRunBack(t *testing.T) {
	fx, _ := workFixture(t, true)
	fx.rt.work = func(dir, prompt string) error {
		writeEvidence(t, dir, workOut{Lines: []workLine{{Line: 1, Kind: "yes"}}, Left: []string{"ask which word"}})
		return nil
	}
	key, r := fx.hand("lead@example.com")
	r = fx.work(r)
	if r.State != store.StateAwaitingAcceptance {
		t.Fatalf("state %s", r.State)
	}
	ctx := context.Background()
	if err := fx.vantage.Move(ctx, key, "doing", "Try again. The word is sandbox."); err != nil {
		t.Fatal(err)
	}
	fx.d.SweepItems(ctx)
	fx.vantage.Pick(key, "lead@example.com", "Try again: sandbox", "")
	fx.d.SweepItems(ctx)
	if r = fx.reread(r); r.State != store.StateWorking || len(r.Work.Asked) != 1 || r.Work.Asked[0].Text != "Try again: sandbox" {
		t.Fatalf("after the answer: %s asked %+v", r.State, r.Work.Asked)
	}
}

func TestAWorkRunsBriefNamesTheItemItWorksOn(t *testing.T) {
	fx, _ := workFixture(t, true)
	var brief string
	fx.rt.work = func(dir, prompt string) error {
		brief = prompt
		writeEvidence(t, dir, workOut{Lines: []workLine{{Line: 1, Kind: "yes"}}, Left: []string{"only the brief was read"}})
		return nil
	}
	key, r := fx.hand("lead@example.com")
	fx.work(r)
	if want := "Your item is " + key + " (" + r.Ticket.URL + ")"; !strings.Contains(brief, want) {
		t.Errorf("the brief does not name its item: want %q in\n%s", want, brief)
	}
}

func TestAnAdminsAskRunsATemplatesTestsAgainAndKeepsWhatTheyFound(t *testing.T) {
	fx, _ := workFixture(t, false)
	ctx := context.Background()
	fx.rt.work = func(dir, prompt string) error {
		write(t, dir, outDir+"/answer.md", "Hello there.")
		return nil
	}
	fx.d.KeepTemplates(ctx)
	if res, _ := fx.st.TemplateTest(ctx, "brief-writer", 2); res == nil || !res.Passed {
		t.Fatalf("first pass %+v", res)
	}
	if err := fx.d.AskTest(ctx, "nobody", "lead@example.com"); !errors.Is(err, ErrNoTests) {
		t.Fatalf("a template Graft does not hold: %v", err)
	}
	if err := fx.d.AskTest(ctx, "brief-writer", "lead@example.com"); err != nil {
		t.Fatal(err)
	}
	// What the agent answers now lacks the word its test wants.
	fx.rt.work = func(dir, prompt string) error {
		write(t, dir, outDir+"/answer.md", "Good day.")
		return nil
	}
	fx.d.TestAsked(ctx)
	fx.d.testing.Lock()
	fx.d.testing.Unlock()
	if res, _ := fx.st.TemplateTest(ctx, "brief-writer", 2); res == nil || res.Passed {
		t.Fatalf("asked again %+v", res)
	}
	if asks, _ := fx.st.TemplateTestAsks(ctx); len(asks) != 0 {
		t.Fatalf("the ask stands once its tests ran: %+v", asks)
	}
}

// unstartable is a sandbox service whose every run ends before it starts,
// as a job starter with no template for it ends one.
type unstartable struct{}

func (unstartable) Open(context.Context, BoxFor) (*Box, error) {
	return nil, errors.New(`the sandbox's run ended failed: the starter has no job template "graft-brief-writer"`)
}

func TestATestThatCannotStartSaysWhyOnItsCatalogEntryUntilItRuns(t *testing.T) {
	fx, _ := workFixture(t, false)
	ctx := context.Background()
	boxes := fx.d.boxes
	fx.d.boxes = unstartable{}
	fx.d.KeepTemplates(ctx)
	last := fx.hub.templates[len(fx.hub.templates)-1]
	if !strings.Contains(last, `tested=not yet run: the last try could not start: the sandbox's run ended failed: the starter has no job template "graft-brief-writer"`) {
		t.Fatalf("entry written: %s", last)
	}
	fx.d.boxes = boxes
	fx.rt.work = func(dir, prompt string) error {
		write(t, dir, outDir+"/answer.md", "Hello there.")
		return nil
	}
	fx.d.KeepTemplates(ctx)
	if last := fx.hub.templates[len(fx.hub.templates)-1]; !strings.Contains(last, "tested=passed") {
		t.Fatalf("once it ran, the entry still says: %s", last)
	}
}

func TestATemplateSetAsideSaysWhyOnItsEntryAndOneOfItsNameThatRunsKeepsItsOwn(t *testing.T) {
	fx, _ := workFixture(t, true)
	fx.d.prog.Broken = []program.Broken{
		{Name: "triage", File: "agents/triage.yaml", Why: "its agent's token: no such file"},
		{Name: "brief-writer", File: "agents/again.yaml", Why: "template brief-writer is in both agents/a.yaml and agents/again.yaml"},
	}
	if err := fx.d.DeclareTemplates(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := []string{"brief-writer@2 tested=passed vet=true", "triage set aside: its agent's token: no such file"}
	if strings.Join(fx.hub.templates, "\n") != strings.Join(want, "\n") {
		t.Fatalf("entries written:\n%s", strings.Join(fx.hub.templates, "\n"))
	}
}

// A template whose tests cannot start for a piece of the estate's setup
// lists it on its entry, the starter's template it starts from and every
// other piece with it, and a refused hand-off says why on any copy
// (GRF-6010).
func TestATemplateThatLacksItsSetupSaysWhichPieceOnItsEntryAndInARefusal(t *testing.T) {
	fx, _ := workFixture(t, false)
	fx.d.cfg.Sandbox, fx.d.cfg.SandboxJobTemplate, fx.d.cfg.SandboxStarterSource = config.SandboxStarter, "graft", "job-starter"
	opens := fx.d.boxes
	fx.d.boxes = unready{LacksAccess}
	ctx := context.Background()
	fx.d.KeepTemplates(ctx)
	e := fx.hub.entries["brief-writer"]
	if e.Sandbox != "graft-work" {
		t.Fatalf("the entry's sandbox %q", e.Sandbox)
	}
	for _, want := range []string{
		"**missing**: the action `graft_acme_sandbox_agents` lets this Graft's machine token ask it, with no approval",
		"**not checked yet**: the job starter `job-starter` has the template `graft-work`",
		"**found**: its agent signs in with the token in",
		"The last try could not start: the hub holds the run for an approval",
	} {
		if !strings.Contains(e.Setup, want) {
			t.Errorf("the setup lacks %q:\n%s", want, e.Setup)
		}
	}
	key, r := fx.hand("lead@example.com")
	if r != nil || !strings.Contains(strings.Join(fx.vantage.Item(key).Notes, "\n"), "its tests: not yet run: the last try could not start: the hub holds the run for an approval") {
		t.Fatalf("the refusal does not say why: %+v %v", r, fx.vantage.Item(key).Notes)
	}
	// Once its sandbox starts, every piece it checks is found.
	fx.d.boxes = opens
	fx.rt.work = func(dir, prompt string) error {
		write(t, dir, outDir+"/answer.md", "Hello there.")
		return nil
	}
	fx.d.KeepTemplates(ctx)
	if e := fx.hub.entries["brief-writer"]; strings.Contains(e.Setup, "missing") || strings.Contains(e.Setup, "could not start") {
		t.Fatalf("after its tests ran:\n%s", e.Setup)
	}
	// The estate takes the access away after its tests passed: the next
	// run's start that lacks it shows it missing again.
	fx.d.boxes = unready{LacksAccess}
	if _, err := fx.d.openBox(ctx, BoxFor{}, fx.d.prog.Template("brief-writer")); err == nil {
		t.Fatal("the sandbox opened")
	}
	if err := fx.d.DeclareTemplates(ctx); err != nil {
		t.Fatal(err)
	}
	if e := fx.hub.entries["brief-writer"]; !strings.Contains(e.Setup, "**missing**: the action `graft_acme_sandbox_agents`") {
		t.Fatalf("after a run lacked its access:\n%s", e.Setup)
	}
}

// unready is a sandbox service that lacks a piece of the estate's setup.
type unready struct{ lacks string }

func (u unready) Open(context.Context, BoxFor) (*Box, error) {
	return nil, &Unready{Lacks: u.lacks, Err: errors.New("the hub holds the run for an approval")}
}

// The run's catalog entry says why it waits, and carries when Graft read it.
func TestAHeldRunsEntrySaysWhyItWaits(t *testing.T) {
	fx, _ := workFixture(t, true)
	a := store.AgentRun{Request: store.TemplateRequest("brief-writer"), Stage: store.SpendWork, Cost: store.CostReported, CostUSD: 11}
	if err := fx.st.AddAgentRun(context.Background(), &a); err != nil {
		t.Fatal(err)
	}
	_, r := fx.hand("lead@example.com")
	r = fx.work(r)
	if r.State != store.StateQueued {
		t.Fatalf("run: %s", r.State)
	}
	var last hub.Run
	for _, e := range fx.hub.runEntries {
		if e.ID == r.ID {
			last = e
		}
	}
	if !strings.Contains(last.Held, "spent its budget for this window") || last.ObservedAt.IsZero() {
		t.Fatalf("entry held %q, read at %v", last.Held, last.ObservedAt)
	}
}
