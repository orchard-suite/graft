package desk

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/orchard-suite/graft/internal/hub"
	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/vantage"
)

// announce tells the conversations' hub which templates exist, so the hub
// can say who may use each and which version runs (ORC-2008). It keeps a
// copy of each first, so a version the hub names is always one Graft can
// run. announced says the hub took the list; until it does, Serve tells it
// again.
func (d *Desk) announce(ctx context.Context) {
	if d.vantage == nil {
		return
	}
	list := vantage.Templates{Templates: []vantage.Template{}, Aside: []vantage.Aside{}, Shelf: shelfTold(d.prog.Shelf)}
	for _, t := range d.prog.Agents {
		if err := d.keepVersion(ctx, t); err != nil {
			d.log.Warn("templates not told to the hub", "error", err)
			return
		}
		tested := "none: it has no agent of its own to test"
		if !t.Live() {
			res, err := d.store.TemplateTest(ctx, t.Name, t.Version)
			if err != nil {
				d.log.Warn("templates not told to the hub", "error", err)
				return
			}
			tested = testState(res)
		}
		list.Templates = append(list.Templates, announced(t, tested))
	}
	for _, b := range d.prog.Broken {
		if d.prog.Template(b.Name) == nil {
			list.Aside = append(list.Aside, vantage.Aside{Name: b.Name, Why: b.Why})
		}
	}
	err := d.vantage.Announce(ctx, list)
	d.announced.Store(err == nil)
	switch {
	case err != nil:
		d.log.Warn("templates not told to the hub", "error", err)
	default:
		d.log.Info("templates told to the hub", "templates", len(list.Templates), "aside", len(list.Aside), "shelf", len(list.Shelf))
	}
}

// announced is a template as the hub is told of it.
func announced(t *program.Template, tested string) vantage.Template {
	sum := sha256.Sum256([]byte(t.Reaches()))
	return vantage.Template{Name: t.Name, Version: t.Version, Mark: hub.Mark(t), Reaches: hex.EncodeToString(sum[:]),
		Owner: t.Owner, Model: t.Model, Tested: tested, Identity: t.Identity, Runs: t.Runs, Covers: t.Covers, Hosted: t.Hosted(),
		Fits: strings.Join(t.Fits, "; "), Settings: t.SettingsLine(), Work: t.Work, Fence: t.Fence, After: t.After,
		Repositories: strings.Join(t.Repositories, ", "), Reach: hub.ReachLine(t), Tools: hub.ToolsLine(t), Holds: holdsTold(t)}
}

// holdsTold is each shelf tool a template holds, by name and level.
func holdsTold(t *program.Template) []vantage.HeldTool {
	out := make([]vantage.HeldTool, 0, len(t.Tools))
	for i := range t.Tools {
		tool := &t.Tools[i]
		out = append(out, vantage.HeldTool{Tool: tool.ID, Level: tool.Level, Waits: t.ActWaits(tool)})
	}
	return out
}

// shelfTold is the shelf as the hub is told of it: each tool, its product,
// and its levels in words, and nothing the gate calls it by (ORC-1023
// point 10).
func shelfTold(shelf []program.ShelfTool) []vantage.ShelfTool {
	out := make([]vantage.ShelfTool, 0, len(shelf))
	for i := range shelf {
		s := &shelf[i]
		told := vantage.ShelfTool{ID: s.ID, Description: strings.TrimSpace(s.Description), Authority: s.Authority, ProductDecides: s.MCP}
		for _, l := range s.Levels {
			tool, _ := s.At(l.Name)
			told.Product = productHost(&tool)
			told.Levels = append(told.Levels, vantage.ShelfLevel{Name: l.Name, Description: strings.TrimSpace(l.Description), Changes: tool.Changes, SendsOut: tool.SendsOut})
		}
		out = append(out, told)
	}
	return out
}

// unnamed says the hub did not say which copy of a template runs: it has
// not taken the list yet, so nothing runs on a guess.
func unnamed(name string) string {
	return fmt.Sprintf("the hub has not said which version of %s runs yet; try again in a minute", name)
}

// named is the copy of a template the hub says runs, or why none does. A
// newer version waits at the hub for an admin's yes, and the one approved
// before it runs meanwhile, from the copy Graft kept.
func (d *Desk) named(ctx context.Context, t *program.Template, s *vantage.Served) (*program.Template, string, error) {
	switch {
	case s == nil:
		return nil, unnamed(t.Name), nil
	case s.Why != "":
		return nil, s.Why, nil
	case s.Name != t.Name:
		return nil, fmt.Sprintf("the hub says that conversation runs on %s, not %s", s.Name, t.Name), nil
	case current(t, s):
		return t, "", nil
	}
	old, err := d.keptCopy(ctx, t.Name, s.Version, s.Mark)
	if err != nil {
		return nil, "", err
	}
	if old == nil {
		return nil, fmt.Sprintf("the hub runs version %d of %s, and this Graft keeps no copy of it", s.Version, t.Name), nil
	}
	return old, "", nil
}

// current says the hub names the copy Graft runs now.
func current(t *program.Template, s *vantage.Served) bool {
	return s.Version == t.Version && s.Mark == hub.Mark(t)
}

// liveServes says why a live template's version is not lent, or nothing
// when it is: the hub names the copy Graft runs. An older version of a
// live template is never lent.
func liveServes(t *program.Template, s *vantage.Served) string {
	switch {
	case s == nil:
		return unnamed(t.Name)
	case s.Why != "":
		return s.Why
	case !current(t, s):
		return fmt.Sprintf("version %d of %s waits until an admin of the hub approves it", t.Version, t.Name)
	}
	return ""
}
