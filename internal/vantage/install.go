package vantage

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
)

// An install puts a job template into one workspace (VAN-3106): the hub
// holds it, its switches, and its settings, and fires each run of it onto
// the estate's broker (ORC-0062). Graft takes the fired event as a hint,
// and reads the install back from the hub before it runs anything
// (GRF-5010), so the event's sender never decides who a job acts for.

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

// PutInstall keeps an install on the fake, with the people it names and
// whether each is on.
func (f *Fake) PutInstall(in Install, people map[string]bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.installs == nil {
		f.installs = map[string]fakeInstall{}
	}
	f.installs[in.ID] = fakeInstall{in: in, people: people}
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
	if on, named := got.people[strings.ToLower(person)]; named && person != "" {
		in.Person = &InstallPerson{Address: strings.ToLower(person), On: on}
	}
	return in, nil
}
