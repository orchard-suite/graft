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
// each line, an agent template, with what its tests spent in a window,
// the spend of each hour by line and model, the live sessions opened, and
// the program file as Graft loaded it. The page draws both of
// its views from it.

// Floor is the whole program, for who runs it.
type Floor struct {
	Program ProgramView `json:"program"`
	Days    int         `json:"days"`
	Since   time.Time   `json:"since"`
	// TotalUSD is what every agent run of the window spent, as the runtime
	// reported.
	TotalUSD float64           `json:"totalUsd"`
	Prompts  int               `json:"prompts"`
	Lines    []LineView        `json:"lines"`
	Hours    []store.HourSpend `json:"hours"`
	Live     LiveView          `json:"live"`
}

// LiveView is the live sessions the hub opened in the window, and how many
// held each template.
type LiveView struct {
	Opened     int            `json:"opened"`
	ByTemplate map[string]int `json:"byTemplate"`
}

// LineView is one line of the floor. Template is its setup in the program
// file; a line with spend and none is one the program file no longer names.
type LineView struct {
	Key      string        `json:"key"`
	Kind     string        `json:"kind"`
	Name     string        `json:"name"`
	Template *TemplateView `json:"template,omitempty"`
	USD      float64       `json:"usd"`
}

// ProgramView is the program file as Graft loaded it.
type ProgramView struct {
	Name         string          `json:"name"`
	Version      string          `json:"version"`
	Sandbox      string          `json:"sandbox"`
	Forge        string          `json:"forge"`
	Admins       []program.Grant `json:"admins"`
	Repositories []string        `json:"repositories"`
	// Owners and Withheld are what a conversation that forges as its
	// person reaches: every repository under the owners, but those withheld.
	Owners    []string   `json:"owners"`
	Withheld  []string   `json:"withheld"`
	Limits    LimitsView `json:"limits"`
	Templates string     `json:"templates,omitempty"`
	Models    string     `json:"models,omitempty"`
	Images    string     `json:"images,omitempty"`
	// SandboxHour is a sandbox's price per hour; nil leaves its cost
	// unknown (GRF-6007).
	SandboxHour *float64 `json:"sandboxHour,omitempty"`
}

type LimitsView struct {
	Tokens int64 `json:"tokens"`
}

// TemplateView is an agent template as Graft loaded it, with how its tests
// went and what it spent in its own budget window.
type TemplateView struct {
	Name         string     `json:"name"`
	Version      int        `json:"version"`
	Owner        string     `json:"owner"`
	Runs         string     `json:"runs,omitempty"`
	Repositories []string   `json:"repositories,omitempty"`
	Plugins      []string   `json:"plugins,omitempty"`
	Covers       string     `json:"covers,omitempty"`
	Model        string     `json:"model,omitempty"`
	Image        string     `json:"image,omitempty"`
	RunUSD       float64    `json:"runUsd"`
	WindowUSD    float64    `json:"windowUsd"`
	WindowHours  float64    `json:"windowHours"`
	Spent        float64    `json:"spent"`
	LivesMinutes float64    `json:"livesMinutes"`
	Tools        []ToolView `json:"tools"`
	Risks        RisksView  `json:"risks"`
	Fits         []string   `json:"fits,omitempty"`
	Fence        string     `json:"fence,omitempty"`
	Tests        TestsView  `json:"tests"`
}

// RisksView is which of the three risks a template carries.
type RisksView struct {
	Strangers bool `json:"strangers"`
	Private   bool `json:"private"`
	Acts      bool `json:"acts"`
}

type ToolView struct {
	ID string `json:"id"`
	// Level is the shelf level the template holds the tool at.
	Level       string `json:"level"`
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

// admin lets through who runs the program, and refuses anyone else.
func (s *Server) admin(w http.ResponseWriter, r *http.Request) (string, bool) {
	person := door.From(r.Context()).Email
	ok, err := s.desk.Admin(r.Context(), person)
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
	for _, h := range hours {
		f.TotalUSD += h.USD
		f.Prompts += h.Prompts
	}

	// The lines the program file names come first, in its order.
	lines := map[string]*LineView{}
	var order []string
	add := func(l *LineView) {
		lines[l.Key] = l
		order = append(order, l.Key)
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
		l := &LineView{Key: key, Kind: kind, Name: name}
		add(l)
		return l
	}
	for _, h := range hours {
		line(h.Line).USD += h.USD
	}
	for _, k := range order {
		f.Lines = append(f.Lines, *lines[k])
	}
	return f, nil
}

func (s *Server) programView() ProgramView {
	p := s.prog
	v := ProgramView{Name: p.Name, Version: s.version, Sandbox: s.sandbox, Forge: p.Forge.Kind, Admins: grants(p.Admins), Repositories: []string{},
		Owners: append([]string{}, p.Forge.Owners...), Withheld: append([]string{}, p.Forge.Withheld...),
		Limits:    LimitsView{Tokens: p.Limits.Tokens},
		Templates: p.Templates, Models: p.Models.Blueprint, Images: p.Images.Blueprint, SandboxHour: p.Prices.Sandbox.Hour}
	for _, r := range p.Repositories {
		v.Repositories = append(v.Repositories, r.Path)
	}
	return v
}

func (s *Server) templateView(ctx context.Context, t *program.Template, asks []store.TestAsk, now time.Time) (*TemplateView, error) {
	window := time.Duration(t.Budget.Per)
	v := &TemplateView{Name: t.Name, Version: t.Version, Owner: t.Owner, Runs: t.Runs, Repositories: t.Repositories, Covers: t.Covers, Model: t.Model, Image: t.Image,
		RunUSD: t.Budget.Run, WindowUSD: t.Budget.Window, WindowHours: window.Hours(), LivesMinutes: t.RunLives().Minutes(),
		Risks: RisksView{Strangers: t.Risks.Strangers, Private: t.Risks.Private, Acts: t.Risks.Acts}, Fits: t.Fits, Fence: t.Fence, Tools: []ToolView{}}
	for _, p := range t.Plugins {
		v.Plugins = append(v.Plugins, p.Named())
	}
	for _, tool := range t.Tools {
		v.Tools = append(v.Tools, ToolView{ID: tool.ID, Level: tool.Level, Description: tool.Description, Authority: tool.Authority, Product: tool.Product, Changes: tool.Changes, SendsOut: tool.SendsOut, Undo: tool.Undo})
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
		v.Tests.Failed = res.Why()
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
