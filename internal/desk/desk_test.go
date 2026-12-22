package desk

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/orchard-suite/platformkit/v3/orrery"

	"github.com/orchard-suite/graft/internal/config"
	"github.com/orchard-suite/graft/internal/hub"
	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/program/programtest"
	"github.com/orchard-suite/graft/internal/runtime"
	"github.com/orchard-suite/graft/internal/shell"
	"github.com/orchard-suite/graft/internal/store"
	"github.com/orchard-suite/graft/internal/store/storetest"
	"github.com/orchard-suite/graft/internal/vantage"
	"github.com/orchard-suite/graft/internal/workspace"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

const testProgram = `
program: acme
forge: { kind: gitlab, url: https://gitlab.example.com }
committer: { email: graft@example.com }
admins:
- { path: teams, values: [platform] }
repositories:
- path: acme/api
`

// fakeForge clones from a bare repository on disk.
type fakeForge struct {
	remote string
}

func (f *fakeForge) Kind() string           { return "gitlab" }
func (f *fakeForge) CloneURL(string) string { return f.remote }
func (f *fakeForge) Basic(context.Context, string) (string, string, error) {
	return "oauth2", "forge-token", nil
}
func (f *fakeForge) AsPerson(token string) (string, string) { return "oauth2", token }

// fakeRuntime runs a scripted function in place of an agent.
type fakeRuntime struct {
	mu sync.Mutex
	// work is a job's agent, and a template's test task.
	work    func(dir, prompt string) error
	prompts []string
	budgets map[string]float64
	// models are the model each session ran, by its key.
	models map[string]string
	// usage is what the runtime reports a prompt consumed, given how it
	// ended; nil reports nothing.
	usage func(s runtime.Session, err error) runtime.Usage
	// stop is what ending a session ends, given its key; nil ends nothing.
	stop func(key string)
	// env is what the last prompt's agent was given besides the engine's
	// own.
	env map[string]string
	// print is what a prompt's run prints, before its agent works; nil
	// prints nothing.
	print func(s runtime.Session) string
}

func (f *fakeRuntime) Name() string { return "ion" }
func (f *fakeRuntime) Stop(_ context.Context, key string) error {
	if f.stop != nil {
		f.stop(key)
	}
	return nil
}
func (f *fakeRuntime) Run(_ context.Context, s runtime.Session, out io.Writer) (runtime.Usage, error) {
	f.mu.Lock()
	if f.print != nil {
		_, _ = io.WriteString(out, f.print(s))
	}
	f.prompts = append(f.prompts, s.Key+"\n"+s.Prompt)
	f.env = s.Env
	if f.budgets == nil {
		f.budgets = map[string]float64{}
	}
	f.budgets[s.Key] = s.Budget
	if f.models == nil {
		f.models = map[string]string{}
	}
	f.models[s.Key] = s.Model
	work := f.work
	f.mu.Unlock()
	var err error
	if work != nil {
		err = work(s.Dir, s.Prompt)
	}
	return f.used(s, err), err
}

func (f *fakeRuntime) used(s runtime.Session, err error) runtime.Usage {
	if f.usage == nil {
		return runtime.Usage{}
	}
	return f.usage(s, err)
}

// fakeHub is the catalog hub: who it admits, the entries Graft writes,
// the tool calls it lends, and the sandbox records it keeps.
type fakeHub struct {
	mu sync.Mutex
	// entries are what Graft last said on each template's entry, by name.
	entries map[string]hub.Entry
	// members are who the admins' grants let in, as the hub judges them.
	members map[string]bool
	reports []orrery.ActionReport
	lends   []hub.Lend
	tool    func(action string) (*orrery.ToolAnswer, error)
	// templates are each template entry written, with whether it was
	// marked to vet again; runEntries each run entry; hidden the entities
	// the catalog shows nobody.
	templates  []string
	runEntries []hub.Run
	hidden     map[string]bool
	// released is the version the catalog still serves for a hidden entity.
	released map[string]*hub.Released
	// models are the models' entries in the catalog, by id; modelErr is
	// what a read of any model answers, while it is set.
	models   map[string]hub.ModelPrice
	modelErr error
	// sandboxAsks are the sandbox records asked of it, in order, each the
	// run it named; sandboxErr is what it answers such an ask, and a
	// report into one, while it is set.
	sandboxAsks []sandboxAsk
	sandboxErr  error
	// sandboxCalls counts every call about a sandbox's record, answered or
	// not; closed are the record runs it holds open no more.
	sandboxCalls int
	closed       map[string]bool
	// reported are the reports into each run, by run.
	reported map[string][]orrery.ActionReport
}

// sandboxAsk is one sandbox record asked of the hub.
type sandboxAsk struct {
	Run, Action, Entity, Person string
	Inputs                      map[string]any
}

func (h *fakeHub) AskSandbox(_ context.Context, action, entity, person string, inputs map[string]any) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sandboxCalls++
	if h.sandboxErr != nil {
		return "", h.sandboxErr
	}
	run := fmt.Sprintf("sbx-run-%d", len(h.sandboxAsks)+1)
	h.sandboxAsks = append(h.sandboxAsks, sandboxAsk{Run: run, Action: action, Entity: entity, Person: person, Inputs: inputs})
	return run, nil
}

func (h *fakeHub) ModelPrice(_ context.Context, model string) (hub.ModelPrice, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.modelErr != nil {
		return hub.ModelPrice{}, h.modelErr
	}
	p, ok := h.models[model]
	if !ok {
		return hub.ModelPrice{}, hub.ErrNoEntry
	}
	return p, nil
}

func (h *fakeHub) PutTemplate(_ context.Context, t *program.Template, e hub.Entry, vet bool) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.templates = append(h.templates, fmt.Sprintf("%s tested=%s vet=%v", t.Key(), e.Tested, vet))
	if h.entries == nil {
		h.entries = map[string]hub.Entry{}
	}
	h.entries[t.Name] = e
	return nil
}

func (h *fakeHub) SetAside(_ context.Context, b program.Broken) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.templates = append(h.templates, fmt.Sprintf("%s set aside: %s", b.Name, b.Why))
	return nil
}

func (h *fakeHub) PutRun(_ context.Context, r hub.Run) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.runEntries = append(h.runEntries, r)
	return nil
}

func (h *fakeHub) Sees(_ context.Context, _ string, entity string) (hub.Seen, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.hidden[entity] {
		return hub.Seen{LetsIn: true}, nil
	}
	return hub.Seen{Released: h.released[entity]}, nil
}

func (h *fakeHub) RunURL(run string) string { return "https://hub.example.com/actions/runs/" + run }

func (h *fakeHub) Admits(_ context.Context, address string, _ []program.Grant) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.members[strings.ToLower(address)], nil
}

func (h *fakeHub) Report(_ context.Context, id string, report orrery.ActionReport) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if strings.HasPrefix(id, "sbx-run-") {
		h.sandboxCalls++
		if h.sandboxErr != nil {
			return h.sandboxErr
		}
		if h.closed[id] {
			return &orrery.APIError{Status: 409, Message: "Run is already unknown"}
		}
		if h.reported == nil {
			h.reported = map[string][]orrery.ActionReport{}
		}
		h.reported[id] = append(h.reported[id], report)
		return nil
	}
	h.reports = append(h.reports, report)
	return nil
}

func (h *fakeHub) CallTool(_ context.Context, action string, _ map[string]any, l hub.Lend) (*orrery.ToolAnswer, error) {
	h.mu.Lock()
	h.lends = append(h.lends, l)
	h.mu.Unlock()
	return h.tool(action)
}

type fixture struct {
	t       *testing.T
	d       *Desk
	st      *store.Store
	forge   *fakeForge
	vantage *vantage.Fake
	rt      *fakeRuntime
	hub     *fakeHub
	remote  string
	seed    string
}

func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// newFixture is a remote with one commit on main and a desk over fakes.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	return newFixtureOf(t, testProgram)
}

// newFixtureOf is newFixture over another program file.
func newFixtureOf(t *testing.T, programFile string) *fixture {
	t.Helper()
	remote := filepath.Join(t.TempDir(), "remote.git")
	run(t, "", "git", "init", "-q", "--bare", "-b", "main", remote)
	seed := filepath.Join(t.TempDir(), "seed")
	run(t, "", "git", "clone", "-q", remote, seed)
	write(t, seed, "a.txt", "one\n")
	write(t, seed, "Makefile", "check:\n\t@grep -q one a.txt\n")
	run(t, seed, "git", "add", "-A")
	run(t, seed, "git", "commit", "-q", "-m", "chore: seed")
	run(t, seed, "git", "push", "-q", "origin", "HEAD:main")

	prog, err := program.Parse([]byte(programFile))
	if err != nil {
		t.Fatal(err)
	}
	st := storetest.Open(t)
	cfg := config.Config{Program: prog, WorkDir: t.TempDir(), SandboxIdle: 15 * time.Minute,
		HandleURL: "http://127.0.0.1:1", PublicURL: "https://graft.example.com", ConsentReturn: []string{"https://vantage.example.com"}}
	srv := httptest.NewServer((&workspace.Server{Root: cfg.WorkDir}).Handler())
	t.Cleanup(srv.Close)
	fx := &fixture{t: t, st: st, remote: remote, seed: seed,
		forge:   &fakeForge{remote: remote},
		vantage: &vantage.Fake{},
		rt:      &fakeRuntime{},
		hub:     &fakeHub{members: map[string]bool{"lead@example.com": true}},
	}
	fx.d = New(cfg, Deps{Store: st, Forge: fx.forge, Vantage: fx.vantage, Sandboxes: &Shared{Workspace: workspace.NewClient(srv.URL), Runtime: fx.rt}, Hub: fx.hub,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	return fx
}

const briefWriter = `
name: brief-writer
version: 2
owner: lead@example.com
image: registry.example.com/agents/brief-writer:1.0.0
model: claude-sonnet-5-5
instructions: Write briefs from what the person gives you.
budget: { run: 2, window: 10, per: 7d }
lives: 1h
identity: agent-writer
tools: { lookup: read, send-mail: send }
risks: { acts: true }
release: [{ values: [first@example.com] }]
tests:
- { task: Say hello., expect: [hello] }
`

// writerShelf holds the brief writer's tools.
const writerShelf = `
- { id: lookup, authority: person, product: https://crm.example.com, description: Looks a customer up., serve: { url: LOOKUP_URL }, levels: [{ name: read, scopes: [Customers.Read], paths: [/customers] }] }
- { id: send-mail, authority: person, product: https://mail.example.com, description: Sends a mail., serve: { url: MAIL_URL }, levels: [{ name: send, scopes: [Mail.Send], paths: [/send], changes: true, sends_out: true }] }
`

// writerWith is the brief writer holding one more tool, at level, from
// the line that puts it on the shelf.
func writerWith(t *testing.T, tool, level, line string) *program.Template {
	t.Helper()
	return programtest.Template(t, strings.Replace(briefWriter, "tools: { ", "tools: { "+tool+": "+level+", ", 1), writerShelf+line+"\n")
}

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
// tested unless untested.
func workFixture(t *testing.T, tested bool) (*fixture, *[]string) {
	t.Helper()
	fx := newFixture(t)
	tmpl := programtest.Template(t, briefWriter, writerShelf)
	if err := fx.d.prog.UseTemplates([]*program.Template{tmpl}); err != nil {
		t.Fatal(err)
	}
	images := &[]string{}
	fx.d.boxes = anyImage{fx.d.boxes, images}
	fx.hub.members = map[string]bool{"lead@example.com": true, "first@example.com": true}
	if tested {
		if err := fx.st.PutTemplateTest(context.Background(), store.TemplateTest{Name: "brief-writer", Version: 2, Passed: true}); err != nil {
			t.Fatal(err)
		}
	}
	return fx, images
}

var errNoBox = errors.New("no sandbox is open here")

// noWorkspace and noRuntime answer every call with errNoBox.
type noWorkspace struct{}

func (noWorkspace) Run(context.Context, io.Writer, shell.Cmd) (shell.Result, error) {
	return shell.Result{}, errNoBox
}
func (noWorkspace) Put(context.Context, string, io.Reader) error { return errNoBox }
func (noWorkspace) Get(context.Context, string, io.Writer) error { return errNoBox }
func (noWorkspace) Remove(context.Context, string) error         { return errNoBox }

type noRuntime struct{}

func (noRuntime) Name() string                               { return "none" }
func (noRuntime) Stop(context.Context, string) error         { return nil }
func (noRuntime) Tell(context.Context, string, string) error { return errNoBox }
func (noRuntime) Run(context.Context, runtime.Session, io.Writer) (runtime.Usage, error) {
	return runtime.Usage{}, errNoBox
}
