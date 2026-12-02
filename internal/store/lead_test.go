package store_test

import (
	"context"
	"strings"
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

func TestAHoldOnOneCopyWaitsForTheOtherCopysHold(t *testing.T) {
	ctx := context.Background()
	a, b := copies(t)
	release, err := a.Hold(ctx, "request:r1")
	if err != nil {
		t.Fatal(err)
	}
	var got atomic.Bool
	go func() {
		release, err := b.Hold(ctx, "request:r1")
		if err == nil {
			got.Store(true)
			release()
		}
	}()
	other, err := b.Hold(ctx, "request:r2")
	if err != nil {
		t.Fatal(err)
	}
	other()
	time.Sleep(200 * time.Millisecond)
	if got.Load() {
		t.Fatal("both copies held the same request")
	}
	release()
	waitFor(t, got.Load)
}

func TestTextWithANulCharacterIsKeptWithoutIt(t *testing.T) {
	ctx := context.Background()
	s := storetest.Open(t)
	r := &Request{Person: "a@example.com", Repo: "acme/api", App: "graft", Doc: Doc{Text: "blank\x00 page", Title: `a \u0000 b`}}
	if err := s.Create(ctx, r); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, r.ID)
	if err != nil || got.Text != "blank page" || got.Title != `a \u0000 b` {
		t.Fatalf("%+v %v", got, err)
	}
	if n, err := s.AddEvidence(ctx, r.ID, "tool", "out", "bytes\x00here"); err != nil || n != 1 {
		t.Fatal(err)
	}
	if ev, _ := s.Evidence(ctx, r.ID); ev[0].Body != "byteshere" {
		t.Fatalf("%q", ev[0].Body)
	}
}

func TestALogIsReadOnAnyCopyAsItIsWritten(t *testing.T) {
	ctx := context.Background()
	a, b := copies(t)
	w := a.LogWriter(ctx, "r1")
	if _, err := w.Write([]byte("==== intake ====\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(strings.Repeat("x", 9<<10))); err != nil {
		t.Fatal(err)
	}
	if log, _ := b.Log(ctx, "r1"); len(log) < 9<<10 {
		t.Fatalf("a full buffer is written at once: %d", len(log))
	}
	if _, err := w.Write([]byte("tail, no newline")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if log, _ := b.Log(ctx, "r1"); log[len(log)-16:] != "tail, no newline" {
		t.Fatalf("closed: %q", log[len(log)-20:])
	}
}

func TestFilesAreKeptInTheDatabase(t *testing.T) {
	ctx := context.Background()
	a, b := copies(t)
	if err := a.PutFile(ctx, "r1", "f1", []byte("picture")); err != nil {
		t.Fatal(err)
	}
	if data, err := b.File(ctx, "r1", "f1"); err != nil || string(data) != "picture" {
		t.Fatalf("%q %v", data, err)
	}
	if err := b.RemoveFile(ctx, "r1", "f1"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.File(ctx, "r1", "f1"); err != ErrNoFile {
		t.Fatalf("want ErrNoFile, got %v", err)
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
