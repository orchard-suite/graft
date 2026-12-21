package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/orchard-suite/graft/internal/auth"
)

// events is the site's events port, with one sender, the broker.
func (s *site) events() http.Handler {
	s.t.Helper()
	dir := s.t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "broker"), []byte("broker-token"), 0o600); err != nil {
		s.t.Fatal(err)
	}
	prog := New(s.st, s.desk, nil, discard, "test", "https://graft.example.com")
	return prog.Events(auth.Apps(dir, discard))
}

// The hub hosts each conversation and fires nothing at Graft: the events
// port takes no event (ORC-0077 point 7).
func TestTheEventsPortTakesNoFiredJob(t *testing.T) {
	s := newSite(t)
	h := s.events()
	fired := `{"specversion":"1.0","id":"evt-1","source":"https://vantage.example.com","type":"vantage.job.fired","data":{"install":"ins_1"}}`
	if code := s.call(h, "POST", "/v1/events", fired, map[string]string{"Authorization": "Bearer stranger-token"}, nil); code != http.StatusUnauthorized {
		t.Fatalf("a token the port does not know: %d", code)
	}
	if code := s.call(h, "POST", "/v1/events", fired, map[string]string{"Authorization": "Bearer broker-token"}, nil); code != http.StatusNotFound {
		t.Fatalf("a fired job: %d", code)
	}
}

func TestAHubSendsAPersonThroughTheSignInAndGetsThemBack(t *testing.T) {
	s := newSite(t)
	as := map[string]string{"X-Forwarded-Email": "user@example.com"}
	back := "https://vantage.example.com/w/sales/jobs/goals?switch=on"
	req := httptest.NewRequest("GET", "/api/consent/writer?return="+url.QueryEscape(back), nil)
	req.Header.Set("X-Forwarded-Email", "user@example.com")
	rec := httptest.NewRecorder()
	s.session.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound || !strings.HasPrefix(rec.Header().Get("Location"), "https://signin.example.com/") {
		t.Fatalf("start: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	for path, want := range map[string]string{
		"/api/consent/callback?state=s1&code=c1":             "graft=granted",
		"/api/consent/callback?state=s2&code=c1":             "graft=refused",
		"/api/consent/callback?state=s1&error=access_denied": "graft=declined",
		"/api/consent/callback?state=s3&error=access_denied&error_subcode=cancel&error_description=" + url.QueryEscape("AADSTS65004: User declined to consent.\r\nTrace ID: 1"): "graft=declined",
		"/api/consent/callback?state=s4&error=access_denied&error_description=" + url.QueryEscape("AADSTS65001: Need admin approval.\r\nTrace ID: 1"):                           "reason=the+sign-in+provider+refused%3A+AADSTS65001%3A+Need+admin+approval.",
	} {
		req := httptest.NewRequest("GET", path, nil)
		for k, v := range as {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		s.session.ServeHTTP(rec, req)
		loc := rec.Header().Get("Location")
		if rec.Code != http.StatusFound || !strings.HasPrefix(loc, "https://vantage.example.com/w/sales/jobs/goals?") || !strings.Contains(loc, want) || !strings.Contains(loc, "switch=on") {
			t.Errorf("%s: %d %s, want back with %s", path, rec.Code, loc, want)
		}
	}
	if code := s.call(s.session, "GET", "/api/consent/writer?return="+url.QueryEscape("https://elsewhere.example.com/"), "", as, nil); code != http.StatusBadRequest {
		t.Fatalf("a return Graft may not send people to: %d", code)
	}
}

func TestAPersonSignsInToTheForgeBehindTheFrontDoorAndOnlyForThemselves(t *testing.T) {
	s := newSite(t)
	if code := s.call(s.session, "GET", "/api/forge/connect", "", nil, nil); code != http.StatusUnauthorized {
		t.Fatalf("nobody signed in at the front door: %d", code)
	}
	req := httptest.NewRequest("GET", "/api/forge/connect", nil)
	req.Header.Set("X-Forwarded-Email", "user@example.com")
	rec := httptest.NewRecorder()
	s.session.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound || !strings.Contains(rec.Header().Get("Location"), "for=user@example.com") {
		t.Fatalf("connect: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	for who, want := range map[string]int{"user@example.com": http.StatusOK, "other@example.com": http.StatusForbidden} {
		if code := s.call(s.session, "GET", "/api/forge/callback?state=f1&code=c1", "", map[string]string{"X-Forwarded-Email": who}, nil); code != want {
			t.Errorf("the forge's answer, back as %s: %d, want %d", who, code, want)
		}
	}
	if code := s.call(s.session, "GET", "/api/forge/callback?state=f1&error=access_denied", "", map[string]string{"X-Forwarded-Email": "user@example.com"}, nil); code != http.StatusForbidden {
		t.Fatalf("a sign-in the person did not finish: %d", code)
	}
}

func TestTheHubAsksOnTheEventsPortWhetherGraftHoldsAPersonsPass(t *testing.T) {
	s := newSite(t)
	h := s.events()
	bearer := map[string]string{"Authorization": "Bearer broker-token"}
	if code := s.call(h, "GET", "/v1/people/user@example.com/pass", "", nil, nil); code != http.StatusUnauthorized {
		t.Fatalf("no token: %d", code)
	}
	for person, held := range map[string]bool{"user@example.com": true, "nobody@example.com": false} {
		var out map[string]bool
		if code := s.call(h, "GET", "/v1/people/"+url.PathEscape(person)+"/pass", "", bearer, &out); code != http.StatusOK || out["held"] != held {
			t.Errorf("%s: %d %v, want held %v", person, code, out, held)
		}
	}
}
