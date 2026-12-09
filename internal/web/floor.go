package web

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/orchard-suite/platformkit/v3/door"

	"github.com/orchard-suite/graft/internal/desk"
	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/store"
)

// The floor is what Graft's admins read of the whole program (GRF-2011):
// each line, a repository's change requests or an agent template, with its
// runs of a window and what they spent, the spend of each hour by line and
// model, the live sessions opened, and the program file as Graft loaded it.
// The page draws both of its views from it.

// Floor is the whole program, for who runs it.
type Floor struct {
	Program  ProgramView `json:"program"`
	Days     int         `json:"days"`
	Since    time.Time   `json:"since"`
	Capacity Capacity    `json:"capacity"`
	// TotalUSD is what every agent run of the window spent, as the runtime
	// reported; Unknown counts the agent runs that reported nothing.
	TotalUSD float64           `json:"totalUsd"`
	Prompts  int               `json:"prompts"`
	Unknown  int               `json:"unknown"`
	Lines    []LineView        `json:"lines"`
	Hours    []store.HourSpend `json:"hours"`
	Live     LiveView          `json:"live"`
}

// Capacity is how many requests and job runs a worker is on now, against
// the program's limits.
type Capacity struct {
	Working      int `json:"working"`
	WorkingLimit int `json:"workingLimit"`
	Jobs         int `json:"jobs"`
	JobsLimit    int `json:"jobsLimit"`
}

// LiveView is the live sessions the hub opened in the window, and how many
// held each template.
type LiveView struct {
	Opened     int            `json:"opened"`
	ByTemplate map[string]int `json:"byTemplate"`
}

// LineView is one line of the floor. Repository or Template is its setup
// in the program file; a line with runs and neither is one the program file
// no longer names.
type LineView struct {
	Key        string        `json:"key"`
	Kind       string        `json:"kind"`
	Name       string        `json:"name"`
	Repository *RepoView     `json:"repository,omitempty"`
	Template   *TemplateView `json:"template,omitempty"`
	// Count is every run of the window; Runs the newest of them, at most
	// lineRuns, and every run not yet ended.
	Count int       `json:"count"`
	USD   float64   `json:"usd"`
	Runs  []RunCard `json:"runs"`
}

// lineRuns is the most runs a line lists that have ended.
const lineRuns = 300

// RunCard is one run as the floor lists it.
type RunCard struct {
	ID        string        `json:"id"`
	Title     string        `json:"title"`
	State     string        `json:"state"`
	Ended     bool          `json:"ended"`
	CreatedAt time.Time     `json:"createdAt"`
	UpdatedAt time.Time     `json:"updatedAt"`
	App       string        `json:"app"`
	Lane      string        `json:"lane,omitempty"`
	USD       float64       `json:"usd"`
	Prompts   int           `json:"prompts"`
	Unknown   int           `json:"unknown,omitempty"`
	Overrun   bool          `json:"overrun,omitempty"`
	Held      string        `json:"held,omitempty"`
	Ticket    *store.Ticket `json:"ticket,omitempty"`
	Job       *JobCard      `json:"job,omitempty"`
	Handed    string        `json:"handed,omitempty"`
}

// JobCard is what fired a job's run: its install, the workspace it is
// installed in, and whether it is a workspace's or a person's.
type JobCard struct {
	Install   string `json:"install"`
	Workspace string `json:"workspace"`
	Mode      string `json:"mode"`
}

// ProgramView is the program file as Graft loaded it.
type ProgramView struct {
	Name      string          `json:"name"`
	Version   string          `json:"version"`
	Sandbox   string          `json:"sandbox"`
	Forge     string          `json:"forge"`
	Notices   string          `json:"notices"`
	Ticket    TicketView      `json:"ticket"`
	Approvers []program.Grant `json:"approvers"`
	Lanes     []LaneView      `json:"lanes"`
	Limits    LimitsView      `json:"limits"`
	Intake    []IntakeView    `json:"intake"`
	Items     []ItemsView     `json:"items"`
	Hours     string          `json:"hours,omitempty"`
	Templates string          `json:"templates,omitempty"`
	Models    string          `json:"models,omitempty"`
	Images    string          `json:"images,omitempty"`
	// SandboxHour is a sandbox's price per hour; nil leaves its cost
	// unknown (GRF-6007).
	SandboxHour *float64 `json:"sandboxHour,omitempty"`
}

type TicketView struct {
	Runs        bool `json:"runs"`
	Screenshots bool `json:"screenshots"`
	Cost        bool `json:"cost"`
}

type LaneView struct {
	ID          string          `json:"id"`
	Members     []program.Grant `json:"members"`
	Fallback    bool            `json:"fallback"`
	Outside     bool            `json:"outside"`
	Waits       bool            `json:"waits"`
	SmallFix    bool            `json:"smallFix"`
	SelfApprove bool            `json:"selfApprove"`
	Protected   bool            `json:"protected"`
	Review      bool            `json:"review"`
	Unasked     int             `json:"unasked"`
	Asked       int             `json:"asked"`
	RetryHours  float64         `json:"retryHours"`
}

type LimitsView struct {
	SmallFixLines   int     `json:"smallFixLines"`
	SpendUSD        float64 `json:"spendUsd"`
	Investigate     float64 `json:"investigate"`
	Revise          float64 `json:"revise"`
	Build           float64 `json:"build"`
	Prove           float64 `json:"prove"`
	Tokens          int64   `json:"tokens"`
	Working         int     `json:"working"`
	Jobs            int     `json:"jobs"`
	PlanRounds      int     `json:"planRounds"`
	RequestsPerHour int     `json:"requestsPerHour"`
	ContextDays     int     `json:"contextDays"`
}

type IntakeView struct {
	App         string   `json:"app"`
	Repository  string   `json:"repository"`
	Environment string   `json:"environment"`
	Paths       []string `json:"paths,omitempty"`
}

type ItemsView struct {
	Kind       string            `json:"kind"`
	Repository string            `json:"repository"`
	Lanes      map[string]string `json:"lanes"`
}

// RepoView is a repository as the program file names it, with its stop
// switch.
type RepoView struct {
	Path      string          `json:"path"`
	Service   string          `json:"service,omitempty"`
	Entity    string          `json:"entity,omitempty"`
	Work      string          `json:"work,omitempty"`
	Protected []string        `json:"protected"`
	Approvers []program.Grant `json:"approvers"`
	Stopped   bool            `json:"stopped"`
	Reason    string          `json:"reason,omitempty"`
	By        string          `json:"by,omitempty"`
	At        *time.Time      `json:"at,omitempty"`
}

// TemplateView is an agent template as Graft loaded it, with how its tests
// went and what it spent in its own budget window.
type TemplateView struct {
	Name          string          `json:"name"`
	Version       int             `json:"version"`
	Owner         string          `json:"owner"`
	Discipline    string          `json:"discipline"`
	Runs          string          `json:"runs"`
	Covers        string          `json:"covers,omitempty"`
	Model         string          `json:"model,omitempty"`
	Image         string          `json:"image,omitempty"`
	RunUSD        float64         `json:"runUsd"`
	WindowUSD     float64         `json:"windowUsd"`
	WindowHours   float64         `json:"windowHours"`
	Spent         float64         `json:"spent"`
	RunsPerPerson int             `json:"runsPerPerson"`
	LivesMinutes  float64         `json:"livesMinutes"`
	WaitsHours    float64         `json:"waitsHours"`
	Tools         []ToolView      `json:"tools"`
	Risks         RisksView       `json:"risks"`
	Offered       []string        `json:"offered,omitempty"`
	Fits          []string        `json:"fits,omitempty"`
	Fence         string          `json:"fence,omitempty"`
	Tests         TestsView       `json:"tests"`
	HandedBy      []program.Grant `json:"handedBy,omitempty"`
}

// RisksView is which of the three risks a template carries.
type RisksView struct {
	Strangers bool `json:"strangers"`
	Private   bool `json:"private"`
	Acts      bool `json:"acts"`
}

type ToolView struct {
	ID          string `json:"id"`
	Description string `json:"description"`
	Authority   string `json:"authority"`
	Product     string `json:"product,omitempty"`
	Changes     bool   `json:"changes"`
	SendsOut    bool   `json:"sendsOut"`
	Undo        bool   `json:"undo"`
}

// TestsView is how a template version's test tasks last went, and an
// admin's ask to run them again, while it waits or once it could not run.
type TestsView struct {
	Tasks  int        `json:"tasks"`
	State  string     `json:"state"`
	At     *time.Time `json:"at,omitempty"`
	Failed []string   `json:"failed,omitempty"`
	// Unstarted is why the last try could not start, while none ran
	// (GRF-6010).
	Unstarted string         `json:"unstarted,omitempty"`
	Asked     *store.TestAsk `json:"asked,omitempty"`
}

// WithSandbox names the sandbox service the program's sessions run in, as
// the floor shows it.
func (s *Server) WithSandbox(kind string) { s.sandbox = kind }

// WithTelemetry relays the page's browser telemetry through h.
func (s *Server) WithTelemetry(h http.Handler) { s.relay = h }

// telemetry takes one batch of the page's browser telemetry, and relays it
// where the estate set a relay.
func (s *Server) telemetry(w http.ResponseWriter, r *http.Request) {
	if s.relay == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	s.relay.ServeHTTP(w, r)
}

// runsProgram says the person holds a lane above the lowest: they run the
// program, every repository of it and every template (GRF-2011).
func (s *Server) runsProgram(ctx context.Context, person string) (bool, error) {
	lanes, err := s.desk.Lanes(ctx, person)
	if err != nil {
		return false, err
	}
	return s.isStaff(lanes), nil
}

// admin lets through who runs the program, and refuses anyone else.
func (s *Server) admin(w http.ResponseWriter, r *http.Request) (string, bool) {
	person := door.From(r.Context()).Email
	ok, err := s.runsProgram(r.Context(), person)
	if err != nil {
		s.fail(w, r, err)
		return "", false
	}
	if !ok {
		writeError(w, http.StatusForbidden, "this is for the people who run Graft's program")
		return "", false
	}
	return person, true
}

// floorDays is the window the floor reads when none is asked, and
// floorMaxDays the longest it reads.
const (
	floorDays    = 30
	floorMaxDays = 90
)

func (s *Server) floor(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.admin(w, r); !ok {
		return
	}
	days := floorDays
	if q := r.URL.Query().Get("days"); q != "" {
		n, err := strconv.Atoi(q)
		if err != nil || n < 1 || n > floorMaxDays {
			writeError(w, http.StatusBadRequest, "days is a whole number of days from 1 to 90")
			return
		}
		days = n
	}
	f, err := s.readFloor(r.Context(), days)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, f)
}

func (s *Server) readFloor(ctx context.Context, days int) (*Floor, error) {
	now := time.Now().UTC()
	since := now.AddDate(0, 0, -days)
	rs, err := s.store.Window(ctx, since)
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(rs))
	for i, r := range rs {
		ids[i] = r.ID
	}
	spends, err := s.store.RequestSpends(ctx, ids)
	if err != nil {
		return nil, err
	}
	overruns, err := s.store.Overruns(ctx, ids)
	if err != nil {
		return nil, err
	}
	hours, err := s.store.SpendHours(ctx, since)
	if err != nil {
		return nil, err
	}
	live, err := s.store.LiveOpened(ctx, since)
	if err != nil {
		return nil, err
	}
	asks, err := s.store.TemplateTestAsks(ctx)
	if err != nil {
		return nil, err
	}
	f := &Floor{Program: s.programView(), Days: days, Since: since, Hours: hours, Live: LiveView{Opened: live.Opened, ByTemplate: live.ByTemplate}}
	if f.Hours == nil {
		f.Hours = []store.HourSpend{}
	}
	f.Capacity = Capacity{WorkingLimit: s.prog.Limits.Working, JobsLimit: s.prog.Limits.Jobs}
	for _, h := range hours {
		f.TotalUSD += h.USD
		f.Prompts += h.Prompts
	}

	// The lines the program file names come first, in its order: each
	// repository's change line, then each template.
	lines := map[string]*LineView{}
	var order []string
	add := func(l *LineView) {
		lines[l.Key] = l
		order = append(order, l.Key)
	}
	for i := range s.prog.Repositories {
		repo := &s.prog.Repositories[i]
		v, err := s.repoView(ctx, repo)
		if err != nil {
			return nil, err
		}
		add(&LineView{Key: store.RepoLine(repo.Path), Kind: "repository", Name: repo.Path, Repository: v})
	}
	for _, t := range s.prog.Agents {
		v, err := s.templateView(ctx, t, asks, now)
		if err != nil {
			return nil, err
		}
		add(&LineView{Key: store.TemplateRequest(t.Name), Kind: "template", Name: t.Name, Template: v})
	}
	line := func(key string) *LineView {
		if l, ok := lines[key]; ok {
			return l
		}
		kind, name, _ := strings.Cut(key, ":")
		if kind == "repo" {
			kind = "repository"
		}
		l := &LineView{Key: key, Kind: kind, Name: name}
		add(l)
		return l
	}
	for _, h := range hours {
		line(h.Line).USD += h.USD
	}
	for _, r := range rs {
		sp := spends[r.ID]
		if !store.Ended(r.State) && store.Working(r.State) {
			if r.Job != nil {
				f.Capacity.Jobs++
			} else {
				f.Capacity.Working++
			}
		}
		f.Unknown += sp.Unknown
		l := line(store.LineOf(r))
		l.Count++
		if store.Ended(r.State) && endedListed(l.Runs) >= lineRuns {
			continue
		}
		l.Runs = append(l.Runs, card(r, sp, overruns[r.ID]))
	}
	for _, k := range order {
		if lines[k].Runs == nil {
			lines[k].Runs = []RunCard{}
		}
		f.Lines = append(f.Lines, *lines[k])
	}
	return f, nil
}

// endedListed counts the ended runs a line lists.
func endedListed(runs []RunCard) int {
	n := 0
	for _, c := range runs {
		if c.Ended {
			n++
		}
	}
	return n
}

// shorten keeps at most n characters of s, cut at a word, and says it was
// cut.
func shorten(s string, n int) string {
	rs := []rune(s)
	if len(rs) <= n {
		return s
	}
	cut := string(rs[:n])
	if i := strings.LastIndex(cut, " "); i > n/2 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " ,.;:") + "…"
}

// card is a request as the floor lists it.
func card(r *store.Request, sp store.RequestSpend, overrun bool) RunCard {
	title := r.Title
	if title == "" {
		title, _, _ = strings.Cut(strings.TrimSpace(r.Text), "\n")
		title = shorten(title, 120)
	}
	c := RunCard{ID: r.ID, Title: title, State: r.State, Ended: store.Ended(r.State), CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, App: r.App, Lane: r.Lane,
		USD: sp.USD, Prompts: sp.Prompts, Unknown: sp.Unknown, Overrun: overrun, Held: r.Held, Ticket: r.Ticket}
	if r.Job != nil {
		c.Job = &JobCard{Install: r.Job.Install, Workspace: r.Job.Workspace, Mode: r.Job.Mode}
	}
	if r.Handed != nil {
		c.Handed = r.Handed.Kind
	}
	return c
}

func (s *Server) programView() ProgramView {
	p := s.prog
	v := ProgramView{Name: p.Name, Version: s.version, Sandbox: s.sandbox, Forge: p.Forge.Kind, Notices: p.Notices, Approvers: grants(p.Approvers),
		Hours: p.Hours.Schedule, Templates: p.Templates, Models: p.Models.Blueprint, Images: p.Images.Blueprint, SandboxHour: p.Prices.Sandbox.Hour,
		Ticket: TicketView{Runs: p.Ticket.Runs == nil || *p.Ticket.Runs, Screenshots: p.Ticket.Screenshots == nil || *p.Ticket.Screenshots, Cost: p.Ticket.Cost}}
	if v.Notices == "" {
		v.Notices = program.NoticesSend
	}
	for i := range p.Lanes {
		l := &p.Lanes[i]
		unasked, asked := l.AgentRetries()
		v.Lanes = append(v.Lanes, LaneView{ID: l.ID, Members: grants(l.Members), Fallback: l.Fallback, Outside: l.Outside, Waits: l.Waits(), SmallFix: l.SmallFix,
			SelfApprove: l.SelfApprove, Protected: l.Protected, Review: l.Review, Unasked: unasked, Asked: asked, RetryHours: l.RetryWait().Hours()})
	}
	lim := p.Limits
	v.Limits = LimitsView{SmallFixLines: lim.SmallFixLines, SpendUSD: lim.SpendUSD, Investigate: lim.Budget.Investigate, Revise: lim.Budget.Revise, Build: lim.Budget.Build,
		Prove: lim.Budget.Prove, Tokens: lim.Budget.Tokens, Working: lim.Working, Jobs: lim.Jobs, PlanRounds: lim.PlanRounds, RequestsPerHour: lim.RequestsPerHour, ContextDays: lim.ContextDays}
	v.Intake = []IntakeView{}
	for _, in := range p.Intake {
		v.Intake = append(v.Intake, IntakeView{App: in.App, Repository: in.Repository, Environment: in.Environment, Paths: in.Paths})
	}
	v.Items = []ItemsView{}
	for _, it := range p.Items {
		v.Items = append(v.Items, ItemsView{Kind: it.Kind, Repository: it.Repository, Lanes: it.Lanes})
	}
	return v
}

func (s *Server) repoView(ctx context.Context, repo *program.Repository) (*RepoView, error) {
	v := &RepoView{Path: repo.Path, Service: repo.Service, Entity: repo.Entity, Work: repo.Work, Protected: repo.Protected, Approvers: grants(s.prog.ApproversOf(repo))}
	if v.Protected == nil {
		v.Protected = []string{}
	}
	sw, err := s.store.Switch(ctx, repo.Path)
	if err != nil {
		return nil, err
	}
	v.Stopped, v.Reason, v.By = sw.Stopped, sw.Reason, sw.By
	if !sw.At.IsZero() {
		at := sw.At.UTC()
		v.At = &at
	}
	return v, nil
}

func (s *Server) templateView(ctx context.Context, t *program.Template, asks []store.TestAsk, now time.Time) (*TemplateView, error) {
	window := time.Duration(t.Budget.Per)
	v := &TemplateView{Name: t.Name, Version: t.Version, Owner: t.Owner, Discipline: t.Discipline, Runs: t.Runs, Covers: t.Covers, Model: t.Model, Image: t.Image,
		RunUSD: t.Budget.Run, WindowUSD: t.Budget.Window, WindowHours: window.Hours(), RunsPerPerson: t.RunsPerPerson, LivesMinutes: t.RunLives().Minutes(),
		WaitsHours: t.RunWaits().Hours(), Risks: RisksView{Strangers: t.Risks.Strangers, Private: t.Risks.Private, Acts: t.Risks.Acts}, Offered: t.Offered.Kinds, Fits: t.Fits, Fence: t.Fence, HandedBy: t.HandedBy, Tools: []ToolView{}}
	for _, tool := range t.Tools {
		v.Tools = append(v.Tools, ToolView{ID: tool.ID, Description: tool.Description, Authority: tool.Authority, Product: tool.Product, Changes: tool.Changes, SendsOut: tool.SendsOut, Undo: tool.Undo})
	}
	if window > 0 {
		spent, err := s.store.TemplateSpend(ctx, t.Name, now.Add(-window))
		if err != nil {
			return nil, err
		}
		v.Spent = spent
	}
	v.Tests = TestsView{Tasks: len(t.Tests), State: "none"}
	if t.Live() {
		return v, nil
	}
	res, err := s.store.TemplateTest(ctx, t.Name, t.Version)
	if err != nil {
		return nil, err
	}
	switch {
	case !res.Ran():
		v.Tests.State = "untested"
		if res != nil {
			v.Tests.Unstarted = res.Unstarted
		}
	case res.Passed:
		v.Tests.State = "passed"
	default:
		v.Tests.State = "failed"
	}
	if res.Ran() {
		at := res.At.UTC()
		v.Tests.At = &at
		for i, task := range res.Tasks {
			switch {
			case task.Error != "":
				v.Tests.Failed = append(v.Tests.Failed, "Task "+strconv.Itoa(i+1)+": "+task.Error)
			case !task.Passed:
				v.Tests.Failed = append(v.Tests.Failed, "Task "+strconv.Itoa(i+1)+" lacked "+strings.Join(task.Missing, ", "))
			}
		}
	}
	if i := slices.IndexFunc(asks, func(a store.TestAsk) bool { return a.Name == t.Name && a.Version == t.Version }); i >= 0 {
		a := asks[i]
		v.Tests.Asked = &a
	}
	return v, nil
}

// grants is a list of grants as JSON writes it: never null.
func grants(g []program.Grant) []program.Grant {
	if g == nil {
		return []program.Grant{}
	}
	return g
}

// askTests asks the lead to run a template version's tests again, for who
// runs the program (GRF-2011).
func (s *Server) askTests(w http.ResponseWriter, r *http.Request) {
	person, ok := s.admin(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	err := s.desk.AskTest(r.Context(), name, person)
	switch {
	case errors.Is(err, desk.ErrNoTests):
		writeError(w, http.StatusNotFound, err.Error())
		return
	case err != nil:
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"template": name, "asked": true})
}
