package program

import (
	"fmt"
	"slices"
	"strings"
)

// A template builds on another (ORC-0075): it names the base it extends,
// and the load stacks the chain, lowest first. A base is a template only
// built on: it is never offered, handed, tested, or run, and says only
// what every template on it shares, such as an estate's or a domain's
// instructions, its image, its reach, and its tools. What a template adds
// on top never loosens what a base below it set.

// baseOnly are the fields a base leaves to the templates on it: who may
// hand work, what it is offered, how it runs, and its tests.
func (t *Template) baseOnly() error {
	switch {
	case !slug.MatchString(t.Name):
		return fmt.Errorf("name %q: want a slug", t.Name)
	case t.Version <= 0:
		return fmt.Errorf("version: a whole number above 0, raised by each change")
	case !email.MatchString(t.Owner):
		return fmt.Errorf("owner: the sign-in address of who answers for it")
	case t.Runs != "" || t.Covers != "":
		return fmt.Errorf("runs: a base is never run; the template on it says how it runs")
	case len(t.HandedBy) > 0 || len(t.Offered.Kinds) > 0 || len(t.Release) > 0:
		return fmt.Errorf("handed_by, offered, and release: a base is never handed work; the template on it says who hands it what")
	case len(t.Tests) > 0 || len(t.Fits) > 0 || len(t.Settings) > 0 || t.Work != "" || t.Fence != "":
		return fmt.Errorf("tests, fits, settings, work, and fence belong to the template that runs, not its base")
	case t.Discipline != "" && t.Discipline != DisciplineChange && t.Discipline != DisciplineWork:
		return fmt.Errorf("discipline %q: want %s or %s", t.Discipline, DisciplineChange, DisciplineWork)
	case t.Model != "" && ClaudeModel(t.Model) != nil:
		return fmt.Errorf("model: %w", ClaudeModel(t.Model))
	}
	return nil
}

// resolve stacks each template on its chain of bases. It returns the
// templates that run, each whole, and sets aside a base that does not
// load, every template on a broken chain, and a template that loosens its
// base, each with why.
func resolve(read []*Template) ([]*Template, []Broken) {
	byName := map[string]*Template{}
	for _, t := range read {
		byName[t.Name] = t
	}
	var out []*Template
	var broken []Broken
	for _, t := range read {
		if t.Base {
			if err := t.baseOnly(); err != nil {
				broken = append(broken, Broken{Name: t.Name, File: t.File, Why: fmt.Sprintf("base %s: %v", t.Name, err)})
			}
			continue
		}
		whole, err := stack(t, byName)
		if err == nil {
			err = whole.check()
		}
		if err != nil {
			broken = append(broken, Broken{Name: t.Name, File: t.File, Why: fmt.Sprintf("template %s: %v", t.Name, err)})
			continue
		}
		out = append(out, whole)
	}
	return out, broken
}

// stack is t on its chain of bases: a copy, the lowest base first, each
// layer added on the one below. A template with no base is itself.
func stack(t *Template, byName map[string]*Template) (*Template, error) {
	chain := []*Template{t}
	for at := t; at.Extends != ""; {
		next, ok := byName[at.Extends]
		switch {
		case !ok:
			return nil, fmt.Errorf("extends %s: no template of that name is in the folder", at.Extends)
		case !next.Base:
			return nil, fmt.Errorf("extends %s: that template runs; a template builds only on a base", at.Extends)
		case slices.Contains(chain, next):
			return nil, fmt.Errorf("extends %s: the chain comes back to itself", at.Extends)
		}
		if err := next.baseOnly(); err != nil {
			return nil, fmt.Errorf("extends %s: its base does not load: %v", next.Name, err)
		}
		chain = append(chain, next)
		at = next
	}
	slices.Reverse(chain)
	whole := *chain[0]
	whole.Tools = slices.Clone(whole.Tools)
	for _, upper := range chain[1:] {
		if err := whole.add(upper); err != nil {
			return nil, err
		}
	}
	whole.Stack = nil
	for _, b := range chain[:len(chain)-1] {
		whole.Stack = append(whole.Stack, b.Key())
	}
	whole.Name, whole.Version, whole.Owner, whole.Base, whole.Extends, whole.File = t.Name, t.Version, t.Owner, false, t.Extends, t.File
	return &whole, nil
}

// add lays upper on the layers stacked so far. Its instructions follow
// theirs; it adds hosts, tools, and acts that wait; it may set what they
// left out; and it never loosens what they set.
func (w *Template) add(upper *Template) error {
	switch {
	case upper.Discipline != "" && w.Discipline != "" && upper.Discipline != w.Discipline:
		return fmt.Errorf("discipline %s: its base %s works under %s", upper.Discipline, w.Name, w.Discipline)
	case w.Budget.Run > 0 && upper.Budget.Run > w.Budget.Run:
		return fmt.Errorf("budget.run %g: raises its base's %g", upper.Budget.Run, w.Budget.Run)
	case w.Budget.Window > 0 && upper.Budget.Window > w.Budget.Window:
		return fmt.Errorf("budget.window %g: raises its base's %g", upper.Budget.Window, w.Budget.Window)
	case w.RunsPerPerson > 0 && upper.RunsPerPerson > w.RunsPerPerson:
		return fmt.Errorf("runs_per_person %d: raises its base's %d", upper.RunsPerPerson, w.RunsPerPerson)
	case w.Lives > 0 && upper.Lives > w.Lives:
		return fmt.Errorf("lives: longer than its base's")
	case w.Waits > 0 && upper.Waits > w.Waits:
		return fmt.Errorf("waits: longer than its base's")
	}
	if err := w.Ceiling.loosens(upper.Ceiling); err != nil {
		return err
	}
	if upper.Ceiling.Memory != "" {
		w.Ceiling.Memory = upper.Ceiling.Memory
	}
	if upper.Ceiling.CPU != "" {
		w.Ceiling.CPU = upper.Ceiling.CPU
	}
	for _, p := range upper.Proof {
		if len(w.Proof) > 0 && !slices.Contains(w.Proof, p) {
			return fmt.Errorf("proof %s: its base takes only %s", p, strings.Join(w.Proof, ", "))
		}
	}
	tools := w.Tools
	for _, tool := range upper.Tools {
		i := slices.IndexFunc(tools, func(x TemplateTool) bool { return x.ID == tool.ID })
		if i < 0 {
			tools = append(tools, tool)
			continue
		}
		if err := narrows(tools[i], tool); err != nil {
			return fmt.Errorf("tool %s: %v", tool.ID, err)
		}
		tools[i] = tool
	}
	w.Tools = tools
	w.Instructions = strings.TrimSpace(strings.Join(slices.DeleteFunc([]string{strings.TrimSpace(w.Instructions), strings.TrimSpace(upper.Instructions)}, func(s string) bool { return s == "" }), "\n\n"))
	for _, h := range upper.Reach {
		if !slices.Contains(w.Reach, h) {
			w.Reach = append(slices.Clone(w.Reach), h)
		}
	}
	for _, id := range upper.WaitsFor {
		if !slices.Contains(w.WaitsFor, id) {
			w.WaitsFor = append(slices.Clone(w.WaitsFor), id)
		}
	}
	w.Risks = Risks{Strangers: w.Risks.Strangers || upper.Risks.Strangers, Private: w.Risks.Private || upper.Risks.Private, Acts: w.Risks.Acts || upper.Risks.Acts}
	set := func(dst *string, v string) {
		if v != "" {
			*dst = v
		}
	}
	set(&w.Discipline, upper.Discipline)
	set(&w.Identity, upper.Identity)
	set(&w.Image, upper.Image)
	set(&w.Model, upper.Model)
	set(&w.Sandbox, upper.Sandbox)
	set(&w.Runs, upper.Runs)
	set(&w.Covers, upper.Covers)
	set(&w.Work, upper.Work)
	set(&w.Fence, upper.Fence)
	if upper.Budget.Run > 0 {
		w.Budget.Run = upper.Budget.Run
	}
	if upper.Budget.Window > 0 {
		w.Budget.Window = upper.Budget.Window
	}
	if upper.Budget.Per > 0 {
		w.Budget.Per = upper.Budget.Per
	}
	if upper.RunsPerPerson > 0 {
		w.RunsPerPerson = upper.RunsPerPerson
	}
	if upper.Lives > 0 {
		w.Lives = upper.Lives
	}
	if upper.Waits > 0 {
		w.Waits = upper.Waits
	}
	if len(upper.Proof) > 0 {
		w.Proof = upper.Proof
	}
	w.HandedBy, w.Offered, w.Release, w.Tests, w.Fits, w.Settings = upper.HandedBy, upper.Offered, upper.Release, upper.Tests, upper.Fits, upper.Settings
	w.Name = upper.Name
	return nil
}

// narrows says why tool, named again above its base, reaches more than
// the base's tool of its id, or nothing: it keeps the authority, product,
// and action, takes scopes, paths, and calls within the base's, and keeps
// every limit the base set.
func narrows(base, tool TemplateTool) error {
	switch {
	case tool.Authority != base.Authority || tool.Product != base.Product || tool.Action != base.Action:
		return fmt.Errorf("its base's tool acts by %s at %s%s; a template above may narrow a tool, never move it", base.Authority, base.Product, base.Action)
	case tool.Changes && !base.Changes:
		return fmt.Errorf("changes: its base's tool changes nothing")
	case base.SendsOut && !tool.SendsOut:
		return fmt.Errorf("sends_out: its base's tool sends out of the estate, and says so")
	case base.HubOnly && !tool.HubOnly:
		return fmt.Errorf("hub_only: its base's tool answers the hub alone")
	case tool.Serve != nil && base.Serve == nil:
		return fmt.Errorf("serve: its base's tool is not served to a plain client")
	case len(base.Calls) > 0 && len(tool.Calls) == 0:
		return fmt.Errorf("calls: its base's tool names the only calls it may make")
	}
	for _, s := range tool.Scopes {
		if !slices.Contains(base.Scopes, s) {
			return fmt.Errorf("scope %s: its base's tool has only %s", s, strings.Join(base.Scopes, ", "))
		}
	}
	for _, p := range tool.Paths {
		if !slices.ContainsFunc(base.Paths, func(b string) bool { return beneath(p, b) }) {
			return fmt.Errorf("path %s: its base's tool reaches only %s", p, strings.Join(base.Paths, ", "))
		}
	}
	for _, c := range tool.Calls {
		if len(base.Calls) > 0 && !slices.Contains(base.Calls, c) {
			return fmt.Errorf("call %s: its base's tool makes only %s", c, strings.Join(base.Calls, ", "))
		}
	}
	return nil
}

// beneath says path p is base or below it.
func beneath(p, base string) bool {
	base = strings.TrimSuffix(base, "/")
	return p == base || strings.HasPrefix(p, base+"/")
}
