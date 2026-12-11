package desk

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/orchard-suite/platformkit/v3/orrery"

	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/runtime"
	"github.com/orchard-suite/graft/internal/store"
	"github.com/orchard-suite/graft/internal/vantage"
)

// goals is a personal job: an install fires it for each person it names,
// and it reads that person's files as them (GRF-5010).
const goals = `
name: goals
version: 1
owner: lead@example.com
discipline: work
runs: personal
identity: agent-goals
image: registry.example.com/agents/goals:1.0.0
model: claude-sonnet-5-5
instructions: Keep the person's goals current from their journal.
budget: { run: 2, window: 1000, per: 1d }
runs_per_person: 1
lives: 1h
waits: 1d
tools:
- { id: files, authority: person, product: PRODUCT, scopes: [Files.Read.All], paths: [/v1.0/me/drive/], description: Reads your files. }
- { id: send-mail, authority: machine, action: acme_send, changes: true, sends_out: true, description: Sends a mail. }
risks: { acts: true }
waits_for: [send-mail]
tests:
- { task: Say hello., expect: [hello] }
`

// jobFixture is the gate's fixture with the goals job in place of the
// brief writer, tested, and its install in the hub: personal, in sales,
// on for user@example.com and off for off@example.com, with the cheaper
// model set on the install.
func jobFixture(t *testing.T) (*fixture, *product) {
	t.Helper()
	fx, _, p := gateFixture(t)
	src := strings.Replace(goals, "PRODUCT", fx.d.prog.Agents[0].Tool("files").Product, 1)
	tmpl, err := program.ParseTemplate([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	fx.d.prog.Agents = []*program.Template{tmpl}
	if err := fx.st.PutTemplateTest(context.Background(), store.TemplateTest{Name: "goals", Version: 1, Passed: true}); err != nil {
		t.Fatal(err)
	}
	fx.vantage.PutInstall(vantage.Install{ID: "ins_1", Template: "goals", Workspace: "sales", Mode: vantage.ModePersonal, Model: "claude-haiku-5-5", On: true, By: "admin@example.com"},
		map[string]bool{"user@example.com": true, "off@example.com": false})
	return fx, p
}

// fired is the event the install puts on the broker for one person.
func fired(person, run string) Fired {
	return Fired{Event: "evt-" + run, Install: "ins_1", Template: "goals", Workspace: "sales", Mode: vantage.ModePersonal, Person: person, Run: run, Trigger: `{"on":"journal"}`}
}

// passThrough is the person turning the job on in the hub: the hub sends
// them through Graft's consent, and the provider asks them nothing.
func (fx *fixture) passThrough(person, back string) Consent {
	fx.t.Helper()
	ctx := context.Background()
	u, err := fx.d.ConsentURL(ctx, Ask{Person: person, Template: "goals", Back: back})
	if err != nil {
		fx.t.Fatal(err)
	}
	q, _ := url.Parse(u)
	c, err := fx.d.Consented(ctx, q.Query().Get("state"), "code:"+person)
	if err != nil {
		fx.t.Fatal(err)
	}
	return c
}

func TestAnInstallsFireRunsItsJobForItsPersonUnderTheInstallsConsentAndModel(t *testing.T) {
	fx, p := jobFixture(t)
	ctx := context.Background()
	if c := fx.passThrough("user@example.com", "https://vantage.example.com/w/sales/jobs"); c.Back != "https://vantage.example.com/w/sales/jobs" || c.Template != "goals" {
		t.Fatalf("the pass sends the person back to %+v", c)
	}
	var answer *ToolResult
	fx.rt.work = func(dir, prompt string) error {
		for _, want := range []string{"Keep the person's goals current", "Workspace: sales", "You work for: user@example.com", `{"on":"journal"}`} {
			if !strings.Contains(prompt, want) {
				t.Errorf("the job's brief lacks %q", want)
			}
		}
		answer = fx.agentCalls(dir, "files", map[string]any{"path": "/v1.0/me/drive/root/children"})
		writeEvidence(t, dir, workOut{Finished: true, Summary: "Goals noted."})
		return nil
	}
	r, again, err := fx.d.Fire(ctx, fired("user@example.com", "job-ins_1-01"))
	if err != nil || again || r.State != store.StateWorking || r.Ticket != nil || r.Person != "user@example.com" || r.Job.Install != "ins_1" || r.Job.Workspace != "sales" {
		t.Fatalf("fired: %+v %v %v", r, again, err)
	}
	// The same fire heard again is the same run.
	if same, again, err := fx.d.Fire(ctx, fired("user@example.com", "job-ins_1-01")); err != nil || !again || same.ID != r.ID {
		t.Fatalf("heard twice: %+v %v %v", same, again, err)
	}
	r = fx.work(r)
	if r.State != store.StateDone || r.Work.Summary != "Goals noted." {
		log, _ := fx.d.Log(ctx, r.ID)
		t.Fatalf("the job's run ended %s %+v\n%s", r.State, r.Work, log)
	}
	if answer.State != "succeeded" || len(p.calls) != 1 || !strings.Contains(p.calls[0], "Bearer pass-") {
		t.Fatalf("the call as the person: %+v %v", answer, p.calls)
	}
	// The call names the hub's run and its install, so the hub holds it to what the install lets a run do.
	if p.runs[0] != "job-ins_1-01 routine:ins_1" {
		t.Fatalf("the call named its run as %q", p.runs[0])
	}
	if model := fx.rt.models[fx.d.key(r, "work")]; model != "claude-haiku-5-5" {
		t.Errorf("the run used %s; the install's model wins", model)
	}
	last := fx.hub.runEntries[len(fx.hub.runEntries)-1]
	if last.Workspace != "sales" || last.Install != "ins_1" || last.JobPerson != "user@example.com" || last.RunID != "job-ins_1-01" || last.Model != "claude-haiku-5-5" || last.State != store.StateDone {
		t.Errorf("the run's catalog entry: %+v", last)
	}
	if len(fx.vantage.Items()) != 0 {
		t.Error("a job filed an item")
	}
}

func TestAFireTheInstallDoesNotStandBehindIsRefused(t *testing.T) {
	fx, _ := jobFixture(t)
	ctx := context.Background()
	for name, f := range map[string]Fired{
		"a person it does not name":   fired("stranger@example.com", "r1"),
		"a person it is off for":      fired("off@example.com", "r2"),
		"an install it does not hold": func() Fired { f := fired("user@example.com", "r3"); f.Install = "ins_9"; return f }(),
		"another workspace":           func() Fired { f := fired("user@example.com", "r4"); f.Workspace = "ops"; return f }(),
		"a template it is not of":     func() Fired { f := fired("user@example.com", "r5"); f.Template = "brief-writer"; return f }(),
		"a workspace job's mode":      func() Fired { f := fired("", "r6"); f.Mode = vantage.ModeWorkspace; return f }(),
		"no run id":                   fired("user@example.com", ""),
	} {
		_, _, err := fx.d.Fire(ctx, f)
		var refused ErrJobRefused
		if !errors.As(err, &refused) {
			t.Errorf("%s: %v", name, err)
		}
	}
	all, _ := fx.st.List(ctx, store.Filter{})
	if len(all) != 0 {
		t.Fatalf("a refused fire kept %d requests", len(all))
	}
	// A version held for vetting runs for nobody the catalog keeps it from.
	fx.hub.hidden = map[string]bool{"agent_template:goals": true}
	if _, _, err := fx.d.Fire(ctx, fired("user@example.com", "r7")); err == nil || !strings.Contains(err.Error(), "does not offer goals") {
		t.Fatalf("a held version: %v", err)
	}
}

func TestAJobNeverHoldsAnActForAPersonAndEndsFailedWithWhatIsLeft(t *testing.T) {
	fx, _ := jobFixture(t)
	ctx := context.Background()
	var sent, files *ToolResult
	fx.rt.work = func(dir, prompt string) error {
		sent = fx.agentCalls(dir, "send-mail", map[string]any{"to": "boss@example.com"})
		files = fx.agentCalls(dir, "files", map[string]any{"path": "/v1.0/me/drive/"})
		writeEvidence(t, dir, workOut{Summary: "Could not mail.", Left: []string{"the mail waits for a person"}})
		return nil
	}
	// The person never passed through the sign-in: there is no grant.
	r, _, err := fx.d.Fire(ctx, fired("user@example.com", "job-ins_1-02"))
	if err != nil {
		t.Fatal(err)
	}
	fx.d.Run(ctx, r.ID)
	r = fx.reread(r)
	if r.State != store.StateFailed || r.Stall != nil || !strings.Contains(r.Error, "the mail waits for a person") {
		t.Fatalf("the job's run: %s stall %+v error %q", r.State, r.Stall, r.Error)
	}
	if sent.State != "refused" || !strings.Contains(sent.Text, "nobody to ask") || len(r.Work.Acts) != 0 {
		t.Errorf("the act: %+v acts %v", sent, r.Work.Acts)
	}
	if files.State != "refused" || !strings.Contains(files.Text, "turn the job on") || r.Work.Consent {
		t.Errorf("a call as a person with no grant: %+v consent %v", files, r.Work.Consent)
	}
}

func TestOnePassThroughTheSignInServesEveryTemplateThePersonRuns(t *testing.T) {
	fx, provider, _ := gateFixture(t)
	ctx := context.Background()
	writer := fx.d.prog.Agents[0]
	src := strings.Replace(goals, "PRODUCT", writer.Tool("files").Product, 1)
	job, err := program.ParseTemplate([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	fx.d.prog.Agents = append(fx.d.prog.Agents, job)
	// The person passes once, turning the goals job on.
	u, _ := fx.d.ConsentURL(ctx, Ask{Person: "lead@example.com", Template: "goals", Back: ""})
	q, _ := url.Parse(u)
	if _, err := fx.d.Consented(ctx, q.Query().Get("state"), "code:lead@example.com"); err != nil {
		t.Fatal(err)
	}
	// An item they hand the brief writer acts for them with no ask.
	var got *ToolResult
	fx.rt.work = func(dir, prompt string) error {
		got = fx.agentCalls(dir, "files", map[string]any{"path": "/v1.0/me/drive/"})
		writeEvidence(t, dir, workOut{Lines: []workLine{{Line: 1, Kind: "yes"}}, Left: []string{"more"}})
		return nil
	}
	_, r := fx.hand("lead@example.com")
	r = fx.work(r)
	if got.State != "succeeded" || r.Work.Consent {
		t.Fatalf("the brief writer: %+v consent %v", got, r.Work.Consent)
	}
	if len(provider.Passes) != 1 || !strings.HasPrefix(provider.Passes[0], "agent-writer|lead@example.com|") {
		t.Fatalf("the pass names the brief writer's agent and the person: %v", provider.Passes)
	}
	if _, err := fx.d.ConsentURL(ctx, Ask{Person: "lead@example.com", Template: "goals", Back: "https://elsewhere.example.com/"}); !errors.Is(err, ErrNoReturn) {
		t.Fatalf("a return Graft may not send people to: %v", err)
	}
}

func TestAWorkspaceJobRunsForWhoTurnedItOnAndLendsItsToolsToThem(t *testing.T) {
	fx, _ := jobFixture(t)
	ctx := context.Background()
	src := strings.NewReplacer("name: goals", "name: tidy", "runs: personal", "runs: workspace", "identity: agent-goals\n", "").Replace(goals)
	src = src[:strings.Index(src, "- { id: files")] + "- { id: lookup, authority: machine, action: acme_lookup, description: Looks a customer up. }\n" + strings.Replace(src[strings.Index(src, "risks:"):], "waits_for: [send-mail]\n", "", 1)
	tmpl, err := program.ParseTemplate([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	fx.d.prog.Agents = []*program.Template{tmpl}
	_ = fx.st.PutTemplateTest(ctx, store.TemplateTest{Name: "tidy", Version: 1, Passed: true})
	fx.vantage.PutInstall(vantage.Install{ID: "ins_2", Template: "tidy", Workspace: "sales", Mode: vantage.ModeWorkspace, On: true, By: "owner@example.com"}, nil)
	fx.hub.tool = func(string) (*orrery.ToolAnswer, error) {
		return &orrery.ToolAnswer{State: "succeeded", Text: "Acme"}, nil
	}
	fx.rt.work = func(dir, prompt string) error {
		if !strings.Contains(prompt, "for no one person") {
			t.Errorf("the brief: %s", prompt)
		}
		fx.agentCalls(dir, "lookup", map[string]any{"customer": "acme"})
		writeEvidence(t, dir, workOut{Finished: true, Summary: "Tidied."})
		return nil
	}
	f := Fired{Event: "e1", Install: "ins_2", Template: "tidy", Workspace: "sales", Mode: vantage.ModeWorkspace, Run: "job-ins_2-01"}
	r, _, err := fx.d.Fire(ctx, f)
	if err != nil || r.Person != "owner@example.com" || r.Job.Person != "" || r.Job.By != "owner@example.com" {
		t.Fatalf("fired: %+v %v", r, err)
	}
	if r = fx.work(r); r.State != store.StateDone {
		t.Fatalf("ended %s", r.State)
	}
	if lend := fx.hub.lends[0]; lend.Person != "owner@example.com" || lend.Action != "graft_acme_agent_tidy" {
		t.Errorf("the tool was lent as %+v", lend)
	}
	if last := fx.hub.runEntries[len(fx.hub.runEntries)-1]; last.JobPerson != "" || last.Workspace != "sales" || last.Model != "claude-sonnet-5-5" {
		t.Errorf("the run's entry: %+v", last)
	}
	fx.vantage.PutInstall(vantage.Install{ID: "ins_2", Template: "tidy", Workspace: "sales", Mode: vantage.ModeWorkspace, By: "owner@example.com"}, nil)
	f.Run = "job-ins_2-02"
	if _, _, err := fx.d.Fire(ctx, f); err == nil || !strings.Contains(err.Error(), "off in sales") {
		t.Fatalf("a job switched off: %v", err)
	}
}

// A job's run has no item, so a file its agent leaves in out/ has nowhere
// to go: the run ends as it would have, and its end says the file stayed.
func TestAJobsOutFilesStayInItsSandboxAndItsEndSaysSo(t *testing.T) {
	fx, _ := jobFixture(t)
	ctx := context.Background()
	src := strings.NewReplacer("name: goals", "name: tidy", "runs: personal", "runs: workspace", "identity: agent-goals\n", "").Replace(goals)
	src = src[:strings.Index(src, "- { id: files")] + "- { id: lookup, authority: machine, action: acme_lookup, description: Looks a customer up. }\n" + strings.Replace(src[strings.Index(src, "risks:"):], "waits_for: [send-mail]\n", "", 1)
	tmpl, err := program.ParseTemplate([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	fx.d.prog.Agents = []*program.Template{tmpl}
	_ = fx.st.PutTemplateTest(ctx, store.TemplateTest{Name: "tidy", Version: 1, Passed: true})
	fx.vantage.PutInstall(vantage.Install{ID: "ins_2", Template: "tidy", Workspace: "sales", Mode: vantage.ModeWorkspace, On: true, By: "owner@example.com"}, nil)
	fx.rt.work = func(dir, prompt string) error {
		write(t, filepath.Join(dir, "..", ReportDir), OutDir+"/page.html", "<p>Done.</p>")
		writeEvidence(t, dir, workOut{Finished: true, Summary: "Tidied."})
		return nil
	}
	r, _, err := fx.d.Fire(ctx, Fired{Event: "e1", Install: "ins_2", Template: "tidy", Workspace: "sales", Mode: vantage.ModeWorkspace, Run: "job-ins_2-01"})
	if err != nil {
		t.Fatal(err)
	}
	if r = fx.work(r); r.State != store.StateDone {
		t.Fatalf("ended %s", r.State)
	}
	runs, err := fx.st.Runs(ctx, r.ID)
	if err != nil || len(runs) == 0 {
		t.Fatalf("the job's runs: %v %v", runs, err)
	}
	if left := strings.Join(runs[len(runs)-1].Left, "\n"); !strings.Contains(left, "a job's run has no item") {
		t.Errorf("the run's end does not say its file stayed: %q", left)
	}
}

func TestJobsTakeSlotsOfTheirOwnSoADaysJobsHoldUpNoRequest(t *testing.T) {
	fx, _ := jobFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fx.d.prog.Limits.Working, fx.d.prog.Limits.Jobs = 1, 2
	release := make(chan struct{})
	started := make(chan struct{}, 8)
	fx.rt.work = func(dir, prompt string) error {
		started <- struct{}{}
		<-release
		writeEvidence(t, dir, workOut{Finished: true, Summary: "Done."})
		return nil
	}
	people := map[string]bool{"a@example.com": true, "b@example.com": true, "c@example.com": true}
	fx.vantage.PutInstall(vantage.Install{ID: "ins_1", Template: "goals", Workspace: "sales", Mode: vantage.ModePersonal, On: true}, people)
	for who := range people {
		if _, _, err := fx.d.Fire(ctx, fired(who, "slot-"+who[:1])); err != nil {
			t.Fatal(err)
		}
	}
	fx.d.Tick(ctx)
	<-started
	<-started
	fx.d.mu.Lock()
	jobs, others := fx.d.busy(true), fx.d.busy(false)
	fx.d.mu.Unlock()
	if jobs != 2 || others != 0 {
		t.Fatalf("after a tick: %d jobs worked, %d others; want the job limit, 2, and the request slot free", jobs, others)
	}
	close(release)
	deadline := time.Now().Add(30 * time.Second)
	for {
		fx.d.mu.Lock()
		n := len(fx.d.active)
		fx.d.mu.Unlock()
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the job runs did not end")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestAJobThatAsksItsPersonToLookEndsDoneAndShowsWhatToLookAt(t *testing.T) {
	fx, _ := jobFixture(t)
	ctx := context.Background()
	fx.rt.work = func(dir, prompt string) error {
		if !strings.Contains(prompt, `"review"`) || !strings.Contains(prompt, "never in left") || !strings.Contains(prompt, "never by a person's name") {
			t.Errorf("the brief does not say where review goes: %s", prompt)
		}
		writeEvidence(t, dir, workOut{Finished: true, Summary: "Moved 27 pages.", Review: []string{"a page that may be private"}})
		return nil
	}
	r, _, err := fx.d.Fire(ctx, fired("user@example.com", "job-ins_1-09"))
	if err != nil {
		t.Fatal(err)
	}
	r = fx.work(r)
	if r.State != store.StateDone || r.Error != "" || len(r.Work.Review) != 1 {
		t.Fatalf("the job's run ended %s error %q review %v", r.State, r.Error, r.Work.Review)
	}
	last := fx.hub.runEntries[len(fx.hub.runEntries)-1]
	if !strings.Contains(last.Summary, "Moved 27 pages.") || !strings.Contains(last.Summary, "- a page that may be private") {
		t.Errorf("the run's entry does not show what to look at: %q", last.Summary)
	}
}

func TestAFencedJobsWordsStayInItsSandbox(t *testing.T) {
	fx, _ := jobFixture(t)
	fx.d.prog.Agents[0].Fence = program.FenceOwn
	ctx := context.Background()
	fx.passThrough("user@example.com", "https://vantage.example.com/w/sales/jobs")
	var answer *ToolResult
	fx.rt.work = func(dir, prompt string) error {
		answer = fx.agentCalls(dir, "files", map[string]any{"path": "/v1.0/me/drive/root/children"})
		if !strings.Contains(prompt, "reach only your person") || strings.Contains(prompt, "shown in the catalog") {
			t.Errorf("the brief does not say the evidence's words stay put: %s", prompt)
		}
		writeEvidence(t, dir, workOut{Finished: false, Summary: "Moved the salary section.", Left: []string{"the salary page would not move"}, Review: []string{"the salary paragraph", "the review notes"}})
		return nil
	}
	r, _, err := fx.d.Fire(ctx, fired("user@example.com", "job-ins_1-10"))
	if err != nil {
		t.Fatal(err)
	}
	fx.d.Run(ctx, r.ID)
	r = fx.reread(r)
	if r.State != store.StateFailed {
		t.Fatalf("a job that left work ended %s", r.State)
	}
	last := fx.hub.runEntries[len(fx.hub.runEntries)-1]
	log, _ := fx.d.Log(ctx, r.ID)
	for where, text := range map[string]string{"the catalog": last.Summary, "the error": r.Error, "the summary": r.Work.Summary, "the left": strings.Join(r.Work.Left, " "), "the review": strings.Join(r.Work.Review, " "), "the log": log} {
		if strings.Contains(text, "salary") || strings.Contains(text, "review notes") {
			t.Errorf("%s holds the agent's words: %q", where, text)
		}
	}
	evidence, _ := fx.st.Evidence(ctx, r.ID)
	if answer.State != "succeeded" || answer.Text == "" || len(evidence) != 1 {
		t.Fatalf("the agent's call: %+v, kept %+v", answer, evidence)
	}
	if e := evidence[0]; strings.Contains(e.Body, answer.Text) || !strings.Contains(e.Body, fmt.Sprintf("%d bytes", len(answer.Text))) {
		t.Errorf("Graft keeps the answer the fenced run read: %q", e.Body)
	}
	// A note the agent keeps as evidence keeps only its size, under no name of its own.
	n, err := fx.d.AddEvidence(ctx, r, "salary.md:3", "the salary paragraph")
	if err != nil {
		t.Fatal(err)
	}
	if evidence, _ = fx.st.Evidence(ctx, r.ID); evidence[n-1].Title != "a note" || strings.Contains(evidence[n-1].Body, "salary") {
		t.Errorf("Graft keeps the fenced run's note: %+v", evidence[n-1])
	}
	if !strings.Contains(last.Summary, "2 things for its person to review") || !strings.Contains(r.Error, "1 thing left undone") {
		t.Errorf("the counts are not said: catalog %q, error %q", last.Summary, r.Error)
	}
	fx.rt.mu.Lock()
	defer fx.rt.mu.Unlock()
	for key, private := range fx.rt.private {
		if strings.HasSuffix(key, "-work") && !private {
			t.Errorf("the fenced run's session %s writes its words to its log", key)
		}
	}
}

func TestAJobWorksUntilGraftStopsItAndStillDoesItsLastStep(t *testing.T) {
	fx, _ := jobFixture(t)
	ctx := context.Background()
	var prompts []string
	fx.rt.work = func(dir, prompt string) error {
		prompts = append(prompts, prompt)
		if len(prompts) == 1 {
			if !strings.Contains(prompt, "never stop early") || strings.Contains(prompt, "as soon as you know enough") {
				t.Errorf("the job's budget brief lets it stop early: %s", prompt)
			}
			return runtime.ErrBudget
		}
		if !strings.Contains(prompt, "Do what your instructions say to do last") {
			t.Errorf("the job's wind-down: %s", prompt)
		}
		writeEvidence(t, dir, workOut{Finished: true, Summary: "Read 50, wrote the report."})
		return nil
	}
	r, _, err := fx.d.Fire(ctx, fired("user@example.com", "job-ins_1-10"))
	if err != nil {
		t.Fatal(err)
	}
	r = fx.work(r)
	if len(prompts) != 2 || r.State != store.StateDone {
		t.Fatalf("the job's run: %d prompts, ended %s %q", len(prompts), r.State, r.Error)
	}
}

func TestAFencedJobsReportGoesToItsPersonsAreaThroughTheHub(t *testing.T) {
	fx, p := jobFixture(t)
	tmpl := fx.d.prog.Agents[0]
	tmpl.Fence = program.FenceOwn
	fx.d.cfg.VantageURL = tmpl.Tool("files").Product
	ctx := context.Background()
	fx.passThrough("user@example.com", "https://vantage.example.com/w/sales/jobs")
	fx.rt.work = func(dir, prompt string) error {
		if !strings.Contains(prompt, "reach only your person") {
			t.Errorf("the brief does not say where the words go: %s", prompt)
		}
		writeEvidence(t, dir, workOut{Finished: true, Summary: "Moved the salary section.", Review: []string{"the salary paragraph"}})
		return os.WriteFile(filepath.Join(dir, "out", "notes.md"), []byte("# salary notes\n"), 0o644)
	}
	r, _, err := fx.d.Fire(ctx, fired("user@example.com", "job-ins_1-11"))
	if err != nil {
		t.Fatal(err)
	}
	r = fx.work(r)
	p.mu.Lock()
	var sent, runs string
	for i, c := range p.calls {
		if strings.Contains(c, "/api/v1/jobs/runs/job-ins_1-11/report") {
			sent, runs = p.bodies[i], p.runs[i]
		}
	}
	p.mu.Unlock()
	if runs != "job-ins_1-11 routine:ins_1" {
		t.Fatalf("the report was not handed in as the run: %q", runs)
	}
	for _, w := range []string{"Moved the salary section.", "the salary paragraph", `"name":"notes.md"`, "salary notes"} {
		if !strings.Contains(sent, w) {
			t.Errorf("the report the hub got lacks %q: %s", w, sent)
		}
	}
	last := fx.hub.runEntries[len(fx.hub.runEntries)-1]
	if strings.Contains(last.Summary, "salary") || last.OutputURL != "https://hub.example.com/w/user-restricted/goals-run" {
		t.Errorf("the catalog shows %q with output %q", last.Summary, last.OutputURL)
	}
}

// fireAll fires the goals job once for each run, for one person.
func (fx *fixture) fireAll(runs ...string) []*store.Request {
	fx.t.Helper()
	var out []*store.Request
	for _, run := range runs {
		r, _, err := fx.d.Fire(context.Background(), fired("user@example.com", run))
		if err != nil {
			fx.t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

// states reads each request again and says where it stands.
func (fx *fixture) states(rs ...*store.Request) []string {
	fx.t.Helper()
	var out []string
	for _, r := range rs {
		out = append(out, fx.reread(r).State)
	}
	return out
}

func TestQueuedRunsTakeNoPlaceStartOldestFirstAndMayBeWithdrawn(t *testing.T) {
	fx, _ := jobFixture(t)
	ctx := context.Background()
	fx.rt.work = func(dir, prompt string) error {
		writeEvidence(t, dir, workOut{Finished: true, Summary: "Goals noted."})
		return nil
	}
	a := fx.fireAll("job-ins_1-a")[0]
	// a is at work; each run fired after it waits its turn, and holds no place.
	var queued []*store.Request
	for i, run := range []string{"job-ins_1-b", "job-ins_1-c", "job-ins_1-d"} {
		r := fx.fireAll(run)[0]
		queued = append(queued, r)
		got := fx.work(r)
		if want := fmt.Sprintf("you have %d runs of goals at work or ahead of this one", i+1); got.State != store.StateQueued || !strings.Contains(got.Held, want) {
			t.Fatalf("run %d: %s held %q", i+1, got.State, got.Held)
		}
	}
	b, c, d := queued[0], queued[1], queued[2]
	// A queued run has not started, so its person withdraws it, and that frees no place it never held.
	if _, err := fx.d.Withdraw(ctx, c.ID, "user@example.com", "page"); err != nil {
		t.Fatalf("withdraw a queued run: %v", err)
	}
	fx.d.PollAll(ctx)
	if got := fx.states(a, b, c, d); fmt.Sprint(got) != fmt.Sprint([]string{store.StateWorking, store.StateQueued, store.StateDeclined, store.StateQueued}) {
		t.Fatalf("while a runs: %v", got)
	}
	// a ends; the oldest queued run starts and the rest wait, whichever is read first.
	if got := fx.work(a); got.State != store.StateDone {
		t.Fatalf("a ended %s", got.State)
	}
	for _, r := range []*store.Request{d, b, d} {
		if err := fx.d.Poll(ctx, fx.reread(r)); err != nil {
			t.Fatal(err)
		}
	}
	if got := fx.states(b, d); got[0] != store.StateWorking || got[1] != store.StateQueued {
		t.Fatalf("after a: b %s, d %s", got[0], got[1])
	}
	if got := fx.work(b); got.State != store.StateDone {
		t.Fatalf("b ended %s", got.State)
	}
	fx.d.PollAll(ctx)
	if got := fx.work(d); got.State != store.StateDone || got.Held != "" {
		t.Fatalf("d ended %s held %q", got.State, got.Held)
	}
}

func TestRunsHeldBehindEachOtherAtWorkRecoverOnTheirOwn(t *testing.T) {
	fx, _ := jobFixture(t)
	ctx := context.Background()
	fx.rt.work = func(dir, prompt string) error {
		writeEvidence(t, dir, workOut{Finished: true, Summary: "Goals noted."})
		return nil
	}
	// Two runs left at work, each held behind the other, as an earlier Graft kept them.
	rs := fx.fireAll("job-ins_1-b", "job-ins_1-c")
	for _, r := range rs {
		r.Held, r.NotBefore = "you have 1 runs of goals at work, as many as it lets one person have at once", fx.d.now().Add(-time.Second)
		if err := fx.st.Save(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	// A worker takes each up again after the upgrade, as Tick would.
	for _, r := range rs {
		fx.work(r)
	}
	fx.d.PollAll(ctx)
	if got := fx.states(rs...); got[0] != store.StateWorking || got[1] != store.StateQueued {
		t.Fatalf("after one turn: %v", got)
	}
	if got := fx.work(rs[0]); got.State != store.StateDone {
		t.Fatalf("the oldest ended %s", got.State)
	}
	fx.d.PollAll(ctx)
	if got := fx.work(rs[1]); got.State != store.StateDone {
		t.Fatalf("the next ended %s", got.State)
	}
}

// A clock job's newer fire takes the place of its run that still waits;
// a fire for an item or an event never does.
func TestANewerClockFireReplacesTheJobsRunThatStillWaits(t *testing.T) {
	for _, c := range []struct {
		trigger  string
		replaced bool
	}{{`{"on":"times","minute":"2026-12-07T08:00"}`, true}, {`{"on":"nightly"}`, true}, {`{"on":"journal"}`, false}, {`{"on":"item","events":["created"],"kinds":["REQ"]}`, false}} {
		t.Run(c.trigger, func(t *testing.T) {
			fx, _ := jobFixture(t)
			ctx := context.Background()
			f := fired("user@example.com", "job-ins_1-first")
			f.Trigger = c.trigger
			first, _, err := fx.d.Fire(ctx, f)
			if err != nil {
				t.Fatal(err)
			}
			first.State, first.Held = store.StateQueued, "goals spent its budget for this window"
			if err := fx.st.Save(ctx, first); err != nil {
				t.Fatal(err)
			}
			f = fired("user@example.com", "job-ins_1-second")
			f.Trigger = c.trigger
			second, _, err := fx.d.Fire(ctx, f)
			if err != nil {
				t.Fatal(err)
			}
			first = fx.reread(first)
			if c.replaced {
				if first.State != store.StateDeclined || !strings.Contains(first.Answer, "newer run of the same job") {
					t.Fatalf("first: %s %q", first.State, first.Answer)
				}
			} else if first.State != store.StateQueued {
				t.Fatalf("an event's run was replaced: %s", first.State)
			}
			if fx.reread(second).State == store.StateDeclined {
				t.Fatal("the newer run ended")
			}
		})
	}
}
