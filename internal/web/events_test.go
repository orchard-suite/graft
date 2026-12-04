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

const firedEvent = `{"specversion":"1.0","id":"evt-1","source":"https://vantage.example.com","type":"vantage.job.fired","subject":"installs/ins_1",
"data":{"install":"ins_1","template":"goals","workspace":"sales","mode":"personal","person":"user@example.com","run":"job-ins_1-01","trigger":{"on":"journal"}}}`

func TestTheBrokerFiresAJobOnTheEventsPortAndNothingElseGetsIn(t *testing.T) {
	s := newSite(t)
	h := s.events()
	bearer := map[string]string{"Authorization": "Bearer broker-token", "Content-Type": "application/cloudevents+json"}
	if code := s.call(h, "POST", "/v1/events", firedEvent, map[string]string{"Authorization": "Bearer web-token"}, nil); code != http.StatusUnauthorized {
		t.Fatalf("an intake app's token on the events port: %d", code)
	}
	var out map[string]string
	if code := s.call(h, "POST", "/v1/events", firedEvent, bearer, &out); code != http.StatusAccepted || out["request"] != "j1" || out["run"] != "job-ins_1-01" {
		t.Fatalf("a fired job: %d %v", code, out)
	}
	f := s.desk.fired[0]
	if f.Event != "evt-1" || f.Install != "ins_1" || f.Template != "goals" || f.Workspace != "sales" || f.Mode != "personal" || f.Person != "user@example.com" || f.Trigger != `{"on":"journal"}` {
		t.Fatalf("the desk was handed %+v", f)
	}
	if code := s.call(h, "POST", "/v1/events", firedEvent, bearer, nil); code != http.StatusOK {
		t.Fatalf("the same fire again: %d", code)
	}
	other := strings.Replace(firedEvent, `"install":"ins_1"`, `"install":"ins_9"`, 1)
	if code := s.call(h, "POST", "/v1/events", other, bearer, &out); code != http.StatusForbidden || !strings.Contains(out["error"], "no install ins_9") {
		t.Fatalf("an install the hub does not hold: %d %v", code, out)
	}
	for body, want := range map[string]int{
		`{"specversion":"1.0","id":"e2","source":"hub","type":"vantage.routine.fired","data":{}}`:    http.StatusAccepted,
		`{"specversion":"1.0","id":"e3","source":"hub","type":"vantage.item.delegated","data":{}}`:   http.StatusAccepted,
		`{"specversion":"1.0","id":"e4","source":"hub","type":"vantage.status.published","data":{}}`: http.StatusNoContent,
		`{"id":"e5","type":"vantage.job.fired"}`:                                                     http.StatusBadRequest,
		`{"specversion":"1.0","id":"e6","source":"hub","type":"vantage.job.fired","data":"x"}`:       http.StatusBadRequest,
	} {
		if code := s.call(h, "POST", "/v1/events", body, bearer, nil); code != want {
			t.Errorf("%s: %d, want %d", body, code, want)
		}
	}
	if s.desk.hints != 2 {
		t.Errorf("hints: %d, want 2", s.desk.hints)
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
