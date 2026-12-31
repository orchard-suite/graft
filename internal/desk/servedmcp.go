package desk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/vantage"
)

// A served tool whose product is not an MCP server reaches the session's
// Claude Code as one the gate runs (GRF-2012): its one tool, call, makes a
// call under the tool's address, which the gate lends as it lends a plain
// client's, held to the tool's grant.

// ServedCall is the one tool of a served tool's MCP server.
const ServedCall = "call"

// ServedTool is a served tool of the template the session runs on.
func (d *Desk) ServedTool(ctx context.Context, session, id string) (*program.TemplateTool, error) {
	conversation, ok := strings.CutPrefix(session, hostedSession)
	if !ok {
		return nil, ErrNoHandle
	}
	v, err := d.gateViewOf(ctx, conversation)
	if err != nil {
		return nil, err
	}
	t := v.template
	if t == nil {
		return nil, ErrNoHandle
	}
	tool := t.Tool(id)
	if tool == nil || !tool.ServedAt() {
		return nil, fmt.Errorf("%w: %s", ErrNotServed, id)
	}
	return tool, nil
}

// ServedBrief is what the agent reads of a served tool's call: the tool's
// description, and what it may reach.
func ServedBrief(tool *program.TemplateTool) string {
	under := "the product"
	if tool.Authority == program.AsHub {
		under = "the hub, under /api/v1"
	}
	b := strings.Builder{}
	b.WriteString(strings.TrimSpace(tool.Description))
	fmt.Fprintf(&b, "\n\nMakes one HTTP call to %s, as its path. It reads under: %s.", under, strings.Join(tool.Paths, ", "))
	switch {
	case len(tool.Calls) > 0:
		fmt.Fprintf(&b, " Past a read it makes only: %s.", strings.Join(tool.Calls, "; "))
	case tool.Changes:
		b.WriteString(" It may change what it reaches.")
	default:
		b.WriteString(" It only reads.")
	}
	for name, what := range tool.Inputs {
		fmt.Fprintf(&b, "\n- %s: %s", name, what)
	}
	return b.String()
}

// ServedSchema is the arguments of a served tool's call.
var ServedSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"method": map[string]any{"type": "string", "enum": []string{"GET", "POST", "PUT", "PATCH", "DELETE"}, "description": "GET when left out"},
		"path":   map[string]any{"type": "string", "description": "The path under the product, from /"},
		"query":  map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}, "description": "The query, name to value"},
		"body":   map[string]any{"description": "The JSON body to send"},
	},
	"required": []string{"path"},
}

// ServedAnswer is what one served call came to, for the agent.
type ServedAnswer struct {
	Text  string
	Error bool
	// raw and kind are the product's answer as it came, for a
	// caller that reads it as more than text.
	raw  []byte
	kind string
}

// CallServed makes the call a served tool's MCP server was asked for, as
// the gate lends it. A call the gate refuses answers why.
func (d *Desk) CallServed(ctx context.Context, session, id string, args map[string]any) (ServedAnswer, error) {
	tool, err := d.ServedTool(ctx, session, id)
	if err != nil {
		return ServedAnswer{}, err
	}
	if tool.MCP {
		// ctx carries the message to the gate's own server here, never the
		// one the call would hand the product's.
		return ServedAnswer{Text: id + " is an MCP server of its own: reach it at " + ServedURL(d.cfg.HandleURL, id) + tool.Paths[0], Error: true}, nil
	}
	method := strings.ToUpper(fmt.Sprint(valueOr(args["method"], http.MethodGet)))
	at, _ := args["path"].(string)
	if !strings.HasPrefix(at, "/") {
		return ServedAnswer{Text: "path is the path under the product, from /, such as " + firstPath(ctx, d, session, id), Error: true}, nil
	}
	query, why := queryOf(args["query"])
	if why != "" {
		return ServedAnswer{Text: why, Error: true}, nil
	}
	at, why = queryInPath(at, query)
	if why != "" {
		return ServedAnswer{Text: why, Error: true}, nil
	}
	var sent []byte
	if b, ok := args["body"]; ok && b != nil {
		raw, why := bodyOf(b)
		if why != "" {
			return ServedAnswer{Text: why, Error: true}, nil
		}
		sent = raw
	}
	waits, err := d.ActWaits(ctx, session, id, method)
	if err != nil {
		var refused *Refusal
		if errors.As(err, &refused) {
			return ServedAnswer{Text: refused.Why, Error: true}, nil
		}
		return ServedAnswer{}, err
	}
	if waits {
		inputs := map[string]any{"method": method, "path": at}
		if len(query) > 0 {
			inputs["query"] = query.Encode()
		}
		if sent != nil {
			inputs["body"] = json.RawMessage(sent)
		}
		text, err := d.HoldServed(ctx, session, id, inputs)
		var refused *Refusal
		if errors.As(err, &refused) {
			return ServedAnswer{Text: refused.Why, Error: true}, nil
		}
		return ServedAnswer{Text: text, Error: false}, err
	}
	lent, err := d.Lend(ctx, session, id, method, at, query.Encode())
	var refused *Refusal
	if errors.As(err, &refused) {
		return ServedAnswer{Text: refused.Why, Error: true}, nil
	}
	if err != nil {
		return ServedAnswer{}, err
	}
	var feed *Feed
	if rpc, ok := RPCOf(ctx); ok {
		feed = d.CardFeed(ctx, session, id, rpc.Call, args)
	}
	return d.callLent(ctx, lent, method, sent, feed)
}

// queryInPath takes the query an agent wrote on the path, as an address
// carries it, off the path and into query. One that query already holds
// with another value is refused, since only the agent knows which it meant.
func queryInPath(at string, query url.Values) (string, string) {
	at, raw, ok := strings.Cut(at, "?")
	if !ok || raw == "" {
		return at, ""
	}
	more, why := queryOf(raw)
	if why != "" {
		return at, why
	}
	for k, v := range more {
		if held, ok := query[k]; ok && !slices.Equal(held, v) {
			return at, fmt.Sprintf("path and query both name %s, with two values; name it once, in query", k)
		}
		query[k] = v
	}
	return at, ""
}

// streamMost bounds a product's event stream: its steps and its answer.
const streamMost = 16 << 20

// callLent makes one call with the authority the gate lent it, and
// answers what the product said, cut to what the agent reads. A carded
// call's feed asks the product for its steps as an event stream, and
// tells each to the hub as it comes, then the rows its answer holds
// (ORC-0085).
func (d *Desk) callLent(ctx context.Context, lent *Lent, method string, sent []byte, feed *Feed) (ServedAnswer, error) {
	defer feed.Close()
	target := lent.Target.String()
	// send makes one request to the product with the authority lent.
	send := func(req *http.Request) (*http.Response, error) {
		for k, v := range lent.Header {
			req.Header[k] = v
		}
		return d.clientFor(lent.Transport).Do(req)
	}
	var body io.Reader
	var mcp http.Header
	if sent != nil {
		// A JSON-RPC body to a product that is an MCP server carries the
		// MCP headers its server checks, as a call through the gate does.
		sent, mcp = d.mcpShaped(ctx, target, sent, send)
		body = bytes.NewReader(sent)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return ServedAnswer{}, err
	}
	req.Header.Set("Accept", "application/json")
	if feed != nil {
		req.Header.Set("Accept", "application/json, text/event-stream")
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if method != http.MethodGet && method != http.MethodHead && d.atHub(target) {
		// The agent has no headers to set, and the hub takes no write
		// without the key that lands one sent twice once.
		req.Header.Set("Idempotency-Key", vantage.Once())
	}
	withMCP(req, mcp)
	start := time.Now()
	resp, err := send(req)
	if err != nil {
		LogCall(ctx, d.log, lent.Tool, method, 0, time.Since(start), err)
		return ServedAnswer{Text: "the product did not answer: " + firstLine(err.Error()), Error: true}, nil
	}
	defer resp.Body.Close()
	d.mcpAnswered(target, mcp, resp.StatusCode)
	status, kind := resp.StatusCode, resp.Header.Get("Content-Type")
	var raw []byte
	if feed != nil && mcp == nil && strings.HasPrefix(kind, "text/event-stream") {
		var ok bool
		status, raw, ok = streamed(io.LimitReader(resp.Body, streamMost), feed)
		LogCall(ctx, d.log, lent.Tool, method, status, time.Since(start), ctx.Err())
		if !ok {
			return ServedAnswer{Text: "the product's stream ended before its answer", Error: true}, nil
		}
		kind = "application/json"
	} else {
		raw, err = io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
		LogCall(ctx, d.log, lent.Tool, method, status, time.Since(start), err)
	}
	text := fmt.Sprintf("%d %s\n", status, http.StatusText(status))
	if len(raw) <= maxAnswer {
		feed.Answer(status, raw)
	}
	if len(raw) > maxAnswer {
		raw, text = raw[:maxAnswer], text+"(the answer was cut; ask for less)\n"
	}
	return ServedAnswer{Text: text + string(raw), Error: status >= 300, raw: raw, kind: kind}, nil
}

// firstPath is a path the tool reads under, for a call that named none.
func firstPath(ctx context.Context, d *Desk, session, id string) string {
	if tool, err := d.ServedTool(ctx, session, id); err == nil && len(tool.Paths) > 0 {
		return tool.Paths[0]
	}
	return "/"
}
