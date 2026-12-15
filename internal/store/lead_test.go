package store_test

import (
	"context"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	. "github.com/orchard-suite/graft/internal/store"
	"github.com/orchard-suite/graft/internal/store/storetest"
)

// Two copies of Graft on one database: both answer, one leads.
func copies(t *testing.T) (*Store, *Store) {
	t.Helper()
	url := storetest.URL(t)
	open := func() *Store {
		s, err := Open(context.Background(), Options{URL: url})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	}
	return open(), open()
}

func TestOnlyOneCopyLeadsAndAnotherTakesOverWhenItStops(t *testing.T) {
	a, b := copies(t)
	var leading atomic.Int32
	var most atomic.Int32
	work := func(name string, led *atomic.Bool) func(context.Context) {
		return func(ctx context.Context) {
			n := leading.Add(1)
			if n > most.Load() {
				most.Store(n)
			}
			led.Store(true)
			<-ctx.Done()
			leading.Add(-1)
		}
	}
	var aLed, bLed atomic.Bool
	actx, stopA := context.WithCancel(context.Background())
	aDone := make(chan struct{})
	go func() { a.Lead(actx, quiet, work("a", &aLed)); close(aDone) }()
	waitFor(t, aLed.Load)
	bctx, stopB := context.WithCancel(context.Background())
	defer stopB()
	bDone := make(chan struct{})
	go func() { b.Lead(bctx, quiet, work("b", &bLed)); close(bDone) }()
	time.Sleep(300 * time.Millisecond)
	if bLed.Load() {
		t.Fatal("two copies led at once")
	}
	stopA()
	<-aDone
	waitFor(t, bLed.Load)
	if most.Load() != 1 {
		t.Fatalf("%d copies led at once", most.Load())
	}
	stopB()
	<-bDone
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); !ok(); {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestTextWithANulCharacterIsKeptWithoutIt(t *testing.T) {
	ctx := context.Background()
	s := storetest.Open(t)
	rec := SandboxRecord{Sandbox: "sb-1", Action: "graft_acme_sandbox", Entity: "repository:acme-api", Person: "a@example.com", Request: "r1", Stage: "chat",
		Asked: time.Now().UTC(), Summary: "blank\x00 page"}
	if err := s.AddSandboxRecord(ctx, rec); err != nil {
		t.Fatal(err)
	}
	got, err := s.SandboxRecordsOf(ctx, "r1")
	if err != nil || len(got) != 1 || got[0].Summary != "blank page" {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestASessionIsKnownByItsSecretAndByTheAddressItIsBoundTo(t *testing.T) {
	ctx := context.Background()
	s := storetest.Open(t)
	if err := s.OpenSession(ctx, "h1", "r1", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.BindSession(ctx, "h1", "10.0.0.42"); err != nil {
		t.Fatal(err)
	}
	if owner, err := s.Session(ctx, "h1"); err != nil || owner != "r1" {
		t.Fatalf("by secret: %s %v", owner, err)
	}
	if owner, err := s.SessionAt(ctx, "10.0.0.42"); err != nil || owner != "r1" {
		t.Fatalf("by address: %s %v", owner, err)
	}
	if err := s.CloseSession(ctx, "h1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SessionAt(ctx, "10.0.0.42"); err != ErrNotFound {
		t.Fatalf("a closed session is still bound: %v", err)
	}
	if err := s.OpenSession(ctx, "h2", "r2", time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Session(ctx, "h2"); err != ErrNotFound {
		t.Fatalf("a session past its end: %v", err)
	}
}

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))
