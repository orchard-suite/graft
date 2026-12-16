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
