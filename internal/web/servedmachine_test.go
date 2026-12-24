package web

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/orchard-suite/graft/internal/program"
)

// A workspace job's machine tool is served on the gate (GRF-2018): a
// plain client POSTs its inputs to the tool's address, and Claude Code
// reaches it as an MCP server whose one tool, call, takes them.
func TestAServedMachineToolTakesItsInputsAndAnswersItsRun(t *testing.T) {
	prog, err := program.Parse([]byte(file))
	if err != nil {
		t.Fatal(err)
	}
	gate := httptest.NewServer(New(nil, &fakeDesk{}, prog, discard, "test", "https://graft.example.com").Handle())
	t.Cleanup(gate.Close)
	send := func(method, path, secret, body string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(method, gate.URL+path, strings.NewReader(body))
		if secret != "" {
			req.Header.Set("Authorization", "Bearer "+secret)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(raw)
	}
	for name, c := range map[string]struct {
		method, path, secret, body string
		status                     int
		says                       string
	}{
		"its inputs":      {"POST", "/serve/lookup", "live-secret", `{"inputs":{"month":"2026-12"}}`, http.StatusOK, `"text":"spend for 2026-12"`},
		"a refused call":  {"POST", "/serve/lookup", "live-secret", `{"inputs":{"month":"1999-01"}}`, http.StatusForbidden, "does not hold the tier"},
		"a read":          {"GET", "/serve/lookup", "live-secret", "", http.StatusMethodNotAllowed, "POST its address"},
		"a path under it": {"POST", "/serve/lookup/v1/x", "live-secret", `{"inputs":{}}`, http.StatusMethodNotAllowed, "POST its address"},
		"no session":      {"POST", "/serve/lookup", "nope", `{"inputs":{}}`, http.StatusUnauthorized, ""},
	} {
		status, body := send(c.method, c.path, c.secret, c.body)
		if status != c.status || !strings.Contains(body, c.says) {
			t.Errorf("%s: %d %s", name, status, body)
		}
	}
	rpc := func(body string) map[string]any {
		t.Helper()
		_, raw := send("POST", "/mcp/lookup", "live-secret", body)
		var out map[string]any
		_ = json.Unmarshal([]byte(raw), &out)
		return out
	}
	list := rpc(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	tool := list["result"].(map[string]any)["tools"].([]any)[0].(map[string]any)
	props := tool["inputSchema"].(map[string]any)["properties"].(map[string]any)
	if tool["name"] != "call" || props["month"] == nil || !strings.Contains(tool["description"].(string), "acme_lookup") {
		t.Fatalf("tools/list: %v", list)
	}
	text := func(got map[string]any) (string, bool) {
		res := got["result"].(map[string]any)
		return res["content"].([]any)[0].(map[string]any)["text"].(string), res["isError"].(bool)
	}
	if said, failed := text(rpc(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"call","arguments":{"month":"2026-11"}}}`)); said != "spend for 2026-11" || failed {
		t.Fatalf("tools/call: %q %v", said, failed)
	}
	if said, failed := text(rpc(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"call","arguments":{"month":"1999-01"}}}`)); !failed || !strings.Contains(said, "tier") {
		t.Fatalf("a refused tools/call: %q %v", said, failed)
	}
}
