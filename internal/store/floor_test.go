package store_test

import (
	"context"
	"testing"
	"time"

	. "github.com/orchard-suite/graft/internal/store"
)

func TestTheFloorReadsAWindowItsSpendAndWhatOverran(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	now := time.Now().UTC()
	change := &Request{Person: "user@example.com", Repo: "acme/web", App: "acme-web"}
	job := &Request{Person: "user@example.com", App: "vantage", Doc: Doc{Template: &TemplateRef{Name: "briefing", Version: 3}, Job: &Job{Install: "ins_1", Workspace: "sales", Mode: "personal", Run: "run-1"}}}
	old := &Request{Person: "user@example.com", Repo: "acme/api", App: "acme-web"}
	for _, r := range []*Request{change, old} {
		if err := s.Create(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CreateJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	// A request made before the window is in it only while it has not
	// ended.
	old.State = StateDone
	if err := s.Save(ctx, old); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Window(ctx, now.AddDate(0, 0, -30)); err != nil || len(got) != 3 {
		t.Fatalf("all made in the window: %d %v", len(got), err)
	}
	got, err := s.Window(ctx, now.Add(time.Hour))
	if err != nil || len(got) != 2 {
		t.Fatalf("made before the window: %d %v", len(got), err)
	}
	for _, r := range got {
		if r.ID == old.ID {
			t.Error("an ended request made before the window is in it")
		}
	}
	if LineOf(change) != "repo:acme/web" || LineOf(job) != "template:briefing" {
		t.Errorf("lines: %q %q", LineOf(change), LineOf(job))
	}

	if err := s.PutRun(ctx, change.ID, &Run{N: 1, Kind: "investigate", Budget: 2, Started: now}); err != nil {
		t.Fatal(err)
	}
	for _, a := range []*AgentRun{
		{Request: change.ID, Stage: SpendInvestigate, Run: 1, Model: "claude-sonnet", Cost: CostReported, CostUSD: 1.5, At: now.Add(-2 * time.Hour)},
		{Request: change.ID, Stage: SpendInvestigate, Run: 1, Model: "claude-sonnet", Cost: CostReported, CostUSD: 2.5, At: now.Add(-2 * time.Hour)},
		{Request: job.ID, Stage: SpendWork, Model: "claude-haiku", Cost: CostUnknown, At: now.Add(-time.Hour)},
		{Request: TemplateRequest("briefing"), Stage: SpendWork, Model: "claude-haiku", Cost: CostReported, CostUSD: 0.25, At: now.Add(-time.Hour)},
	} {
		if err := s.AddAgentRun(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	spends, err := s.RequestSpends(ctx, []string{change.ID, job.ID, old.ID})
	if err != nil || spends[change.ID] != (RequestSpend{USD: 4, Prompts: 2}) || spends[job.ID] != (RequestSpend{Prompts: 1, Unknown: 1}) {
		t.Fatalf("spends: %+v %v", spends, err)
	}
	if _, ok := spends[old.ID]; ok {
		t.Error("a request with no agent run has a spend")
	}
	over, err := s.Overruns(ctx, []string{change.ID, job.ID})
	if err != nil || !over[change.ID] || over[job.ID] {
		t.Fatalf("overruns: %v %v", over, err)
	}

	hours, err := s.SpendHours(ctx, now.AddDate(0, 0, -1))
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]HourSpend{}
	for _, h := range hours {
		by[h.Line] = h
	}
	if len(hours) != 2 || by["repo:acme/web"].USD != 4 || by["repo:acme/web"].Prompts != 2 || by["template:briefing"].USD != 0.25 || by["template:briefing"].Prompts != 2 {
		t.Fatalf("hours: %+v", hours)
	}
}

func TestAnAskToRunTestsWaitsOnceAndIsAskedAfreshAfterItFailed(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	first := time.Date(2026, 11, 2, 15, 0, 0, 0, time.UTC)
	if err := s.AskTemplateTest(ctx, TestAsk{Name: "briefing", Version: 3, By: "dev@example.com", At: first}); err != nil {
		t.Fatal(err)
	}
	// Asked again while it waits: the first ask stands.
	if err := s.AskTemplateTest(ctx, TestAsk{Name: "briefing", Version: 3, By: "other@example.com", At: first.Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	asks, err := s.TemplateTestAsks(ctx)
	if err != nil || len(asks) != 1 || asks[0].By != "dev@example.com" || !asks[0].At.Equal(first) {
		t.Fatalf("asks: %+v %v", asks, err)
	}
	if err := s.FailTemplateTestAsk(ctx, "briefing", 3, "the sandbox did not start"); err != nil {
		t.Fatal(err)
	}
	if asks, _ := s.TemplateTestAsks(ctx); asks[0].Error != "the sandbox did not start" {
		t.Fatalf("failed ask: %+v", asks)
	}
	// Asked after it failed: asked afresh, with no error.
	if err := s.AskTemplateTest(ctx, TestAsk{Name: "briefing", Version: 3, By: "other@example.com", At: first.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if asks, _ := s.TemplateTestAsks(ctx); asks[0].Error != "" || asks[0].By != "other@example.com" {
		t.Fatalf("asked afresh: %+v", asks)
	}
	if err := s.DropTemplateTestAsk(ctx, "briefing", 3); err != nil {
		t.Fatal(err)
	}
	if asks, _ := s.TemplateTestAsks(ctx); len(asks) != 0 {
		t.Fatalf("dropped: %+v", asks)
	}
}
