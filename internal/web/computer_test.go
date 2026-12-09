package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/orchard-suite/graft/internal/desk"
)

// CallComputer answers the seat's own secret alone: a run prints what the
// command was, and any other tool is refused as the desk refuses one.
func (f *fakeDesk) CallComputer(_ context.Context, secret, tool string, args map[string]any) (desk.ComputerResult, error) {
	if secret != "seat-secret" {
		return desk.ComputerResult{}, desk.ErrNoHandle
	}
	if tool != "run" {
		return desk.ComputerResult{}, desk.ErrNoComputer("a seat's computer has no tool " + tool)
	}
	return desk.ComputerResult{Text: "ran " + args["command"].(string) + "\n[exit 0]"}, nil
}

func rpc(t *testing.T, h http.Handler, secret, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/computer", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+secret)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func TestASeatsComputerIsAnMCPServerUnderTheSeatsSecret(t *testing.T) {
	s := newSite(t)
	code, out := rpc(t, s.handle, "seat-secret", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`)
	if code != http.StatusOK || out["result"].(map[string]any)["protocolVersion"] != "2025-06-18" {
		t.Fatalf("initialize: %d %v", code, out)
	}
	if code, _ := rpc(t, s.handle, "seat-secret", `{"jsonrpc":"2.0","method":"notifications/initialized"}`); code != http.StatusAccepted {
		t.Fatalf("a notification answers 202, got %d", code)
	}
	_, out = rpc(t, s.handle, "seat-secret", `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	var names []string
	for _, tool := range out["result"].(map[string]any)["tools"].([]any) {
		names = append(names, tool.(map[string]any)["name"].(string))
	}
	if strings.Join(names, ",") != "run,read_file,write_file,list_files" {
		t.Fatalf("tools: %v", names)
	}
	_, out = rpc(t, s.handle, "seat-secret", `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"run","arguments":{"command":"echo hi"}}}`)
	res := out["result"].(map[string]any)
	if res["isError"] != false || res["content"].([]any)[0].(map[string]any)["text"] != "ran echo hi\n[exit 0]" {
		t.Fatalf("call: %v", out)
	}
	// A tool the computer lacks is a failed result the model reads.
	_, out = rpc(t, s.handle, "seat-secret", `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"Bash","arguments":{}}}`)
	if out["result"].(map[string]any)["isError"] != true {
		t.Fatalf("a missing tool: %v", out)
	}
	get := httptest.NewRecorder()
	s.handle.ServeHTTP(get, httptest.NewRequest(http.MethodGet, "/computer", nil))
	if get.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET opens no stream: %d", get.Code)
	}
}

func TestOnlyARunningSeatReachesAComputer(t *testing.T) {
	s := newSite(t)
	for _, secret := range []string{"", "made-up", "live-secret"} {
		if code, _ := rpc(t, s.handle, secret, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); code != http.StatusUnauthorized {
			t.Fatalf("secret %q: %d", secret, code)
		}
	}
}
