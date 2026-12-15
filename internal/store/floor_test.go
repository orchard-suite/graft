package store_test

import (
	"context"
	"testing"
	"time"

	. "github.com/orchard-suite/graft/internal/store"
)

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
