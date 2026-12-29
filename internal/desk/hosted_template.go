package desk

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/orchard-suite/graft/internal/annals"
	"github.com/orchard-suite/graft/internal/host"
	"github.com/orchard-suite/graft/internal/hub"
	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/runtime/claude"
	"github.com/orchard-suite/graft/internal/store"
	"github.com/orchard-suite/graft/internal/vantage"
	kit "github.com/orchard-suite/platformkit/v3/annals"
)

// A conversation on the shared host runs on the agent template its person
// picked (ORC-0077 point 10): Claude Code takes the template's model and
// instructions, and the gate lends it the template's tools, as for a run
// on an item. Its sandbox stays on the estate's own image, whose engine
// runs the runner. With no template it runs as Graft's own agent.

// hostedSession is how the gate names a shared conversation's session.
const hostedSession = "conversation:"

// hostedTemplate is the template a start or a resume names, or nil for
// none: no name, or the agent the shared host's hello names. One this
// Graft does not run is refused.
func (d *Desk) hostedTemplate(name string) (*program.Template, error) {
	if name == "" || name == sharedAgent {
		return nil, nil
	}
	t := d.prog.Template(name)
	switch {
	case t == nil:
		return nil, errors.New("this Graft runs no agent template " + name)
	case t.Live() || t.Base:
		return nil, errors.New("the agent template " + name + " has no agent of its own to run")
	}
	return t, nil
}

// jobRest is how long a job's conversation stands with no turn before its
// sandbox ends. A job never waits on a person (ORC-0077 point 12), so it
// rests soon after its turn: long enough for the brief that follows its
// start, and a message after it opens a fresh sandbox (point 9).
const jobRest = time.Minute

// chatRest is how long a person's chat stands with no turn before its
// sandbox ends. A quiet chat holds a sandbox nobody uses, so it lets it go
// soon: its files and session were kept at its last turn's end, and its
// next message opens a ready sandbox that takes them back (GRF-1008). The
// stray sweep keeps its own, longer wait (GRF-1004).
const chatRest = 2 * time.Minute

// workRest is how long work a turn left running, such as a test run or a
// build, keeps its sandbox: the agent is at work until it ends, and a
// command that never ends must not hold a sandbox for good.
const workRest = 2 * time.Hour

// runnerStart is what a shared conversation's runner starts with: its
// person, its folder and state, its secret, its model and how hard it
// thinks, and its template's
// instructions and served tools, after what its agent must hear of its
// last sandbox, then what the hub's chat that draws its words is, then
// its person's stack (ORC-0080 point 7), held to
// the plugins and skills its person's packs hold where they were read. A
// job's rests after jobRest, a chat's after chatRest.
func (d *Desk) runnerStart(conversation, person, name, secret string, t *program.Template, model, effort, chat, stack string, holds *claude.Holds, job bool) claude.RunnerStart {
	idle := min(d.cfg.SandboxIdle, chatRest)
	if job {
		idle = min(idle, jobRest)
	}
	s := claude.RunnerStart{Person: person, Dir: d.cfg.WorkDir, IdleSeconds: int(idle / time.Second), WorkSeconds: int(workRest / time.Second), Token: secret, State: d.conversationState(), Instructions: d.toldKilled(conversation), Model: model, Effort: effort, Holds: holds}
	var settings [][2]string
	if t != nil {
		s.Instructions += templateInstructions(t)
		served := d.servedOn(t, secret)
		s.Env, s.MCP, s.Kubeconfig, s.Azure, s.Deny = served.Env, served.MCP, served.Kubeconfig, served.Azure, served.Deny
		if served.Azure != nil {
			s.Instructions += azureInstructions(*served.Azure)
		}
		s.Plugins = d.pluginRepositories(t)
		if t.ChangesRepositories() {
			s.Instructions += d.landsItsOwn(t)
			settings, s.Signer = d.lentSigning()
		} else if t.ReachesForge() {
			s.Instructions += d.readsCode(t)
		}
		s.Instructions += servedGitWords(t)
		if t.ChangesRepositories() || t.ServesGitPushes() {
			by := d.commitsAs(person, name, job)
			settings = append(settings, [2]string{"user.name", by.Name}, [2]string{"user.email", by.Email})
		}
	}
	if chat = strings.TrimSpace(chat); chat != "" && !job {
		s.Instructions += chat + "\n\n"
		s.Drawn = true
	}
	if stack = strings.TrimSpace(stack); stack != "" {
		s.Instructions += stack + "\n\n"
		s.Handed = true
	}
	// Every conversation's git reaches the forge through the gate, which
	// lends it to one whose template reaches repositories and tells any
	// other why not.
	s.Env = d.gitEnv(t, secret, s.Env, settings...)
	return s
}

// pluginRepositories are the plugins t's conversations fetch as they start.
func (d *Desk) pluginRepositories(t *program.Template) []claude.PluginRepository {
	if d.forge == nil {
		return nil
	}
	var out []claude.PluginRepository
	for _, p := range t.Plugins {
		out = append(out, claude.PluginRepository{URL: d.forge.CloneURL(p.Repository), Ref: p.Ref})
	}
	return out
}

// commitsAs is whose name a conversation's commits carry: its person's own,
// as on their machine (GRF-2016), or the program's committer for a job,
// which has no person there, and where the hub gave no name.
func (d *Desk) commitsAs(person, name string, job bool) program.Committer {
	name = strings.Join(strings.Fields(name), " ")
	if job || name == "" || person == "" {
		return d.prog.Committer
	}
	return program.Committer{Name: name, Email: person}
}

// landsItsOwn tells a conversation on a template that changes
// repositories how its change reaches the forge (ORC-0077 point 7), and
// which repositories it reaches.
func (d *Desk) landsItsOwn(t *program.Template) string {
	reach := strings.Join(t.Repositories, ", ")
	lends := "the forge's token"
	if t.ForgesAsPerson() {
		reach = d.everyRepository()
		if len(d.prog.Forge.Withheld) > 0 {
			reach += ". You fetch these and never push to them: " + strings.Join(d.prog.Forge.Withheld, ", ")
		}
		lends = "your person's own sign-in at the forge, so it reaches what they may"
		if len(t.Repositories) > 0 {
			lends += ", or the forge's token for " + strings.Join(t.Repositories, ", ")
		}
	}
	return `## How your change lands

You reach ` + reach + `. Clone each one the job needs into its own folder here, and work in it as you would on your person's machine: one conversation carries the whole job, across every repository it touches. You land your own change, the way the repository's own instructions say: its check, its delivery rule, and its landing command. Your git reaches the forge through Graft's gate, which lends each fetch and push ` + lends + `; you hold no forge credential, and need none. git signs with a key the gate holds: release-damnit's landing proof is signed through the SSH agent in your sandbox, and the gate signs nothing else. Clone a repository by its usual address. A call the gate refuses says why: that is final.

` + d.forgeCLIWords(t)
}

// everyRepository names what a conversation that forges as its person
// reaches.
func (d *Desk) everyRepository() string {
	var all []string
	for _, o := range d.prog.Forge.Owners {
		all = append(all, "every repository under "+o)
	}
	for _, r := range d.prog.Repositories {
		all = append(all, r.Path)
	}
	return strings.Join(all, ", ")
}

// readsCode tells a conversation that reads repositories and changes none
// what it reaches, and where a change goes.
func (d *Desk) readsCode(t *program.Template) string {
	return `## The code you can read

You read ` + d.everyRepository() + `, as your person: git fetches through Graft's gate with their own sign-in at the forge, which the gate holds. Clone a repository by its usual address and read it to answer from the code itself. You change none: the gate refuses a push. When your person wants a change, it goes out as a work item, which starts an agent that makes it in a sandbox of its own. A call the gate refuses says why: that is final.

` + d.forgeCLIWords(t)
}

// templateInstructions are what a template tells its agent first.
func templateInstructions(t *program.Template) string {
	return "## From your template, " + t.Key() + "\n\n" + strings.TrimSpace(t.Instructions) + "\n\n"
}

// lendHosted lends a shared conversation's call its template's tool, for
// the person it runs for, as a run on an item is lent it.
func (d *Desk) lendHosted(ctx context.Context, conversation, id, method, at, query string) (*Lent, error) {
	v, err := d.gateViewOf(ctx, conversation)
	if err != nil {
		return nil, err
	}
	t, person, job := v.template, v.person, v.job
	var tool *program.TemplateTool
	if t != nil {
		tool = t.Tool(id)
	}
	if tool == nil || !tool.ServedAt() {
		return nil, fmt.Errorf("%w: %s", ErrNotServed, id)
	}
	if tool.Authority == program.AsMachine {
		return nil, ErrMachineTool
	}
	session := hostedSession + conversation
	r := &store.Run{ID: session, Person: person, State: store.StateWorking, Job: job, Template: &store.TemplateRef{Name: t.Name, Version: t.Version}}
	step := annals.Step{Verb: "conversation.tool_called", Items: []kit.Item{{System: "graft", Kind: "tool", ID: t.Name + "/" + id, Access: tool.Authority}},
		Labels: map[string]string{"tool": id, "template": t.Key(), "authority": tool.Authority, "agent": t.Name, "conversation": conversation, "served": "true"}}
	lent, err := d.lend(ctx, r, t, tool, method, at, query)
	if tool.MCP && err == nil {
		// Annals hears the agent's calls, never the client's talk with
		// the server; a refusal is heard whatever it was.
		rpc, _ := RPCOf(ctx)
		if rpc.Method != "tools/call" {
			return lent, err
		}
		step.Labels["mcp_tool"] = rpc.Name
	}
	if repo, service := servedGitCall(tool, method, at, query); service != "" {
		if err == nil && strings.HasSuffix(at, infoRefs) {
			// A fetch or a push is two calls; Annals gets the one that carries its pack.
			return lent, nil
		}
		step.Labels["repository"], step.Labels["git"] = repo, strings.TrimPrefix(service, "git-")
	}
	d.annals.PostLive(ctx, session, person, d.liveStep(), judged(step, err))
	return lent, err
}

// hostedModel is the model a hosted conversation's runs use: its job's
// install's, read back from the hub, where it names one; for a person's
// own, the one the hub orders for it (an admin's lock, the conversation's
// pick, the person's default, ORC-0080 point 6) where it names one; else
// its template's. The hub answers an install that names the word
// strongest with the model its estate calls strongest now. "default", as
// Claude Code lists it, is no pick.
func (d *Desk) hostedModel(ctx context.Context, t *program.Template, got vantage.Shared) (string, error) {
	model := ""
	if t != nil {
		model = t.Model
	}
	if got.Job == nil && got.Model != "" && got.Model != "default" {
		// The hub's pick is a value Claude Code itself listed, an alias such
		// as opus included, so it is passed as it is.
		return got.Model, nil
	}
	if j := got.Job; j != nil && j.Install != "" {
		in, err := d.vantage.Install(ctx, j.Install, got.Person)
		if err != nil {
			return "", fmt.Errorf("read its install back: %w", err)
		}
		if in.Model != "" {
			model = in.Model
		}
	}
	switch {
	case model == program.Strongest:
		return "", errors.New("its template runs on the estate's strongest model, and the hub names none: an admin sets one in the hub's job settings")
	case model != "":
		if err := d.prog.Serves(t, model); err != nil {
			return "", fmt.Errorf("its model: %w", err)
		}
	}
	return model, nil
}

// jobOf is the install's run a conversation is, as the hub read it back;
// nil for a person's own. A personal job acts for its person, a workspace
// job for no one person in it (GRF-5010).
func jobOf(got vantage.Shared) *store.Job {
	j := got.Job
	if j == nil || j.Install == "" {
		return nil
	}
	job := &store.Job{Install: j.Install, Run: j.Run, Workspace: j.Workspace, Mode: j.Mode, Acts: j.Acts, By: j.By}
	if j.Mode == vantage.ModePersonal {
		job.Person = got.Person
	}
	return job
}

// turnEnded counts a hosted conversation's turn that ended, and writes a
// job's as its run's entry in the catalog.
func (d *Desk) turnEnded(ctx context.Context, h *hosted, outcome string, costUSD float64) {
	d.mu.Lock()
	t := h.template
	d.mu.Unlock()
	name := ""
	if t != nil {
		name = t.Name
	}
	d.countTurn(ctx, name, outcome, costUSD)
	d.showJobTurn(ctx, h, outcome, costUSD)
}

// showJobTurn writes a job conversation's turn that ended as its run's
// entry in the catalog, where the hub meters it against its install
// (ORC-0077 point 1). A turn the agent finished is done; any other failed.
// The words stay in the conversation, which is its person's.
func (d *Desk) showJobTurn(ctx context.Context, h *hosted, outcome string, costUSD float64) {
	d.mu.Lock()
	job, t := h.job, h.template
	d.mu.Unlock()
	if job == nil || t == nil {
		return
	}
	state := store.StateFailed
	if outcome == host.Done {
		state = store.StateDone
	}
	owner := hostedSession + h.id
	r := &store.Run{ID: owner, Person: h.person, State: state, Job: job, Template: &store.TemplateRef{Name: t.Name, Version: t.Version}}
	meter, sandboxRun, err := d.meterOf(ctx, r, store.Spend{TotalUSD: costUSD, Runs: 1})
	if err != nil {
		d.log.Warn("a job conversation's run not shown in the catalog: its counts were not read", "conversation", h.id, "error", err)
		return
	}
	// The run is for a personal job's person, or for who turned a workspace job on.
	who := job.Person
	if who == "" {
		who = job.By
	}
	now := d.now()
	run := hub.Run{ID: "conversation-" + h.id, Template: t.Name, Version: t.Version, State: state, Person: who, Model: h.model,
		Workspace: job.Workspace, Install: job.Install, JobPerson: job.Person, RunID: job.Run,
		RequestedAt: now, UpdatedAt: now, EndedAt: now, Spend: hub.Spend{TotalUSD: costUSD, AgentRuns: 1}, SandboxRun: sandboxRun, Meter: meter, ObservedAt: now}
	if err := d.hub.PutRun(ctx, run); err != nil {
		d.log.Warn("a job conversation's run not shown in the catalog", "conversation", h.id, "error", err)
	}
	d.log.Info("job conversation turn ended", "conversation", h.id, "install", job.Install, "run", job.Run, "state", state, "cost_usd", costUSD)
}
