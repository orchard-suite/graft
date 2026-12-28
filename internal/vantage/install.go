package vantage

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
)

// An install puts a template into one workspace (VAN-3106): the hub holds
// it, its switches, and its settings. A job's fire is a conversation the
// hub starts on the shared host, and a live template's install is the
// consent of the people it covers. Graft reads an install back from the
// hub before it lends a tool by it (GRF-5010), so no caller's word decides
// who a template acts for.

// Modes of an install, as the hub names them: a workspace job, a personal
// job, or a live template, whose tools the hub's own agent holds for each
// person the install covers (ORC-0063).
const (
	ModeWorkspace = "workspace"
	ModePersonal  = "personal"
	ModeLive      = "live"
)

// Install is a job's install as the hub answers it now.
type Install struct {
	ID        string `json:"id"`
	Template  string `json:"template"`
	Workspace string `json:"workspace"`
	Mode      string `json:"mode"`
	// Serves is which copy of the template the install runs, or why none does.
	Serves *Served `json:"serves"`
	// Model is the install's model setting; empty runs the template's.
	Model string `json:"model"`
	// On says a workspace job is switched on; By is who switched it, its
	// workspace's owner or an admin.
	On bool   `json:"on"`
	By string `json:"by"`
	// Person is the person asked about, as the install names them: nil
	// when it does not name them.
	Person *InstallPerson `json:"person"`
	// Acts is how the workspace lets the job act, ActsSuggest or ActsDo;
	// Guidance is what the workspace's owner wrote for its runs.
	Acts     string `json:"acts"`
	Guidance string `json:"guidance"`
	// Budget is what the install's runs may spend over a rolling window,
	// as the hub sets it on the install; nil when it sets none (VAN-3119).
	Budget *InstallBudget `json:"budget"`
}

// InstallBudget is an install's budget: Amount US dollars per window,
// Per whole days or hours, as 7d or 36h.
type InstallBudget struct {
	Amount float64 `json:"amount"`
	Per    string  `json:"per"`
}

// How an install lets its job act, as the hub's setting names it.
const (
	// ActsSuggest suggests changes and makes none itself.
	ActsSuggest = "suggest"
	// ActsDo makes changes.
	ActsDo = "do"
)

// InstallPerson is one person a personal job's install names: their
// sign-in address, and whether the job is on for them.
type InstallPerson struct {
	Address string `json:"address"`
	On      bool   `json:"on"`
}

// ErrNoInstall is an install the hub does not hold, or does not show Graft.
var ErrNoInstall = errors.New("vantage: no such install")

// Install reads an install back from the hub, and, for person, whether it
// names them and is on for them: `GET /installs/{id}?person=`.
func (c *Client) Install(ctx context.Context, id, person string) (Install, error) {
	path := "/installs/" + url.PathEscape(id)
	if person != "" {
		path += "?person=" + url.QueryEscape(strings.ToLower(person))
	}
	var out Install
	err := c.do(ctx, http.MethodGet, path, nil, "", &out)
	var e *Error
	if errors.As(err, &e) && e.Status == http.StatusNotFound {
		return Install{}, ErrNoInstall
	}
	return out, err
}

type fakeInstall struct {
	in     Install
	people map[string]bool
}

func (f *Fake) Install(_ context.Context, id, person string) (Install, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Down {
		return Install{}, errDown
	}
	got, ok := f.installs[id]
	if !ok {
		return Install{}, ErrNoInstall
	}
	in := got.in
	in.Serves = f.runs(in.Serves, in.Template)
	if on, named := got.people[strings.ToLower(person)]; named && person != "" {
		in.Person = &InstallPerson{Address: strings.ToLower(person), On: on}
	}
	return in, nil
}

// Strongest is the model the hub's estate names as its strongest, which an
// install whose model is the word strongest runs on: `GET /jobs/settings`.
// It is empty when the estate names none.
func (c *Client) Strongest(ctx context.Context) (string, error) {
	var out struct {
		Strongest *string `json:"strongest"`
	}
	if err := c.do(ctx, http.MethodGet, "/jobs/settings", nil, "", &out); err != nil {
		return "", err
	}
	if out.Strongest == nil {
		return "", nil
	}
	return *out.Strongest, nil
}

// SetStrongest names the model the fake's estate calls strongest.
func (f *Fake) SetStrongest(model string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.strongest = model
}

func (f *Fake) Strongest(context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Down {
		return "", errDown
	}
	return f.strongest, nil
}
