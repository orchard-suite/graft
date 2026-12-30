package desk_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/orchard-suite/graft/internal/desk"
	"github.com/orchard-suite/graft/internal/web"
)

// catalogServer is an MCP server that keeps which of its tools were called.
type catalogServer struct {
	mu     sync.Mutex
	tools  []string
	called []string
	stream bool
	// newer takes no handshake: it refuses a message whose headers and
	// params do not name its version, as a server of 2026-07-28 does.
	newer bool
	asked int
}

func (c *catalogServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var m struct {
		ID     any    `json:"id"`
		Method string `json:"method"`
		Params struct {
			Name string `json:"name"`
		} `json:"params"`
	}
	raw, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(raw, &m)
	if c.newer {
		var p struct {
			Params struct {
				Meta map[string]any `json:"_meta"`
			} `json:"params"`
		}
		_ = json.Unmarshal(raw, &p)
		h, v := r.Header, p.Params.Meta["io.modelcontextprotocol/protocolVersion"]
		if r.Method != http.MethodPost || v != "2026-07-28" || h.Get("MCP-Protocol-Version") != v || h.Get("Mcp-Method") != m.Method || m.Method == "initialize" || strings.HasPrefix(m.Method, "notifications/") {
			c.called = append(c.called, "refused "+r.Method+" "+m.Method)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
	}
	var result any
	switch m.Method {
	case "initialize":
		result = map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{"tools": map[string]any{}}}
	case "server/discover":
		c.asked++
		if !c.newer {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		result = map[string]any{"supportedVersions": []string{"2026-07-28"}, "capabilities": map[string]any{"tools": map[string]any{"listChanged": false}},
			"instructions": "Search first.", "_meta": map[string]any{"io.modelcontextprotocol/serverInfo": map[string]any{"name": "catalog-server", "version": "2"}}}
	case "tools/list":
		list := []map[string]any{}
		for _, name := range c.tools {
			list = append(list, map[string]any{"name": name, "inputSchema": map[string]any{"type": "object"}})
		}
		result = map[string]any{"tools": list}
	case "tools/call":
		if h := r.Header.Get("Mcp-Name"); h != m.Params.Name {
			c.called = append(c.called, "header "+h)
		}
		c.called = append(c.called, m.Params.Name)
		result = map[string]any{"content": []map[string]any{{"type": "text", "text": "ran " + m.Params.Name}}}
	default:
		c.called = append(c.called, m.Method)
	}
	raw, _ = json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result})
	if c.stream {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: message\ndata: "+string(raw)+"\n\n")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(raw)
}

// A conversation's MCP client reaches its product's server through the
// handle port: it is shown and may call only the tools its level names,
// and one the server adds later is held by nobody.
func TestAConversationHoldsOnlyTheServerToolsItsLevelNames(t *testing.T) {
	for _, stream := range []bool{false, true} {
		server := &catalogServer{tools: []string{"search", "drop"}, stream: stream}
		up := httptest.NewServer(server)
		t.Cleanup(up.Close)
		d, _ := desk.ServerGate(t, up.URL, false, "search")
		post := gateClient(t, d)

		list := post(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
		if !strings.Contains(list, `"search"`) || strings.Contains(list, "drop") {
			t.Fatalf("the conversation was shown %s", list)
		}
		if got := post(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"search","arguments":{}}}`); !strings.Contains(got, "ran search") {
			t.Fatalf("a tool the level names: %s", got)
		}
		server.mu.Lock()
		server.tools = append(server.tools, "added")
		server.mu.Unlock()
		if list := post(`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`); strings.Contains(list, "added") {
			t.Fatalf("a tool the server added was shown: %s", list)
		}
		for _, name := range []string{"drop", "added"} {
			got := post(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"` + name + `","arguments":{}}}`)
			if !strings.Contains(got, `"isError":true`) || !strings.Contains(got, `"id":4`) || !strings.Contains(got, "catalog at read may call only these of its server's tools: search") {
				t.Fatalf("a call of %s answered %s", name, got)
			}
		}
		if got := post(`{"jsonrpc":"2.0","id":5,"method":"resources/read","params":{"uri":"x://y"}}`); !strings.Contains(got, `"error"`) {
			t.Fatalf("a resource: %s", got)
		}
		if got := post(`[{"jsonrpc":"2.0","id":6,"method":"tools/list"},{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"drop"}}]`); !strings.HasPrefix(got, "400 ") {
			t.Fatalf("a batch: %s", got)
		}
		if !slices.Equal(server.called, []string{"search"}) {
			t.Fatalf("the server ran %v", server.called)
		}
	}
}

// The sandbox's client opens every server with a handshake. One that takes
// none was refused at the handshake, and the run went on with no mail.
func TestAClientsHandshakeReachesAServerThatTakesNone(t *testing.T) {
	for _, stream := range []bool{false, true} {
		server := &catalogServer{tools: []string{"search", "drop"}, stream: stream, newer: true}
		up := httptest.NewServer(server)
		t.Cleanup(up.Close)
		d, _ := desk.ServerGate(t, up.URL, false, "search")
		post := gateClient(t, d)
		opened := post(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"c","version":"1"}}}`)
		for _, want := range []string{"200 ", `"id":1`, `"protocolVersion":"2025-06-18"`, `"catalog-server"`, "Search first."} {
			if !strings.Contains(opened, want) {
				t.Fatalf("the handshake answered %s, without %s", opened, want)
			}
		}
		if got := post(`{"jsonrpc":"2.0","method":"notifications/initialized"}`); !strings.HasPrefix(got, "202 ") {
			t.Fatalf("the client's notice answered %s", got)
		}
		if list := post(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`); !strings.Contains(list, `"search"`) || strings.Contains(list, "drop") {
			t.Fatalf("the conversation was shown %s", list)
		}
		if got := post(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"search","arguments":{}}}`); !strings.Contains(got, "ran search") {
			t.Fatalf("a call: %s", got)
		}
		if !slices.Equal(server.called, []string{"search"}) || server.asked != 1 {
			t.Fatalf("the server ran %v, asked %d times", server.called, server.asked)
		}
	}
	// A server with a handshake is asked once and given the client's own.
	server := &catalogServer{tools: []string{"search"}}
	up := httptest.NewServer(server)
	t.Cleanup(up.Close)
	d, _ := desk.ServerGate(t, up.URL, false, "search")
	post := gateClient(t, d)
	for range 2 {
		if got := post(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`); !strings.Contains(got, "2025-06-18") || strings.Contains(got, "catalog-server") {
			t.Fatalf("the handshake answered %s", got)
		}
	}
	if server.asked != 1 {
		t.Fatalf("the server was asked %d times", server.asked)
	}
}

// A call the level does not name is refused at once, never shown to the
// person as an act to send.
func TestACallTheLevelDoesNotNameIsNeverHeldForASend(t *testing.T) {
	server := &catalogServer{tools: []string{"post", "drop"}}
	up := httptest.NewServer(server)
	t.Cleanup(up.Close)
	d, hub := desk.ServerGate(t, up.URL, true, "post")
	post := gateClient(t, d)
	if got := post(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"drop"}}`); !strings.Contains(got, "may call only") || len(hub.HeldActs("c1")) != 0 {
		t.Fatalf("answered %s, held %+v", got, hub.HeldActs("c1"))
	}
	if got := post(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"post"}}`); !strings.Contains(got, "waits for the person") || len(hub.HeldActs("c1")) != 1 || len(server.called) != 0 {
		t.Fatalf("answered %s, held %+v, ran %v", got, hub.HeldActs("c1"), server.called)
	}
}

// gateClient posts to the conversation's MCP server on the handle port as
// its Claude Code does, and answers the status and body.
func gateClient(t *testing.T, d *desk.Desk) func(body string) string {
	t.Helper()
	gate := httptest.NewServer(web.New(nil, d, nil, slog.New(slog.DiscardHandler), "test", "https://graft.example.com").Handle())
	t.Cleanup(gate.Close)
	return func(body string) string {
		req, _ := http.NewRequest(http.MethodPost, gate.URL+"/serve/catalog/mcp", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer secret-of-c1")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Mcp-Name", "search")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.Status + "\n" + string(raw)
	}
}
