package program

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// A shelf tool is declared once, in the runtime's config (ORC-1023 point
// 1): its product, how it gets its authority, and its levels. A level is
// a name in plain words and what it may do, each holding all of the one
// before it (point 2). A template names shelf tools by name and level and
// writes none out (point 5), and so does a person's pack (ORC-0080): a
// live session, a run on an item, and a job hold a tool the same way
// (point 6).

// ShelfTool is one tool on the shelf.
type ShelfTool struct {
	ID string `yaml:"id"`
	// Wires names a tool a suite member ships, as product/id, that this
	// file wires for the estate: how its calls get their authority and are
	// served, and each level's scopes. Its levels are the member's.
	Wires       string `yaml:"wires"`
	Description string `yaml:"description"`
	// Authority is how its calls get their authority, as a template tool's.
	Authority string `yaml:"authority"`
	// Product is the address of what an AsPerson tool's pass is for.
	Product string `yaml:"product"`
	// Tenant names the other tenant of the sign-in provider an AsPerson
	// tool's passes are got in, one of the program file's tenants; empty is
	// the estate's own.
	Tenant string `yaml:"tenant"`
	// Action is the hub action an AsMachine tool calls through the door.
	Action string `yaml:"action"`
	// Undo says what any level changes can be undone.
	Undo    bool              `yaml:"undo"`
	HubOnly bool              `yaml:"hub_only"`
	Inputs  map[string]string `yaml:"inputs"`
	// Serve opens the tool to a client in a sandbox. Every tool but one
	// only the hub reads names it, and a machine tool names it for a
	// workspace job to hold it (GRF-2018); a live template, which has no
	// sandbox, holds the tool unserved.
	Serve *Serve `yaml:"serve"`
	// Card says how a call of the tool reads on its live card in a
	// conversation (ORC-0085); a tool with none keeps its plain row.
	Card *Card `yaml:"card"`
	// Timeout is how long an agent waits for one call of the tool, as a
	// duration; one that names none has CallTimeout. A product slower than
	// that names more than its own limit, so the product gives up first.
	Timeout string `yaml:"timeout"`
	MCP     bool   `yaml:"mcp"`
	CA      string `yaml:"ca"`
	// Levels are lowest first.
	Levels []Level `yaml:"levels"`
	File   string  `yaml:"-"`
}

// Level is one level of a shelf tool: its name, what it adds in plain
// words, and what it adds to the level before it: scopes at the product,
// paths it reads under, calls past a read, an MCP server's tools by name,
// and whether it changes or sends something out. What a level below holds,
// it holds too.
type Level struct {
	Name        string   `yaml:"name"`
	Description string   `yaml:"description"`
	Scopes      []string `yaml:"scopes"`
	Paths       []string `yaml:"paths"`
	Calls       []string `yaml:"calls"`
	Tools       []string `yaml:"tools"`
	Changes     bool     `yaml:"changes"`
	SendsOut    bool     `yaml:"sends_out"`
}

// At is the tool as a template or a pack holds it at level: what that
// level and every one before it hold. False when the tool has no such
// level.
func (s *ShelfTool) At(level string) (TemplateTool, bool) {
	at := slices.IndexFunc(s.Levels, func(l Level) bool { return l.Name == level })
	if at < 0 {
		return TemplateTool{}, false
	}
	tool := TemplateTool{ID: s.ID, Level: level, Authority: s.Authority, Product: s.Product, Tenant: s.Tenant, Action: s.Action, HubOnly: s.HubOnly, Inputs: s.Inputs, MCP: s.MCP, CA: s.CA}
	if s.Serve != nil {
		serve := *s.Serve
		tool.Serve = &serve
	}
	if s.Card != nil {
		card := *s.Card
		tool.Card = &card
	}
	// The shelf's check read it, so it parses.
	tool.Timeout, _ = time.ParseDuration(strings.TrimSpace(s.Timeout))
	words := []string{strings.TrimSpace(s.Description)}
	add := func(to []string, more []string) []string {
		for _, m := range more {
			if !slices.Contains(to, m) {
				to = append(to, m)
			}
		}
		return to
	}
	for _, l := range s.Levels[:at+1] {
		tool.Scopes, tool.Paths, tool.Calls = add(tool.Scopes, l.Scopes), add(tool.Paths, l.Paths), add(tool.Calls, l.Calls)
		tool.Tools = add(tool.Tools, l.Tools)
		tool.Changes, tool.SendsOut = tool.Changes || l.Changes, tool.SendsOut || l.SendsOut
		words = append(words, strings.TrimSpace(l.Description))
	}
	tool.Undo = s.Undo && tool.Changes
	tool.Description = strings.Join(slices.DeleteFunc(words, func(w string) bool { return w == "" }), " ")
	return tool, true
}

// ReadAt is the tool at its highest level, at or below level, that changes
// nothing and sends nothing out. False when it has none.
func (s *ShelfTool) ReadAt(level string) (TemplateTool, bool) {
	return s.AtMost(level, MayRead)
}

// rank is the place of level among the tool's levels, lowest first, or -1.
func (s *ShelfTool) rank(level string) int {
	return slices.IndexFunc(s.Levels, func(l Level) bool { return l.Name == level })
}

func (s *ShelfTool) check() error {
	if !slug.MatchString(s.ID) {
		return fmt.Errorf("id %q: want a slug", s.ID)
	}
	if len(s.Levels) == 0 {
		return fmt.Errorf("tool %s: name its levels, lowest first", s.ID)
	}
	names := map[string]bool{}
	for _, l := range s.Levels {
		if !slug.MatchString(l.Name) || names[l.Name] {
			return fmt.Errorf("tool %s: level %q: want a slug, once", s.ID, l.Name)
		}
		names[l.Name] = true
	}
	if s.Undo {
		if top, _ := s.At(s.Levels[len(s.Levels)-1].Name); !top.Changes {
			return fmt.Errorf("tool %s: undo says what it changes can be undone, and no level changes anything", s.ID)
		}
	}
	// A machine tool with no serve is a live template's alone; served, it
	// is a workspace job's too, and a live template holds it unserved
	// (GRF-2018).
	machine := s.Authority == AsMachine
	unserved := (machine && s.Serve == nil) || s.HubOnly
	if s.Card != nil {
		if unserved || machine {
			return fmt.Errorf("tool %s: card: only the calls of a tool served to a person's conversation show on a card", s.ID)
		}
		if err := s.Card.check(); err != nil {
			return fmt.Errorf("tool %s: card: %w", s.ID, err)
		}
	}
	if err := s.checkTimeout(); err != nil {
		return err
	}
	if s.Serve == nil && !unserved {
		return fmt.Errorf("tool %s: a shelf tool is served on the gate; name serve, with the variable that tells its client where", s.ID)
	}
	// Each level is checked as the one tool of a template that holds it:
	// a live one where the tool is never served, and a workspace job where
	// a machine tool is.
	for _, l := range s.Levels {
		tool, _ := s.At(l.Name)
		probe := &Template{Name: "shelf", Identity: "shelf", Tools: []TemplateTool{tool}, Risks: Risks{Acts: tool.Changes || tool.SendsOut, Strangers: tool.Authority == AsPublic}}
		switch {
		case unserved:
			probe.Runs = RunsLive
		case machine:
			probe.Runs = RunsWorkspace
		}
		if err := probe.checkTools(); err != nil {
			return fmt.Errorf("level %s: %w", l.Name, err)
		}
	}
	return nil
}

// LoadShelf reads every shelf tool in dir, one .yaml or .yml file each.
// A file that does not load is set aside with why, as a template is
// (GRF-6009): it stops only itself. A template that names its tool is set
// aside in turn, and a pack that holds it holds it no more, each saying
// so, so nothing holds less than it says.
func LoadShelf(dir string) ([]ShelfTool, []Broken, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, fmt.Errorf("shelf: %w", err)
	}
	var out []ShelfTool
	var aside []Broken
	ids := map[string]string{}
	for _, e := range entries {
		ext := filepath.Ext(e.Name())
		if e.IsDir() || (ext != ".yaml" && ext != ".yml") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		stem := strings.TrimSuffix(e.Name(), ext)
		raw, err := os.ReadFile(path)
		if err != nil {
			aside = append(aside, Broken{Name: stem, File: path, Why: err.Error()})
			continue
		}
		s, err := ParseShelfTool(raw)
		if err != nil {
			aside = append(aside, Broken{Name: idIn(raw, stem), File: path, Why: err.Error()})
			continue
		}
		if other, ok := ids[s.ID]; ok {
			aside = append(aside, Broken{Name: s.ID, File: path, Why: fmt.Sprintf("tool %s is in both %s and %s", s.ID, other, path)})
			continue
		}
		ids[s.ID], s.File = path, path
		out = append(out, *s)
	}
	return out, aside, nil
}

// idIn is the id a shelf file gives its tool, where its top level reads
// as YAML with an id that is a slug, else its file's.
func idIn(raw []byte, file string) string {
	var top struct {
		ID string `yaml:"id"`
	}
	if yaml.Unmarshal(raw, &top) == nil && slug.MatchString(top.ID) {
		return top.ID
	}
	return file
}

// ParseShelfTool reads and checks one shelf tool. A key it does not know
// is an error.
func ParseShelfTool(raw []byte) (*ShelfTool, error) {
	s, err := decodeShelfTool(raw)
	if err != nil {
		return nil, err
	}
	if s.Wires != "" {
		// A wiring is checked whole, once it lies on what it wires, and
		// names its tool as the member does.
		if _, id, ok := strings.Cut(s.Wires, "/"); ok && s.ID == "" {
			s.ID = id
		}
		return s, nil
	}
	if err := s.check(); err != nil {
		return nil, err
	}
	return s, nil
}

// ServesCloud says a shelf tool serves the Azure command line, whose
// calls reach the gate over TLS.
func (p *Program) ServesCloud() bool {
	for _, s := range p.Shelf {
		if s.Serve != nil && s.Serve.Azure != "" {
			return true
		}
	}
	return false
}

// CloudHosts are the hosts the shelf serves the Azure command line, each
// once.
func (p *Program) CloudHosts() []string {
	var out []string
	for _, s := range p.Shelf {
		if host := cloudHost(s.Product, s.Serve); host != "" && !slices.Contains(out, host) {
			out = append(out, host)
		}
	}
	return out
}

// ShelfTool is the shelf's tool named id, or nil.
func (p *Program) ShelfTool(id string) *ShelfTool { return onShelf(p.Shelf, id) }

func onShelf(shelf []ShelfTool, id string) *ShelfTool {
	for i := range shelf {
		if shelf[i].ID == id {
			return &shelf[i]
		}
	}
	return nil
}

// Held is a shelf tool a person's pack holds, at a level.
type Held struct {
	Tool, Level string
}

// Equipped is t with the shelf tools held added to its own, each at its
// level, and why each that was not added was left off. A tool the
// template names already is its own; a held tool's variable or
// kubeconfig context or Azure cloud that the template already sets, a level the shelf
// lacks, and a tool that acts
// as the person on a template with no identity at the sign-in provider
// are left off, as is one in a tenant the template has no identity in, and a level that
// acts beyond the template's risks. A
// tool that sends out on a template that reads strangers and private data
// waits for the person's Send in a conversation (GRF-2014), and is left
// off a job's. A held tool that reads the public web makes the template
// read strangers, with the same waits (GRF-2015). On a template that only
// reads systems, a held forge, cluster, or cloud is held at its highest
// level that changes nothing (ORC-0080). A tool that serves an endpoint of
// a cloud whose Resource Manager no tool serves is left off. t itself is
// not changed.
func (p *Program) Equipped(t *Template, held []Held) (*Template, []string) {
	out := *t
	out.Tools = slices.Clone(t.Tools)
	out.WaitsFor = slices.Clone(t.WaitsFor)
	envs := map[string]bool{}
	take := func(product, tenant string, s *Serve) {
		for _, v := range s.claims(product, tenant) {
			envs[v] = true
		}
	}
	for _, tool := range t.Tools {
		if tool.Serve != nil {
			take(tool.Product, tool.Tenant, tool.Serve)
		}
	}
	var off []string
	for _, h := range held {
		s := p.ShelfTool(h.Tool)
		switch {
		case s == nil:
			off = append(off, h.Tool+": the shelf holds no such tool, or Graft set its file aside")
			continue
		case out.Tool(h.Tool) != nil:
			continue
		case s.Authority == AsForge && t.Job():
			off = append(off, h.Tool+": a job pushes to its template's repositories, never as a person")
			continue
		case s.Authority == AsPerson && t.Identity == "":
			off = append(off, h.Tool+": it acts as the person, and template "+t.Name+" names no identity")
			continue
		case slices.ContainsFunc(s.Serve.claims(s.Product, s.Tenant), func(v string) bool { return envs[v] }):
			off = append(off, h.Tool+": template "+t.Name+" sets its variable or names its context already")
			continue
		}
		if _, ok := p.AgentIn(t, s.Tenant); !ok && s.Tenant != "" {
			off = append(off, h.Tool+": it is in tenant "+s.Tenant+", where template "+t.Name+" has no agent identity")
			continue
		}
		tool, ok := s.At(h.Level)
		if !ok {
			off = append(off, fmt.Sprintf("%s: it has no level %s (%s)", h.Tool, h.Level, levelNames(s)))
			continue
		}
		if out.Systems == ReadOnly && tool.System() {
			if tool, ok = s.ReadAt(h.Level); !ok {
				off = append(off, fmt.Sprintf("%s: template %s only reads systems, and the tool has no level at or below %s that changes nothing", h.Tool, t.Name, h.Level))
				continue
			}
		}
		// The public web is strangers' text: a template that reaches
		// private data and holds it holds each tool that sends out to its
		// person's Send (GRF-2010).
		strangers := out.Risks.Strangers || tool.Authority == AsPublic
		var sends []string
		if strangers && !out.Risks.Strangers && out.Risks.Private {
			for _, own := range out.Tools {
				if own.SendsOut && !slices.Contains(out.WaitsFor, own.ID) {
					sends = append(sends, own.ID)
				}
			}
		}
		switch {
		case (tool.Changes || tool.SendsOut) && !out.Risks.Acts:
			off = append(off, h.Tool+" at "+h.Level+": it changes or sends something, and template "+t.Name+" does not declare it can")
			continue
		case len(sends) > 0 && t.Job():
			off = append(off, h.Tool+" at "+h.Level+": it reads strangers' text, template "+t.Name+" reaches private data and sends out by "+strings.Join(sends, ", ")+", and a job has nobody to send it")
			continue
		case tool.SendsOut && strangers && out.Risks.Private && t.Job():
			off = append(off, h.Tool+" at "+h.Level+": it sends something out, template "+t.Name+" reads strangers and private data, and a job has nobody to send it")
			continue
		case tool.SendsOut && strangers && out.Risks.Private:
			sends = append(sends, tool.ID)
		}
		out.WaitsFor = append(out.WaitsFor, sends...)
		out.Risks.Strangers = strangers
		take(s.Product, s.Tenant, s.Serve)
		out.Tools = append(out.Tools, tool)
	}
	kept, alone := cloudless(out.Tools)
	out.Tools = kept
	return &out, append(off, alone...)
}

// LivePacks is what a live session holds of the shelf tools held, and
// why each it does not hold was left off (GRF-2017). It is a template of
// the pack tools alone: the template live.packs_as names, with its
// identity and risks and none of its own tools, equipped as a
// conversation on it would be, so a pack tool is left off or waits in a
// live session as it would there. A live session has no sandbox, so it
// holds only a tool that acts as the person on a product, unserved, so
// one that serves git is held for its API alone; a tool that reaches a cluster, a cloud, the forge, or the public web, a machine
// tool, and one whose answer is the hub's alone are left off. Nil, with
// why, where live.packs_as names no template Graft runs.
func (p *Program) LivePacks(held []Held) (*Template, []string) {
	if len(held) == 0 {
		return nil, nil
	}
	if p.Live.PacksAs == "" {
		return nil, []string{"the program file names no live.packs_as, so a live session holds no pack tools"}
	}
	as := p.Template(p.Live.PacksAs)
	if as == nil {
		return nil, []string{"live.packs_as names " + p.Live.PacksAs + ", which Graft set aside, so a live session holds no pack tools"}
	}
	base := *as
	base.Tools, base.Picks, base.WaitsFor = nil, nil, slices.Clone(as.WaitsFor)
	out, off := p.Equipped(&base, held)
	kept := out.Tools[:0]
	for _, tool := range out.Tools {
		switch {
		case tool.Authority != AsPerson:
			off = append(off, tool.ID+": a live session has no sandbox, and only a tool that acts as the person on a product reaches one")
			continue
		case tool.HubOnly:
			off = append(off, tool.ID+": its answer is the hub's alone")
			continue
		case tool.Serve != nil && tool.Serve.Kubeconfig != "":
			off = append(off, tool.ID+": it serves kubectl in a sandbox, and a live session has none")
			continue
		case tool.Serve != nil && tool.Serve.Azure != "":
			off = append(off, tool.ID+": it serves the Azure command line in a sandbox, and a live session has none")
			continue
		}
		tool.Serve = nil
		kept = append(kept, tool)
	}
	out.Tools = kept
	if len(kept) == 0 {
		return nil, off
	}
	return out, off
}

func levelNames(s *ShelfTool) string {
	var names []string
	for _, l := range s.Levels {
		names = append(names, l.Name)
	}
	return strings.Join(names, ", ")
}

// decodeShelfTool reads one shelf tool, unchecked. A key it does not know
// is an error.
func decodeShelfTool(raw []byte) (*ShelfTool, error) {
	if err := refuseGoneShelfTool(raw); err != nil {
		return nil, err
	}
	var s ShelfTool
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&s); err != nil {
		return nil, err
	}
	return &s, nil
}
