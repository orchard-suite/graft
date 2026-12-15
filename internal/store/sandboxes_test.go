package store_test

import (
	"context"
	"testing"
	"time"

	. "github.com/orchard-suite/graft/internal/store"
)

func TestASandboxRecordIsKeptUntilTheCatalogHasItsEnd(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	rec := SandboxRecord{Sandbox: "graft-1", Action: "graft_acme_sandbox", Entity: "repository:acme-api", Person: "lead@example.com", Request: "r1", Stage: "build", Asked: at, Ready: at.Add(time.Minute)}
	if err := s.AddSandboxRecord(ctx, rec); err != nil {
		t.Fatal(err)
	}
	// A reading raises its peaks, and a lower one leaves them.
	if err := s.RaiseSandboxPeaks(ctx, "graft-1", 512, 250); err != nil {
		t.Fatal(err)
	}
	if err := s.RaiseSandboxPeaks(ctx, "graft-1", 256, 900); err != nil {
		t.Fatal(err)
	}
	running, err := s.OpenSandboxRecords(ctx)
	if err != nil || len(running) != 1 || running[0].PeakMemoryBytes != 512 || running[0].PeakCPUMillicores != 900 || !running[0].Ready.Equal(at.Add(time.Minute)) || !running[0].Ended.IsZero() {
		t.Fatalf("open %+v: %v", running, err)
	}
	// It runs: it is unsent, and does not yet wait to be sent.
	if n, err := s.CountUnsentSandboxRecords(ctx); err != nil || n != 0 {
		t.Fatalf("waiting %d: %v", n, err)
	}
	if err := s.SetSandboxRecordSent(ctx, running[0].ID, "run7", ToldRunning); err != nil {
		t.Fatal(err)
	}
	if ended, err := s.EndSandboxRecord(ctx, "graft-1", at.Add(time.Hour), false, "the session ended"); err != nil || !ended {
		t.Fatalf("ended %v: %v", ended, err)
	}
	// Ending it again ends nothing, and a reading after its end is not its.
	if ended, err := s.EndSandboxRecord(ctx, "graft-1", at.Add(2*time.Hour), true, "again"); err != nil || ended {
		t.Fatalf("ended twice %v: %v", ended, err)
	}
	if err := s.RaiseSandboxPeaks(ctx, "graft-1", 4096, 4000); err != nil {
		t.Fatal(err)
	}
	unsent, err := s.UnsentSandboxRecords(ctx, 10)
	if err != nil || len(unsent) != 1 {
		t.Fatalf("unsent %+v: %v", unsent, err)
	}
	got := unsent[0]
	if got.Run != "run7" || got.Told != ToldRunning || got.Summary != "the session ended" || got.Failed || !got.Ended.Equal(at.Add(time.Hour)) || got.PeakMemoryBytes != 512 || got.Person != "lead@example.com" {
		t.Fatalf("record %+v", got)
	}
	if n, _ := s.CountUnsentSandboxRecords(ctx); n != 1 {
		t.Fatalf("waiting %d", n)
	}
	if err := s.SetSandboxRecordSent(ctx, got.ID, "run7", ToldEnded); err != nil {
		t.Fatal(err)
	}
	if unsent, _ := s.UnsentSandboxRecords(ctx, 10); len(unsent) != 0 {
		t.Fatalf("unsent after its end was told: %+v", unsent)
	}
	if of, err := s.SandboxRecordsOf(ctx, "r1"); err != nil || len(of) != 1 || of[0].Run != "run7" {
		t.Fatalf("the request's records %+v: %v", of, err)
	}
}

func TestASandboxThatTakesAnEarlierOnesIdEndsItsRecord(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for i := range 2 {
		rec := SandboxRecord{Sandbox: "graft-r1-build", Action: "graft_acme_sandbox", Request: "r1", Stage: "build", Asked: at.Add(time.Duration(i) * time.Hour)}
		if err := s.AddSandboxRecord(ctx, rec); err != nil {
			t.Fatal(err)
		}
	}
	// One that never started has no id, and ends nothing.
	if err := s.AddSandboxRecord(ctx, SandboxRecord{Action: "graft_acme_sandbox", Request: "r1", Stage: "build", Asked: at, Ended: at, Failed: true, Summary: "no"}); err != nil {
		t.Fatal(err)
	}
	of, err := s.SandboxRecordsOf(ctx, "r1")
	if err != nil || len(of) != 3 || of[0].Ended.IsZero() || of[0].Summary != "another sandbox took its place" || !of[1].Ended.IsZero() || !of[2].Failed {
		t.Fatalf("records %+v: %v", of, err)
	}
	// A record goes a while after its sandbox ended; one that runs stays.
	if n, err := s.DropSandboxRecords(ctx, at.Add(30*time.Minute)); err != nil || n != 1 {
		t.Fatalf("dropped %d: %v", n, err)
	}
	if n, err := s.DropSandboxRecords(ctx, at.Add(24*time.Hour)); err != nil || n != 1 {
		t.Fatalf("dropped %d: %v", n, err)
	}
	if running, _ := s.OpenSandboxRecords(ctx); len(running) != 1 {
		t.Fatalf("open %+v", running)
	}
}
