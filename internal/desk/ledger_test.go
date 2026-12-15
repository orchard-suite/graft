package desk

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/orchard-suite/graft/internal/hub"
)

// ownBoxes is a sandbox service that makes each sandbox itself, reads what
// each uses, and lists those that stand.
type ownBoxes struct {
	mu       sync.Mutex
	n        int
	fail     error
	lost     bool
	standing map[string]bool
	usage    map[string]Usage
	ended    map[string]string
}

func newOwnBoxes() *ownBoxes {
	return &ownBoxes{standing: map[string]bool{}, usage: map[string]Usage{}, ended: map[string]string{}}
}

func (b *ownBoxes) Open(_ context.Context, f BoxFor) (*Box, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.fail != nil {
		return nil, b.fail
	}
	b.n++
	id := fmt.Sprintf("sbx-%d", b.n)
	b.standing[id] = true
	return &Box{WS: noWorkspace{}, RT: noRuntime{}, Timed: true, Run: id, Held: map[string]string{"run": id},
		Lost: func() bool { b.mu.Lock(); defer b.mu.Unlock(); return b.lost },
		Close: func(context.Context) {
			b.mu.Lock()
			defer b.mu.Unlock()
			delete(b.standing, id)
		}}, nil
}

func (b *ownBoxes) Usage(context.Context) (map[string]Usage, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := map[string]Usage{}
	for id, u := range b.usage {
		out[id] = u
	}
	return out, nil
}

func (b *ownBoxes) Standing(context.Context) ([]Standing, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []Standing
	for id := range b.standing {
		out = append(out, Standing{ID: id, Asked: time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)})
	}
	return out, nil
}

func (b *ownBoxes) EndStray(_ context.Context, id, why string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.standing, id)
	b.ended[id] = why
	return nil
}

// ledgerFixture is a desk whose sandboxes are its own, at a time the test
// moves.
func ledgerFixture(t *testing.T) (*fixture, *ownBoxes, *clock) {
	t.Helper()
	fx := newFixture(t)
	boxes := newOwnBoxes()
	fx.d.boxes = boxes
	c := &clock{at: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	fx.d.now = c.now
	return fx, boxes, c
}

var build = BoxFor{Request: "r1", Stage: "build", For: "lead@example.com", Entity: "repository:acme-api"}

func TestASandboxStartsAndEndsWithTheCatalogUnreachableAndItsRecordArrivesAfter(t *testing.T) {
	fx, _, c := ledgerFixture(t)
	ctx := context.Background()
	fx.hub.sandboxErr = errors.New("dial tcp: connection refused")
	box, err := fx.d.newBox(ctx, build)
	if err != nil {
		t.Fatalf("the sandbox did not start with the catalog unreachable: %v", err)
	}
	c.wait(20 * time.Minute)
	box.Close(ctx)
	// Nothing in the start or the end called the catalog.
	if fx.hub.sandboxCalls != 0 {
		t.Fatalf("starting and ending a sandbox called the catalog %d times", fx.hub.sandboxCalls)
	}
	// The record waits while the catalog does not answer.
	fx.d.KeepRecords(ctx)
	if n, err := fx.st.CountUnsentSandboxRecords(ctx); err != nil || n != 1 || len(fx.hub.sandboxAsks) != 0 {
		t.Fatalf("waiting %d, asked %v: %v", n, fx.hub.sandboxAsks, err)
	}
	// It arrives once the catalog answers: one run, asked for the person on
	// the entry, ended as it ended, with its real times.
	fx.hub.sandboxErr = nil
	fx.d.KeepRecords(ctx)
	fx.d.KeepRecords(ctx)
	if len(fx.hub.sandboxAsks) != 1 {
		t.Fatalf("asked %+v", fx.hub.sandboxAsks)
	}
	ask := fx.hub.sandboxAsks[0]
	if ask.Action != fx.d.prog.SandboxAction() || ask.Entity != "repository:acme-api" || ask.Person != "lead@example.com" || ask.Inputs["request"] != "r1" || ask.Inputs["stage"] != "build" {
		t.Fatalf("asked %+v", ask)
	}
	reports := fx.hub.reported[ask.Run]
	if len(reports) != 1 || reports[0].State != "succeeded" || reports[0].Summary != "the session ended" {
		t.Fatalf("reports %+v", reports)
	}
	out := reports[0].Outputs
	if out["sandbox"] != box.Run || out["asked_at"] != "2026-01-02T03:04:05Z" || out["ended_at"] != "2026-01-02T03:24:05Z" || out["ran_seconds"] != int64(1200) {
		t.Fatalf("outputs %v", out)
	}
	if n, _ := fx.st.CountUnsentSandboxRecords(ctx); n != 0 {
		t.Fatalf("%d records still wait", n)
	}
}

func TestTheCatalogShowsASandboxWhileItRunsWithThePeaksGraftRead(t *testing.T) {
	fx, boxes, c := ledgerFixture(t)
	ctx := context.Background()
	box, err := fx.d.newBox(ctx, build)
	if err != nil {
		t.Fatal(err)
	}
	boxes.usage[box.Run] = Usage{MemoryBytes: 768 << 20, CPUMillicores: 1750}
	fx.d.KeepRecords(ctx)
	// A later reading that is lower leaves the peak.
	boxes.usage[box.Run] = Usage{MemoryBytes: 256 << 20, CPUMillicores: 100}
	fx.d.KeepRecords(ctx)
	run := fx.hub.sandboxAsks[0].Run
	if reports := fx.hub.reported[run]; len(fx.hub.sandboxAsks) != 1 || len(reports) != 1 || reports[0].State != "running" || reports[0].Outputs["ready_at"] != "2026-01-02T03:04:05Z" {
		t.Fatalf("while it runs: asks %+v, reports %+v", fx.hub.sandboxAsks, fx.hub.reported[run])
	}
	c.wait(time.Minute)
	boxes.lost = true
	box.Close(ctx)
	box.Close(ctx)
	fx.d.KeepRecords(ctx)
	reports := fx.hub.reported[run]
	last := reports[len(reports)-1]
	if len(reports) != 2 || last.State != "failed" || last.Summary != "the sandbox stopped answering" || last.Outputs["peak_memory_bytes"] != int64(768<<20) || last.Outputs["peak_cpu_millicores"] != int64(1750) {
		t.Fatalf("reports %+v", reports)
	}
	// The request's own run entry reads the same record.
	if memory, cpu, of := fx.d.recordsOf(ctx, "r1"); memory != 768<<20 || cpu != 1750 || of != run {
		t.Fatalf("peaks %d %d of run %q", memory, cpu, of)
	}
}

func TestASandboxThatNeverStartedIsARecordThatFailed(t *testing.T) {
	fx, boxes, _ := ledgerFixture(t)
	ctx := context.Background()
	boxes.fail = errors.New("sandbox graft-1: the sandbox was not ready within 5m0s: Pod is pending")
	if _, err := fx.d.newBox(ctx, build); err == nil {
		t.Fatal("the sandbox opened")
	}
	// A sandbox this Graft starts none of was never asked for.
	boxes.fail = ErrNoWarm
	if _, err := fx.d.newBox(ctx, BoxFor{Request: "warm-1", Stage: "warm", Entity: "repository:acme-api", Warm: true}); !errors.Is(err, ErrNoWarm) {
		t.Fatalf("got %v", err)
	}
	fx.d.KeepRecords(ctx)
	if len(fx.hub.sandboxAsks) != 1 {
		t.Fatalf("asked %+v", fx.hub.sandboxAsks)
	}
	reports := fx.hub.reported[fx.hub.sandboxAsks[0].Run]
	if len(reports) != 1 || reports[0].State != "failed" || reports[0].Summary != "sandbox graft-1: the sandbox was not ready within 5m0s: Pod is pending" || reports[0].Outputs["sandbox"] != nil {
		t.Fatalf("reports %+v", reports)
	}
}

func TestEachKindOfSandboxIsARunOfItsOwnActionAndOneOnNoEntryIsNone(t *testing.T) {
	fx, _, _ := ledgerFixture(t)
	ctx := context.Background()
	for _, f := range []BoxFor{
		build,
		{Request: "warm-1", Stage: "warm", Entity: "repository:acme-api", Warm: true},
		{Request: "r2", Stage: "work", Entity: "agent_template:brief-writer", Template: "brief-writer"},
		{Request: "seat:seat-1", Stage: "scratch", For: "user@example.com", Scratch: true},
		// A repository with no catalog entry: nothing to be a run on.
		{Request: "r3", Stage: "build"},
	} {
		box, err := fx.d.newBox(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		box.Close(ctx)
	}
	fx.d.KeepRecords(ctx)
	p := fx.d.prog
	want := []string{p.SandboxAction() + " repository:acme-api", p.WarmSandboxAction() + " repository:acme-api", p.AgentSandboxAction() + " agent_template:brief-writer", p.ScratchSandboxAction() + " "}
	if len(fx.hub.sandboxAsks) != len(want) {
		t.Fatalf("asked %+v", fx.hub.sandboxAsks)
	}
	for i, ask := range fx.hub.sandboxAsks {
		if got := ask.Action + " " + ask.Entity; got != want[i] {
			t.Errorf("record %d is %q, want %q", i, got, want[i])
		}
	}
}

func TestAnActionGraftMayNotAskHoldsItsRecordsAndIsAskedAgainLater(t *testing.T) {
	fx, _, c := ledgerFixture(t)
	ctx := context.Background()
	fx.hub.sandboxErr = fmt.Errorf("%w: %s", hub.ErrMayNotAsk, fx.d.prog.SandboxAction())
	for range 2 {
		box, err := fx.d.newBox(ctx, build)
		if err != nil {
			t.Fatal(err)
		}
		box.Close(ctx)
	}
	fx.d.KeepRecords(ctx)
	fx.d.KeepRecords(ctx)
	// One ask found the access missing; nothing asks again at once.
	went, err := fx.st.Mark(ctx, recordMark(fx.d.prog.SandboxAction()))
	if err != nil || went != recordRefused || fx.hub.sandboxCalls != 1 {
		t.Fatalf("mark %d after %d calls: %v", went, fx.hub.sandboxCalls, err)
	}
	// An admin gives the access: the records it held arrive.
	fx.hub.sandboxErr = nil
	c.wait(askAgainAfter)
	fx.d.KeepRecords(ctx)
	went, _ = fx.st.Mark(ctx, recordMark(fx.d.prog.SandboxAction()))
	if n, _ := fx.st.CountUnsentSandboxRecords(ctx); went != recordTaken || n != 0 || len(fx.hub.sandboxAsks) != 2 {
		t.Fatalf("mark %d, %d wait, asked %+v", went, n, fx.hub.sandboxAsks)
	}
}

func TestARunTheCatalogClosedUnheardTakesNoMoreAndItsRecordStopsWaiting(t *testing.T) {
	fx, _, _ := ledgerFixture(t)
	ctx := context.Background()
	box, err := fx.d.newBox(ctx, build)
	if err != nil {
		t.Fatal(err)
	}
	fx.d.KeepRecords(ctx)
	fx.hub.closed = map[string]bool{fx.hub.sandboxAsks[0].Run: true}
	box.Close(ctx)
	fx.d.KeepRecords(ctx)
	if n, _ := fx.st.CountUnsentSandboxRecords(ctx); n != 0 {
		t.Fatalf("%d records wait on a run the catalog closed", n)
	}
}

func TestARecordWhoseSandboxIsGoneOrEndedAsAStrayEndsWithWhy(t *testing.T) {
	fx, boxes, c := ledgerFixture(t)
	ctx := context.Background()
	gone, err := fx.d.newBox(ctx, build)
	if err != nil {
		t.Fatal(err)
	}
	stray, err := fx.d.newBox(ctx, BoxFor{Request: "r2", Stage: "build", For: "lead@example.com", Entity: "repository:acme-api"})
	if err != nil {
		t.Fatal(err)
	}
	// The Graft that held both stopped. The cluster ended one at the end
	// of its life; the other still stands, held by nothing.
	boxes.mu.Lock()
	delete(boxes.standing, gone.Run)
	boxes.mu.Unlock()
	c.wait(time.Hour)
	if ended := fx.d.EndStrays(ctx); ended != 1 || boxes.ended[stray.Run] == "" {
		t.Fatalf("ended %d: %v", ended, boxes.ended)
	}
	recs, err := fx.st.UnsentSandboxRecords(ctx, 10)
	if err != nil || len(recs) != 2 {
		t.Fatalf("records %+v: %v", recs, err)
	}
	why := map[string]string{}
	for _, rec := range recs {
		if rec.Ended.IsZero() || !rec.Failed {
			t.Fatalf("record %+v did not end", rec)
		}
		why[rec.Sandbox] = rec.Summary
	}
	if why[gone.Run] != goneWhy || why[stray.Run] != strayWhy {
		t.Fatalf("why %v", why)
	}
}

func TestARecordIsDroppedAMonthAfterItsSandboxEnded(t *testing.T) {
	fx, _, c := ledgerFixture(t)
	ctx := context.Background()
	old, err := fx.d.newBox(ctx, build)
	if err != nil {
		t.Fatal(err)
	}
	old.Close(ctx)
	c.wait(recordKept + time.Hour)
	if _, err := fx.d.newBox(ctx, BoxFor{Request: "r2", Stage: "build", Entity: "repository:acme-api"}); err != nil {
		t.Fatal(err)
	}
	fx.d.dropOldRecords(ctx)
	recs, err := fx.st.UnsentSandboxRecords(ctx, 10)
	if err != nil || len(recs) != 1 || recs[0].Request != "r2" {
		t.Fatalf("records %+v: %v", recs, err)
	}
}
