package desk

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	kit "github.com/orchard-suite/platformkit/v3/annals"

	"github.com/orchard-suite/graft/internal/annals"
	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/store"
	"github.com/orchard-suite/graft/internal/vantage"
)

// A served tool that waits holds its act for the person's Send in a
// conversation on the shared host (GRF-2014). The gate keeps only the
// act's shape, a hash of its inputs, and hands the inputs to the hub,
// which shows them on a card. When the person sends it, the hub hands the
// same inputs back: Graft checks they are the act's shape, lends the call
// its tool's authority again from the person's packs, makes it once, and
// forgets the act. Cancel forgets it. A job has nobody to send an act, so
// a job never holds one: its template may not serve a tool that waits.

// heldText is what the agent reads of an act that waits.
const heldText = "This act waits for the person: they see a card in the conversation that says what will go, with Send and Cancel. Do not try it another way, and do not call it again. You hear how it went with their next message."

// ActWaits says a served call of the session's tool waits for its person:
// the tool waits on the session's template, and the call is an act. An
// MCP server's act is a tools/call; any other tool's is a call that is not
// a read. When it cannot tell, it says so, and the call does not go.
func (d *Desk) ActWaits(ctx context.Context, session, id, method string) (bool, error) {
	conversation, ok := strings.CutPrefix(session, hostedSession)
	if !ok {
		return false, nil
	}
	v, err := d.gateViewOf(ctx, conversation)
	if err != nil {
		return false, err
	}
	if v.template == nil {
		return false, nil
	}
	t := v.template
	tool := t.Tool(id)
	if tool == nil || !tool.ServedAt() || !t.ActWaits(tool) {
		return false, nil
	}
	if tool.MCP {
		rpc, _ := RPCOf(ctx)
		// One the level does not name is refused, never held for a Send.
		return rpc.Method == "tools/call" && tool.HoldsServerTool(rpc.Name), nil
	}
	return method != http.MethodGet && method != http.MethodHead, nil
}

// HoldServed holds one served act for the conversation's person: its
// shape here, its inputs on the hub's card. inputs are the call as the
// gate would make it: method, path, query, and body. A hub that will not
// show the card refuses the act, and nothing is held.
func (d *Desk) HoldServed(ctx context.Context, session, id string, inputs map[string]any) (string, error) {
	conversation, _ := strings.CutPrefix(session, hostedSession)
	v, err := d.gateViewOf(ctx, conversation)
	if err != nil {
		return "", err
	}
	t, person, job := v.template, v.person, v.job
	if t == nil {
		return "", ErrNoHandle
	}
	tool := t.Tool(id)
	if tool == nil {
		return "", fmt.Errorf("%w: %s", ErrNotServed, id)
	}
	if job != nil {
		return "", &Refusal{http.StatusForbidden, fmt.Sprintf("%s waits for a person, and a job has nobody to send it (GRF-2014)", id)}
	}
	inputs = plain(inputs)
	shape, _ := shapeOf(t.Name+"."+id, inputs)
	act, err := d.store.HoldLiveAct(ctx, store.LiveAct{Person: person, Template: t.Name, Tool: id, Shape: shape})
	if err != nil {
		return "", err
	}
	step := annals.Step{Verb: "conversation.act_held", Items: []kit.Item{{System: "graft", Kind: "tool", ID: t.Name + "/" + id, Access: tool.Authority}},
		Labels: map[string]string{"tool": id, "template": t.Key(), "conversation": conversation, "served": "true"}}
	err = d.vantage.HoldAct(ctx, conversation, vantage.Held{Act: act.ID, Tool: id, Description: strings.TrimSpace(tool.Description), Inputs: inputs})
	if err != nil {
		_ = d.store.DropLiveAct(context.WithoutCancel(ctx), act.ID)
		var refused *vantage.HeldRefused
		if errors.As(err, &refused) {
			step.Outcome, step.Reason = annals.Refused, refused.Why
			d.annals.PostLive(ctx, session, person, d.liveStep(), step)
			return "", &Refusal{http.StatusConflict, "The hub shows no card for this act, so it does not go: " + refused.Why}
		}
		return "", fmt.Errorf("tell the hub the act waits: %w", err)
	}
	step.Outcome, step.Reason = annals.Refused, "the act waits for the person's Send"
	d.annals.PostLive(ctx, session, person, d.liveStep(), step)
	return heldText, nil
}

// heldAct is an act that waits for person, or a refusal that reads the
// same for an act of another person's and one nobody holds.
func (d *Desk) heldAct(ctx context.Context, act, person string) (store.LiveAct, *program.Template, error) {
	a, err := d.store.GetLiveAct(ctx, act)
	if errors.Is(err, store.ErrNotFound) || (err == nil && !strings.EqualFold(a.Person, person)) {
		return store.LiveAct{}, nil, ErrLiveRefused("no such act waits for this person")
	}
	if err != nil {
		return store.LiveAct{}, nil, err
	}
	t := d.prog.Template(a.Template)
	if t == nil || t.Live() || t.Job() {
		return store.LiveAct{}, nil, ErrLiveRefused("the act's template no longer runs a conversation here")
	}
	return a, t, nil
}

// SendHeld makes an act its person sent from its card in conversation:
// inputs must be the act held, and its tool still theirs. It is made
// once: the act is forgotten before the call goes. A refused send
// answers why; a send Graft could not try now leaves the act waiting.
func (d *Desk) SendHeld(ctx context.Context, conversation, act, person string, inputs map[string]any) (*ToolResult, error) {
	a, t, err := d.heldAct(ctx, act, person)
	if err != nil {
		return nil, err
	}
	inputs = plain(inputs)
	if shape, _ := shapeOf(t.Name+"."+a.Tool, inputs); shape != a.Shape {
		return nil, ErrLiveRefused("these are not the inputs of the act that waits")
	}
	// What the hub's admins let the person's agent do may have changed
	// since the act was held.
	got, err := d.vantage.Shared(ctx, conversation)
	if errors.Is(err, vantage.ErrNoShared) {
		return nil, ErrLiveRefused("the hub holds no such conversation on the shared host")
	}
	if err != nil {
		return nil, fmt.Errorf("read the conversation back: %w", err)
	}
	session := hostedSession + conversation
	out, _ := d.equip(ctx, session, holderOf(got), t, nil, got.Apps)
	tool := out.Tool(a.Tool)
	if tool == nil || !tool.ServedAt() || !out.ActWaits(tool) {
		return nil, ErrLiveRefused(fmt.Sprintf("%s is no longer among this person's tools", a.Tool))
	}
	step := annals.Step{Verb: "conversation.act_sent", Approval: &kit.Approval{Required: true, By: a.Person},
		Items:  []kit.Item{{System: "graft", Kind: "tool", ID: t.Name + "/" + a.Tool, Access: tool.Authority}},
		Labels: map[string]string{"tool": a.Tool, "template": t.Key(), "conversation": conversation, "served": "true"}}
	done := func(res *ToolResult, outcome, reason string) (*ToolResult, error) {
		step.Outcome, step.Reason = outcome, reason
		d.annals.PostLive(ctx, session, a.Person, d.liveStep(), step)
		return res, nil
	}
	method, _ := inputs["method"].(string)
	at, _ := inputs["path"].(string)
	query, _ := inputs["query"].(string)
	var body []byte
	if b, ok := inputs["body"]; ok && b != nil {
		body, _ = json.Marshal(b)
	}
	if tool.MCP {
		if rpc, sent, err := ReadRPC(body); err == nil {
			ctx, body = WithRPC(ctx, rpc), sent
		}
	}
	r := &store.Run{ID: session, Person: a.Person, State: store.StateWorking, Template: &store.TemplateRef{Name: t.Name, Version: t.Version}}
	// A lend that fails leaves the act to be sent again; one the gate
	// refuses ends it, as its card does. Once lent, the act is forgotten
	// before the call goes, so it goes once.
	lent, err := d.lend(ctx, r, out, tool, method, at, query)
	var refused *Refusal
	if err != nil && !errors.As(err, &refused) {
		return nil, err
	}
	if err := d.store.DropLiveAct(ctx, a.ID); err != nil {
		return nil, err
	}
	if refused != nil {
		return done(&ToolResult{State: "refused", Text: refused.Why}, annals.Refused, refused.Why)
	}
	answer, err := d.callLent(ctx, lent, method, body, nil)
	if err != nil {
		return nil, err
	}
	if toolsCall(tool, inputs) && !answer.Error {
		// An MCP server answers a failed tool with a 200 too: the card
		// says what the tool said, and that it failed when it did.
		answer = toolAnswer(answer)
	}
	if answer.Error {
		return done(&ToolResult{State: "failed", Text: answer.Text}, annals.Failed, "the product answered with a failure")
	}
	return done(&ToolResult{State: "succeeded", Text: answer.Text}, annals.OK, "")
}

// CancelHeld forgets an act its person cancelled from its card.
func (d *Desk) CancelHeld(ctx context.Context, conversation, act, person string) error {
	a, t, err := d.heldAct(ctx, act, person)
	if err != nil {
		return err
	}
	if err := d.store.DropLiveAct(ctx, a.ID); err != nil {
		return err
	}
	d.annals.PostLive(ctx, hostedSession+conversation, a.Person, d.liveStep(), annals.Step{Verb: "conversation.act_cancelled", Outcome: annals.Refused, Reason: "the person cancelled the act",
		Items:  []kit.Item{{System: "graft", Kind: "tool", ID: t.Name + "/" + a.Tool}},
		Labels: map[string]string{"tool": a.Tool, "template": t.Key(), "conversation": conversation, "served": "true"}})
	return nil
}

// toolsCall says an act is a tools/call to an MCP server: through a tool
// that is one, or as the JSON-RPC body an agent sent another tool's call.
func toolsCall(tool *program.TemplateTool, inputs map[string]any) bool {
	body, _ := inputs["body"].(map[string]any)
	return tool.MCP || body["method"] == "tools/call"
}

// toolAnswer reads an MCP server's answer to one tools/call, as JSON or
// as the data of an event stream: the tool's text, and whether it failed.
// An answer it cannot read failed, since nobody can say it went.
func toolAnswer(a ServedAnswer) ServedAnswer {
	type message struct {
		Result *struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	messages := [][]byte{a.raw}
	if strings.HasPrefix(a.kind, "text/event-stream") {
		messages = nil
		sc := bufio.NewScanner(bytes.NewReader(a.raw))
		sc.Buffer(make([]byte, 0, 64<<10), maxAnswer)
		for sc.Scan() {
			if data, ok := strings.CutPrefix(sc.Text(), "data:"); ok {
				messages = append(messages, []byte(strings.TrimSpace(data)))
			}
		}
	}
	for i := len(messages) - 1; i >= 0; i-- {
		var m message
		if json.Unmarshal(messages[i], &m) != nil {
			continue
		}
		if m.Error != nil {
			return ServedAnswer{Text: "The server refused the call: " + m.Error.Message, Error: true}
		}
		if m.Result == nil {
			continue
		}
		var text []string
		for _, c := range m.Result.Content {
			if c.Type == "text" && c.Text != "" {
				text = append(text, c.Text)
			}
		}
		if len(text) == 0 {
			text = []string{"The tool answered with no text."}
		}
		return ServedAnswer{Text: strings.Join(text, "\n"), Error: m.Result.IsError}
	}
	return ServedAnswer{Text: "The server answered in a shape Graft does not read, so it may or may not have gone. Check before you send it again.\n" + a.Text, Error: true}
}

// plain is inputs as JSON reads them back, so the act's shape is the
// same whether the gate or the hub holds them: a body the gate kept raw
// and one the hub kept as JSON hash alike.
func plain(inputs map[string]any) map[string]any {
	raw, err := json.Marshal(inputs)
	if err != nil {
		return inputs
	}
	out := map[string]any{}
	if json.Unmarshal(raw, &out) != nil {
		return inputs
	}
	return out
}
