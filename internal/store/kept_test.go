package store_test

import (
	"context"
	"testing"
	"time"

	. "github.com/orchard-suite/graft/internal/store"
)

func TestAConversationLeftGoingIsKeptUntilItIsPickedUp(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	k := KeptConversation{ID: "conv-1", Person: "ana@example.com", Template: "brief-writer", Model: "claude-opus-5-5",
		Job: &Job{Install: "ins-1", Run: "run-1", Workspace: "shop", Mode: "personal"}, Box: map[string]string{"run": "graft-1", "token": "t"},
		Session: "hash", N: 7, Turn: "t2", At: at}
	if err := s.KeepConversation(ctx, k); err != nil {
		t.Fatal(err)
	}
	k.N = 9
	if err := s.KeepConversation(ctx, k); err != nil {
		t.Fatal(err)
	}
	if err := s.KeepConversation(ctx, KeptConversation{ID: "conv-2", Person: "bo@example.com", Box: map[string]string{"run": "graft-2"}, At: at.Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	got, err := s.KeptConversations(ctx)
	if err != nil || len(got) != 2 || got[0].ID != "conv-1" || got[0].N != 9 || got[0].Job.Install != "ins-1" || got[0].Box["run"] != "graft-1" || got[0].Turn != "t2" || got[1].ID != "conv-2" {
		t.Fatalf("kept %+v: %v", got, err)
	}
	if err := s.DropKeptConversation(ctx, "conv-1"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.KeptConversations(ctx); err != nil || len(got) != 1 || got[0].ID != "conv-2" {
		t.Fatalf("after one was picked up %+v: %v", got, err)
	}
}

func TestALostSessionsEndLeavesTheConversationToTheSessionThatTookIt(t *testing.T) {
	s, ctx := open(t), context.Background()
	until := time.Now().Add(time.Hour)
	for _, hash := range []string{"session-old", "session-new"} {
		if err := s.OpenSession(ctx, hash, "conversation:c1", until); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.HostConversation(ctx, Hosted{ID: "c1", Session: "session-old", Person: "ada@example.com"}); err != nil {
		t.Fatal(err)
	}
	// Its sandbox was lost, and a new session took the conversation before the old one's end ran.
	if err := s.HostConversation(ctx, Hosted{ID: "c1", Session: "session-new", Person: "ada@example.com"}); err != nil {
		t.Fatal(err)
	}
	if err := s.HoldAddresses(ctx, "c1", []string{"docs.example.com"}, 10); err != nil {
		t.Fatal(err)
	}
	if owned, err := s.EndHosted(ctx, "c1", "session-old", "conversation:c1"); err != nil || owned {
		t.Fatalf("the old session's end: owned %v, error %v; want it to own nothing", owned, err)
	}
	if h, err := s.HostedConversation(ctx, "c1"); err != nil || h.Session != "session-new" {
		t.Fatalf("the gate view after the old end: %+v, %v", h, err)
	}
	if held, err := s.HoldsAddress(ctx, "c1", "docs.example.com"); err != nil || !held {
		t.Fatalf("the new session's address after the old end: %v, %v", held, err)
	}
	if owned, err := s.EndHosted(ctx, "c1", "session-new", "conversation:c1"); err != nil || !owned {
		t.Fatalf("the new session's end: owned %v, error %v", owned, err)
	}
	if _, err := s.HostedConversation(ctx, "c1"); err != ErrNotFound {
		t.Fatalf("the gate view after its own end: %v, want not found", err)
	}
	if held, _ := s.HoldsAddress(ctx, "c1", "docs.example.com"); held {
		t.Fatal("its addresses outlived its end")
	}
}

func TestASessionsEndForgetsWhatTheGateCountedForItAtOnce(t *testing.T) {
	s, ctx := open(t), context.Background()
	until := time.Now().Add(time.Hour)
	const request = "conversation:c1"
	for _, hash := range []string{"session-old", "session-new"} {
		if err := s.OpenSession(ctx, hash, request, until); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.HostConversation(ctx, Hosted{ID: "c1", Session: "session-old", Person: "ada@example.com"}); err != nil {
		t.Fatal(err)
	}
	if err := s.HoldBudget(ctx, request, Hold{USD: 5, Tokens: 1000}); err != nil {
		t.Fatal(err)
	}
	if err := s.CountCall(ctx, request, "m", Tokens{Input: 10, Output: 20}, true); err != nil {
		t.Fatal(err)
	}
	// Its sandbox was lost and its end runs while nothing has taken the conversation yet.
	if owned, err := s.EndHosted(ctx, "c1", "session-old", "conversation:c1"); err != nil || !owned {
		t.Fatalf("the old session's end: owned %v, error %v", owned, err)
	}
	if usage, err := s.GateUsage(ctx, request); err != nil || len(usage) != 0 {
		t.Fatalf("what the gate counted after the end: %+v, %v; want nothing", usage, err)
	}
	if b, err := s.Budget(ctx, request); err != nil || b != nil {
		t.Fatalf("the hold on its spend after the end: %+v, %v; want none", b, err)
	}
	// The session that takes it next counts from nothing, and its turn is priced from there.
	if err := s.HostConversation(ctx, Hosted{ID: "c1", Session: "session-new", Person: "ada@example.com"}); err != nil {
		t.Fatal(err)
	}
	if err := s.HoldBudget(ctx, request, Hold{USD: 5, Tokens: 1000}); err != nil {
		t.Fatal(err)
	}
	if base, err := s.MarkTurn(ctx, "c1", request); err != nil || len(base) != 0 {
		t.Fatalf("the new turn's base: %+v, %v; want nothing", base, err)
	}
}
