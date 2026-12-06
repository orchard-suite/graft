package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	. "github.com/orchard-suite/graft/internal/store"
)

func TestALiveSessionIsKnownByItsSecretsHashUntilItEnds(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	now := time.Now()
	l := LiveSession{ID: "live-1", Person: "User@Example.com", AllRisks: true, Opened: now, Until: now.Add(time.Hour),
		Grants: []LiveGrant{{Template: "desk", Version: 2, Install: "ins_live", Workspace: "sales"}}}
	if err := s.OpenLive(ctx, l, "hash-1"); err != nil {
		t.Fatal(err)
	}
	got, err := s.LiveByHash(ctx, "hash-1")
	if err != nil || got.ID != "live-1" || got.Person != "user@example.com" || !got.AllRisks || got.Scheduled || !got.Holds("desk") || got.Holds("mail") ||
		got.Grants[0] != l.Grants[0] || got.Until.Sub(now) < 59*time.Minute {
		t.Fatalf("by hash: %+v %v", got, err)
	}
	if byID, err := s.Live(ctx, "live-1"); err != nil || byID.Person != got.Person {
		t.Fatalf("by id: %+v %v", byID, err)
	}
	// Opened again, the session takes the new secret alone.
	l.Scheduled = true
	if err := s.OpenLive(ctx, l, "hash-2"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LiveByHash(ctx, "hash-1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the secret before: %v", err)
	}
	if got, err := s.LiveByHash(ctx, "hash-2"); err != nil || !got.Scheduled {
		t.Fatalf("the new secret: %+v %v", got, err)
	}
	// A session past its end is not read, and ending any session clears it.
	old := LiveSession{ID: "live-old", Person: "user@example.com", Opened: now.Add(-2 * time.Hour), Until: now.Add(-time.Hour)}
	if err := s.OpenLive(ctx, old, "hash-old"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LiveByHash(ctx, "hash-old"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a session past its end: %v", err)
	}
	if was, err := s.EndLive(ctx, "live-old"); err != nil || was {
		t.Fatalf("ending a session past its end: %v %v", was, err)
	}
	if was, err := s.EndLive(ctx, "live-1"); err != nil || !was {
		t.Fatalf("end: %v %v", was, err)
	}
	if _, err := s.Live(ctx, "live-1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after the end: %v", err)
	}
	if was, err := s.EndLive(ctx, "live-1"); err != nil || was {
		t.Fatalf("ended twice: %v %v", was, err)
	}
}

func TestAnActThatWaitsIsHeldOnceForItsShapeAndGoesThroughOnceWhenAllowed(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	act := LiveAct{Person: "User@Example.com", Template: "desk", Tool: "send", Shape: "shape-1"}
	if ok, err := s.TakeLiveAct(ctx, "user@example.com", "desk", "send", "shape-1"); err != nil || ok {
		t.Fatalf("an act nobody held: %v %v", ok, err)
	}
	held, err := s.HoldLiveAct(ctx, act)
	if err != nil || held.ID == "" || held.Allowed || held.Person != "user@example.com" {
		t.Fatalf("held: %+v %v", held, err)
	}
	if again, err := s.HoldLiveAct(ctx, act); err != nil || again.ID != held.ID {
		t.Fatalf("held twice: %+v %v", again, err)
	}
	other, err := s.HoldLiveAct(ctx, LiveAct{Person: "user@example.com", Template: "desk", Tool: "send", Shape: "shape-2"})
	if err != nil || other.ID == held.ID {
		t.Fatalf("another shape: %+v %v", other, err)
	}
	if ok, _ := s.TakeLiveAct(ctx, "user@example.com", "desk", "send", "shape-1"); ok {
		t.Fatal("an act nobody allowed went through")
	}
	if err := s.AllowLiveAct(ctx, held.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := s.GetLiveAct(ctx, held.ID); err != nil || !got.Allowed || got.Tool != "send" {
		t.Fatalf("allowed: %+v %v", got, err)
	}
	// The yes is for that person's act of that shape, once.
	if ok, _ := s.TakeLiveAct(ctx, "other@example.com", "desk", "send", "shape-1"); ok {
		t.Fatal("another person's call took the yes")
	}
	if ok, _ := s.TakeLiveAct(ctx, "user@example.com", "desk", "send", "shape-2"); ok {
		t.Fatal("another shape took the yes")
	}
	if ok, err := s.TakeLiveAct(ctx, "User@Example.com", "desk", "send", "shape-1"); err != nil || !ok {
		t.Fatalf("the allowed act: %v %v", ok, err)
	}
	if ok, _ := s.TakeLiveAct(ctx, "user@example.com", "desk", "send", "shape-1"); ok {
		t.Fatal("the yes was remembered")
	}
	if _, err := s.GetLiveAct(ctx, held.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a used act is still kept: %v", err)
	}
	if err := s.DropLiveAct(ctx, other.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetLiveAct(ctx, other.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a cancelled act is still kept: %v", err)
	}
}
