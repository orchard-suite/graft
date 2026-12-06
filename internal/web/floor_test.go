package web

import (
	"context"
	"net/http"
	"testing"

	"github.com/orchard-suite/graft/internal/store"
)

// Who runs the program reads every run of it, a job's run that changes no
// repository too, and the floor; anyone else reads neither (GRF-2011).
func TestWhoRunsTheProgramReadsTheFloorAndEveryRun(t *testing.T) {
	s := newSite(t)
	ctx := context.Background()
	change := &store.Request{Person: "user@example.com", Repo: "acme/web", App: "acme-web", Doc: store.Doc{Text: "the orders page is blank"}}
	if err := s.st.Create(ctx, change); err != nil {
		t.Fatal(err)
	}
	job := &store.Request{Person: "user@example.com", App: "vantage", Doc: store.Doc{Title: "Morning briefing", Template: &store.TemplateRef{Name: "briefing", Version: 3},
		Job: &store.Job{Install: "ins_1", Workspace: "sales", Mode: "personal", Run: "run-1"}}}
	if err := s.st.CreateJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	if err := s.st.AddAgentRun(ctx, &store.AgentRun{Request: job.ID, Stage: store.SpendWork, Model: "claude-haiku", Cost: store.CostReported, CostUSD: 0.5}); err != nil {
		t.Fatal(err)
	}

	var list []View
	if s.call(s.session, "GET", "/api/requests", "", as("dev@example.com"), &list); len(list) != 2 {
		t.Fatalf("who runs the program reads %d runs", len(list))
	}
	if code := s.call(s.session, "GET", "/api/requests/"+job.ID, "", as("dev@example.com"), nil); code != http.StatusOK {
		t.Errorf("a job's run: %d", code)
	}
	if code := s.call(s.session, "GET", "/api/requests/"+job.ID, "", as("stranger@example.com"), nil); code != http.StatusNotFound {
		t.Errorf("a stranger reads a job's run: %d", code)
	}

	var f Floor
	if code := s.call(s.session, "GET", "/api/floor?days=7", "", as("dev@example.com"), &f); code != http.StatusOK {
		t.Fatalf("floor: %d", code)
	}
	if f.Days != 7 || f.Program.Name != "acme" || f.TotalUSD != 0.5 || f.Prompts != 1 {
		t.Errorf("floor: %+v", f)
	}
	lines := map[string]LineView{}
	for _, l := range f.Lines {
		lines[l.Key] = l
	}
	web, api, briefing := lines["repo:acme/web"], lines["repo:acme/api"], lines["template:briefing"]
	if f.Lines[0].Key != "repo:acme/api" || web.Repository == nil || web.Count != 1 || len(web.Runs) != 1 || web.Runs[0].Title != "the orders page is blank" {
		t.Errorf("a repository's line: %+v", web)
	}
	if api.Count != 0 || api.Runs == nil {
		t.Errorf("a line with no runs lists none: %+v", api)
	}
	if briefing.Kind != "template" || briefing.Count != 1 || briefing.USD != 0.5 || briefing.Runs[0].Job == nil || briefing.Runs[0].Job.Install != "ins_1" || briefing.Runs[0].USD != 0.5 {
		t.Errorf("a template the program file no longer names keeps its line: %+v", briefing)
	}

	for _, days := range []string{"0", "91", "week"} {
		if code := s.call(s.session, "GET", "/api/floor?days="+days, "", as("dev@example.com"), nil); code != http.StatusBadRequest {
			t.Errorf("days=%s: %d", days, code)
		}
	}
	for _, who := range []string{"user@example.com", "approver@example.com"} {
		if code := s.call(s.session, "GET", "/api/floor", "", as(who), nil); code != http.StatusForbidden {
			t.Errorf("%s reads the floor: %d", who, code)
		}
	}
}

// The page sends a request only to test a line, for who runs the program.
func TestOnlyWhoRunsTheProgramSendsARequestFromThePage(t *testing.T) {
	s := newSite(t)
	if code := s.call(s.session, "POST", "/api/requests", `{"repository":"acme/web","text":"try the line"}`, as("user@example.com"), nil); code != http.StatusForbidden {
		t.Errorf("someone in the lowest lane: %d", code)
	}
	if len(s.desk.subs) != 0 {
		t.Errorf("submitted: %+v", s.desk.subs)
	}
	if code := s.call(s.session, "POST", "/api/requests", `{"repository":"acme/web","text":"try the line"}`, as("dev@example.com"), nil); code != http.StatusCreated {
		t.Errorf("who runs the program: %d", code)
	}
}

func TestAnAdminAsksATemplatesTestsToRunAgain(t *testing.T) {
	s := newSite(t)
	var got struct {
		Template string
		Asked    bool
	}
	if code := s.call(s.session, "POST", "/api/templates/briefing/tests", "", as("dev@example.com"), &got); code != http.StatusAccepted || got.Template != "briefing" || !got.Asked {
		t.Fatalf("asked: %d %+v", code, got)
	}
	if code := s.call(s.session, "POST", "/api/templates/nope/tests", "", as("dev@example.com"), nil); code != http.StatusNotFound {
		t.Errorf("a template with no tests: %d", code)
	}
	if code := s.call(s.session, "POST", "/api/templates/briefing/tests", "", as("user@example.com"), nil); code != http.StatusForbidden {
		t.Errorf("someone in the lowest lane: %d", code)
	}
	if len(s.desk.tests) != 1 || s.desk.tests[0] != "briefing" {
		t.Errorf("asks the desk got: %v", s.desk.tests)
	}
}

func TestALongRequestIsCutAtAWord(t *testing.T) {
	long := "The orders page on the Delta Portal stays blank after the last release, and customers see a spinner that never stops spinning at all"
	got := shorten(long, 120)
	if got != "The orders page on the Delta Portal stays blank after the last release, and customers see a spinner that never stops…" {
		t.Errorf("%q", got)
	}
	if shorten("short", 120) != "short" || shorten("ééééé", 3) != "ééé…" {
		t.Error("short text, or runes")
	}
}
