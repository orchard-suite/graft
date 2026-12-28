package vantage

import (
	"context"
	"errors"
	"net/http"
)

// The hub says who may use an agent and which version of it runs
// (ORC-2008). Graft tells it which templates exist: each one it runs, at
// the version it serves, and each it set aside with why.

// Template is an agent template as Graft tells the hub of it.
type Template struct {
	Name    string `json:"name"`
	Version int    `json:"version"`
	// Mark names this copy of the version: what Graft keeps it by, and what
	// the hub names back when it says which copy runs.
	Mark string `json:"mark"`
	// Reaches changes when what a run can touch does (GRF-5016), so the hub
	// asks for a new yes only then.
	Reaches string `json:"reaches"`
	Owner   string `json:"owner"`
	Model   string `json:"model"`
	Tested  string `json:"tested"`
	// Identity is its agent's own identity at the sign-in provider.
	Identity     string `json:"identity"`
	Runs         string `json:"runs"`
	Covers       string `json:"covers"`
	Hosted       bool   `json:"hosted"`
	Fits         string `json:"fits"`
	Settings     string `json:"settings"`
	Work         string `json:"work"`
	Fence        string `json:"fence"`
	After        string `json:"after"`
	Repositories string `json:"repositories"`
	Reach        string `json:"reach"`
	Tools        string `json:"tools"`
}

// Aside is a template Graft runs none of, and why.
type Aside struct {
	Name string `json:"name"`
	Why  string `json:"why"`
}

// Templates is every template Graft holds, as one list: one it leaves out
// is one it holds no more.
type Templates struct {
	Templates []Template `json:"templates"`
	Aside     []Aside    `json:"aside"`
}

// ErrNoList is a hub from before the hub kept the list of templates.
var ErrNoList = errors.New("vantage: the hub keeps no list of templates")

// Announce tells the hub which templates exist: `PUT /runtime/templates`.
func (c *Client) Announce(ctx context.Context, t Templates) error {
	err := c.do(ctx, http.MethodPut, "/runtime/templates", t, "", nil)
	var e *Error
	if errors.As(err, &e) && e.Status == http.StatusNotFound {
		return ErrNoList
	}
	return err
}

// Served is which copy of a template the hub says runs: its version and
// the mark Graft announced it with, or why none does. Nil from a hub that
// keeps no list.
type Served struct {
	Name    string `json:"name"`
	Version int    `json:"version"`
	Mark    string `json:"mark"`
	Why     string `json:"why,omitempty"`
}

func (f *Fake) Announce(_ context.Context, t Templates) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Down {
		return errDown
	}
	if f.NoList {
		return ErrNoList
	}
	f.announced = append(f.announced, t)
	return nil
}

// Announced is each list of templates the fake was told, oldest first.
func (f *Fake) Announced() []Templates {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Templates(nil), f.announced...)
}
