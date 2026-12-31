package desk

import (
	"context"
	"strconv"
	"strings"

	"github.com/orchard-suite/graft/internal/annals"
	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/runtime/claude"
	"github.com/orchard-suite/graft/internal/toolshed"
	"github.com/orchard-suite/graft/internal/vantage"
	kit "github.com/orchard-suite/platformkit/v3/annals"
)

// A conversation holds what its person's packs hold, as their laptop
// does (ORC-0080): Toolshed says which packs, and each pack's shelf tools
// at their levels, plugins, and skills. As a session starts, Graft adds
// the shelf tools to its template's own, served like them, and keeps its
// Claude Code to the plugins and skills held. A builder holds its own
// entry's packs, as the shed declares it, and none of its starter's; its
// tools still act with the starter's sign-in.

// Packs reads what a person or a builder holds in a session: the last
// answer, and stale, where Toolshed does not answer now.
type Packs interface {
	For(ctx context.Context, person string) (p toolshed.Packs, stale bool, err error)
	ForBuilder(ctx context.Context, name string) (p toolshed.Packs, stale bool, err error)
}

// holder is whose packs a session holds: its person's, or its builder's
// where the shed declares the builder it is. A job holds none: its tools
// are the ones its install was turned on with.
type holder struct {
	Person, Builder string
	Job             bool
}

// holderOf is whose packs a conversation holds, as the hub read it back.
func holderOf(got vantage.Shared) holder {
	return holder{Person: got.Person, Builder: got.Builder, Job: jobOf(got) != nil}
}

func (h holder) packs(ctx context.Context, from Packs) (toolshed.Packs, bool, error) {
	if h.Builder != "" {
		return from.ForBuilder(ctx, h.Builder)
	}
	return from.For(ctx, h.Person)
}

// equip is t with what its holder's packs hold added, and the plugins and
// skills they hold, nil where no packs are read. A Toolshed with no
// answer, now or kept, leaves the session its template alone and none
// of the image's plugins or skills: a session never holds more than the
// shed gives. Every tool, the template's own and the packs', is held
// within apps, the limits the hub's admins set for the person. Each start logs and sends to Annals which packs and which
// version of each layer of its stack it ran (ORC-0080), so a
// session can be measured by its parts.
func (d *Desk) equip(ctx context.Context, session string, who holder, t *program.Template, stack *vantage.SharedStack, apps program.AppLimits) (*program.Template, *claude.Holds) {
	key := ""
	left := func(off []string) {
		for _, why := range off {
			d.log.Warn("a tool is left off a session", "session", session, "template", key, "why", why)
		}
	}
	if t != nil {
		key = t.Key()
		var off []string
		t, off = d.prog.HeldBack(t, apps)
		left(off)
	}
	labels := map[string]string{"template": key}
	if who.Builder != "" {
		labels["builder"] = who.Builder
	}
	var items []kit.Item
	var packs []string
	if stack != nil {
		labels["stack"], labels["layers"] = stack.Version, stack.Layers()
	}
	out, holds := t, (*claude.Holds)(nil)
	if d.packs != nil && t != nil && !who.Job {
		p, stale, err := who.packs(ctx, d.packs)
		if err != nil {
			d.log.Warn("a session starts with no packs: Toolshed did not answer", "session", session, "error", err)
			holds = &claude.Holds{}
			labels["packs"] = "unread"
		} else {
			shelf, plugins, skills := p.Loads()
			held := make([]program.Held, 0, len(shelf))
			for _, s := range shelf {
				held = append(held, program.Held{Tool: s.Tool, Level: s.Level})
			}
			held, off := d.prog.HoldBack(held, apps)
			left(off)
			out, off = d.prog.Equipped(t, held)
			left(off)
			holds = &claude.Holds{Plugins: plugins, Skills: skills}
			packs = p.Names()
			labels["packs"], labels["shed"], labels["stale"] = strings.Join(packs, ","), p.ShedDigest, boolText(stale)
			labels["shelf"], labels["plugins"], labels["skills"] = strconv.Itoa(len(out.Tools)-len(t.Tools)), strconv.Itoa(len(plugins)), strconv.Itoa(len(skills))
			items = append(items, kit.Item{System: "toolshed", Kind: "shed", ID: p.ShedDigest})
		}
	}
	if stack == nil && labels["packs"] == "" {
		return out, holds
	}
	args := []any{"session", session}
	for _, k := range []string{"template", "builder", "packs", "shed", "stale", "shelf", "plugins", "skills", "stack", "layers"} {
		if v, ok := labels[k]; ok {
			args = append(args, k, v)
		}
	}
	d.log.Info("session equipped", args...)
	d.annals.PostLive(ctx, session, who.Person, "equipped", equipped(labels, items, packs, stack))
	return out, holds
}

// equipped is the step Annals keeps for a session's equipping. A label
// holds a short, low-cardinality value, so each pack and each layer goes
// as an item of its own, and its label holds how many there are. The
// shed's digest is already an item, and the stack's version goes as one.
func equipped(labels map[string]string, items []kit.Item, packs []string, stack *vantage.SharedStack) annals.Step {
	sent := make(map[string]string, len(labels))
	for k, v := range labels {
		sent[k] = v
	}
	if packs != nil {
		sent["packs"] = strconv.Itoa(len(packs))
		for _, p := range packs {
			items = append(items, kit.Item{System: "toolshed", Kind: "pack", ID: p})
		}
	}
	delete(sent, "shed")
	if stack != nil {
		delete(sent, "stack")
		items = append(items, kit.Item{System: "vantage", Kind: "stack", ID: stack.Version})
		sent["layers"] = strconv.Itoa(len(stack.Parts))
		for _, p := range stack.Parts {
			items = append(items, kit.Item{System: "vantage", Kind: "layer", ID: p.Layer + ":" + p.Name, Title: p.Version})
		}
	}
	return annals.Step{Verb: "conversation.equipped", Items: items, Labels: sent}
}

func boolText(b bool) string {
	if b {
		return "true"
	}
	return "false"
}
