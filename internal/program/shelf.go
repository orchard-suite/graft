package program

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// A shelf tool is declared once, in the runtime's config (ORC-1023 point
// 1): its product, how it gets its authority, and its levels. A level is
// a name and the calls it may make, each holding the calls of the one
// before it (point 2). A person's packs name shelf tools by name and
// level (ORC-0080), and a session of theirs holds each one so, beside its
// template's own tools.

// ShelfTool is one tool on the shelf: a template tool whose calls its
// levels say.
type ShelfTool struct {
	TemplateTool `yaml:",inline"`
	Levels       []Level `yaml:"levels"`
	File         string  `yaml:"-"`
}

// Level is a level of a shelf tool: its name, and the calls it adds to
// the level before it.
type Level struct {
	Name  string   `yaml:"name"`
	Calls []string `yaml:"calls"`
}

// At is the tool as a session holds it at level: its calls are those of
// that level and every one before it. False when the tool has no such
// level.
func (s *ShelfTool) At(level string) (TemplateTool, bool) {
	at := slices.IndexFunc(s.Levels, func(l Level) bool { return l.Name == level })
	if at < 0 {
		return TemplateTool{}, false
	}
	tool := s.TemplateTool
	tool.Calls = nil
	for _, l := range s.Levels[:at+1] {
		tool.Calls = append(tool.Calls, l.Calls...)
	}
	return tool, true
}

func (s *ShelfTool) check() error {
	if len(s.Calls) > 0 {
		return fmt.Errorf("tool %s: a shelf tool's calls are its levels'", s.ID)
	}
	if s.Serve == nil {
		return fmt.Errorf("tool %s: a shelf tool is served on the gate; name serve, with the variable that tells its client where", s.ID)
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
	top, _ := s.At(s.Levels[len(s.Levels)-1].Name)
	acts := top.Changes || top.SendsOut
	probe := &Template{Name: "shelf", Identity: "shelf", Tools: []TemplateTool{top}, Risks: Risks{Acts: acts, Strangers: top.Authority == AsPublic}}
	return probe.checkTools()
}

// LoadShelf reads every shelf tool in dir, one .yaml or .yml file each.
// Unlike a template, a tool that does not load stops Graft: a pack that
// names it would hold less than the shelf says.
func LoadShelf(dir string) ([]ShelfTool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("shelf: %w", err)
	}
	var out []ShelfTool
	ids := map[string]string{}
	for _, e := range entries {
		ext := filepath.Ext(e.Name())
		if e.IsDir() || (ext != ".yaml" && ext != ".yml") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("shelf: %w", err)
		}
		var s ShelfTool
		dec := yaml.NewDecoder(bytes.NewReader(raw))
		dec.KnownFields(true)
		if err := dec.Decode(&s); err != nil {
			return nil, fmt.Errorf("shelf %s: %w", path, err)
		}
		if err := s.check(); err != nil {
			return nil, fmt.Errorf("shelf %s: %w", path, err)
		}
		if other, ok := ids[s.ID]; ok {
			return nil, fmt.Errorf("shelf: tool %s is in both %s and %s", s.ID, other, path)
		}
		ids[s.ID], s.File = path, path
		out = append(out, s)
	}
	return out, nil
}

// ShelfTool is the shelf's tool named id, or nil.
func (p *Program) ShelfTool(id string) *ShelfTool {
	for i := range p.Shelf {
		if p.Shelf[i].ID == id {
			return &p.Shelf[i]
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
// kubeconfig context that the template already sets, a level the shelf
// lacks, and a tool that acts
// as the person on a template with no identity at the sign-in provider
// are left off, as is a level that acts beyond the template's risks. A
// tool that sends out on a template that reads strangers and private data
// waits for the person's Send in a conversation (GRF-2014), and is left
// off a job's. A held tool that reads the public web makes the template
// read strangers, with the same waits (GRF-2015). t itself is not changed.
func (p *Program) Equipped(t *Template, held []Held) (*Template, []string) {
	out := *t
	out.Tools = slices.Clone(t.Tools)
	out.WaitsFor = slices.Clone(t.WaitsFor)
	envs := map[string]bool{}
	taken := func(s *Serve) bool {
		for _, v := range s.Vars() {
			if envs[v] {
				return true
			}
		}
		return s.Kubeconfig != "" && envs["kubeconfig:"+s.Kubeconfig]
	}
	take := func(s *Serve) {
		for _, v := range s.Vars() {
			envs[v] = true
		}
		if s.Kubeconfig != "" {
			envs["kubeconfig:"+s.Kubeconfig] = true
		}
	}
	for _, tool := range t.Tools {
		if tool.Serve != nil {
			take(tool.Serve)
		}
	}
	var off []string
	for _, h := range held {
		s := p.ShelfTool(h.Tool)
		switch {
		case s == nil:
			off = append(off, h.Tool+": the shelf holds no such tool")
			continue
		case out.Tool(h.Tool) != nil:
			continue
		case s.Authority == AsForge && t.Job():
			off = append(off, h.Tool+": a job pushes to its template's repositories, never as a person")
			continue
		case s.Authority == AsPerson && t.Identity == "":
			off = append(off, h.Tool+": it acts as the person, and template "+t.Name+" names no identity")
			continue
		case taken(s.Serve):
			off = append(off, h.Tool+": template "+t.Name+" sets its variable or names its context already")
			continue
		}
		tool, ok := s.At(h.Level)
		if !ok {
			off = append(off, fmt.Sprintf("%s: it has no level %s (%s)", h.Tool, h.Level, levelNames(s)))
			continue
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
		take(s.Serve)
		out.Tools = append(out.Tools, tool)
	}
	return &out, off
}

func levelNames(s *ShelfTool) string {
	var names []string
	for _, l := range s.Levels {
		names = append(names, l.Name)
	}
	return strings.Join(names, ", ")
}
