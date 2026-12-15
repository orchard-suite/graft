package store_test

import (
	"context"
	"testing"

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
