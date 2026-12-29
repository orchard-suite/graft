package vantage

import (
	"context"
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
	// Holds is each shelf tool it holds, and at which level.
	Holds []HeldTool `json:"holds"`
}

// HeldTool is one shelf tool a template holds, by name and level.
type HeldTool struct {
	Tool  string `json:"tool"`
	Level string `json:"level"`
	// Waits says each of its acts waits for the person's Send.
	Waits bool `json:"waits"`
}

// ShelfTool is a tool on the shelf as the hub is told of it: what a person
// reads, and never its address, scope, path, or credential (ORC-1023
// point 10).
type ShelfTool struct {
	ID          string `json:"id"`
	Description string `json:"description"`
	// Authority is how its calls get their authority, as a template
	// tool's.
	Authority string `json:"authority"`
	// Product is the host of the product a tool that acts as the person
	// calls; empty for any other.
	Product string `json:"product"`
	// ProductDecides says the gate cannot tell a read from a change among
	// its calls, so what a level says it leaves alone is held by the
	// product and the person's own access, not by the gate.
	ProductDecides bool         `json:"product_decides"`
	Levels         []ShelfLevel `json:"levels"`
}

// ShelfLevel is one level of a shelf tool, lowest first. Changes and
// SendsOut are of the level with every one below it.
type ShelfLevel struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Changes     bool   `json:"changes"`
	SendsOut    bool   `json:"sends_out"`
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
	// Shelf is every tool on the shelf, whether or not a template holds it.
	Shelf []ShelfTool `json:"shelf"`
}

// Announce tells the hub which templates exist: `PUT /runtime/templates`.
func (c *Client) Announce(ctx context.Context, t Templates) error {
	return c.do(ctx, http.MethodPut, "/runtime/templates", t, "", nil)
}

// Served is which copy of a template the hub says runs: its version and
// the mark Graft announced it with, or why none does. Nil while the
// hub has taken no list yet.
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
	f.announced = append(f.announced, t)
	return nil
}

// Announced is each list of templates the fake was told, oldest first.
func (f *Fake) Announced() []Templates {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Templates(nil), f.announced...)
}
