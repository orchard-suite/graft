package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/orchard-suite/graft/internal/seal"
	. "github.com/orchard-suite/graft/internal/store"
)

func TestAFiredRunIsKeptOnceAndReadyIsReadWithoutItsDocument(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	job := func(run string) *Request {
		return &Request{Person: "user@example.com", App: "vantage", Doc: Doc{Job: &Job{Install: "ins_1", Workspace: "sales", Mode: "personal", Run: run}}}
	}
	first := job("run-1")
	if err := s.CreateJob(ctx, first); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateJob(ctx, job("run-1")); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("the same run kept twice: %v", err)
	}
	// It is kept working from its first write: a worker that reads it
	// then never takes it for a person's message to screen.
	if got, err := s.ByJobRun(ctx, "run-1"); err != nil || got.ID != first.ID || got.Job.Install != "ins_1" || got.State != StateWorking || first.State != StateWorking {
		t.Fatalf("by run: %+v %v", got, err)
	}
	held := job("run-2")
	if err := s.CreateJob(ctx, held); err != nil {
		t.Fatal(err)
	}
	held.State, held.NotBefore = StateWorking, time.Now().Add(time.Hour)
	if err := s.Save(ctx, held); err != nil {
		t.Fatal(err)
	}
	plain := &Request{Person: "a@example.com", Repo: "acme/api", App: "web"}
	_ = s.Create(ctx, plain)
	ready, err := s.ReadyNow(ctx, time.Now())
	if err != nil || len(ready) != 2 || ready[0] != (Ready{ID: first.ID, Job: true}) || ready[1] != (Ready{ID: plain.ID}) {
		t.Fatalf("ready: %+v %v", ready, err)
	}
	changes, _ := s.List(ctx, Filter{Changes: true})
	if len(changes) != 1 || changes[0].ID != plain.ID {
		t.Fatalf("requests of a repository: %d", len(changes))
	}
}

func TestAPersonHasOneGrantAndAConsentKeepsWhereToSendThemBack(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	if err := s.PutGrant(ctx, "User@example.com", seal.Sealed{Data: "one"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutGrant(ctx, "user@example.com", seal.Sealed{Data: "two"}); err != nil {
		t.Fatal(err)
	}
	if g, err := s.Grant(ctx, "user@example.com"); err != nil || g == nil || g.Data != "two" {
		t.Fatalf("grant %+v %v", g, err)
	}
	if err := s.AskConsent(ctx, "st", Consent{Person: "user@example.com", Template: "goals", Back: "https://vantage.example.com/w/sales"}); err != nil {
		t.Fatal(err)
	}
	if c, err := s.TakeConsent(ctx, "st", time.Minute); err != nil || c.Back != "https://vantage.example.com/w/sales" || c.Template != "goals" {
		t.Fatalf("consent %+v %v", c, err)
	}
	if _, err := s.TakeConsent(ctx, "st", time.Minute); !errors.Is(err, ErrNotFound) {
		t.Fatal("a consent was answered twice")
	}
}
