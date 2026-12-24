package web

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/orchard-suite/graft/internal/desk"
	"github.com/orchard-suite/graft/internal/program"
)

// mcpBody is the most one message to a served tool's MCP server may hold.
const mcpBody = 8 << 20

type rpcMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

// servedMCP is a served tool as an MCP server the gate runs (GRF-2012), for
// a tool whose product is not one: the session's Claude Code reaches it at
// `/mcp/<tool>` under the session's secret. It answers each message with
// JSON and opens no stream.
func (s *Server) servedMCP(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("tool")
	session, ok := s.servedSession(r)
	if !ok {
		s.log.WarnContext(r.Context(), "served mcp refused: no session", "tool", id)
		writeError(w, http.StatusUnauthorized, "no agent session is running under this secret or from this address")
		return
	}
	tool, err := s.desk.ServedTool(r.Context(), session, id)
	if !s.lent(w, r, err) {
		return
	}
	// A tool that reads the public web has its fetch; any other, its call,
	// whose arguments are a machine tool's inputs (GRF-2018).
	public := tool.Authority == program.AsPublic
	machine := tool.Authority == program.AsMachine
	one := desk.ServedCall
	if public {
		one = desk.FetchCall
	}
	var m rpcMessage
	if err := json.NewDecoder(io.LimitReader(r.Body, mcpBody)).Decode(&m); err != nil {
		writeError(w, http.StatusBadRequest, "the body is one JSON-RPC message")
		return
	}
	if len(m.ID) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	answer := func(result any) {
		writeJSON(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result})
	}
	fault := func(code int, msg string) {
		writeJSON(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": map[string]any{"code": code, "message": msg}})
	}
	switch m.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(m.Params, &p)
		if p.ProtocolVersion == "" {
			p.ProtocolVersion = "2025-06-18"
		}
		answer(map[string]any{"protocolVersion": p.ProtocolVersion, "capabilities": map[string]any{"tools": map[string]any{}},
			"serverInfo": map[string]any{"name": id, "version": s.version}})
	case "ping":
		answer(map[string]any{})
	case "tools/list":
		if public {
			answer(map[string]any{"tools": []map[string]any{{"name": desk.FetchCall, "description": desk.FetchBrief(tool), "inputSchema": desk.FetchSchema}}})
			return
		}
		if machine {
			answer(map[string]any{"tools": []map[string]any{{"name": desk.ServedCall, "description": desk.MachineBrief(tool), "inputSchema": desk.MachineSchema(tool)}}})
			return
		}
		answer(map[string]any{"tools": []map[string]any{{"name": desk.ServedCall, "description": desk.ServedBrief(tool), "inputSchema": desk.ServedSchema}}})
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
			Meta      map[string]any `json:"_meta"`
		}
		if err := json.Unmarshal(m.Params, &p); err != nil || p.Name != one {
			fault(-32602, "the one tool is "+one+", with its arguments")
			return
		}
		var res desk.ServedAnswer
		if machine {
			var called *desk.ToolResult
			called, err = s.desk.CallServedMachine(r.Context(), session, id, p.Arguments)
			if err == nil {
				res = desk.ServedAnswer{Text: called.Text, Error: called.State != "succeeded"}
				if called.Truncated {
					res.Text += "\n(the answer was cut)"
				}
			}
		} else if public {
			address, _ := p.Arguments["url"].(string)
			res, err = s.desk.FetchPublic(r.Context(), session, id, address, desk.OffsetOf(p.Arguments["offset"]))
		} else {
			call, _ := p.Meta[desk.CallKey].(string)
			ctx := desk.WithRPC(r.Context(), desk.RPC{Method: m.Method, Name: p.Name, Call: call, Arguments: p.Arguments})
			res, err = s.desk.CallServed(ctx, session, id, p.Arguments)
		}
		var refused *desk.Refusal
		switch {
		case errors.As(err, &refused):
			res = desk.ServedAnswer{Text: refused.Why, Error: true}
		case err != nil:
			s.log.ErrorContext(r.Context(), "served mcp call failed", "tool", id, "error", err)
			res = desk.ServedAnswer{Text: "the gate could not lend the call its authority", Error: true}
		}
		answer(map[string]any{"content": []map[string]any{{"type": "text", "text": res.Text}}, "isError": res.Error})
	default:
		fault(-32601, "no method "+m.Method)
	}
}

// sproutMCP hands one message of a session's Sprout tools to the hub, as
// the conversation the session is, and answers the hub's reply: JSON, or
// nothing for a notice.
func (s *Server) sproutMCP(w http.ResponseWriter, r *http.Request) {
	session, ok := s.servedSession(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "no agent session is running under this secret or from this address")
		return
	}
	message, err := io.ReadAll(io.LimitReader(r.Body, mcpBody))
	if err != nil {
		writeError(w, http.StatusBadRequest, "the body is one JSON-RPC message")
		return
	}
	reply, err := s.desk.SproutMCP(r.Context(), session, message)
	switch {
	case errors.Is(err, desk.ErrNoSprout):
		writeError(w, http.StatusForbidden, err.Error())
		return
	case err != nil:
		s.log.ErrorContext(r.Context(), "sprout mcp call failed", "error", err)
		writeError(w, http.StatusBadGateway, "the hub did not answer Sprout's tools")
		return
	case len(reply) == 0:
		w.WriteHeader(http.StatusAccepted)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(reply)
}
