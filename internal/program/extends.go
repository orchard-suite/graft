package program

import (
	"fmt"
	"slices"
	"strings"
)

// A template builds on another (ORC-0075): it names the base it extends,
// and the load stacks the chain, lowest first. A base is a template only
// built on: it is never tested or run, and says only
// what every template on it shares, such as an estate's or a domain's
// instructions, its image, its reach, and its tools. What a template adds
// on top never loosens what a base below it set.

// baseOnly are the fields a base leaves to the templates on it: how it
// runs, its release group, and its tests. Each tool it names is on shelf.
func (t *Template) baseOnly(shelf []ShelfTool) error {
	if err := (&Template{Picks: t.Picks}).equip(shelf); err != nil {
		return err
	}
	switch {
	case !slug.MatchString(t.Name):
		return fmt.Errorf("name %q: want a slug", t.Name)
	case t.Version <= 0:
		return fmt.Errorf("version: a whole number above 0, raised by each change")
	case !email.MatchString(t.Owner):
		return fmt.Errorf("owner: the sign-in address of who answers for it")
	case t.Runs != "" || t.Covers != "":
		return fmt.Errorf("runs: a base is never run; the template on it says how it runs")
	case len(t.Release) > 0:
		return fmt.Errorf("release: a base is never run; the template on it names its release group")
	case len(t.Tests) > 0 || len(t.Fits) > 0 || len(t.Settings) > 0 || t.Work != "" || t.Fence != "" || t.After != "":
		return fmt.Errorf("tests, fits, settings, work, fence, and after belong to the template that runs, not its base")
	case t.Model != "" && t.Model != Strongest && ClaudeModel(t.Model) != nil:
		return fmt.Errorf("model: %w", ClaudeModel(t.Model))
	}
	return nil
}

// resolve stacks each template on its chain of bases. It returns the
// templates that run, each whole, and sets aside a base that does not
// load, every template on a broken chain, and a template that loosens its
// base, each with why.
func resolve(read []*Template, shelf []ShelfTool, ships Ships) ([]*Template, []Broken) {
	byName := map[string]*Template{}
	for _, t := range read {
		byName[t.Name] = t
	}
	var out []*Template
	var broken []Broken
	for _, t := range read {
		if t.Base {
			if err := t.baseOnly(shelf); err != nil {
				broken = append(broken, Broken{Name: t.Name, File: t.File, Why: fmt.Sprintf("base %s: %v", t.Name, err)})
			}
			continue
		}
		var whole *Template
		var err error
		if t.Wires != "" {
			whole, err = wireJob(t, ships)
		} else {
			whole, err = stack(t, byName, shelf)
		}
		if err == nil {
			err = whole.equip(shelf)
		}
		if err == nil {
			err = whole.check()
		}
		if err != nil {
			broken = append(broken, Broken{Name: t.Name, File: t.File, Why: fmt.Sprintf("template %s: %v", t.Name, err)})
			continue
		}
		out = append(out, whole)
	}
	return afterJobs(out, broken)
}

// afterJobs sets aside a job that starts after a job no template here
// runs as a personal job: the hub would wait on a run that never comes.
func afterJobs(out []*Template, broken []Broken) ([]*Template, []Broken) {
	personal := map[string]bool{}
	for _, t := range out {
		personal[t.Name] = t.Runs == RunsPersonal
	}
	kept := out[:0:0]
	for _, t := range out {
		if t.After != "" && !personal[t.After] {
			broken = append(broken, Broken{Name: t.Name, File: t.File, Why: fmt.Sprintf("template %s: after %s: no personal job of that name runs here", t.Name, t.After)})
			continue
		}
		kept = append(kept, t)
	}
	return kept, broken
}

// stack is t on its chain of bases: a copy, the lowest base first, each
// layer added on the one below. A template with no base is itself.
func stack(t *Template, byName map[string]*Template, shelf []ShelfTool) (*Template, error) {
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
		if err := next.baseOnly(shelf); err != nil {
			return nil, fmt.Errorf("extends %s: its base does not load: %v", next.Name, err)
		}
		chain = append(chain, next)
		at = next
	}
	slices.Reverse(chain)
	whole := *chain[0]
	whole.Picks = slices.Clone(whole.Picks)
	for _, upper := range chain[1:] {
		if err := whole.add(upper, shelf); err != nil {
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
// left out; and it never loosens what they set: a tool they named it may
// name again only at the same level or one below it on the shelf.
func (w *Template) add(upper *Template, shelf []ShelfTool) error {
	if err := w.bounds(upper); err != nil {
		return err
	}
	for _, r := range upper.Repositories {
		if len(w.Repositories) > 0 && !slices.Contains(w.Repositories, r) {
			return fmt.Errorf("repositories %s: its base changes only %s", r, strings.Join(w.Repositories, ", "))
		}
	}
	if len(upper.Repositories) > 0 {
		w.Repositories = upper.Repositories
	}
	w.Plugins = addPlugins(w.Plugins, upper.Plugins)
	picks := w.Picks
	for _, p := range upper.Picks {
		i := slices.IndexFunc(picks, func(x Pick) bool { return x.Tool == p.Tool })
		if i < 0 {
			picks = append(picks, p)
			continue
		}
		if s := onShelf(shelf, p.Tool); s != nil && s.rank(p.Level) > s.rank(picks[i].Level) {
			return fmt.Errorf("tool %s at %s: its base holds it at %s; a template above may hold a tool at a lower level, never a higher one", p.Tool, p.Level, picks[i].Level)
		}
		picks[i] = p
	}
	w.Picks = picks
	w.Instructions = joined(w.Instructions, upper.Instructions)
	for _, id := range upper.WaitsFor {
		if !slices.Contains(w.WaitsFor, id) {
			w.WaitsFor = append(slices.Clone(w.WaitsFor), id)
		}
	}
	w.Risks = Risks{Strangers: w.Risks.Strangers || upper.Risks.Strangers, Private: w.Risks.Private || upper.Risks.Private, Acts: w.Risks.Acts || upper.Risks.Acts}
	w.setRun(upper)
	set(&w.Runs, upper.Runs)
	set(&w.Covers, upper.Covers)
	set(&w.Work, upper.Work)
	set(&w.Fence, upper.Fence)
	set(&w.Systems, upper.Systems)
	set(&w.After, upper.After)
	w.Release, w.Tests, w.Fits, w.Settings = upper.Release, upper.Tests, upper.Fits, upper.Settings
	w.Name = upper.Name
	return nil
}

// bounds refuses an upper layer that raises a budget, lengthens lives, or
// loosens the ceiling of the layers below it, and takes the ceiling it
// tightens.
func (w *Template) bounds(upper *Template) error {
	switch {
	case w.Budget.Run > 0 && upper.Budget.Run > w.Budget.Run:
		return fmt.Errorf("budget.run %g: raises its base's %g", upper.Budget.Run, w.Budget.Run)
	case w.Budget.Window > 0 && upper.Budget.Window > w.Budget.Window:
		return fmt.Errorf("budget.window %g: raises its base's %g", upper.Budget.Window, w.Budget.Window)
	case w.Lives > 0 && upper.Lives > w.Lives:
		return fmt.Errorf("lives: longer than its base's")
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
	return nil
}

// setRun takes what an upper layer sets of how a run runs: who its agent
// signs in as, its image, model, and sandbox, its budget and lives, and
// the hosts it reaches.
func (w *Template) setRun(upper *Template) {
	set(&w.Identity, upper.Identity)
	set(&w.Image, upper.Image)
	set(&w.Model, upper.Model)
	set(&w.Sandbox, upper.Sandbox)
	if upper.Budget.Run > 0 {
		w.Budget.Run = upper.Budget.Run
	}
	if upper.Budget.Window > 0 {
		w.Budget.Window = upper.Budget.Window
	}
	if upper.Budget.Per > 0 {
		w.Budget.Per = upper.Budget.Per
	}
	if upper.Lives > 0 {
		w.Lives = upper.Lives
	}
	for _, h := range upper.Reach {
		if !slices.Contains(w.Reach, h) {
			w.Reach = append(slices.Clone(w.Reach), h)
		}
	}
}

// set takes v where it is not empty.
func set(dst *string, v string) {
	if v != "" {
		*dst = v
	}
}
