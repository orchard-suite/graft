package desk

import (
	"context"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/orchard-suite/graft/internal/program"
)

// A conversation's sandbox has a ceiling, set by its template (ORC-0077
// point 15). Past its memory the cluster kills every process in the
// container the agent runs in, at once: the agent cannot be told then, so
// the turn under way ends failed with why, the kill is counted, and the
// conversation's next sandbox tells its agent first.

var ceilingKills, _ = otel.Meter("graft").Int64Counter("graft.sandbox.ceiling_kills",
	metric.WithDescription("Conversation sandboxes whose agent was killed for passing its memory ceiling, by program and template."))

// ceilingRead is how long after a sandbox stops its cluster is read again
// for why.
const ceilingRead = 3 * time.Second

// killedAtCeiling says whether the conversation's sandbox stopped because
// it passed its memory ceiling, and if so counts it and keeps it for the
// next sandbox's agent.
func (d *Desk) killedAtCeiling(ctx context.Context, h *hosted, c program.Ceiling) bool {
	k, ok := d.boxes.(Kills)
	if !ok || h.box == nil || h.box.Run == "" {
		return false
	}
	killed, err := k.CeilingKilled(ctx, h.box.Run)
	if err == nil && !killed {
		// The cluster writes why a container ended a moment after it ends.
		select {
		case <-ctx.Done():
			return false
		case <-time.After(ceilingRead):
		}
		killed, err = k.CeilingKilled(ctx, h.box.Run)
	}
	if err != nil {
		d.log.Warn("whether a conversation's sandbox passed its memory ceiling was not read", "conversation", h.id, "error", err)
		return false
	}
	if !killed {
		return false
	}
	template := sharedAgent
	if h.template != nil {
		template = h.template.Name
	}
	ceilingKills.Add(ctx, 1, metric.WithAttributes(attribute.String("program", d.prog.Name), attribute.String("template", template)))
	d.log.Warn("a conversation's sandbox passed its memory ceiling", "conversation", h.id, "run", h.box.Run, "template", template, "memory", c.Memory)
	d.mu.Lock()
	d.killed[h.id] = c.Memory
	d.mu.Unlock()
	return true
}

// ceilingWhy is what the person reads when their conversation's sandbox
// passed its memory ceiling.
func ceilingWhy(memory string) string {
	return "its sandbox passed its memory ceiling of " + memory + ", and every process in it was killed. Its files are kept; the next message opens a fresh sandbox"
}

// toldKilled is what the agent of a conversation whose last sandbox was
// killed at its ceiling is told first in its next, once; empty for none.
// It lives in this Graft's memory: one that starts again forgets it.
func (d *Desk) toldKilled(conversation string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	memory, ok := d.killed[conversation]
	if !ok {
		return ""
	}
	delete(d.killed, conversation)
	return "## Your last sandbox\n\nYour last sandbox passed its memory ceiling of " + memory + ", and every process in it was killed at once, you with them: what was running ended, and the turn under way failed. Your files and this conversation are kept. Do not run that work the same way again: run less at once, or ask your person to run it on their own machine, which has no ceiling.\n\n"
}
