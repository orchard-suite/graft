package desk

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"net/url"
	"path/filepath"
	"strings"

	kit "github.com/orchard-suite/platformkit/v3/annals"

	"github.com/orchard-suite/graft/internal/annals"
	"github.com/orchard-suite/graft/internal/config"
	"github.com/orchard-suite/graft/internal/hub"
	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/runtime"
	"github.com/orchard-suite/graft/internal/shell"
	"github.com/orchard-suite/graft/internal/store"
)

// serves says why a template's version does not serve the person yet, or
// nothing when it does (GRF-5009): a released version serves its first
// group alone until its test tasks pass, and then everyone it lets hand it
// work.
func (d *Desk) serves(ctx context.Context, t *program.Template, person string) (string, error) {
	if t.Live() {
		// A live template has no agent of its own, so no tests to pass:
		// the catalog's vetting is what holds a new version (ORC-0063).
		return "", nil
	}
	res, err := d.store.TemplateTest(ctx, t.Name, t.Version)
	if err != nil {
		return "", err
	}
	if res != nil && res.Passed {
		return "", nil
	}
	if len(t.Release) > 0 {
		ok, err := d.hub.Admits(ctx, person, t.Release)
		if err != nil || ok {
			return "", err
		}
	}
	// The refusal says why the tests have not passed, so whoever reads it
	// needs no log (GRF-6010).
	return fmt.Sprintf("version %d of %s serves only its first group until its test tasks pass; its tests: %s", t.Version, t.Name, testState(res)), nil
}

// catalogMark names the mark that keeps which version of a template Graft
// last wrote to the catalog, and reachMark the mark of that version's reach.
func catalogMark(template string) string { return "catalog:" + template }
func reachMark(template string) string   { return "catalog-reach:" + template }

// reachSum is a template's reach as a mark's number.
func reachSum(t *program.Template) int64 {
	h := fnv.New64a()
	h.Write([]byte(t.Reaches()))
	return int64(h.Sum64() >> 1)
}

// DeclareTemplates writes each template as its catalog entry. A new
// template, or a version whose reach differs from the one Graft last wrote,
// is marked to vet again, so a hub that holds the blueprint keeps it to its
// vetting audience until a person releases it (ORY-2005, GRF-5016). Any
// other version is written unmarked, with whether its tests passed: they
// gate it from everyone until they pass.
func (d *Desk) DeclareTemplates(ctx context.Context) error {
	for _, t := range d.prog.Agents {
		was, err := d.store.Mark(ctx, catalogMark(t.Name))
		if err != nil {
			return err
		}
		res, err := d.store.TemplateTest(ctx, t.Name, t.Version)
		if err != nil {
			return err
		}
		reach, err := d.store.Mark(ctx, reachMark(t.Name))
		if err != nil {
			return err
		}
		sum := reachSum(t)
		// A version written before Graft kept its reach is vetted again
		// only when its version moved.
		vet := was == 0 || (reach != 0 && reach != sum) || (reach == 0 && was != int64(t.Version))
		started, err := d.store.Mark(ctx, startMark(t.Name))
		if err != nil {
			return err
		}
		recorded, err := d.store.Mark(ctx, recordMark(d.prog.AgentSandboxAction()))
		if err != nil {
			return err
		}
		e := hub.Entry{Tested: testState(res), Setup: d.setup(t, res, started, recorded)}
		if t.Live() {
			e.Tested = "none: it has no agent of its own to test"
		} else if d.cfg.Sandbox == config.SandboxAgent {
			e.Sandbox = t.SandboxTemplate(d.cfg.SandboxTemplate)
		}
		if err := d.hub.PutTemplate(ctx, t, e, vet); err != nil {
			return err
		}
		if was != int64(t.Version) || reach != sum {
			if err := d.store.SetMark(ctx, catalogMark(t.Name), int64(t.Version)); err != nil {
				return err
			}
			if err := d.store.SetMark(ctx, reachMark(t.Name), sum); err != nil {
				return err
			}
		}
		if vet {
			d.log.Info("template written to the catalog to be vetted", "template", t.Key())
		}
	}
	// A template set aside says why on its entry, unless one of its name
	// runs: then the second file is only in the log (GRF-6009).
	for _, b := range d.prog.Broken {
		if d.prog.Template(b.Name) != nil {
			continue
		}
		if err := d.hub.SetAside(ctx, b); err != nil {
			return err
		}
	}
	return nil
}

// KeepTemplates runs the test tasks of each template version that has
// none kept yet, and keeps how each went: a version serves everyone only
// once they pass. It writes every template's catalog entry first, so a
// new template's sandbox can be asked on it and an entry says what the
// catalog's links say now, and again after any test it tried, so the
// entry says how that went.
func (d *Desk) KeepTemplates(ctx context.Context) {
	if err := d.DeclareTemplates(ctx); err != nil {
		d.log.Warn("templates not written to the catalog", "error", err)
	}
	if !d.testTemplates(ctx) || ctx.Err() != nil {
		return
	}
	if err := d.DeclareTemplates(ctx); err != nil {
		d.log.Warn("templates not written to the catalog", "error", err)
	}
}

// testTemplates tests each version not yet tested, and says whether it
// tried any.
func (d *Desk) testTemplates(ctx context.Context) (tried bool) {
	if !d.testing.TryLock() {
		// An admin's ask runs now; this pass tests what is left next time.
		return false
	}
	defer d.testing.Unlock()
	for _, t := range d.prog.Agents {
		if t.Live() {
			continue
		}
		res, err := d.store.TemplateTest(ctx, t.Name, t.Version)
		if err != nil {
			d.log.Error("template tests not read", "template", t.Key(), "error", err)
			continue
		}
		if res.Ran() {
			continue
		}
		tried = true
		got, err := d.testTemplate(ctx, t)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			// The sandbox, its session, or its run failed, not the
			// template: no result is kept, so the next pass tests it
			// again, and every copy says why meanwhile.
			d.log.Warn("template not tested; trying again on the next pass", "template", t.Key(), "error", err)
			d.keepUnstarted(ctx, t, err)
			continue
		}
		if err := d.store.PutTemplateTest(ctx, got); err != nil {
			d.log.Error("template tests not kept", "template", t.Key(), "error", err)
			continue
		}
		if got.Passed {
			d.log.Info("template tested", "template", t.Key(), "passed", true, "tasks", len(got.Tasks))
		} else {
			// The log names what each task lacked, never what the agent wrote.
			d.log.Warn("template tests failed", "template", t.Key(), "tasks", len(got.Tasks), "lacked", testLacked(&got))
		}
	}
	return tried
}

// AskTest keeps an admin's ask to run a template version's tests again
// (GRF-2011). The lead runs it on its next tick.
func (d *Desk) AskTest(ctx context.Context, name, by string) error {
	t := d.prog.Template(name)
	if t == nil || t.Live() {
		return ErrNoTests
	}
	return d.store.AskTemplateTest(ctx, store.TestAsk{Name: t.Name, Version: t.Version, By: by, At: d.now().UTC()})
}

// ErrNoTests is an ask for the tests of a template Graft does not hold,
// or of one that runs live and has none.
var ErrNoTests = errors.New("no such template has tests to run")

// TestAsked runs, one at a time and beside the lead's other work, the tests
// an admin asked to run again. Its result is kept as any pass's is, so a
// version whose tests now fail stops serving everyone (GRF-5009).
func (d *Desk) TestAsked(ctx context.Context) {
	asks, err := d.store.TemplateTestAsks(ctx)
	if err != nil {
		d.log.Error("asked template tests not read", "error", err)
		return
	}
	var next *store.TestAsk
	for i := range asks {
		if asks[i].Error == "" {
			next = &asks[i]
			break
		}
	}
	if next == nil || !d.testing.TryLock() {
		return
	}
	d.workers.Add(1)
	go func(a store.TestAsk) {
		defer d.workers.Done()
		defer d.testing.Unlock()
		t := d.prog.Template(a.Name)
		if t == nil || t.Version != a.Version || t.Live() {
			// The version is gone since it was asked: nothing runs it.
			if err := d.store.DropTemplateTestAsk(ctx, a.Name, a.Version); err != nil {
				d.log.Error("template test ask not dropped", "template", a.Name, "error", err)
			}
			return
		}
		d.log.Info("template tests asked again", "template", t.Key())
		got, err := d.testTemplate(ctx, t)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			d.log.Warn("asked template tests could not run", "template", t.Key(), "error", err)
			d.keepUnstarted(ctx, t, err)
			if err := d.store.FailTemplateTestAsk(context.WithoutCancel(ctx), a.Name, a.Version, clip(firstLine(err.Error()), 200)); err != nil {
				d.log.Error("template test ask not kept", "template", t.Key(), "error", err)
			}
			return
		}
		if err := d.store.PutTemplateTest(ctx, got); err != nil {
			d.log.Error("template tests not kept", "template", t.Key(), "error", err)
			return
		}
		if err := d.store.DropTemplateTestAsk(ctx, a.Name, a.Version); err != nil {
			d.log.Error("template test ask not dropped", "template", t.Key(), "error", err)
		}
		d.log.Info("template tested", "template", t.Key(), "passed", got.Passed, "tasks", len(got.Tasks), "asked", true)
		if err := d.DeclareTemplates(ctx); err != nil {
			d.log.Warn("templates not written to the catalog", "error", err)
		}
	}(*next)
}

// keepUnstarted keeps why a version's tests could not start, so every
// copy's entry and refusal say it (GRF-6010). A version whose tests ran keeps
// their result.
func (d *Desk) keepUnstarted(ctx context.Context, t *program.Template, err error) {
	ctx = context.WithoutCancel(ctx)
	if res, rerr := d.store.TemplateTest(ctx, t.Name, t.Version); rerr != nil || res.Ran() {
		return
	}
	kept := store.TemplateTest{Name: t.Name, Version: t.Version, At: d.now().UTC(), Unstarted: clip(firstLine(err.Error()), 300)}
	if err := d.store.PutTemplateTest(ctx, kept); err != nil {
		d.log.Error("why template tests could not start not kept", "template", t.Key(), "error", err)
	}
}

// setup is every piece the estate gives a template, as its entry lists it
// (GRF-6010): each with whether Graft found it, and how to give it. Graft
// grants none of them itself.
func (d *Desk) setup(t *program.Template, res *store.TemplateTest, started, recorded int64) string {
	if t.Live() {
		return "Nothing: a live template's tools are called by the hub's own agent, through the tool door or as the person."
	}
	var lines []string
	line := func(state, piece string) { lines = append(lines, "- **"+state+"**: "+piece) }
	switch {
	case t.Job() && t.HubTools():
		line("found", fmt.Sprintf("its agent signs in with the token in `%s`, made in the hub with `workspace: installs`.", filepath.Join(d.cfg.AgentTokenDir, t.Name)))
	case !t.Job():
		line("found", fmt.Sprintf("its agent signs in with the token in `%s`, made in the hub for the template's own agent.", filepath.Join(d.cfg.AgentTokenDir, t.Name)))
	}
	if d.cfg.Sandbox == config.SandboxAgent {
		// The newest start of its sandbox, a test's, a job's, or a run's,
		// says what it found; the newest ask of its record says the other.
		sandbox, access := "not checked yet", "not checked yet"
		switch started {
		case startedFine:
			sandbox = "found"
		case startLackedSandbox:
			sandbox = "missing"
		}
		switch recorded {
		case recordTaken:
			access = "found"
		case recordRefused:
			access = "missing"
		}
		namespace := "Graft's own namespace"
		if d.cfg.SandboxNamespace != "" {
			namespace = "the namespace `" + d.cfg.SandboxNamespace + "`"
		}
		line(sandbox, fmt.Sprintf("%s has the SandboxTemplate `%s`, lets this Graft's service account make a Sandbox from it, and admits the image `%s`.", namespace, t.SandboxTemplate(d.cfg.SandboxTemplate), t.Image))
		line(access, fmt.Sprintf("the action `%s` lets this Graft's machine token ask it, with no approval, so the catalog takes each sandbox's record. Given once, for every template. A sandbox starts without it.", d.prog.AgentSandboxAction()))
		if res != nil && res.Unstarted != "" {
			lines = append(lines, "", "The last try could not start: "+res.Unstarted)
		}
	}
	for _, tool := range t.Tools {
		if tool.Authority == program.AsMachine {
			line("the hub's to judge", fmt.Sprintf("the tool `%s` calls the action `%s` through the tool door. The access of `%s` lets in who its runs are for, and carries the tier of `%s`. The hub judges each call; a call it refuses is listed on the run's entry.", tool.ID, tool.Action, d.prog.TemplateAction(t.Name), tool.Action))
		}
	}
	if len(lines) == 0 {
		return "Nothing beyond the file."
	}
	return strings.Join(lines, "\n")
}

// testState is how a version's tests went, as its catalog entry says it:
// passed, not yet run, or failed with each failed task's reason.
func testState(res *store.TemplateTest) string {
	switch {
	case res == nil:
		return "not yet run"
	case res.Unstarted != "":
		return "not yet run: the last try could not start: " + res.Unstarted
	case res.Passed:
		return "passed"
	}
	why := res.Why()
	if len(why) == 0 {
		return "failed"
	}
	return "failed: " + strings.Join(why, "; ")
}

// testLacked is what each failed task lacked, for the log.
func testLacked(res *store.TemplateTest) string {
	var out []string
	for i, task := range res.Tasks {
		switch {
		case task.Error != "":
			out = append(out, fmt.Sprintf("task %d: %s", i+1, task.Error))
		case !task.Passed:
			out = append(out, fmt.Sprintf("task %d: %s", i+1, strings.Join(task.Missing, ", ")))
		}
	}
	return strings.Join(out, "; ")
}

// testAnswerMax is how much of a failed task's answer is kept.
const testAnswerMax = 400

// testPrompt is what a test task's agent is told: its template's
// instructions, the task, and that a test lends no tool. A test acts for
// nobody, so no tool may act as a person or reach a workspace; the agent
// is told which tools its runs have, and says what it would do with each.
func testPrompt(t *program.Template, task string) string {
	var b strings.Builder
	b.WriteString(strings.TrimSpace(t.Instructions))
	b.WriteString("\n\n## Test task\n\nThis is a test of your template. It acts for nobody, so it lends you no tool")
	if tools := templateTools(t).Tools; len(tools) > 0 {
		b.WriteString(": do not call `graft tool`, and do not try to reach any of them another way. Your runs have these tools:\n\n")
		for _, tool := range tools {
			fmt.Fprintf(&b, "- `%s`: %s\n", tool.ID, tool.Description)
		}
		b.WriteString("\nWhere your instructions say to call one, or to read something only a tool reads, say which tool you would call, with what, and what you would do with its answer.")
	} else {
		b.WriteString(".")
	}
	b.WriteString("\n\n" + task + "\n\nWrite your whole answer in " + outDir + "/answer.md, in plain words.")
	return b.String()
}

// testTemplate runs each test task of a template's version in a sandbox
// of its image, with its instructions and model and no tools, and checks
// each answer holds every word it must. A failed task keeps how its answer
// began, and the result names the tools the test lent none of. Each prompt is kept with what it
// spent, under the template. An error is a fault of what runs the tests
// (the session, the sandbox, the runtime), never of the template, so it
// is no result.
func (d *Desk) testTemplate(ctx context.Context, t *program.Template) (store.TemplateTest, error) {
	res := store.TemplateTest{Name: t.Name, Version: t.Version, At: d.now().UTC(), Passed: true}
	for _, tool := range templateTools(t).Tools {
		res.Unlent = append(res.Unlent, tool.ID)
	}
	id := fmt.Sprintf("test-%s-%d", t.Name, t.Version)
	home := filepath.Join(d.cfg.WorkDir, "tests", id)
	fail := func(err error) (store.TemplateTest, error) {
		return store.TemplateTest{}, err
	}
	secret, err := d.openSession(ctx, store.TemplateRequest(t.Name))
	if err != nil {
		return fail(err)
	}
	defer d.store.CloseSession(context.WithoutCancel(ctx), HashSecret(secret))
	box, err := d.openBox(ctx, BoxFor{Request: id, Stage: "test", Key: "graft-" + id, Home: home, Image: t.Image, Template: t.Name, Secret: secret, Reach: t.Reach, For: t.Owner, Entity: program.TemplateEntity(t.Name)}, t)
	if err != nil {
		return fail(err)
	}
	if box.Address != "" {
		if err := d.store.BindSession(ctx, HashSecret(secret), box.Address); err != nil {
			box.Close(context.WithoutCancel(ctx))
			return fail(err)
		}
	}
	d.holdLoose(box.Run)
	defer func() {
		box.Close(context.WithoutCancel(ctx))
		d.letGoLoose(box.Run)
	}()
	dir := filepath.Join(home, "work")
	if _, err := box.WS.Run(ctx, io.Discard, cmdMkdir(d.cfg.WorkDir, filepath.Join(dir, outDir))); err != nil {
		return fail(err)
	}
	answer := filepath.Join(dir, outDir, "answer.md")
	for i, task := range t.Tests {
		_, _ = box.WS.Run(ctx, io.Discard, shell.Cmd{Dir: dir, Args: []string{"rm", "-f", answer}})
		s := runtime.Session{Dir: dir, Key: fmt.Sprintf("graft-%s-%d", id, i+1), Model: t.Model, MaxTurns: workTurns, Timeout: t.RunLives(), Budget: t.Budget.Run,
			Prompt: testPrompt(t, task.Task) + sessionEnds}
		s.Token = secret
		if err := d.holdBudget(ctx, store.TemplateRequest(t.Name), s.Budget); err != nil {
			return fail(err)
		}
		before := d.gateCounted(ctx, store.TemplateRequest(t.Name))
		use, runErr := box.RT.Run(ctx, s, io.Discard)
		if spent := d.releaseBudget(ctx, store.TemplateRequest(t.Name)); spent != "" {
			runErr = runtime.ErrBudget
		}
		_ = box.RT.Stop(context.WithoutCancel(ctx), s.Key)
		outcome, why := agentEnd(ctx, box, runErr)
		a := agentRunOf(store.TemplateRequest(t.Name), agentPart{stage: store.SpendWork, round: t.Version, try: i + 1}, s, use, outcome, why)
		d.byGate(context.WithoutCancel(ctx), &a, before, d.gateCounted(ctx, store.TemplateRequest(t.Name)))
		if err := d.store.AddAgentRun(context.WithoutCancel(ctx), &a); err != nil {
			d.log.Error("agent run not kept", "template", t.Key(), "error", err)
		}
		if runErr != nil && !errors.Is(runErr, runtime.ErrBudget) && !errors.Is(runErr, runtime.ErrTimeout) {
			return fail(fmt.Errorf("task %d: %w", i+1, runErr))
		}
		tt := store.TaskTest{Passed: true}
		w := &capWriter{max: maxOut}
		if err := box.WS.Get(ctx, answer, w); err != nil {
			tt = store.TaskTest{Error: "no answer was written"}
			if runErr != nil {
				tt.Error += ": " + clip(firstLine(runErr.Error()), 200)
			}
		} else {
			got := strings.ToLower(w.buf.String())
			for _, want := range task.Expect {
				if !strings.Contains(got, strings.ToLower(want)) {
					tt.Passed = false
					tt.Missing = append(tt.Missing, want)
				}
			}
			if !tt.Passed {
				tt.Answer = clip(strings.Join(strings.Fields(w.buf.String()), " "), testAnswerMax)
			}
		}
		res.Passed = res.Passed && tt.Passed
		res.Tasks = append(res.Tasks, tt)
	}
	return res, nil
}

// modelFor is the model a change run uses: its template's, or Graft's own
// for the stage.
func (d *Desk) modelFor(r *store.Request, own string) string {
	if t := d.prog.Template(templateOf(r)); t != nil {
		return t.Model
	}
	return own
}

// instructionsFor are what a change run's template tells its agent first,
// or nothing for Graft's own agent.
func (d *Desk) instructionsFor(r *store.Request) string {
	if t := d.prog.Template(templateOf(r)); t != nil {
		return "## From your template, " + t.Key() + "\n\n" + strings.TrimSpace(t.Instructions) + "\n\n"
	}
	return ""
}

// templateTools are the tools a template's run may call, for the agent.
func templateTools(t *program.Template) ToolList {
	list := ToolList{Default: program.NonProduction, Tools: []ToolInfo{}}
	for _, tool := range t.Tools {
		if tool.HubOnly {
			// Its answer is the hub's alone: no agent is offered it.
			continue
		}
		inputs := map[string]map[string]any{}
		for name, what := range tool.Inputs {
			inputs[name] = map[string]any{"description": what}
		}
		list.Tools = append(list.Tools, ToolInfo{ID: tool.ID, Title: tool.ID, Description: tool.Brief(), Tier: tool.Authority, Inputs: inputs, Environments: []string{program.NonProduction}, Product: productHost(&tool), Changes: tool.Changes})
	}
	return list
}

// productHost is the host of the product a tool that acts as the person
// calls, and nothing for any other tool.
func productHost(tool *program.TemplateTool) string {
	if tool.Authority != program.AsPerson || tool.Product == "" {
		return ""
	}
	u, err := url.Parse(tool.Product)
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Host
}

// shapeOf names one call by its tool and its inputs, so an act a person
// allowed is let through once for exactly what they read.
func shapeOf(tool string, inputs map[string]any) (string, string) {
	raw, _ := json.Marshal(inputs)
	sum := sha256.Sum256(append([]byte(tool+"\x00"), raw...))
	return hex.EncodeToString(sum[:]), clip(string(raw), 1000)
}

// callTemplateTool calls one of a template's tools for a work run (GRF-5009,
// GRF-2009). An act that cannot be undone, that sends something out, or
// that the template holds, waits for the person: the call is kept as an act
// and answers that it waits, until the person allows that act, which lets
// exactly that call through once. A tool that acts as a machine identity
// goes through the hub's tool door, lent to the person and judged on the
// template's action; the hub checks the tier on every call.
func (d *Desk) callTemplateTool(ctx context.Context, r *store.Request, t *program.Template, id string, inputs map[string]any) (*ToolResult, error) {
	tool := t.Tool(id)
	if tool == nil || tool.HubOnly {
		// A tool whose answer is the hub's alone is no run's to call.
		return nil, fmt.Errorf("%w: %s", ErrNoTool, id)
	}
	// Annals gets the call's shape: the tool, how it got its authority, the
	// agent, the item, and how it ended, under the person. Never its inputs
	// or its answer.
	step := annals.Step{Verb: "request.tool_called", Items: []kit.Item{{System: "graft", Kind: "tool", ID: t.Name + "/" + id, Access: tool.Authority}},
		Labels: map[string]string{"tool": id, "template": t.Key(), "authority": tool.Authority, "agent": t.Name, "item": item(r), "stage": r.State}}
	if t.ActWaits(tool) && r.Job != nil {
		// A job has nobody to ask, so an act that waits for a person is
		// refused, never held (GRF-5010).
		why := "this act waits for a person: " + actHeld + " A job has nobody to ask, so it may not take it."
		step.Outcome, step.Reason = annals.Refused, "the act waits for a person, and a job has nobody to ask"
		n, err := d.store.AddEvidence(ctx, r.ID, toolEvidence("refused"), id+": refused", why)
		if err != nil {
			return nil, err
		}
		d.annals.Post(ctx, r, fmt.Sprintf("e%d", n), step)
		return &ToolResult{Evidence: n, State: "refused", Text: why}, nil
	}
	if t.ActWaits(tool) {
		res, held, err := d.heldAct(ctx, r, t, tool, inputs)
		if err != nil || held {
			if held {
				step.Outcome, step.Reason = annals.Refused, "the act waits for a person"
				d.annals.Post(ctx, r, "act", step)
			}
			return res, err
		}
	}
	if tool.Authority == program.AsPerson || tool.Authority == program.AsHub {
		call, answers := d.callAsPerson, "product"
		if tool.Authority == program.AsHub {
			call, answers = d.callAsHub, "hub"
		}
		res, why, err := call(ctx, r, t, tool, inputs)
		if err != nil {
			return nil, err
		}
		if res.State == "waiting" {
			step.Outcome, step.Reason = annals.Refused, why
			d.annals.Post(ctx, r, "consent", step)
			return res, nil
		}
		title := id + ": " + res.State
		if why != "" {
			step.Outcome, step.Reason = annals.Refused, why
		} else if res.State != "succeeded" {
			step.Outcome, step.Reason = annals.Failed, "the "+answers+" answered with a failure"
		}
		n, err := d.store.AddEvidence(ctx, r.ID, toolEvidence(res.State), title, d.kept(r, res.Text))
		if err != nil {
			return nil, err
		}
		res.Evidence = n
		d.annals.Post(ctx, r, fmt.Sprintf("e%d", n), step)
		return res, nil
	}
	answer, err := d.hub.CallTool(ctx, tool.Action, inputs, hub.Lend{Person: r.Person, Action: d.prog.TemplateAction(t.Name), Entity: program.TemplateEntity(t.Name)})
	if err != nil {
		why := hub.Refused(err)
		if why == "" {
			return nil, err
		}
		step.Outcome, step.Reason = annals.Refused, why
		n, _ := d.store.AddEvidence(ctx, r.ID, toolEvidence("refused"), id+": refused", d.kept(r, why))
		d.annals.Post(ctx, r, fmt.Sprintf("e%d", n), step)
		return &ToolResult{Evidence: n, State: "refused", Text: why}, nil
	}
	n, err := d.store.AddEvidence(ctx, r.ID, toolEvidence(answer.State), id+": "+answer.State, d.kept(r, answer.Text))
	if err != nil {
		return nil, err
	}
	if answer.State != "succeeded" {
		step.Outcome, step.Reason = annals.Failed, "the tool's run ended "+answer.State
	}
	d.annals.Post(ctx, r, fmt.Sprintf("e%d", n), step)
	return &ToolResult{Evidence: n, State: answer.State, Text: answer.Text, Truncated: answer.Truncated}, nil
}

// heldAct holds an act that waits for a person. An act the person allowed
// for exactly these inputs goes ahead once; any other is kept, once, and
// answers that it waits.
func (d *Desk) heldAct(ctx context.Context, r *store.Request, t *program.Template, tool *program.TemplateTool, inputs map[string]any) (*ToolResult, bool, error) {
	release, err := d.lockRequest(ctx, "acts:"+r.ID)
	if err != nil {
		return nil, false, err
	}
	defer release()
	cur, err := d.store.Get(ctx, r.ID)
	if err != nil || cur.Work == nil {
		return nil, false, fmt.Errorf("the run's acts: %v", err)
	}
	shape, shown := shapeOf(tool.ID, inputs)
	acts := cur.Work.Acts
	for i := range acts {
		a := &acts[i]
		if a.Shape != shape || a.Used {
			continue
		}
		if a.Allowed != "" {
			a.Used = true
			return nil, false, d.store.SetActs(ctx, r.ID, acts)
		}
		return waiting(*a), true, nil
	}
	why := actHeld
	a := store.Act{N: len(acts) + 1, Tool: tool.ID, Shape: shape, Inputs: shown, Why: why, At: d.now().UTC()}
	if err := d.store.SetActs(ctx, r.ID, append(acts, a)); err != nil {
		return nil, false, err
	}
	return waiting(a), true, nil
}

func waiting(a store.Act) *ToolResult {
	return &ToolResult{State: "waiting", Text: fmt.Sprintf("Act %d waits for the person: %s Graft asks them on the item when this run ends. Do not try it another way; say in what is left that it waits.", a.N, a.Why)}
}

// actHeld is why an act waits for a person: its template names the tool
// in waits_for, the one hold there is (GRF-2010).
const actHeld = "its template holds every act of this tool for a person."
