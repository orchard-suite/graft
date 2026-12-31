package program

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// A suite member ships the jobs that work its own model, and the shelf
// tools they name (ORC-0060 point 5). The program file names the members
// it runs jobs from in ships; Graft reads each at start, and the estate's
// files wire what it ships: a shelf file with wires says how a tool is
// served, and a template file with wires says who answers for a job, who
// its agent signs in as, its model, image, and budget. A shipped job or
// tool no file wires does not run.

// Shipped is what one member ships, as its hub answers it.
type Shipped struct {
	Product   string        `json:"product"`
	Release   string        `json:"release"`
	Templates []ShippedFile `json:"templates"`
	Shelf     []ShippedFile `json:"shelf"`
}

// ShippedFile is one shipped template, by name, or shelf tool, by id, as
// the text a file of the estate's would hold.
type ShippedFile struct {
	Name    string `json:"name,omitempty"`
	ID      string `json:"id,omitempty"`
	Version int    `json:"version,omitempty"`
	Text    string `json:"text"`
}

// Hash says what the member ships, apart from the release it came in: a
// release that changes no job or tool hashes the same.
func (s *Shipped) Hash() string {
	raw, _ := json.Marshal(struct{ T, S []ShippedFile }{s.Templates, s.Shelf})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// Ship is what a member named in ships answered at load: what it ships, or
// why it could not be read.
type Ship struct {
	Got *Shipped
	Why string
}

// Ships are the members a program runs jobs from, by product.
type Ships map[string]Ship

// Fetch reads what product ships.
type Fetch func(product string) (*Shipped, error)

// Hashes are what each member shipped at load, by product; empty for one
// that could not be read, so a watcher sees it come back.
func (s Ships) Hashes() map[string]string {
	out := map[string]string{}
	for product, ship := range s {
		if ship.Got != nil {
			out[product] = ship.Got.Hash()
		} else {
			out[product] = ""
		}
	}
	return out
}

// shipped finds what wires names: a member in ships, and its file of name.
func (s Ships) shipped(wires string, pick func(*Shipped) []ShippedFile, key func(ShippedFile) string) (ShippedFile, error) {
	product, name, ok := strings.Cut(wires, "/")
	if !ok || !slug.MatchString(product) || !slug.MatchString(name) {
		return ShippedFile{}, fmt.Errorf("wires %q: want product/name, such as vantage/triage", wires)
	}
	ship, ok := s[product]
	switch {
	case !ok:
		return ShippedFile{}, fmt.Errorf("wires %s: the program file's ships names no %s", wires, product)
	case ship.Got == nil:
		return ShippedFile{}, fmt.Errorf("wires %s: what %s ships could not be read: %s", wires, product, ship.Why)
	}
	files := pick(ship.Got)
	at := slices.IndexFunc(files, func(f ShippedFile) bool { return key(f) == name })
	if at < 0 {
		return ShippedFile{}, fmt.Errorf("wires %s: %s ships no %s at release %s", wires, product, name, ship.Got.Release)
	}
	return files[at], nil
}

// owner is the member that ships id, or nothing.
func (s Ships) owner(id string, pick func(*Shipped) []ShippedFile, key func(ShippedFile) string) string {
	for product, ship := range s {
		if ship.Got != nil && slices.ContainsFunc(pick(ship.Got), func(f ShippedFile) bool { return key(f) == id }) {
			return product
		}
	}
	return ""
}

func shelfOfShip(s *Shipped) []ShippedFile     { return s.Shelf }
func templatesOfShip(s *Shipped) []ShippedFile { return s.Templates }
func byID(f ShippedFile) string                { return f.ID }
func byName(f ShippedFile) string              { return f.Name }

// wireShelf lays each wiring on the tool it wires, and sets aside a
// wiring that does not fit and an estate's own tool of a shipped tool's
// id, each with why.
func wireShelf(tools []ShelfTool, ships Ships) ([]ShelfTool, []Broken) {
	var out []ShelfTool
	var aside []Broken
	for _, t := range tools {
		if t.Wires == "" {
			if product := ships.owner(t.ID, shelfOfShip, byID); product != "" {
				aside = append(aside, Broken{Name: t.ID, File: t.File, Why: fmt.Sprintf("tool %s: %s ships it; wire it with wires: %s/%s, and name only how it is served", t.ID, product, product, t.ID)})
				continue
			}
			out = append(out, t)
			continue
		}
		whole, err := wireTool(t, ships)
		if err != nil {
			aside = append(aside, Broken{Name: t.ID, File: t.File, Why: fmt.Sprintf("tool %s: %v", t.ID, err)})
			continue
		}
		out = append(out, *whole)
	}
	return out, aside
}

// wireTool is the shipped tool w wires, with how the estate serves it: its
// authority, product, action, inputs, serve, and certificate, each level's
// scopes, and, where the estate says, how long a call may take. What each
// level reaches is the member's.
func wireTool(w ShelfTool, ships Ships) (*ShelfTool, error) {
	file, err := ships.shipped(w.Wires, shelfOfShip, byID)
	if err != nil {
		return nil, err
	}
	whole, err := decodeShelfTool([]byte(file.Text))
	if err != nil {
		return nil, fmt.Errorf("wires %s: what it ships does not load: %w", w.Wires, err)
	}
	switch {
	case whole.Wires != "" || whole.Serve != nil || whole.Authority != "":
		return nil, fmt.Errorf("wires %s: a shipped tool says what it reaches and leaves how it is served to the estate", w.Wires)
	case w.ID != whole.ID:
		return nil, fmt.Errorf("id %s: it wires %s, so it is that tool", w.ID, whole.ID)
	case w.Description != "" || w.Undo || w.Card != nil:
		return nil, fmt.Errorf("description, undo, and card are the tool's own; a wiring says how it is served")
	}
	for _, l := range w.Levels {
		at := slices.IndexFunc(whole.Levels, func(s Level) bool { return s.Name == l.Name })
		switch {
		case at < 0:
			return nil, fmt.Errorf("level %s: the tool has no such level", l.Name)
		case l.Description != "" || len(l.Paths) > 0 || len(l.Calls) > 0 || len(l.Tools) > 0 || l.Changes || l.SendsOut:
			return nil, fmt.Errorf("level %s: a wiring names only its scopes; what it reaches is the tool's own", l.Name)
		}
		whole.Levels[at].Scopes = l.Scopes
	}
	whole.Authority, whole.Product, whole.Action, whole.HubOnly = w.Authority, w.Product, w.Action, w.HubOnly
	whole.Tenant = w.Tenant
	whole.Inputs, whole.Serve, whole.MCP, whole.CA = w.Inputs, w.Serve, w.MCP, w.CA
	whole.Wires, whole.File = w.Wires, w.File
	if w.Timeout != "" {
		whole.Timeout = w.Timeout
	}
	if err := whole.check(); err != nil {
		return nil, err
	}
	return whole, nil
}

// wireJob is the shipped job w wires, with the estate's wiring on it. A
// wiring says who answers for the job (owner), its own version, who its
// agent signs in as, its model where the job names none, its image,
// sandbox, ceiling, budget and lives no larger than the job's, the hosts
// its sandbox reaches, its release group, and instructions and tests the
// estate adds. What the job does, whom it runs for, and what it holds are
// the member's. Its version is the job's and the wiring's together, so a
// change to either is a new version to test.
func wireJob(w *Template, ships Ships) (*Template, error) {
	file, err := ships.shipped(w.Wires, templatesOfShip, byName)
	if err != nil {
		return nil, err
	}
	job, err := decodeTemplate([]byte(file.Text))
	if err != nil {
		return nil, fmt.Errorf("wires %s: what it ships does not load: %w", w.Wires, err)
	}
	switch {
	case job.Base || job.Extends != "" || job.Wires != "":
		return nil, fmt.Errorf("wires %s: a shipped job stands alone", w.Wires)
	case w.Name != job.Name:
		return nil, fmt.Errorf("name %s: it wires %s, so it is that job", w.Name, job.Name)
	case w.Base || w.Extends != "":
		return nil, fmt.Errorf("a wiring lies on the job it wires and builds on no base")
	case w.Runs != "" || w.Covers != "" || len(w.Repositories) > 0 || len(w.Plugins) > 0 || len(w.Picks) > 0 || len(w.WaitsFor) > 0 || w.Risks != (Risks{}) || len(w.Fits) > 0 || len(w.Settings) > 0 || w.Work != "" || w.Fence != "" || w.After != "" || w.Judge:
		return nil, fmt.Errorf("runs, covers, repositories, plugins, tools, waits_for, risks, fits, settings, work, fence, after, and judge are the job's own; a wiring says who runs it, on what, and for how much")
	case w.Model != "" && job.Model != "":
		return nil, fmt.Errorf("model %s: the job runs on %s; a wiring names a model only for a job that names none", w.Model, job.Model)
	}
	whole := *job
	if err := whole.bounds(w); err != nil {
		return nil, err
	}
	whole.setRun(w)
	whole.Instructions = joined(whole.Instructions, w.Instructions)
	whole.Tests = append(slices.Clone(whole.Tests), w.Tests...)
	whole.Release = w.Release
	whole.Stack = []string{fmt.Sprintf("%s@%d", w.Wires, job.Version)}
	whole.Version = job.Version + w.Version
	whole.Owner, whole.Wires, whole.File = w.Owner, w.Wires, w.File
	if w.Version <= 0 {
		return nil, fmt.Errorf("version: a whole number above 0, raised by each change to the wiring")
	}
	return &whole, nil
}

// joined is two layers of instructions, the lower first.
func joined(lower, upper string) string {
	return strings.TrimSpace(strings.Join(slices.DeleteFunc([]string{strings.TrimSpace(lower), strings.TrimSpace(upper)}, func(s string) bool { return s == "" }), "\n\n"))
}
