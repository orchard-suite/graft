package web

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/orchard-suite/graft/internal/desk"
)

// A Sprout seat's computer at the gate (GRF-1004): an MCP server over
// HTTP, answering each message with JSON and opening no stream, which the
// seat's Claude Code calls under the seat's secret. Its tools are the
// desk's; only a seat whose process runs on this copy of Graft reaches
// them.

// computerBody is the most one message may hold: a file a seat writes
// rides in it.
const computerBody = 8 << 20

type rpcMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

func (s *Server) computer(w http.ResponseWriter, r *http.Request) {
	secret, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	owner, err := s.desk.Session(r.Context(), secret)
	if errors.Is(err, desk.ErrNoHandle) || (err == nil && !strings.HasPrefix(owner, "seat:")) {
		s.log.WarnContext(r.Context(), "computer refused", "reason", "no seat holds the secret")
		writeError(w, http.StatusUnauthorized, "only a Sprout seat's running process reaches its computer")
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var m rpcMessage
	if err := json.NewDecoder(io.LimitReader(r.Body, computerBody)).Decode(&m); err != nil {
		writeError(w, http.StatusBadRequest, "the body is one JSON-RPC message")
		return
	}
	if len(m.ID) == 0 {
		// A notification: nothing answers it.
		w.WriteHeader(http.StatusAccepted)
		return
	}
	answer := func(result any) {
		writeJSON(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result})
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
			"serverInfo": map[string]any{"name": "computer", "version": s.version}})
	case "ping":
		answer(map[string]any{})
	case "tools/list":
		answer(map[string]any{"tools": desk.ComputerTools})
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(m.Params, &p); err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": map[string]any{"code": -32602, "message": "params are a tool's name and its arguments"}})
			return
		}
		res, err := s.desk.CallComputer(r.Context(), secret, p.Name, p.Arguments)
		var no desk.ErrNoComputer
		switch {
		case errors.As(err, &no):
			s.log.WarnContext(r.Context(), "computer call refused", "seat", owner, "tool", p.Name, "reason", err.Error())
			res = desk.ComputerResult{Text: err.Error(), Error: true}
		case err != nil:
			s.log.ErrorContext(r.Context(), "computer call failed", "seat", owner, "tool", p.Name, "error", err)
			res = desk.ComputerResult{Text: "The computer could not be reached: " + err.Error(), Error: true}
		default:
			s.log.InfoContext(r.Context(), "computer call", "seat", owner, "tool", p.Name, "failed", res.Error, "reason", res.Reason)
		}
		answer(map[string]any{"content": []map[string]any{{"type": "text", "text": res.Text}}, "isError": res.Error})
	default:
		writeJSON(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": map[string]any{"code": -32601, "message": "no method " + m.Method}})
	}
}
