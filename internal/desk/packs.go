package desk

import (
	"context"
	"strings"

	"github.com/orchard-suite/graft/internal/annals"
	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/runtime/claude"
	"github.com/orchard-suite/graft/internal/toolshed"
	kit "github.com/orchard-suite/platformkit/v3/annals"
)

// A conversation holds what its person's packs hold, as their laptop
// does (ORC-0080): Toolshed says which packs, and each pack's shelf tools
// at their levels, plugins, and skills. As a session starts, Graft adds
// the shelf tools to its template's own, served like them, and keeps its
// Claude Code to the plugins and skills held.

// Packs reads what a person holds in their sessions: the last answer,
// and stale, where Toolshed does not answer now.
type Packs interface {
	For(ctx context.Context, person string) (p toolshed.Packs, stale bool, err error)
}

// equip is t with what person's packs hold added, and the plugins and
// skills they hold, nil where no packs are read. A Toolshed with no
// answer, now or kept, leaves the session its template alone and none
// of the image's plugins or skills: a session never holds more than the
// shed gives.
func (d *Desk) equip(ctx context.Context, session, person string, t *program.Template) (*program.Template, *claude.Holds) {
	if d.packs == nil || t == nil {
		return t, nil
	}
	p, stale, err := d.packs.For(ctx, person)
	if err != nil {
		d.log.Warn("a session starts with no packs: Toolshed did not answer", "session", session, "error", err)
		return t, &claude.Holds{}
	}
	shelf, plugins, skills := p.Loads()
	held := make([]program.Held, 0, len(shelf))
	for _, s := range shelf {
		held = append(held, program.Held{Tool: s.Tool, Level: s.Level})
	}
	out, off := d.prog.Equipped(t, held)
	for _, why := range off {
		d.log.Warn("a pack's shelf tool is left off a session", "session", session, "template", t.Key(), "why", why)
	}
	names := strings.Join(p.Names(), ",")
	d.log.Info("session equipped from its packs", "session", session, "template", t.Key(), "packs", names, "shed", p.ShedDigest, "stale", stale,
		"shelf", len(out.Tools)-len(t.Tools), "plugins", len(plugins), "skills", len(skills))
	d.annals.PostLive(ctx, session, person, "equipped", annals.Step{Verb: "conversation.equipped",
		Items:  []kit.Item{{System: "toolshed", Kind: "shed", ID: p.ShedDigest}},
		Labels: map[string]string{"template": t.Key(), "packs": names, "shed": p.ShedDigest, "stale": boolText(stale)}})
	return out, &claude.Holds{Plugins: plugins, Skills: skills}
}

func boolText(b bool) string {
	if b {
		return "true"
	}
	return "false"
}
