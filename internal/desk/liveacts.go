package desk

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	kit "github.com/orchard-suite/platformkit/v3/annals"

	"github.com/orchard-suite/graft/internal/annals"
	"github.com/orchard-suite/graft/internal/hub"
	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/store"
)

// A live session's tool call is made as its person, held to what its
// template's tool reaches, and nothing of it is kept: Annals gets the
// call's shape, never its inputs or its answer. An act of a tool that
// waits is held, by its shape, until the hub says the person clicked Send
// on its card; the same call then goes through, once (ORC-0068). Nothing
// remembers the yes.

// liveTool finds the template and tool a live session's tool id names, or
// nothing when the session does not hold it. A tool its person's packs
// name is found under the template whose identity it acts through
// (GRF-2017), with the grant its pack stands for. changed says Graft no
// longer holds the copy the session opened on, and the template is the one
// it runs now.
func (d *Desk) liveTool(ctx context.Context, ls *store.LiveSession, id string) (g *store.LiveGrant, t *program.Template, tool *program.TemplateTool, changed bool) {
	name, toolID, ok := strings.Cut(id, ".")
	if !ok {
		return nil, nil, nil, false
	}
	for i := range ls.Grants {
		g = &ls.Grants[i]
		if g.Template != name {
			continue
		}
		if t := d.liveHeld(ctx, ls, g); t != nil {
			return g, t, t.Tool(toolID), false
		}
		t := d.prog.Template(name)
		if t == nil || !t.Live() {
			return nil, nil, nil, false
		}
		return g, t, t.Tool(toolID), true
	}
	if pt := d.livePacks(ls); pt != nil && pt.Name == name {
		return &store.LiveGrant{Template: pt.Name, Version: pt.Version}, pt, pt.Tool(toolID), false
	}
	return nil, nil, nil, false
}

// CallLive calls one tool of a live session, named `<template>.<tool>`. A
// tool that acts as the person is called with a pass traded for their one
// sealed grant; a tool that acts as a machine identity goes through the
// hub's tool door, lent to the person and judged on the template's action.
// An act that waits answers that it waits, with the act's id for the hub's
// card.
func (d *Desk) CallLive(ctx context.Context, ls *store.LiveSession, id string, inputs map[string]any) (*ToolResult, error) {
	g, t, tool, changed := d.liveTool(ctx, ls, id)
	if tool == nil {
		return nil, fmt.Errorf("%w: %s", ErrNoTool, id)
	}
	step := annals.Step{Verb: "live.tool_called", Items: []kit.Item{{System: "graft", Kind: "tool", ID: t.Name + "/" + tool.ID, Access: tool.Authority}},
		Labels: map[string]string{"tool": tool.ID, "template": t.Key(), "authority": tool.Authority, "install": g.Install, "workspace": g.Workspace, "scheduled": strconv.FormatBool(ls.Scheduled), "pack": strconv.FormatBool(!t.Live())}}
	done := func(res *ToolResult, outcome, reason string) (*ToolResult, error) {
		step.Outcome, step.Reason = outcome, reason
		d.annals.PostLive(ctx, ls.ID, ls.Person, d.liveStep(), step)
		return res, nil
	}
	if changed {
		// A new version waits for its own yes before it is lent, so a
		// session whose copy Graft no longer holds does not carry over.
		why := fmt.Sprintf("%s changed since this session opened. The hub opens the session again to take its new version.", t.Name)
		return done(&ToolResult{State: "refused", Text: why}, annals.Refused, "the template's version changed since the session opened")
	}
	if tool.MCP {
		// A call the level does not hold is refused, never held for a Send.
		if _, _, why := serverInputs(tool, inputs); why != "" {
			return done(&ToolResult{State: "refused", Text: why}, annals.Refused, why)
		}
	}
	if liveWaits(ls, t, tool) {
		shape, _ := shapeOf(id, inputs)
		sent, err := d.store.TakeLiveAct(ctx, ls.Person, t.Name, tool.ID, shape)
		if err != nil {
			return nil, err
		}
		if !sent {
			act, err := d.store.HoldLiveAct(ctx, store.LiveAct{Person: ls.Person, Template: t.Name, Tool: tool.ID, Shape: shape})
			if err != nil {
				return nil, err
			}
			why := "This act waits for the person: they see a card that says what will go, with Send and Cancel. Do not try it another way. When they send it, call this tool again with exactly these inputs."
			if ls.Scheduled {
				why = "This act waits for the person, and nobody is here to send it: it is left as a card in the conversation for them to send when they read it. Do not try it another way."
			}
			return done(&ToolResult{State: "waiting", Text: why, Act: act.ID}, annals.Refused, "the act waits for the person's Send")
		}
		step.Approval = &kit.Approval{Required: true, By: ls.Person}
	}
	if tool.Authority == program.AsPerson {
		res, why, err := d.callProduct(ctx, ls.Person, t, tool, inputs, func(*http.Request) {})
		if errors.Is(err, consentNeeded) {
			text := "Graft holds no grant to act for this person yet. They pass through the sign-in provider once, from the hub, and this tool works after."
			return done(&ToolResult{State: "refused", Text: text, Consent: true}, annals.Refused, "the person holds no grant")
		}
		if err != nil {
			return nil, err
		}
		switch {
		case why != "":
			return done(res, annals.Refused, why)
		case res.State != "succeeded":
			return done(res, annals.Failed, "the product answered with a failure")
		}
		return done(res, annals.OK, "")
	}
	answer, err := d.hub.CallTool(ctx, tool.Action, inputs, hub.Lend{Person: ls.Person, Action: d.prog.TemplateAction(t.Name), Entity: program.TemplateEntity(t.Name)})
	if err != nil {
		why := hub.Refused(err)
		if why == "" {
			return nil, err
		}
		return done(&ToolResult{State: "refused", Text: why}, annals.Refused, why)
	}
	res := &ToolResult{State: answer.State, Text: answer.Text, Truncated: answer.Truncated}
	if answer.State != "succeeded" {
		return done(res, annals.Failed, "the tool's run ended "+answer.State)
	}
	return done(res, annals.OK, "")
}

// liveAct is an act that waits, for the hub to send or cancel in the
// session its person is in. An act of another person's, or one nobody
// holds, reads the same: no such act.
func (d *Desk) liveAct(ctx context.Context, session, act string) (*store.LiveSession, store.LiveAct, error) {
	ls, err := d.store.Live(ctx, session)
	if errors.Is(err, store.ErrNotFound) {
		return nil, store.LiveAct{}, ErrLiveRefused("no live session " + session + " is open")
	}
	if err != nil {
		return nil, store.LiveAct{}, err
	}
	if ls.Scheduled {
		return nil, store.LiveAct{}, ErrLiveRefused("a scheduled turn has nobody to answer an act: its person answers it from their own session")
	}
	a, err := d.store.GetLiveAct(ctx, act)
	if errors.Is(err, store.ErrNotFound) || (err == nil && a.Person != ls.Person) {
		return nil, store.LiveAct{}, ErrLiveRefused("no such act waits for this session's person")
	}
	return ls, a, err
}

// SendLiveAct takes the hub's word that the session's person clicked Send
// on an act's card: the next call of exactly that shape goes through,
// once. The act is the person's, so a card left by a scheduled turn is
// sent from the session they read it in.
func (d *Desk) SendLiveAct(ctx context.Context, session, act string) error {
	ls, a, err := d.liveAct(ctx, session, act)
	if err != nil {
		return err
	}
	if err := d.store.AllowLiveAct(ctx, a.ID); err != nil {
		return err
	}
	d.annals.PostLive(ctx, ls.ID, ls.Person, d.liveStep(), annals.Step{Verb: "live.act_sent", Approval: &kit.Approval{Required: true, By: ls.Person},
		Items:  []kit.Item{{System: "graft", Kind: "tool", ID: a.Template + "/" + a.Tool}},
		Labels: map[string]string{"tool": a.Tool, "template": a.Template}})
	return nil
}

// CancelLiveAct takes the hub's word that the session's person clicked
// Cancel on an act's card: the act is forgotten.
func (d *Desk) CancelLiveAct(ctx context.Context, session, act string) error {
	ls, a, err := d.liveAct(ctx, session, act)
	if err != nil {
		return err
	}
	if err := d.store.DropLiveAct(ctx, a.ID); err != nil {
		return err
	}
	d.annals.PostLive(ctx, ls.ID, ls.Person, d.liveStep(), annals.Step{Verb: "live.act_cancelled", Outcome: annals.Refused, Reason: "the person cancelled the act",
		Items:  []kit.Item{{System: "graft", Kind: "tool", ID: a.Template + "/" + a.Tool}},
		Labels: map[string]string{"tool": a.Tool, "template": a.Template}})
	return nil
}
