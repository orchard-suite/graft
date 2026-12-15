package web

import (
	"context"
	"net/http"
	"testing"

	"github.com/orchard-suite/graft/internal/store"
)

// Who runs the program reads the floor; anyone else does not (GRF-2011).
func TestOnlyWhoRunsTheProgramReadsTheFloor(t *testing.T) {
	s := newSite(t)
	ctx := context.Background()
	if err := s.st.AddAgentRun(ctx, &store.AgentRun{Request: store.TemplateRequest("briefing"), Stage: store.SpendWork, Model: "claude-haiku", Cost: store.CostReported, CostUSD: 0.5}); err != nil {
		t.Fatal(err)
	}
	var f Floor
	if code := s.call(s.session, "GET", "/api/floor?days=7", "", as("lead@example.com"), &f); code != http.StatusOK {
		t.Fatalf("floor: %d", code)
	}
	if f.Days != 7 || f.Program.Name != "acme" || f.TotalUSD != 0.5 || f.Prompts != 1 {
		t.Errorf("floor: %+v", f)
	}
	if len(f.Lines) != 1 || f.Lines[0].Kind != "template" || f.Lines[0].Name != "briefing" || f.Lines[0].USD != 0.5 {
		t.Errorf("a template the program file no longer names keeps its line: %+v", f.Lines)
	}
	for _, days := range []string{"0", "91", "week"} {
		if code := s.call(s.session, "GET", "/api/floor?days="+days, "", as("lead@example.com"), nil); code != http.StatusBadRequest {
			t.Errorf("days=%s: %d", days, code)
		}
	}
	if code := s.call(s.session, "GET", "/api/floor", "", as("user@example.com"), nil); code != http.StatusForbidden {
		t.Errorf("someone who does not run the program reads the floor: %d", code)
	}
}

func TestAnAdminAsksATemplatesTestsToRunAgain(t *testing.T) {
	s := newSite(t)
	var got struct {
		Template string
		Asked    bool
	}
	if code := s.call(s.session, "POST", "/api/templates/briefing/tests", "", as("lead@example.com"), &got); code != http.StatusAccepted || got.Template != "briefing" || !got.Asked {
		t.Fatalf("asked: %d %+v", code, got)
	}
	if code := s.call(s.session, "POST", "/api/templates/nope/tests", "", as("lead@example.com"), nil); code != http.StatusNotFound {
		t.Errorf("a template with no tests: %d", code)
	}
	if code := s.call(s.session, "POST", "/api/templates/briefing/tests", "", as("user@example.com"), nil); code != http.StatusForbidden {
		t.Errorf("someone who does not run the program: %d", code)
	}
	if len(s.desk.tests) != 1 || s.desk.tests[0] != "briefing" {
		t.Errorf("asks the desk got: %v", s.desk.tests)
	}
}
