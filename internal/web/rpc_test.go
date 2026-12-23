package web

import (
	"io"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/orchard-suite/graft/internal/desk"
)

func TestTheGateReadsAPostsJSONRPCCallAndPassesItsBodyOnWhole(t *testing.T) {
	for _, c := range []struct {
		body string
		want desk.RPC
		ok   bool
	}{
		{`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"search","arguments":{}}}`, desk.RPC{Method: "tools/call", Name: "search", Arguments: map[string]any{}}, true},
		{`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"ask","arguments":{"q":"x"},"_meta":{"claudecode/toolUseId":"toolu_1","progressToken":1}}}`, desk.RPC{Method: "tools/call", Name: "ask", Call: "toolu_1", Arguments: map[string]any{"q": "x"}}, true},
		{`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`, desk.RPC{Method: "initialize"}, true},
		{`[{"jsonrpc":"2.0","method":"notifications/initialized"},{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"run"}}]`, desk.RPC{Method: "tools/call", Name: "run"}, true},
		{`not json`, desk.RPC{}, false},
	} {
		r := httptest.NewRequest("POST", "/serve/files/mcp", strings.NewReader(c.body))
		got, ok := rpcCall(r)
		if !reflect.DeepEqual(got, c.want) || ok != c.ok {
			t.Errorf("%s: got %+v %v", c.body, got, ok)
		}
		if rest, _ := io.ReadAll(r.Body); string(rest) != c.body {
			t.Errorf("the body passed on as %q", rest)
		}
	}
	if _, ok := rpcCall(httptest.NewRequest("GET", "/serve/files/mcp", nil)); ok {
		t.Error("a GET named a call")
	}
}
