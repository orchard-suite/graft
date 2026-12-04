package web

import (
	"compress/gzip"
	"encoding/json"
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

func TestAPassStandsOutsideTheGateAndTrustsOnlyWhatTheHubAsks(t *testing.T) {
	s := newSite(t)
	// No one signed in at Graft's front door, and a header claiming
	// someone else is not read: the pass is for who the hub names.
	req := httptest.NewRequest("GET", "/api/consent?silent=1&person=lead@example.com&return="+url.QueryEscape("https://vantage.example.com/w/sales"), nil)
	req.Header.Set("X-Forwarded-Email", "admin@example.com")
	rec := httptest.NewRecorder()
	s.session.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "https://signin.example.com/authorize?for=lead@example.com" {
		t.Fatalf("start: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if a := s.desk.ask; !a.Silent || a.Person != "lead@example.com" || a.Template != "" || a.Back != "https://vantage.example.com/w/sales" {
		t.Fatalf("asked %+v", a)
	}
	for _, path := range []string{"/api/consent/callback?state=s1&code=c1", "/api/consent/callback?state=s2&code=c1"} {
		rec := httptest.NewRecorder()
		s.session.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != http.StatusFound || !strings.HasPrefix(rec.Header().Get("Location"), "https://vantage.example.com/w/sales?graft=") {
			t.Errorf("%s: %d %s, want back at the hub", path, rec.Code, rec.Header().Get("Location"))
		}
	}
	for path, want := range map[string]int{"/api/consent/writer": 302, "/api/consent/nobody": 404, "/api/requests": 401} {
		rec := httptest.NewRecorder()
		s.session.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != want {
			t.Errorf("%s: %d, want %d", path, rec.Code, want)
		}
	}
	for path, want := range map[string]int{"/api/consent/callback?state=s1&code=c1": 200, "/api/consent/callback?state=s2&code=c1": 403} {
		rec := httptest.NewRecorder()
		s.session.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != want {
			t.Errorf("%s with nowhere to go back: %d, want %d", path, rec.Code, want)
		}
	}
}

func TestAnAdminsConsentForTheOrganizationIsTakenAsOne(t *testing.T) {
	s := newSite(t)
	req := httptest.NewRequest("GET", "/api/consent/callback?admin_consent=True&tenant=00000000-0000-0000-0000-000000000001", nil)
	req.Header.Set("X-Forwarded-Email", "lead@example.com")
	rec := httptest.NewRecorder()
	s.session.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "organization") {
		t.Fatalf("an admin's consent: %d %s", rec.Code, rec.Body.String())
	}
}

func TestAConsentTheProviderRefusesSaysWhyAndADeclineDoesNot(t *testing.T) {
	s := newSite(t)
	for q, want := range map[string]struct {
		code int
		says string
	}{
		"error=access_denied&error_description=" + url.QueryEscape("AADSTS65001: Need admin approval.\r\nTrace ID: 1"): {http.StatusForbidden, "It said: AADSTS65001: Need admin approval."},
		"error=invalid_request":                    {http.StatusForbidden, "It said: invalid_request"},
		"error=access_denied&error_subcode=cancel": {http.StatusOK, "You did not pass"},
	} {
		req := httptest.NewRequest("GET", "/api/consent/callback?state=none&"+q, nil)
		req.Header.Set("X-Forwarded-Email", "lead@example.com")
		rec := httptest.NewRecorder()
		s.session.ServeHTTP(rec, req)
		if rec.Code != want.code || !strings.Contains(rec.Body.String(), want.says) || strings.Contains(rec.Body.String(), "Trace ID") {
			t.Errorf("%s: %d %s", q, rec.Code, rec.Body.String())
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
	return meteredSiteAt(t, provider.URL)
}

// meteredSiteAt is meteredSite whose provider is at providerURL.
func meteredSiteAt(t *testing.T, providerURL string) (http.Handler, *fakeDesk) {
	t.Helper()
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
	up, _ := url.Parse(providerURL)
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

func TestAKeylessEngineCallsTheModelFromItsBoundAddressWithTheHelpersKey(t *testing.T) {
	h, _, paths := modelSite(t, false)
	// Claude Code with no key presents the engine's helper key, which is no
	// session's secret: the sandbox's bound address is what the gate takes.
	for addr, want := range map[string]int{"10.0.0.42:5000": http.StatusOK, "10.0.0.43:5000": http.StatusUnauthorized} {
		req := httptest.NewRequest("POST", "/model/v1/messages", strings.NewReader(`{}`))
		req.RemoteAddr = addr
		req.Header.Set("Authorization", "Bearer graft-gate")
		req.Header.Set("X-Api-Key", "graft-gate")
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

func TestTheGateRefusesTheNextCallOnceTheRunsBudgetIsSpent(t *testing.T) {
	calls := 0
	h, fd := meteredSite(t, func(w http.ResponseWriter) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"model":"model-a","usage":{"input_tokens":1,"output_tokens":1}}`)
	})
	if rec := callModel(t, h, "/model/v1/messages"); rec.Code != http.StatusOK {
		t.Fatalf("a call within the budget: %d", rec.Code)
	}
	fd.spent = map[string]string{"r1": "Graft: this run's budget is spent: $1.61 of $1.60."}
	rec := callModel(t, h, "/model/v1/messages")
	var answer struct {
		Type  string `json:"type"`
		Error struct{ Type, Message string }
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	// In the model's own error shape, which Claude Code shows and ends its turn on.
	if rec.Code != http.StatusBadRequest || answer.Type != "error" || answer.Error.Type != "invalid_request_error" || answer.Error.Message != fd.spent["r1"] {
		t.Fatalf("the refusal: %d %s", rec.Code, rec.Body)
	}
	if calls != 1 || len(fd.counted) != 1 {
		t.Fatalf("a refused call reached the provider: %d calls, %d counted", calls, len(fd.counted))
	}
	// Counting tokens costs nothing, and is never refused.
	if rec := callModel(t, h, "/model/v1/messages/count_tokens"); rec.Code != http.StatusOK {
		t.Fatalf("a token count past the budget: %d", rec.Code)
	}
}

func TestASubscriptionsTokenCrossesTheGateWithItsOAuthBeta(t *testing.T) {
	var got []http.Header
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Header.Clone())
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(provider.Close)
	prog, err := program.Parse([]byte(file))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ key, sent, want string }{
		{"sk-ant-oat01-subscription", "claude-code-20250219,effort-2025-11-24", "claude-code-20250219,effort-2025-11-24,oauth-2025-04-20"},
		{"sk-ant-oat01-subscription", "", "oauth-2025-04-20"},
		{"sk-ant-api03-a-key", "claude-code-20250219", "claude-code-20250219"},
	} {
		keyFile := filepath.Join(t.TempDir(), "model-key")
		if err := os.WriteFile(keyFile, []byte(c.key+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		srv := New(nil, &fakeDesk{}, prog, discard, "test", "https://graft.example.com")
		up, _ := url.Parse(provider.URL)
		srv.WithModel(&Model{Upstream: up, KeyFile: keyFile, Header: "authorization"})
		req := httptest.NewRequest("POST", "/model/v1/messages", strings.NewReader(`{}`))
		req.RemoteAddr = "10.0.0.7:5555"
		req.Header.Set("Authorization", "Bearer live-secret")
		if c.sent != "" {
			req.Header.Set("Anthropic-Beta", c.sent)
		}
		srv.Handle().ServeHTTP(httptest.NewRecorder(), req)
		h := got[len(got)-1]
		if h.Get("Authorization") != "Bearer "+c.key || h.Get("Anthropic-Beta") != c.want {
			t.Errorf("%s with %q: the provider saw %q, %q", c.key, c.sent, h.Get("Authorization"), h.Get("Anthropic-Beta"))
		}
	}
}

func TestTheGateReadsTheUsageOfAnAnswerTheEngineAskedCompressed(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			_, _ = io.WriteString(w, streamedAnswer)
			return
		}
		// The provider compresses whatever may be compressed.
		w.Header().Set("Content-Encoding", "gzip")
		z := gzip.NewWriter(w)
		_, _ = io.WriteString(z, streamedAnswer)
		_ = z.Close()
	}))
	t.Cleanup(provider.Close)
	h, fd := meteredSiteAt(t, provider.URL)
	req := httptest.NewRequest("POST", "/model/v1/messages", strings.NewReader(`{"model":"model-a","stream":true}`))
	req.RemoteAddr = "10.0.0.7:5555"
	req.Header.Set("Authorization", "Bearer live-secret")
	// As Claude Code asks.
	req.Header.Set("Accept-Encoding", "gzip, deflate, br")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != streamedAnswer || rec.Header().Get("Content-Encoding") != "" {
		t.Fatalf("the engine got %d %q %q", rec.Code, rec.Header().Get("Content-Encoding"), rec.Body)
	}
	want := store.Tokens{Input: 1200, Output: 350, CacheRead: 3000, CacheWrite: 400}
	if len(fd.counted) != 1 || !fd.counted[0].call.Known || fd.counted[0].call.Tokens != want || fd.counted[0].call.Model != "model-a" {
		t.Fatalf("counted %+v, want %+v", fd.counted, want)
	}
}
