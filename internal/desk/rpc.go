package desk

import "context"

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
