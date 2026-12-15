package desk

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/orchard-suite/graft/internal/annals"
	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/runtime/claude"
	"github.com/orchard-suite/graft/internal/store"
	kit "github.com/orchard-suite/platformkit/v3/annals"
)

// A conversation on the shared host runs on the agent template its person
// picked (ORC-0077 point 10): Claude Code takes the template's model and
// instructions, and the gate lends it the template's tools, as for a run
// on an item. Its sandbox stays on the estate's own image, whose engine
// runs the runner. With no template it runs as Graft's own agent.

// hostedSession is how the gate names a shared conversation's session.
const hostedSession = "conversation:"

// hostedTemplate is the template a start or a resume names, or nil for
// none: no name, or the agent the shared host's hello names. One this
// Graft does not run is refused.
func (d *Desk) hostedTemplate(name string) (*program.Template, error) {
	if name == "" || name == sharedAgent {
		return nil, nil
	}
	t := d.prog.Template(name)
	switch {
	case t == nil:
		return nil, errors.New("this Graft runs no agent template " + name)
	case t.Live() || t.Base:
		return nil, errors.New("the agent template " + name + " has no agent of its own to run")
	}
	return t, nil
}

// runnerStart is what a shared conversation's runner starts with: its
// person, its folder and state, its secret, and its template's model,
// instructions, and served tools.
func (d *Desk) runnerStart(person, secret string, t *program.Template) claude.RunnerStart {
	s := claude.RunnerStart{Person: person, Dir: d.cfg.WorkDir, IdleSeconds: int(d.cfg.SandboxIdle / time.Second), Token: secret, State: d.conversationState()}
	if t != nil {
		s.Model, s.Instructions, s.Env = t.Model, templateInstructions(t), d.servedOn(t, secret)
	}
	return s
}

// templateInstructions are what a template tells its agent first.
func templateInstructions(t *program.Template) string {
	return "## From your template, " + t.Key() + "\n\n" + strings.TrimSpace(t.Instructions) + "\n\n"
}

// lendHosted lends a shared conversation's call its template's tool, for
// the person it runs for, as a run on an item is lent it.
func (d *Desk) lendHosted(ctx context.Context, conversation, id, method, at, query string) (*Lent, error) {
	d.mu.Lock()
	h := d.hosted[conversation]
	var t *program.Template
	person := ""
	if h != nil && h.box != nil && !h.over {
		t, person = h.template, h.person
	}
	d.mu.Unlock()
	if person == "" {
		return nil, ErrNoHandle
	}
	var tool *program.TemplateTool
	if t != nil {
		tool = t.Tool(id)
	}
	if tool == nil || tool.Serve == nil {
		return nil, fmt.Errorf("%w: %s", ErrNotServed, id)
	}
	session := hostedSession + conversation
	r := &store.Request{ID: session, Person: person, State: store.StateWorking, Doc: store.Doc{Template: &store.TemplateRef{Name: t.Name, Version: t.Version, Discipline: t.Discipline}}}
	step := annals.Step{Verb: "conversation.tool_called", Items: []kit.Item{{System: "graft", Kind: "tool", ID: t.Name + "/" + id, Access: tool.Authority}},
		Labels: map[string]string{"tool": id, "template": t.Key(), "authority": tool.Authority, "agent": t.Name, "conversation": conversation, "served": "true"}}
	lent, err := d.lend(ctx, r, t, tool, method, at, query)
	d.annals.PostLive(ctx, session, person, "served", judged(step, err))
	return lent, err
}
