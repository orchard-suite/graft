// Package desk works a request from the words a person sent to the answer
// they get. Each stage is a state of the request; a stage that stops midway
// is run again from its start, so every stage can be run twice.
//
// The stages that decide anything are plain code. A model screens, an agent
// investigates and writes a verdict and a plan, and an agent builds; none
// of them holds a credential, and what they write is checked by code before
// anything acts on it.
package desk

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/orchard-suite/platformkit/v3/dispatch"
	"github.com/orchard-suite/platformkit/v3/orrery"
	"golang.org/x/crypto/ssh"

	"github.com/orchard-suite/graft/internal/annals"
	"github.com/orchard-suite/graft/internal/config"
	"github.com/orchard-suite/graft/internal/forge"
	"github.com/orchard-suite/graft/internal/hub"
	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/seal"
	"github.com/orchard-suite/graft/internal/shell"
	"github.com/orchard-suite/graft/internal/signin"
	"github.com/orchard-suite/graft/internal/store"
	"github.com/orchard-suite/graft/internal/vantage"
)

// Hub is what the desk asks the catalog hub.
type Hub interface {
	Lanes(ctx context.Context, email string) ([]string, error)
	AskPlan(ctx context.Context, ask hub.PlanAsk) (*hub.PlanRun, error)
	AskRetry(ctx context.Context, ask hub.RetryAsk) (*hub.PlanRun, error)
	Run(ctx context.Context, id string) (*hub.PlanRun, error)
	LetsIn(ctx context.Context, address string, grants []program.Grant) (bool, error)
	Admits(ctx context.Context, address string, grants []program.Grant) (bool, error)
	Report(ctx context.Context, id string, report orrery.ActionReport) error
	Withdraw(ctx context.Context, id, reason string) error
	CallTool(ctx context.Context, action string, inputs map[string]any, l hub.Lend) (*orrery.ToolAnswer, error)
	Needs(ctx context.Context, entity string, relations []string) ([]string, error)
	PutRequest(ctx context.Context, r hub.Request) error
	PutRequests(ctx context.Context, rs []hub.Request) (int, error)
	SyncTools(ctx context.Context, repo *program.Repository, file *program.RepoFile, was []string) ([]string, error)
	PutTemplate(ctx context.Context, t *program.Template, e hub.Entry, vet bool) error
	SetAside(ctx context.Context, b program.Broken) error
	PutRun(ctx context.Context, r hub.Run) error
	// ModelPrice is a model's price from its catalog entry (GRF-6007).
	ModelPrice(ctx context.Context, model string) (hub.ModelPrice, error)
	Sees(ctx context.Context, address, entity string) (bool, error)
	RunURL(run string) string
	// AskSandbox asks the run that is a sandbox's record (GRF-1007), which
	// Graft then reports into.
	AskSandbox(ctx context.Context, action, entity, person string, inputs map[string]any) (string, error)
}

// Incidents is what the desk asks the incident desk. A nil
// *dispatch.Client answers every call with nothing.
type Incidents interface {
	OpenIncidents(ctx context.Context, service string) ([]dispatch.Incident, error)
	OpenIncident(ctx context.Context, in dispatch.NewIncident) (*dispatch.Incident, error)
	Send(ctx context.Context, ev dispatch.Event) error
	RecordChange(ctx context.Context, ch dispatch.Change) error
	OnCall(ctx context.Context) ([]dispatch.OnCall, error)
}

// Workspace is where an agent's clone lives and where every command that
// reads it runs. It holds no credential.
type Workspace interface {
	Run(ctx context.Context, log io.Writer, cmd shell.Cmd) (shell.Result, error)
	Put(ctx context.Context, path string, r io.Reader) error
	Get(ctx context.Context, path string, w io.Writer) error
	Remove(ctx context.Context, path string) error
}

// Deps are the things a desk works with.
type Deps struct {
	Store *store.Store
	Forge forge.Forge
	// Vantage is where a request's ticket is kept, as an item (GRF-5007).
	Vantage vantage.Tracker
	// Agents are each agent template's own agent in the hub, by the
	// template's name (GRF-5009): what a template's run writes on its item
	// reads as that agent.
	Agents map[string]vantage.Tracker
	// Doors are each workspace job template's own agent at the hub, by
	// the template's name, for its hub tools (GRF-5012).
	Doors map[string]vantage.Door
	// SignIn is the estate's sign-in provider, and Seal what seals the
	// grants a person's consent gives (GRF-2009). Either nil, no tool acts
	// as a person.
	SignIn    signin.Provider
	Seal      seal.Wrapper
	Sandboxes Sandboxes
	Hub       Hub
	Incidents Incidents
	Annals    *annals.Client
	// Seats is the engine Sprout's seats run on (ORC-0071); nil runs none.
	Seats SeatEngine
	// Line is the hub's shared line, which the shared host holds where
	// GRAFT_SHARED_HOST is set (ORC-0077 point 4).
	Line SharedLine
	Log  *slog.Logger
}

type Desk struct {
	cfg   config.Config
	prog  *program.Program
	store *store.Store
	forge forge.Forge
	// vantage keeps each request's ticket as an item.
	vantage vantage.Tracker
	agents  map[string]vantage.Tracker
	doors   map[string]vantage.Door
	signin  signin.Provider
	sealer  seal.Wrapper
	// passes are the passes the gate holds, until shortly before each ends;
	// products is the client the gate calls a product with.
	passes   map[passKey]signin.Pass
	products *http.Client
	boxes    Sandboxes
	hub      Hub
	inc      Incidents
	annals   *annals.Client
	log      *slog.Logger
	now      func() time.Time

	mu sync.Mutex
	// files are the repository files last read from each main branch.
	files map[string]*program.RepoFile
	// active are the requests a worker is on now, and jobs says which of
	// them an install fired.
	active map[string]bool
	jobs   map[string]bool
	// hints wakes the items' sweep at once, for an event the broker
	// brought (Hint).
	hints chan struct{}
	// open are the sandboxes open now, by request.
	open map[string]*Box
	// secrets are the secret of each open box's session.
	secrets map[string]string
	// loose are the sandboxes open for no request, by their id at the
	// sandbox service: a template's tests.
	loose map[string]bool
	// computers are the computers of the seats whose processes run here,
	// by seat (GRF-1004).
	computers map[string]*computer
	// conversations are the sandboxes of the Sprout conversations whose
	// turns run here, by conversation (ORC-0077).
	conversations map[string]*conversation
	// hosted are the conversations on the shared host whose sandboxes
	// live now, by conversation; line is the hub's shared line.
	hosted map[string]*hosted
	// killed are the conversations whose last sandbox passed its memory
	// ceiling, with that ceiling, until their next sandbox's agent is told.
	killed map[string]string
	// landKey is the deployment's landing key, which the sign door
	// signs with, read once.
	keyOnce sync.Once
	landKey ssh.Signer
	keyErr  error
	line    SharedLine
	// listened is when each waiting request's ticket was last read for
	// comments.
	listened map[string]time.Time
	// warming are the repositories whose warm build runs now (GRF-1006).
	warming map[string]bool
	// runs are each request's open run, by request.
	runs map[string]*live
	// kinds are the work kinds' lifecycles, read from the hub once; work
	// is each repository's work kind; claimed is when Graft last claimed
	// each request's item.
	kinds   map[string]vantage.Kind
	work    map[string]string
	claimed map[string]time.Time
	// metered is when each request's run record was last written for a
	// model call the gate counted.
	metered map[string]time.Time
	// refused are the acts the hub refused in each job's run now, by the
	// call's shape, with why.
	refused map[string]map[string]string
	// askWent is how the newest ask of each sandbox action went, and
	// unasked when the catalog last refused Graft one (GRF-1007).
	askWent map[string]int64
	unasked map[string]time.Time
	// mcpVersions is the protocol version each MCP server a person tool
	// calls said it speaks, by its URL.
	mcpVersions map[string]string
	// workers are the goroutines Serve started that may hold a sandbox:
	// each request's worker, and an admin's asked tests.
	workers sync.WaitGroup
	// testing is held while a template's tests run, so two passes never
	// open the same test sandbox at once; keeping while a pass over the
	// templates runs beside the main loop.
	testing sync.Mutex
	keeping atomic.Bool
	// watching says a read of the runs that work is under way.
	watching atomic.Bool
	// seats runs Sprout's turns; seatSlots holds one token per turn
	// running now, up to the configured count.
	seats     SeatEngine
	seatSlots chan struct{}
}

func New(cfg config.Config, deps Deps) *Desk {
	return &Desk{cfg: cfg, prog: cfg.Program, store: deps.Store, forge: deps.Forge, vantage: deps.Vantage, agents: deps.Agents, doors: deps.Doors, signin: deps.SignIn, sealer: deps.Seal, passes: map[passKey]signin.Pass{},
		products: &http.Client{Timeout: time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, boxes: deps.Sandboxes, hub: deps.Hub,
		inc: deps.Incidents, annals: deps.Annals, log: deps.Log, now: time.Now, files: map[string]*program.RepoFile{}, active: map[string]bool{}, jobs: map[string]bool{}, hints: make(chan struct{}, 1), open: map[string]*Box{}, secrets: map[string]string{}, loose: map[string]bool{}, computers: map[string]*computer{}, conversations: map[string]*conversation{}, hosted: map[string]*hosted{}, killed: map[string]string{}, line: deps.Line, listened: map[string]time.Time{}, runs: map[string]*live{}, warming: map[string]bool{}, mcpVersions: map[string]string{},
		kinds: map[string]vantage.Kind{}, work: map[string]string{}, claimed: map[string]time.Time{}, metered: map[string]time.Time{}, refused: map[string]map[string]string{}, askWent: map[string]int64{}, unasked: map[string]time.Time{},
		seats: deps.Seats, seatSlots: make(chan struct{}, max(cfg.SeatSlots, 1))}
}

// tracker is the hub as the agent that works the request signs in to it:
// its template's own agent, or Graft's.
func (d *Desk) tracker(r *store.Request) vantage.Tracker {
	return d.trackerOf(templateOf(r))
}

func (d *Desk) trackerOf(template string) vantage.Tracker {
	if t, ok := d.agents[template]; ok && template != "" {
		return t
	}
	return d.vantage
}

// templateOf is the name of the template a request runs under, or empty.
func templateOf(r *store.Request) string {
	if r.Template == nil {
		return ""
	}
	return r.Template.Name
}

// templateRef names a template by name alone, or nil for none.
func templateRef(name string) *store.TemplateRef {
	if name == "" {
		return nil
	}
	return &store.TemplateRef{Name: name}
}

// Log is the request's log as it stands.
func (d *Desk) Log(ctx context.Context, id string) (string, error) {
	return d.store.Log(ctx, id)
}

func (d *Desk) openLog(ctx context.Context, id string) (io.WriteCloser, error) {
	return d.store.LogWriter(ctx, id), nil
}

type stepFn func(ctx context.Context, r *store.Request, log io.Writer) error

func (d *Desk) steps() map[string]stepFn {
	return map[string]stepFn{
		store.StateReceived:      d.intake,
		store.StateScreening:     d.screen,
		store.StateChecking:      d.check,
		store.StateInvestigating: d.investigate,
		store.StatePlanning:      d.plan,
		store.StateBuilding:      d.build,
		store.StateLanding:       d.land,
		store.StateWatching:      d.watch,
		store.StateWorking:       d.runWork,
	}
}

// backToAgent is a stage's way of handing the request back to the build
// agent: the next round starts from prompt in the same session.
type backToAgent struct {
	why    string
	prompt string
}

func (e *backToAgent) Error() string { return e.why }

// Run works the request through every stage from its current one. It
// returns when the request has ended, waits on a person or a timer, or the
// context ends; where it stands is in the store.
func (d *Desk) Run(ctx context.Context, id string) {
	r, err := d.store.Get(ctx, id)
	if err != nil {
		d.log.Error("request not read", "request", id, "error", err)
		return
	}
	f, err := d.openLog(ctx, id)
	if err != nil {
		d.fail(ctx, r, err)
		return
	}
	defer f.Close()
	// No sandbox outlives the run that opened it.
	defer d.shut(ctx, r)
	// The item is left where the request waits or ended.
	defer func() {
		if ctx.Err() == nil {
			d.settleItem(ctx, r)
		}
	}()
	steps := d.steps()
	for store.Working(r.State) {
		if r.NotBefore.After(d.now()) {
			return
		}
		if r.Stall != nil && r.Stall.Stage != r.State {
			// The stage that failed is behind the request now.
			r.Stall = nil
		}
		stage := r.State
		fmt.Fprintf(f, "\n==== %s %s ====\n", d.now().UTC().Format(time.RFC3339), stage)
		d.working(ctx, r, stage)
		d.begin(ctx, r, stage)
		err := steps[stage](ctx, r, f)
		if ctx.Err() != nil {
			d.stoppedByGraft(ctx, r, stage, f)
			return
		}
		var back *backToAgent
		if errors.As(err, &back) {
			fmt.Fprintf(f, "\n%s; back to the agent:\n%s\n", back.why, back.prompt)
			if r.Rounds >= d.cfg.BuildRounds {
				err = d.giveUp(ctx, r, f, back)
			} else {
				r.State, r.Feedback, err = store.StateBuilding, back.prompt, nil
				d.note(ctx, r, stage, back.why+"; back to the builder")
			}
		}
		if err != nil {
			fmt.Fprintf(f, "\nFAILED: %v\n", err)
			if r.Work != nil {
				d.stopWork(ctx, r, err, f)
				return
			}
			d.stop(ctx, r, stage, err, f)
			return
		}
		if r.Stall != nil && r.State != r.Stall.Stage {
			r.Stall = nil
		}
		d.after(ctx, r)
		if err := d.save(ctx, r); err != nil {
			d.log.Error("request not saved", "request", r.ID, "error", err)
			return
		}
		if r.State == stage && r.NotBefore.After(d.now()) {
			return
		}
	}
}

// save keeps the request and shows it to the catalog.
func (d *Desk) save(ctx context.Context, r *store.Request) error {
	if err := d.store.Save(ctx, r); err != nil {
		return err
	}
	d.show(ctx, r)
	return nil
}

// show writes the request as a catalog record. The record is a view: a
// hub that refuses it is logged and nothing more.
func (d *Desk) show(ctx context.Context, r *store.Request) {
	spend, err := d.store.Spend(context.WithoutCancel(ctx), r.ID)
	if err != nil {
		// A record without its spend would show less than it did.
		d.log.Warn("request not shown in the catalog: its spend was not read", "request", r.ID, "error", err)
		return
	}
	if r.Template != nil {
		// Each run of a template is an entry of its own (ORC-0060).
		d.showRun(ctx, r, spend)
	}
	hr, ok := d.catalogRecord(r, spend)
	if !ok {
		return
	}
	if err := d.hub.PutRequest(context.WithoutCancel(ctx), hr); err != nil {
		d.log.Debug("request not shown in the catalog", "request", r.ID, "error", err)
	}
}

// catalogRecord is the request as its catalog record, with what its agents
// spent, or false for one whose repository the program no longer lists. An
// ended request changes no more, so its last change is when it ended.
func (d *Desk) catalogRecord(r *store.Request, spend store.Spend) (hub.Request, bool) {
	repo := d.prog.Repository(r.Repo)
	if repo == nil {
		return hub.Request{}, false
	}
	hr := hub.Request{ID: r.ID, Person: r.Person, Title: d.title(r), State: r.State, Lane: r.Lane, Sort: r.Sort, Entity: repo.Entity, URL: d.requestURL(r),
		Plan: r.RunURL, Decision: r.Decision, DecidedBy: r.DecidedBy, DecidedAt: r.DecidedAt, RequestedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, Round: r.PlanRound}
	if store.Ended(r.State) {
		hr.EndedAt = r.UpdatedAt
	}
	if r.Verdict != nil {
		hr.Verdict = r.Verdict.Verdict
	}
	if r.Ticket != nil {
		hr.Ticket = r.Ticket.URL
	}
	hr.Runs = runList(r.Runs)
	by := spend.ByStage()
	hr.Spend = hub.Spend{TotalUSD: spend.TotalUSD, ScreenUSD: by[store.SpendScreen], PlanUSD: by[store.SpendInvestigate] + by[store.SpendRevise], BuildUSD: by[store.SpendBuild] + by[store.SpendProve], AgentRuns: spend.Runs}
	return hr, true
}

// ShowAll writes every request of a repository Graft holds, worked,
// waiting, or ended, as its catalog record, in one run of the hub, so each record holds what the
// request holds now: a record a Graft before wrote gains what it lacked.
// Writing a record as it already is costs the hub nothing, so it runs at
// every start.
func (d *Desk) ShowAll(ctx context.Context) error {
	start := d.now()
	all, err := d.store.List(ctx, store.Filter{Changes: true})
	if err != nil {
		return fmt.Errorf("read the requests: %w", err)
	}
	spend, err := d.store.ChangeSpend(ctx)
	if err != nil {
		return fmt.Errorf("read what the requests spent: %w", err)
	}
	var rs []hub.Request
	for _, r := range all {
		if hr, ok := d.catalogRecord(r, spend[r.ID]); ok {
			rs = append(rs, hr)
		}
	}
	took, err := d.hub.PutRequests(ctx, rs)
	if err != nil {
		return fmt.Errorf("write the requests to the catalog: %w", err)
	}
	d.log.Info("requests written to the catalog", "requests", len(rs), "taken", took, "ms", d.now().Sub(start).Milliseconds())
	return nil
}

// title is the request in one line.
func (d *Desk) title(r *store.Request) string {
	if r.Title != "" {
		return r.Title
	}
	if len(r.Secrets) > 0 {
		return "A request that held a secret"
	}
	return clip(firstLine(r.Text), 100)
}

func (d *Desk) requestURL(r *store.Request) string {
	if d.cfg.PublicURL == "" {
		return ""
	}
	return d.cfg.PublicURL + "/#" + r.ID
}

// note records something that happened inside a stage, for the page, and
// on the open run's comment as one of Graft's steps.
func (d *Desk) note(ctx context.Context, r *store.Request, stage, msg string) {
	if err := d.store.AddEvent(context.WithoutCancel(ctx), r.ID, stage, msg); err != nil {
		d.log.Error("event not kept", "request", r.ID, "error", err)
	}
	d.noteStep(r, msg)
}

// record notes a step on the page and posts it to Annals. Annals
// gets the step's own words only, never an agent's or a reporter's.
func (d *Desk) record(ctx context.Context, r *store.Request, msg string, s annals.Step) {
	d.note(ctx, r, r.State, msg)
	r.Seq++
	r.AnnalsKey = d.annals.Post(context.WithoutCancel(ctx), r, fmt.Sprint(r.Seq), s)
}

// key names one of the request's agent sessions. The cost reader names the
// session's spend by it.
func (d *Desk) key(r *store.Request, stage string) string {
	return "graft-" + r.ID + "-" + stage
}

// repo is the request's repository in the program file.
func (d *Desk) repo(r *store.Request) (*program.Repository, error) {
	repo := d.prog.Repository(r.Repo)
	if repo == nil {
		return nil, fmt.Errorf("%s is no longer a repository of %s", r.Repo, d.prog.Name)
	}
	return repo, nil
}

// intakeApp is the request's intake app in the program file, or nil for a
// request made on Graft's own page or opened from an item handed over.
func (d *Desk) intakeApp(r *store.Request) (*program.Intake, error) {
	if r.App == program.PageApp || r.App == program.ItemApp {
		return nil, nil
	}
	return d.prog.IntakeFor(r.App, r.Repo)
}

// lane is the request's lane in the program file.
func (d *Desk) lane(r *store.Request) (*program.Lane, error) {
	lane := d.prog.Lane(r.Lane)
	if lane == nil {
		return nil, fmt.Errorf("%s is no longer a lane of %s", r.Lane, d.prog.Name)
	}
	return lane, nil
}

// hold keeps a worker off the request for a while, and says why.
func (d *Desk) hold(ctx context.Context, r *store.Request, why string, wait time.Duration) {
	if r.Held != why {
		d.note(ctx, r, r.State, "holding: "+why)
	}
	r.Held, r.NotBefore = why, d.now().Add(wait)
}

// unhold clears a hold once its reason has passed.
func (d *Desk) unhold(r *store.Request) {
	r.Held, r.NotBefore = "", time.Time{}
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	return s
}

// clip cuts s to at most n bytes, the ellipsis it ends with included, at a
// rune boundary.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	if n < len("...") {
		return "..."[:max(n, 0)]
	}
	n -= len("...")
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n] + "..."
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// stoppedByGraft says, on the request's log, Graft's log, and its open
// run, that Graft's own stop ended the stage, and what comes of it: the
// stage runs again from its start, or its run goes on for the next Graft
// (GRF-6011, GRF-1005).
func (d *Desk) stoppedByGraft(ctx context.Context, r *store.Request, stage string, log io.Writer) {
	ctx = context.WithoutCancel(ctx)
	doing := stageWords[stage]
	if doing == "" {
		doing = stage
	}
	next := "the stage runs again from its start"
	if r.LetGo != nil {
		next = "its run goes on in its sandbox, and the next Graft picks it up"
	}
	fmt.Fprintf(log, "\n==== %s Graft stopped while %s; %s ====\n", d.now().UTC().Format(time.RFC3339), doing, next)
	d.log.Info("Graft stopped a stage", "request", r.ID, "stage", stage, "left_going", r.LetGo != nil)
	if lv := d.running(r.ID); lv != nil {
		lv.add(store.Step{At: d.now(), By: store.ByGraft, Kind: store.StepDid, Text: "Graft stopped while " + doing + ", for a release or a restart; " + next + "."})
		d.flush(ctx, r, lv, true)
	}
}
