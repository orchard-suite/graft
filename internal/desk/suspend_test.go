package desk

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/orchard-suite/graft/internal/store"
)

// suspending is a sandbox service that suspends: a box it suspends keeps
// its files, and resumes as the same one unless it is told to fail.
type suspending struct {
	Sandboxes
	mu                       sync.Mutex
	opened, resumed, dropped []string
	suspended                []time.Time
	failResume               bool
}

func (s *suspending) Open(ctx context.Context, f BoxFor) (*Box, error) {
	s.mu.Lock()
	s.opened = append(s.opened, f.Key)
	s.mu.Unlock()
	box, err := s.Sandboxes.Open(ctx, f)
	if err != nil {
		return nil, err
	}
	box.Held = map[string]string{"sandbox": f.Key}
	return box, nil
}

func (s *suspending) Suspend(_ context.Context, held map[string]string, until time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.suspended = append(s.suspended, until)
	return nil
}

func (s *suspending) Resume(ctx context.Context, f BoxFor, held map[string]string) (*Box, error) {
	s.mu.Lock()
	fail := s.failResume
	s.resumed = append(s.resumed, held["sandbox"])
	s.mu.Unlock()
	if fail {
		return nil, errors.New("the snapshot is gone")
	}
	box, err := s.Sandboxes.Open(ctx, f)
	if err != nil {
		return nil, err
	}
	box.Held = held
	return box, nil
}

func (s *suspending) Drop(_ context.Context, held map[string]string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dropped = append(s.dropped, held["sandbox"])
	return nil
}

func suspendFixture(t *testing.T) (*fixture, *suspending) {
	t.Helper()
	fx, _ := workFixture(t, true)
	s := &suspending{Sandboxes: fx.d.boxes}
	fx.d.boxes = s
	return fx, s
}

func TestAWaitingRunSuspendsItsSandboxAndResumesTheSameOne(t *testing.T) {
	fx, s := suspendFixture(t)
	round := 0
	fx.rt.work = func(dir, prompt string) error {
		round++
		if round == 1 {
			write(t, dir, "notes.txt", "what I read so far")
		} else if _, err := os.Stat(filepath.Join(dir, "notes.txt")); err != nil {
			return errors.New("the resumed sandbox lost the run's own notes")
		}
		write(t, dir, "out/brief.md", "# Acme\n")
		writeEvidence(t, dir, workOut{Finished: true, Lines: []workLine{{Line: 1, Kind: "file", Ref: "brief.md"}, {Line: 2, Kind: "yes"}}})
		return nil
	}
	key, r := fx.hand("lead@example.com")
	r = fx.work(r)
	if r.Work.Suspended == nil || len(s.suspended) != 1 || !s.suspended[0].Equal(r.Work.Suspended.Until) {
		t.Fatalf("suspended %+v, calls %v", r.Work.Suspended, s.suspended)
	}
	if want := r.Work.Suspended.At.Add(72 * time.Hour); !r.Work.Suspended.Until.Equal(want) {
		t.Errorf("the snapshot ends %v, want the template's wait, %v", r.Work.Suspended.Until, want)
	}
	fx.vantage.Say(key, "lead@example.com", "Shorter, please.")
	fx.d.SweepItems(context.Background())
	r = fx.work(fx.reread(r))
	if len(s.opened) != 1 || len(s.resumed) != 1 || r.State != store.StateAwaitingAcceptance || round != 2 {
		t.Fatalf("opened %v resumed %v state %s round %d", s.opened, s.resumed, r.State, round)
	}
	fx.vantage.Say(key, "lead@example.com", AcceptCommand)
	fx.d.SweepItems(context.Background())
	if r = fx.reread(r); r.State != store.StateAccepted || r.Work.Suspended != nil || len(s.dropped) != 1 {
		t.Fatalf("accepted: state %s suspended %+v dropped %v", r.State, r.Work.Suspended, s.dropped)
	}
}

func TestASandboxThatDoesNotResumeStartsAgainFromTheWorkKept(t *testing.T) {
	fx, s := suspendFixture(t)
	round := 0
	fx.rt.work = func(dir, prompt string) error {
		round++
		if round == 2 {
			got, err := os.ReadFile(filepath.Join(dir, "out", "brief.md"))
			if err != nil || string(got) != "# Acme, round 1\n" {
				return errors.New("the new sandbox did not start from the brief kept")
			}
		}
		write(t, dir, "out/brief.md", "# Acme, round 1\n")
		writeEvidence(t, dir, workOut{Finished: true, Lines: []workLine{{Line: 1, Kind: "file", Ref: "brief.md"}, {Line: 2, Kind: "yes"}}})
		return nil
	}
	key, r := fx.hand("lead@example.com")
	r = fx.work(r)
	s.failResume = true
	fx.vantage.Say(key, "lead@example.com", "Again.")
	fx.d.SweepItems(context.Background())
	r = fx.work(fx.reread(r))
	if round != 2 || len(s.opened) != 2 || len(s.dropped) != 1 || r.State != store.StateAwaitingAcceptance {
		log, _ := fx.d.Log(context.Background(), r.ID)
		t.Fatalf("round %d opened %v dropped %v state %s\n%s", round, s.opened, s.dropped, r.State, log)
	}
}

func TestASnapshotPastItsEndIsDroppedAndTheRunWaitsForARetry(t *testing.T) {
	fx, s := suspendFixture(t)
	fx.rt.work = func(dir, prompt string) error {
		write(t, dir, "out/brief.md", "# Acme\n")
		writeEvidence(t, dir, workOut{Lines: []workLine{{Line: 1, Kind: "file", Ref: "brief.md"}}, Left: []string{"line 2"}})
		return nil
	}
	key, r := fx.hand("lead@example.com")
	r = fx.work(r)
	fx.d.now = func() time.Time { return time.Now().Add(73 * time.Hour) }
	if err := fx.d.Poll(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	r = fx.reread(r)
	if r.State != store.StateStalled || r.Work.Suspended != nil || len(s.dropped) != 1 || !strings.Contains(r.Stall.Cause, "snapshot ended") {
		t.Fatalf("state %s suspended %+v dropped %v stall %+v", r.State, r.Work.Suspended, s.dropped, r.Stall)
	}
	fx.d.now = time.Now
	fx.vantage.Say(key, "lead@example.com", RetryCommand)
	fx.d.SweepItems(context.Background())
	if r = fx.reread(r); r.State != store.StateWorking {
		t.Fatalf("retried: %s", r.State)
	}
	r = fx.work(r)
	if len(s.opened) != 2 || len(s.resumed) != 0 {
		t.Fatalf("opened %v resumed %v", s.opened, s.resumed)
	}
}
