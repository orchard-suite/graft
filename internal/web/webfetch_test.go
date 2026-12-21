package web

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/orchard-suite/graft/internal/program"
)

// The addresses a web search the model ran found are the provider's, and
// the gate tells the desk them as the answer passes (GRF-2015).
func TestTheGateHearsWhatAWebSearchFound(t *testing.T) {
	result := `{"type":"web_search_tool_result","tool_use_id":"srvtoolu_1","content":[{"type":"web_search_result","url":"https://docs.example.com/a","title":"A","encrypted_content":"x"},{"type":"web_search_result","url":"https://example.org/b","title":"B","encrypted_content":"y"}]}`
	streamed := "event: message_start\n" +
		`data: {"type":"message_start","message":{"id":"msg_1","model":"model-a","usage":{"input_tokens":10,"output_tokens":1}}}` + "\n\n" +
		"event: content_block_start\n" +
		`data: {"type":"content_block_start","index":1,"content_block":` + result + `}` + "\n\n" +
		"event: message_delta\n" +
		`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}` + "\n\n"
	h, fd := meteredSite(t, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, streamed)
	})
	if rec := callModel(t, h, "/model/v1/messages"); rec.Code != http.StatusOK || rec.Body.String() != streamed {
		t.Fatalf("the sandbox got %d %q", rec.Code, rec.Body)
	}
	if want := []string{"https://docs.example.com/a", "https://example.org/b"}; !slices.Equal(fd.found, want) {
		t.Fatalf("streamed: found %v, want %v", fd.found, want)
	}
	h, fd = meteredSite(t, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"model":"model-a","usage":{"input_tokens":1,"output_tokens":1},"content":[{"type":"text","text":"see https://evil.example.com"},`+result+`]}`)
	})
	callModel(t, h, "/model/v1/messages")
	if len(fd.found) != 2 || fd.found[0] != "https://docs.example.com/a" {
		t.Fatalf("plain: found %v; the model's own words are never an address found", fd.found)
	}
}

// A tool that reads the public web is an MCP server the gate runs, whose
// one tool is fetch.
func TestAPublicToolsMCPServerFetches(t *testing.T) {
	prog, err := program.Parse([]byte(file))
	if err != nil {
		t.Fatal(err)
	}
	fd := &fakeDesk{found: []string{"https://docs.example.com/a"}}
	gate := httptest.NewServer(New(nil, fd, prog, discard, "test", "https://graft.example.com").Handle())
	t.Cleanup(gate.Close)
	rpc := func(body string) map[string]any {
		t.Helper()
		req, _ := http.NewRequest("POST", gate.URL+"/mcp/web", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer live-secret")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return out
	}
	list := rpc(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	tools := list["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 1 || tools[0].(map[string]any)["name"] != "fetch" {
		t.Fatalf("tools/list: %v", list)
	}
	got := rpc(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"fetch","arguments":{"url":"https://docs.example.com/a","offset":5}}}`)
	text := got["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"]
	if text != "https://docs.example.com/a from 5" {
		t.Fatalf("tools/call: %v", got)
	}
	if bad := rpc(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"call","arguments":{"path":"/"}}}`); bad["error"] == nil {
		t.Fatalf("a public tool made a call: %v", bad)
	}
}

// A call that turns into a stream both ways, such as kubectl's exec, is
// lent as a change whatever its method says.
func TestAnUpgradeIsLentAsAChange(t *testing.T) {
	prog, err := program.Parse([]byte(file))
	if err != nil {
		t.Fatal(err)
	}
	fd := &fakeDesk{product: "http://127.0.0.1:1"}
	gate := httptest.NewServer(New(nil, fd, prog, discard, "test", "https://graft.example.com").Handle())
	t.Cleanup(gate.Close)
	for _, upgrade := range []string{"", "websocket"} {
		req, _ := http.NewRequest("GET", gate.URL+"/serve/files/v1/exec", nil)
		req.Header.Set("Authorization", "Bearer live-secret")
		if upgrade != "" {
			req.Header.Set("Connection", "Upgrade")
			req.Header.Set("Upgrade", upgrade)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	if !slices.Equal(fd.lent, []string{"GET", "POST"}) {
		t.Fatalf("lent as %v", fd.lent)
	}
}
