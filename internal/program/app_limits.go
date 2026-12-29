package program

import (
	"fmt"
	"slices"
)

// AppLimits are the apps the hub's admins hold a person's agent back in,
// each by its name and the most the agent may do there (VAN-5021): a
// shelf tool's id, or a live template's name for every tool it holds. An
// app no limit names is held as the template and the person's packs say.
// A limit only narrows: it never gives a tool or a level.
type AppLimits map[string]string

// The most an agent may do in an app: nothing, read, or read and change
// what reaches nobody else.
const (
	MayNothing = "none"
	MayRead    = "read"
	MayChange  = "change"
)

// strictest is the tightest limit on any of the names, "" where none is
// limited. A limit Graft does not know holds the app back whole.
func (l AppLimits) strictest(names ...string) string {
	out := ""
	for _, name := range names {
		switch may, ok := l[name]; {
		case !ok || out == MayNothing:
		case may != MayRead && may != MayChange:
			out = MayNothing
		case out != MayRead:
			out = may
		}
	}
	return out
}

func within(may string, tool *TemplateTool) bool {
	switch may {
	case "":
		return true
	case MayRead:
		return !tool.Changes && !tool.SendsOut
	case MayChange:
		return !tool.SendsOut
	}
	return false
}

// AtMost is the tool at its highest level, at or below level, that a
// limit lets through. False when it has none.
func (s *ShelfTool) AtMost(level, may string) (TemplateTool, bool) {
	for i := s.rank(level); i >= 0; i-- {
		if tool, _ := s.At(s.Levels[i].Name); within(may, &tool) {
			return tool, true
		}
	}
	return TemplateTool{}, false
}

// HeldBack is t with each of its tools held at its highest level the
// limits let through, and why each it no longer holds was left off. t
// itself is not changed.
func (p *Program) HeldBack(t *Template, limits AppLimits) (*Template, []string) {
	if len(limits) == 0 {
		return t, nil
	}
	out := *t
	out.Tools = nil
	var off []string
	for _, tool := range t.Tools {
		names := []string{tool.ID}
		if t.Live() {
			names = append(names, t.Name)
		}
		may := limits.strictest(names...)
		if !within(may, &tool) {
			var lower TemplateTool
			ok := false
			if s := p.ShelfTool(tool.ID); s != nil {
				lower, ok = s.AtMost(tool.Level, may)
			}
			if !ok {
				off = append(off, fmt.Sprintf("%s: an admin of the hub holds it at %s, and it has no such level", tool.ID, may))
				continue
			}
			if tool.Serve == nil {
				lower.Serve = nil
			}
			tool = lower
		}
		out.Tools = append(out.Tools, tool)
	}
	out.WaitsFor = slices.DeleteFunc(slices.Clone(t.WaitsFor), func(id string) bool { return out.Tool(id) == nil })
	return &out, off
}

// HoldBack is the shelf tools held, each at its highest level the limits
// let through, and why each left off was.
func (p *Program) HoldBack(held []Held, limits AppLimits) ([]Held, []string) {
	if len(limits) == 0 {
		return held, nil
	}
	var out []Held
	var off []string
	for _, h := range held {
		may := limits.strictest(h.Tool)
		if s := p.ShelfTool(h.Tool); s != nil && may != "" && s.rank(h.Level) >= 0 {
			tool, ok := s.AtMost(h.Level, may)
			if !ok {
				off = append(off, fmt.Sprintf("%s: an admin of the hub holds it at %s, and it has no such level", h.Tool, may))
				continue
			}
			h.Level = tool.Level
		}
		out = append(out, h)
	}
	return out, off
}
