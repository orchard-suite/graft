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
	"github.com/orchard-suite/graft/internal/store"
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

// meteredSite is a handle port whose model's door leads to a provider that
// answers each call with answer, and the desk that keeps what it counted.
func meteredSite(t *testing.T, answer func(w http.ResponseWriter)) (http.Handler, *fakeDesk) {
	t.Helper()
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { answer(w) }))
	t.Cleanup(provider.Close)
	key := filepath.Join(t.TempDir(), "model-key")
	if err := os.WriteFile(key, []byte("sk-the-model-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	prog, err := program.Parse([]byte(file))
	if err != nil {
		t.Fatal(err)
	}
	fd := &fakeDesk{}
	srv := New(nil, fd, prog, discard, "test", "https://graft.example.com")
	up, _ := url.Parse(provider.URL)
	srv.WithModel(&Model{Upstream: up, KeyFile: key, Header: "x-api-key"})
	return srv.Handle(), fd
}

func callModel(t *testing.T, h http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", path, strings.NewReader(`{"model":"model-a"}`))
	req.RemoteAddr = "10.0.0.7:5555"
	req.Header.Set("Authorization", "Bearer live-secret")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

const streamedAnswer = "event: message_start\n" +
	`data: {"type":"message_start","message":{"id":"msg_1","model":"model-a","usage":{"input_tokens":1200,"output_tokens":1,"cache_read_input_tokens":3000,"cache_creation_input_tokens":400}}}` + "\n\n" +
	"event: content_block_delta\n" +
	`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hello"}}` + "\n\n" +
	"event: message_delta\n" +
	`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":350}}` + "\n\n" +
	"event: message_stop\n" + `data: {"type":"message_stop"}` + "\n\n"

func TestTheGateCountsAStreamedAnswersTokensAgainstTheSessionsRequest(t *testing.T) {
	h, fd := meteredSite(t, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		// Sent in pieces, split inside a line, as a stream arrives.
		for _, part := range []string{streamedAnswer[:90], streamedAnswer[90:400], streamedAnswer[400:]} {
			_, _ = io.WriteString(w, part)
			w.(http.Flusher).Flush()
		}
	})
	rec := callModel(t, h, "/model/v1/messages")
	if rec.Code != http.StatusOK || rec.Body.String() != streamedAnswer {
		t.Fatalf("the sandbox got %d %q", rec.Code, rec.Body)
	}
	if len(fd.counted) != 1 {
		t.Fatalf("counted %+v", fd.counted)
	}
	got := fd.counted[0]
	want := store.Tokens{Input: 1200, Output: 350, CacheRead: 3000, CacheWrite: 400}
	if got.request != "r1" || got.call.Model != "model-a" || !got.call.Known || got.call.Tokens != want {
		t.Fatalf("counted %+v, want %+v for r1", got, want)
	}
}

func TestTheGateCountsAPlainAnswersTokens(t *testing.T) {
	h, fd := meteredSite(t, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","model":"model-a","content":[{"type":"text","text":"hi"}],"usage":{"input_tokens":12,"output_tokens":34,"cache_read_input_tokens":0,"cache_creation_input_tokens":56}}`)
	})
	callModel(t, h, "/model/v1/messages")
	want := store.Tokens{Input: 12, Output: 34, CacheWrite: 56}
	if len(fd.counted) != 1 || !fd.counted[0].call.Known || fd.counted[0].call.Tokens != want || fd.counted[0].call.Model != "model-a" {
		t.Fatalf("counted %+v", fd.counted)
	}
	// Counting tokens is no model call.
	callModel(t, h, "/model/v1/messages/count_tokens")
	if len(fd.counted) != 1 {
		t.Fatalf("a token count was counted as a call: %+v", fd.counted)
	}
}

func TestACallWhoseUsageCannotBeReadIsCountedAsUnknownNeverZero(t *testing.T) {
	for name, answer := range map[string]func(w http.ResponseWriter){
		"a stream cut before its usage": func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, streamedAnswer[:strings.Index(streamedAnswer, "event: message_delta")])
		},
		"a plain answer with no usage": func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"model":"model-a","content":[]}`)
		},
		"a plain answer cut short": func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"model":"model-a","usage":{"input_tok`)
		},
	} {
		h, fd := meteredSite(t, answer)
		callModel(t, h, "/model/v1/messages")
		if len(fd.counted) != 1 || fd.counted[0].call.Known || fd.counted[0].call.Tokens != (store.Tokens{}) {
			t.Errorf("%s: counted %+v, want one call of unknown usage", name, fd.counted)
		}
	}
	// An error answer is the provider refusing: no model call, no usage.
	h, fd := meteredSite(t, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error"}}`)
	})
	if rec := callModel(t, h, "/model/v1/messages"); rec.Code != http.StatusTooManyRequests || len(fd.counted) != 0 {
		t.Fatalf("an error answer: %d, counted %+v", rec.Code, fd.counted)
	}
}
