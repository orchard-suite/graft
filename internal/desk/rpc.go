package desk

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

// RPC is the JSON-RPC call a request to a tool whose product is an MCP
// server carries: its method, and for tools/call the tool it names. Only
// a tools/call is the agent calling a tool; a handshake, a tool list, and
// a notification are the client's own talk with the server. Call is the
// id the agent's runtime gave the tools/call, the same id its chat's tool
// row carries, and Arguments what the call was given.
type RPC struct {
	Method, Name string
	Call         string
	Arguments    map[string]any
	// ID is the request's own id; nil for a notice, and for the client's
	// answer to something the server asked it, which has no Method either.
	ID json.RawMessage
	// Whole says ReadRPC read the message, so it is all the body holds.
	Whole bool
}

// ErrNotRPC is a body that is not the one JSON-RPC message an MCP server
// takes in a POST.
var ErrNotRPC = errors.New("the body is one JSON-RPC message, as JSON, and never a batch")

// ReadRPC reads the one JSON-RPC message a call to an MCP server carries,
// and answers the body to send in its place. The body is written again
// from what the gate read, each key once, so the server cannot read
// another method or tool in it than the gate judged.
func ReadRPC(raw []byte) (RPC, []byte, error) {
	var got map[string]json.RawMessage
	if json.Unmarshal(raw, &got) != nil || got == nil {
		return RPC{}, nil, ErrNotRPC
	}
	msg := map[string]json.RawMessage{}
	for _, key := range []string{"jsonrpc", "id", "method", "params", "result", "error"} {
		if v, ok := got[key]; ok {
			msg[key] = v
		}
	}
	rpc := RPC{Whole: true}
	if id := msg["id"]; string(id) != "null" {
		rpc.ID = id
	}
	if method, ok := msg["method"]; ok {
		if json.Unmarshal(method, &rpc.Method) != nil || rpc.Method == "" {
			return RPC{}, nil, ErrNotRPC
		}
	} else if msg["result"] == nil && msg["error"] == nil {
		return RPC{}, nil, ErrNotRPC
	}
	if rpc.Method == "tools/call" {
		var params map[string]json.RawMessage
		if json.Unmarshal(msg["params"], &params) != nil || params == nil {
			return RPC{}, nil, ErrNotRPC
		}
		for key := range params {
			// A server that reads keys in any case would take it for the name.
			if key != "name" && strings.EqualFold(key, "name") {
				delete(params, key)
			}
		}
		if json.Unmarshal(params["name"], &rpc.Name) != nil || rpc.Name == "" {
			return RPC{}, nil, ErrNotRPC
		}
		_ = json.Unmarshal(params["arguments"], &rpc.Arguments)
		var meta map[string]any
		_ = json.Unmarshal(params["_meta"], &meta)
		rpc.Call, _ = meta[CallKey].(string)
		msg["params"], _ = json.Marshal(params)
	}
	sent, err := json.Marshal(msg)
	if err != nil {
		return RPC{}, nil, ErrNotRPC
	}
	return rpc, sent, nil
}

// SetHeaders makes the MCP headers of a call say what its body does,
// whatever the client wrote there.
func (rpc RPC) SetHeaders(h http.Header) {
	h.Del("Mcp-Method")
	h.Del("Mcp-Name")
	if rpc.Method != "" {
		h.Set("Mcp-Method", mcpHeaderValue(rpc.Method))
	}
	if rpc.Method == "tools/call" {
		h.Set("Mcp-Name", mcpHeaderValue(rpc.Name))
	}
}

// Refused is the JSON-RPC answer that tells an MCP client why the gate
// refused its request: words its agent reads for a tools/call, and an
// error for any other method.
func (rpc RPC) Refused(why string) map[string]any {
	out := map[string]any{"jsonrpc": "2.0", "id": rpc.ID}
	if rpc.Method == "tools/call" {
		out["result"] = map[string]any{"content": []map[string]string{{"type": "text", "text": why}}, "isError": true}
	} else {
		out["error"] = map[string]any{"code": -32601, "message": why}
	}
	return out
}

// CallKey is where Claude Code names, in a tools/call's _meta, the call id
// its own stream gives the same call. No spec names it (ORC-0085).
const CallKey = "claudecode/toolUseId"

type rpcKey struct{}

// WithRPC is ctx carrying the JSON-RPC call its request holds.
func WithRPC(ctx context.Context, rpc RPC) context.Context {
	return context.WithValue(ctx, rpcKey{}, rpc)
}

// RPCOf is the JSON-RPC call ctx carries.
func RPCOf(ctx context.Context) (RPC, bool) {
	rpc, ok := ctx.Value(rpcKey{}).(RPC)
	return rpc, ok
}
