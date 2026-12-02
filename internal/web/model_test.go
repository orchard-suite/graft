package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/orchard-suite/graft/internal/program"
)

// modelSite is a handle port whose model's door leads to a stand-in for
// the model provider, which keeps what each call carried.
func modelSite(t *testing.T, shared bool) (http.Handler, *[]http.Header, *[]string) {
	t.Helper()
	var headers []http.Header
	var paths []string
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headers, paths = append(headers, r.Header.Clone()), append(paths, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: message_stop\ndata: {}\n\n")
	}))
	t.Cleanup(provider.Close)
	key := filepath.Join(t.TempDir(), "model-key")
	if err := os.WriteFile(key, []byte("sk-the-model-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	prog, err := program.Parse([]byte(file))
	if err != nil {
		t.Fatal(err)
	}
	srv := New(nil, &fakeDesk{}, prog, discard, "test", "https://graft.example.com")
	up, _ := url.Parse(provider.URL + "/api")
	srv.WithModel(&Model{Upstream: up, KeyFile: key, Header: "x-api-key", Shared: shared})
	return srv.Handle(), &headers, &paths
}

func TestASandboxCallsTheModelOnlyThroughTheGateWhichAddsTheCredential(t *testing.T) {
	h, headers, paths := modelSite(t, false)
	call := func(method, path, secret string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(`{"model":"m"}`))
		req.RemoteAddr = "10.0.0.7:5555"
		if secret != "" {
			req.Header.Set("Authorization", "Bearer "+secret)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	if rec := call("POST", "/model/v1/messages", "live-secret"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "message_stop") {
		t.Fatalf("a live session's call: %d %s", rec.Code, rec.Body)
	}
	got := (*headers)[0]
	if got.Get("X-Api-Key") != "sk-the-model-key" || got.Get("Authorization") != "" || (*paths)[0] != "POST /api/v1/messages" {
		t.Fatalf("the provider saw %v at %v", got, *paths)
	}
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"no secret":            call("POST", "/model/v1/messages", ""),
		"a session that ended": call("POST", "/model/v1/messages", "old-secret"),
		"another path":         call("POST", "/model/v1/files", "live-secret"),
		"a write to models":    call("DELETE", "/model/v1/models/m", "live-secret"),
	} {
		if rec.Code < 400 {
			t.Errorf("%s: %d", name, rec.Code)
		}
	}
	if len(*paths) != 1 {
		t.Fatalf("a refused call reached the provider: %v", *paths)
	}
}

func TestTheSharedEngineCallsTheModelFromThePodsLoopback(t *testing.T) {
	h, _, paths := modelSite(t, true)
	req := httptest.NewRequest("POST", "/model/v1/messages", strings.NewReader(`{}`))
	req.RemoteAddr = "127.0.0.1:4000"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || len(*paths) != 1 {
		t.Fatalf("the shared engine: %d", rec.Code)
	}
	req = httptest.NewRequest("POST", "/model/v1/messages", strings.NewReader(`{}`))
	req.RemoteAddr = "10.0.0.9:4000"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("a caller off the loopback with no secret: %d", rec.Code)
	}
}

func TestAPersonConsentsThroughThePage(t *testing.T) {
	s := newSite(t)
	h := map[string]string{"X-Forwarded-Email": "lead@example.com"}
	req := httptest.NewRequest("GET", "/api/consent/writer", nil)
	for k, v := range h {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.session.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "https://signin.example.com/authorize?for=lead@example.com" {
		t.Fatalf("start: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	for path, want := range map[string]int{"/api/consent/callback?state=s1&code=c1": 200, "/api/consent/callback?state=s2&code=c1": 403, "/api/consent/nobody": 404} {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("X-Forwarded-Email", "lead@example.com")
		rec := httptest.NewRecorder()
		s.session.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("%s: %d, want %d", path, rec.Code, want)
		}
	}
}

func TestAWarmSandboxCallsTheModelFromTheAddressItsSessionIsBoundTo(t *testing.T) {
	h, _, paths := modelSite(t, false)
	for addr, want := range map[string]int{"10.0.0.42:5000": http.StatusOK, "10.0.0.43:5000": http.StatusUnauthorized} {
		req := httptest.NewRequest("POST", "/model/v1/messages", strings.NewReader(`{}`))
		req.RemoteAddr = addr
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("%s: %d, want %d", addr, rec.Code, want)
		}
	}
	if len(*paths) != 1 {
		t.Fatalf("calls that reached the provider: %v", *paths)
	}
}
