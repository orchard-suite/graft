package desk

import "context"

// RPC is the JSON-RPC call a request to a tool whose product is an MCP
// server carries: its method, and for tools/call the tool it names. Only
// a tools/call is the agent calling a tool; a handshake, a tool list, and
// a notification are the client's own talk with the server.
type RPC struct {
	Method, Name string
}

type rpcKey struct{}

// WithRPC is ctx carrying the JSON-RPC call its request holds.
func WithRPC(ctx context.Context, rpc RPC) context.Context {
	return context.WithValue(ctx, rpcKey{}, rpc)
}

func rpcOf(ctx context.Context) (RPC, bool) {
	rpc, ok := ctx.Value(rpcKey{}).(RPC)
	return rpc, ok
}
