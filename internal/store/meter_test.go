package store_test

import (
	"context"
	"testing"
	"time"

	. "github.com/orchard-suite/graft/internal/store"
)

func TestTheGatesCountsAddUpByModelAndAnUnreadCallAddsNoTokens(t *testing.T) {
	s, ctx := open(t), context.Background()
	for _, c := range []struct {
		request, model string
		t              Tokens
		known          bool
	}{
		{"r1", "model-a", Tokens{Input: 100, Output: 20, CacheRead: 5, CacheWrite: 1}, true},
		{"r1", "model-a", Tokens{Input: 50, Output: 10}, true},
		{"r1", "model-a", Tokens{Input: 9999}, false},
		{"r1", "model-b", Tokens{Output: 7}, true},
		{"r2", "model-a", Tokens{Input: 1}, true},
	} {
		if err := s.CountCall(ctx, c.request, c.model, c.t, c.known); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.GateUsage(ctx, "r1")
	if err != nil {
		t.Fatal(err)
	}
	want := []ModelUsage{
		{Model: "model-a", Calls: 3, Unknown: 1, Tokens: Tokens{Input: 150, Output: 30, CacheRead: 5, CacheWrite: 1}},
		{Model: "model-b", Calls: 1, Tokens: Tokens{Output: 7}},
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestSandboxTimeSumsOnlyTheSpansItRan(t *testing.T) {
	s, ctx := open(t), context.Background()
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for _, e := range []SandboxEvent{
		{At: at, Event: SandboxStart, Run: "run-1"},
		{At: at.Add(10 * time.Minute), Event: SandboxSuspend},
		{At: at.Add(26 * time.Hour), Event: SandboxResume, Run: "run-1"},
		{At: at.Add(26*time.Hour + 5*time.Minute), Event: SandboxEnd},
	} {
		if err := s.AddSandboxEvent(ctx, "r1", e); err != nil {
			t.Fatal(err)
		}
	}
	events, err := s.SandboxEvents(ctx, "r1")
	if err != nil {
		t.Fatal(err)
	}
	// Ten minutes, then a day suspended, then five: fifteen minutes ran.
	if got := SandboxTime(events, at.Add(48*time.Hour)); got != 15*time.Minute {
		t.Fatalf("ran %v, want 15m", got)
	}
	if run := SandboxRunOf(events); run != "run-1" {
		t.Fatalf("run %q", run)
	}
	// A sandbox that runs now counts until the moment asked.
	running := []SandboxEvent{{At: at, Event: SandboxStart}, {At: at.Add(time.Minute), Event: SandboxSuspend}, {At: at.Add(time.Hour), Event: SandboxResume}}
	if got := SandboxTime(running, at.Add(time.Hour+2*time.Minute)); got != 3*time.Minute {
		t.Fatalf("running now: %v, want 3m", got)
	}
	// A start nothing ended, as when Graft stopped, ends at the next event.
	lost := []SandboxEvent{{At: at, Event: SandboxStart}, {At: at.Add(4 * time.Minute), Event: SandboxStart}, {At: at.Add(5 * time.Minute), Event: SandboxEnd}}
	if got := SandboxTime(lost, at.Add(time.Hour)); got != 5*time.Minute {
		t.Fatalf("a lost end: %v, want 5m", got)
	}
}
