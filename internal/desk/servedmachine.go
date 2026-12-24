package desk

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	kit "github.com/orchard-suite/platformkit/v3/annals"

	"github.com/orchard-suite/graft/internal/annals"
	"github.com/orchard-suite/graft/internal/hub"
	"github.com/orchard-suite/graft/internal/program"
)

// A workspace job's machine tool is served on the gate like any other
// (GRF-2018): its client in the sandbox reaches it by its variable, or as
// an MCP server the gate runs, and holds no credential. The gate makes
// each call through the catalog hub's tool door as the template's own
// agent, lent nobody's person, and judged on the template's action, whose
// access lets Graft's machine token in and carries the tiers. A call from
// anything but a workspace job's run is refused. Annals gets each call's
// shape, never its inputs or its answer.

// ErrMachineTool is a served call to a machine tool, which goes through
// the hub's tool door with its inputs rather than to a product's address.
var ErrMachineTool = errors.New("a machine tool is called through the hub's tool door with its inputs")

// MachineBrief is what the agent reads of a served machine tool's call:
// the tool's description, the action it calls, and its inputs.
func MachineBrief(tool *program.TemplateTool) string {
	b := strings.Builder{}
	b.WriteString(strings.TrimSpace(tool.Description))
	fmt.Fprintf(&b, "\n\nCalls the catalog hub's action %s once, as this job's own agent, and answers what it printed. Its arguments are the action's inputs.", tool.Action)
	for _, name := range slices.Sorted(maps.Keys(tool.Inputs)) {
		fmt.Fprintf(&b, "\n- %s: %s", name, tool.Inputs[name])
	}
	return b.String()
}

// MachineSchema is the arguments of a served machine tool's call: the
// action's inputs, as the tool names them. The hub checks each value.
func MachineSchema(tool *program.TemplateTool) map[string]any {
	props := map[string]any{}
	for name, what := range tool.Inputs {
		props[name] = map[string]any{"description": what}
	}
	return map[string]any{"type": "object", "properties": props, "additionalProperties": true}
}

// CallServedMachine makes one call of a served machine tool of the
// session's template, with inputs, through the hub's tool door as the
// template's own agent for the run's install. A refusal answers why, as a
// result whose state is refused.
func (d *Desk) CallServedMachine(ctx context.Context, session, id string, inputs map[string]any) (*ToolResult, error) {
	conversation, ok := strings.CutPrefix(session, hostedSession)
	if !ok {
		return nil, ErrNoHandle
	}
	v, err := d.gateViewOf(ctx, conversation)
	if err != nil {
		return nil, err
	}
	t := v.template
	var tool *program.TemplateTool
	if t != nil {
		tool = t.Tool(id)
	}
	if tool == nil || !tool.ServedAt() || tool.Authority != program.AsMachine {
		return nil, fmt.Errorf("%w: %s", ErrNotServed, id)
	}
	labels := map[string]string{"tool": id, "template": t.Key(), "authority": tool.Authority, "agent": t.Name, "conversation": conversation, "served": "true"}
	if j := v.job; j != nil {
		labels["install"], labels["workspace"] = j.Install, j.Workspace
	}
	step := annals.Step{Verb: "conversation.tool_called", Items: []kit.Item{{System: "graft", Kind: "tool", ID: t.Name + "/" + id, Access: tool.Authority}}, Labels: labels}
	done := func(res *ToolResult, outcome, reason string) (*ToolResult, error) {
		step.Outcome, step.Reason = outcome, reason
		d.annals.PostLive(ctx, session, v.person, d.liveStep(), step)
		return res, nil
	}
	if t.Runs != program.RunsWorkspace || v.job == nil || v.job.Install == "" || v.job.Run == "" {
		why := "only a workspace job's run calls a machine tool, as its template's own agent"
		return done(&ToolResult{State: "refused", Text: why}, annals.Refused, why)
	}
	if inputs == nil {
		inputs = map[string]any{}
	}
	action := d.prog.TemplateAction(t.Name)
	answer, err := d.hub.CallTool(ctx, tool.Action, inputs, hub.Lend{Agent: t.Name + " for install " + v.job.Install, Action: action, Entity: program.TemplateEntity(t.Name)})
	if err != nil {
		why := agentRefused(err, t.Name, tool, action)
		if why == "" {
			_, _ = done(nil, annals.Failed, "the hub's tool door did not answer")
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

// agentRefused says, in plain words, why the hub refused a call lent to a
// template's agent, or nothing when it did not refuse it.
func agentRefused(err error, template string, tool *program.TemplateTool, action string) string {
	switch hub.Status(err) {
	case http.StatusForbidden:
		return fmt.Sprintf("%s's agent does not hold the tier %s needs: the access of the hub action %s lets this Graft's machine token in and carries that tier in its tiers", template, tool.Action, action)
	case http.StatusConflict:
		return "no runner serves this tool here"
	case http.StatusNotFound:
		return "the hub does not know the action " + tool.Action
	case http.StatusBadRequest:
		return "the hub refused the call's inputs or its lend; an older hub lends a tool to a person alone"
	}
	return ""
}
