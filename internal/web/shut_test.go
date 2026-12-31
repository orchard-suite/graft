package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/orchard-suite/platformkit/v3/guard/guardtest"

	"github.com/orchard-suite/graft/internal/auth"
	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/store/storetest"
)

// Every route of every port refuses somebody nobody knows, but for the
// doors each port names as public.
func TestEveryPortIsShutToWhoeverItDoesNotKnow(t *testing.T) {
	st := storetest.Open(t)
	prog, err := program.Parse([]byte(file))
	if err != nil {
		t.Fatal(err)
	}
	srv := New(st, &fakeDesk{st: st}, prog, discard, "test", "https://graft.example.com")
	guardtest.Shut(t, srv.sessionPort(auth.Middleware(auth.ModeProxy, discard)))
	guardtest.Shut(t, srv.handlePort())
	guardtest.Shut(t, srv.eventsPort(auth.Apps(t.TempDir(), discard)))
}

func TestTheGatePassesAnAskThatOnlyTalksToTheModel(t *testing.T) {
	for name, c := range map[string]struct {
		body   string
		passes bool
	}{
		"plain words":             {`{"model":"m","messages":[{"role":"user","content":"hi"}]}`, true},
		"the engine's own tools":  {`{"tools":[{"name":"Read","input_schema":{}},{"type":"custom","name":"x"},{"type":"web_search_20250305","name":"web_search"}],"messages":[]}`, true},
		"a picture sent whole":    {`{"messages":[{"content":[{"type":"tool_result","content":[{"type":"image","source":{"type":"base64","data":"aa"}}]}]}]}`, true},
		"what an agent wrote":     {`{"messages":[{"content":[{"type":"tool_use","input":{"type":"image","source":{"type":"url"},"mcp_servers":[]}}]}]}`, true},
		"a server to call":        {`{"mcp_servers":[{"url":"https://example.com"}],"messages":[]}`, false},
		"a tool it does not know": {`{"tools":[{"type":"web_fetch_20250910","name":"web_fetch"}],"messages":[]}`, false},
		"a tool nearly known":     {`{"tools":[{"type":"custom_20250910"}],"messages":[]}`, false},
		"a picture by address":    {`{"messages":[{"content":[{"type":"image","source":{"type":"url","url":"https://example.com/a.png"}}]}]}`, false},
		"one inside a result":     {`{"messages":[{"content":[{"type":"tool_result","content":[{"type":"image","source":{"type":"url"}}]}]}]}`, false},
		"one inside a document":   {`{"messages":[{"content":[{"type":"document","source":{"type":"content","content":[{"type":"image","source":{"type":"url"}}]}}]}]}`, false},
		"a document in system":    {`{"system":[{"type":"document","source":{"type":"file","file_id":"f"}}],"messages":[]}`, false},
		"a key said twice":        {`{"messages":[{"content":[{"type":"image","source":{"type":"url"},"source":{"type":"base64"}}]}]}`, false},
		"two asks":                {`{"messages":[]}{"mcp_servers":[]}`, false},
		"no object":               {`[]`, false},
	} {
		r := httptest.NewRequest(http.MethodPost, "/model/v1/messages", strings.NewReader(c.body))
		why := modelAsk(r)
		if (why == "") != c.passes {
			t.Errorf("%s: %q", name, why)
		}
		if left, _ := io.ReadAll(r.Body); c.passes && string(left) != c.body {
			t.Errorf("%s: the model would get %q", name, left)
		}
	}
	r := httptest.NewRequest(http.MethodPost, "/model/v1/messages", strings.NewReader(`{"messages":[]}`))
	r.Header.Set("Content-Encoding", "gzip")
	if modelAsk(r) == "" {
		t.Error("a packed ask passed")
	}
}

// What a session's sandbox sends reaches the model only when the gate
// passes it, and a comment reaches the forge only when it is a comment.
func TestAnAskTheGateRefusesNeverLeaves(t *testing.T) {
	gate, got := servedSite(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("{}")) })
	send := func(path, body string) int {
		req, _ := http.NewRequest(http.MethodPost, gate.URL+path, strings.NewReader(body))
		req.Header.Set("Private-Token", "live-secret")
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	const notes = "/api/v4/projects/forge%2Facme%2Fapi/merge_requests/3/notes"
	if code := send(notes, `{"body":"looks right"}`); code != http.StatusOK || len(*got) != 1 {
		t.Fatalf("a comment: %d, the forge got %d calls", code, len(*got))
	}
	if code := send(notes, `{"body":"looks right\n/merge"}`); code != http.StatusForbidden || len(*got) != 1 {
		t.Fatalf("a comment that merges: %d, the forge got %d calls", code, len(*got))
	}
}
