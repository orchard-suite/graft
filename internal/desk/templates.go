package desk

import (
	"bytes"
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

	"github.com/orchard-suite/graft/internal/config"
	"github.com/orchard-suite/graft/internal/hub"
	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/runtime"
	"github.com/orchard-suite/graft/internal/shell"
	"github.com/orchard-suite/graft/internal/store"
)

// serves says why a template's version does not serve the person yet, or
// nothing when it does (GRF-5009): a released version serves its first
// group alone until its test tasks pass, and then everyone it lets use it.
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
func reachSum(t *program.Template) int64 { return sumOf(t.Reaches()) }

// handedReachSum is the reach a template had when its reach also named who
// handed it work and what offered it, for one that named neither and names
// no repositories: the same reach, written in the longer form, so such a
// template is not vetted again for the form alone.
func handedReachSum(t *program.Template) int64 {
	if len(t.Repositories) > 0 {
		return -1
	}
	return sumOf(strings.Replace(t.Reaches(), `,"Risks":`, `,"HandedBy":null,"Offered":{"Kinds":null},"Risks":`, 1))
}

func sumOf(text string) int64 {
	h := fnv.New64a()
	h.Write([]byte(text))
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
		vet := was == 0 || (reach != 0 && reach != sum && reach != handedReachSum(t) && reach != sumOf(t.ReachesAsVersioned())) || (reach == 0 && was != int64(t.Version))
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
		if err := d.keepVersion(ctx, t); err != nil {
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
	d.tellTemplates(ctx)
	if !d.testTemplates(ctx) || ctx.Err() != nil {
		return
	}
	d.tellTemplates(ctx)
}

// tellTemplates tells both hubs what Graft's templates are now: the
// conversations' hub, which says who may use each, and the catalog, which
// lists them.
func (d *Desk) tellTemplates(ctx context.Context) {
	d.announce(ctx)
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
		d.tellTemplates(ctx)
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
		image := "the estate's own image"
		if t.Image != "" {
			image = "the image `" + t.Image + "`"
		}
		line(sandbox, fmt.Sprintf("%s has the SandboxTemplate `%s`, lets this Graft's service account make a Sandbox from it, and admits %s.", namespace, t.SandboxTemplate(d.cfg.SandboxTemplate), image))
		line(access, fmt.Sprintf("the action `%s` lets this Graft's machine token ask it, with no approval, so the catalog takes each sandbox's record. Given once, for every template. A sandbox starts without it.", d.prog.AgentSandboxAction()))
		if res != nil && res.Unstarted != "" {
			lines = append(lines, "", "The last try could not start: "+res.Unstarted)
		}
	}
	for _, tool := range t.Tools {
		if tool.Authority == program.AsMachine {
			// A workspace job's machine tool is lent to its own agent, as
			// this Graft's machine token, and needs a hub that lends so
			// (GRF-2018).
			line("the hub's to judge", fmt.Sprintf("the tool `%s` calls the action `%s` through the tool door as the job's own agent. The access of `%s` names this Graft's machine token in a grant, and carries the tier of `%s` in its `tiers`; the hub lends a tool to an agent from Orrery 3.85.0. The hub judges each call; a call it refuses is listed on the run's entry.", tool.ID, tool.Action, d.prog.TemplateAction(t.Name), tool.Action))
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
		b.WriteString(": do not try to reach any of them. Your runs have these tools:\n\n")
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
	model, err := d.testModel(ctx, t)
	if err != nil {
		return fail(err)
	}
	for i, task := range t.Tests {
		_, _ = box.WS.Run(ctx, io.Discard, shell.Cmd{Dir: dir, Args: []string{"rm", "-f", answer}})
		s := runtime.Session{Dir: dir, Key: fmt.Sprintf("graft-%s-%d", id, i+1), Model: model, MaxTurns: workTurns, Timeout: t.RunLives(), Budget: t.Budget.Run,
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

// outDir is where, inside its clone, the investigator writes its verdict
// and its plan. The investigator's clone is never built from or landed.
const outDir = ".graft-out"

func cmdMkdir(root, dir string) shell.Cmd {
	return shell.Cmd{Dir: root, Args: []string{"mkdir", "-p", dir}}
}

// workTurns are the model turns one work run may take.
const workTurns = 400

// capWriter keeps at most max bytes and says when more came.
type capWriter struct {
	buf  bytes.Buffer
	max  int
	over bool
}

// maxOut is the most Graft reads of a verdict or a plan.
const maxOut = 64 << 10

func (w *capWriter) Write(p []byte) (int, error) {
	if room := w.max - w.buf.Len(); room < len(p) {
		w.over = true
		if room > 0 {
			w.buf.Write(p[:room])
		}
		return len(p), nil
	}
	return w.buf.Write(p)
}

// testModel is the model a template's tests run on: its own, or for the
// word strongest the model the hub's estate calls strongest now, since a
// test has no install to answer it.
func (d *Desk) testModel(ctx context.Context, t *program.Template) (string, error) {
	if t.Model != program.Strongest {
		return t.Model, nil
	}
	if d.vantage == nil {
		return "", errors.New("its model is the estate's strongest, and this Graft reads no Vantage hub to say which")
	}
	model, err := d.vantage.Strongest(ctx)
	switch {
	case err != nil:
		return "", fmt.Errorf("read the estate's strongest model: %w", err)
	case model == "":
		return "", errors.New("its model is the estate's strongest, and the hub names none: an admin sets one in the hub's job settings")
	case program.ClaudeModel(model) != nil:
		return "", fmt.Errorf("the estate's strongest model: %w", program.ClaudeModel(model))
	}
	return model, nil
}
