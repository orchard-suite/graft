package desk

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/orchard-suite/graft/internal/program"
)

// What the gate judged is what the server reads: a body with a key twice,
// or a key in another case, never carries a second method or tool past it.
func TestAMessageToAnMCPServerIsSentAsTheGateReadIt(t *testing.T) {
	for _, c := range []struct{ body, name string }{
		{`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"drop","name":"search","arguments":{"q":"<a>"}}}`, "search"},
		{`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"search","Name":"drop","NAME":"drop"}}`, "search"},
		{`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"drop"},"params":{"name":"search"},"Params":{"name":"drop"},"METHOD":"x"}`, "search"},
	} {
		rpc, sent, err := ReadRPC([]byte(c.body))
		if err != nil || rpc.Name != c.name || strings.Contains(string(sent), "drop") || strings.Contains(string(sent), "METHOD") {
			t.Errorf("%s read as %+v, sent as %s: %v", c.body, rpc, sent, err)
		}
	}
	for _, body := range []string{``, `null`, `[]`, `[{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"search"}}]`, `{"jsonrpc":"2.0"}`,
		`{"jsonrpc":"2.0","method":7}`, `{"jsonrpc":"2.0","method":"tools/call"}`, `{"jsonrpc":"2.0","method":"tools/call","params":{"name":["search"]}}`, `{"Method":"tools/call","params":{"name":"search"}}`} {
		if rpc, _, err := ReadRPC([]byte(body)); err == nil {
			t.Errorf("%s was read as %+v", body, rpc)
		}
	}
	if _, _, err := ReadRPC([]byte(`{"jsonrpc":"2.0","id":4,"result":{"action":"accept"}}`)); err != nil {
		t.Errorf("a client's answer to its server: %v", err)
	}
}

func TestTheGateTakesOnlyTheToolsALevelNamesAndAClientsOwnTalk(t *testing.T) {
	tool := &program.TemplateTool{ID: "catalog", Level: "read", MCP: true, Tools: []string{"search", "get"}}
	for _, rpc := range []RPC{{Method: "initialize"}, {Method: "ping"}, {Method: "tools/list"}, {Method: "notifications/initialized"}, {}, {Method: "tools/call", Name: "get"}} {
		rpc.Whole = true
		if why := serverRefusal(tool, http.MethodPost, rpc); why != "" {
			t.Errorf("%+v: %s", rpc, why)
		}
	}
	for _, rpc := range []RPC{{Method: "tools/call", Name: "Search"}, {Method: "tools/call", Name: "search "}, {Method: "resources/read"}, {Method: "prompts/get"}, {Method: "tasks/result"}} {
		rpc.Whole = true
		if serverRefusal(tool, http.MethodPost, rpc) == "" {
			t.Errorf("%+v was let through", rpc)
		}
	}
	if serverRefusal(tool, http.MethodPost, RPC{Method: "tools/call", Name: "get"}) == "" {
		t.Error("a message the gate did not read whole was let through")
	}
	// A copy kept from before levels named tools holds none.
	if serverRefusal(&program.TemplateTool{ID: "catalog", MCP: true}, http.MethodPost, RPC{Method: "tools/call", Name: "search", Whole: true}) == "" {
		t.Error("a tool that names none of its server's tools called one")
	}
}

// A list may come on any stream of the server's, over many data lines, and
// a comment between events must pass on at once.
func TestAStreamsListsAreCutAndTheRestPassesOnWhole(t *testing.T) {
	tool := &program.TemplateTool{MCP: true, Tools: []string{"search"}}
	call := "event: message\r\ndata: {\"jsonrpc\":\"2.0\",\"id\":3,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"tools\"}]}}\r\n\r\n"
	list := "event: message\nid: 7\ndata: {\"jsonrpc\":\"2.0\",\"id\":2,\ndata: \"result\":{\"tools\":[{\"name\":\"search\"},{\"name\":\"drop\"}],\"nextCursor\":\"p2\"}}\n\n"
	resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(": here\n\n" + call + list + "data: tail"))}
	if err := onlyHeld(tool, RPC{})(resp); err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(resp.Body)
	got := string(raw)
	if err != nil || !strings.HasPrefix(got, ": here\n\n"+call+"event: message\nid: 7\ndata: {") || !strings.HasSuffix(got, "}\n\ndata: tail") {
		t.Fatalf("the stream passed on as %q: %v", got, err)
	}
	if strings.Contains(got, "drop") || !strings.Contains(got, `{"name":"search"}`) || !strings.Contains(got, `"nextCursor":"p2"`) {
		t.Fatalf("the list passed on as %q", got)
	}
	long := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("data: " + strings.Repeat("x", streamMost)))}
	_ = onlyHeld(tool, RPC{})(long)
	if n, err := io.Copy(io.Discard, long.Body); err == nil || n != 0 {
		t.Fatalf("an event too long to read passed on %d bytes: %v", n, err)
	}
	for name, r := range map[string]*http.Response{
		"no JSON":    {StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"tools":[`))},
		"compressed": {StatusCode: 200, Header: http.Header{"Content-Encoding": {"br"}}, Body: io.NopCloser(strings.NewReader(`x`))},
	} {
		if onlyHeld(tool, RPC{Method: "tools/list"})(r) == nil {
			t.Errorf("a list with %s passed on", name)
		}
	}
}

// A live session hands an MCP server's message as its call's body: it is
// held to the same tools, sees the same list, and may not go as a file.
func TestALiveSessionsCallIsHeldToTheToolsItsLevelNames(t *testing.T) {
	fx, _ := servedFixture(t)
	reached := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Mcp-Method") != "initialize" {
			reached++
		}
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"search"},{"name":"drop"}]}}`)
	}))
	t.Cleanup(srv.Close)
	fx.d.products = srv.Client()
	tool := fx.d.prog.Agents[0].Tool("files")
	tool.MCP, tool.Paths, tool.Product, tool.Tools = true, []string{"/mcp"}, srv.URL, []string{"search"}
	call := func(method, name string) map[string]any {
		body := map[string]any{"jsonrpc": "2.0", "id": 1, "method": method}
		if name != "" {
			body["params"] = map[string]any{"name": name}
		}
		return map[string]any{"method": "POST", "path": "/mcp", "body": body}
	}
	filed := call("tools/call", "search")
	filed["save"] = true
	for what, inputs := range map[string]map[string]any{"another tool": call("tools/call", "drop"), "a resource": call("resources/read", ""), "a file": filed,
		"no message": {"method": "POST", "path": "/mcp"}, "another server": {"method": "POST", "path": "/mcp/admin", "body": call("tools/list", "")["body"]}} {
		if res, err := asLead(fx, inputs); err != nil || res.State != "refused" || reached != 0 {
			t.Errorf("%s: %+v %v, and the server heard %d calls", what, res, err, reached)
		}
	}
	if res, err := asLead(fx, call("tools/call", "search")); err != nil || res.State != "succeeded" || reached != 1 {
		t.Fatalf("a tool the level names: %+v %v", res, err)
	}
	res, err := asLead(fx, call("tools/list", ""))
	if err != nil || strings.Contains(res.Text, "drop") || !strings.Contains(res.Text, "search") {
		t.Fatalf("the list: %+v %v", res, err)
	}
	// The gate's own server for plain tools is no way round.
	got, err := fx.d.CallServed(WithRPC(context.Background(), RPC{Method: "tools/call", Name: "search"}), hostOn(fx, "c1", nil), "files", call("tools/call", "drop"))
	if err != nil || !got.Error || reached != 2 {
		t.Fatalf("a call through the gate's own server: %+v %v", got, err)
	}
	if b, _ := json.Marshal(templateTools(fx.d.prog.Agents[0])); !strings.Contains(string(b), "You hold these of its tools: search.") {
		t.Fatalf("the session is told %s", b)
	}
}
