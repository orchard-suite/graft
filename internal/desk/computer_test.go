package desk

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/orchard-suite/graft/internal/runtime/claude"
	"github.com/orchard-suite/graft/internal/workspace"
)

// scratchBoxes starts each box as a real workspace over the desk's work
// folder, and keeps what each was asked for and how many were shut.
type scratchBoxes struct {
	url    string
	mu     sync.Mutex
	asked  []BoxFor
	closed int
}

func (s *scratchBoxes) Open(_ context.Context, f BoxFor) (*Box, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, f)
	return &Box{WS: workspace.NewClient(s.url), Address: "10.0.0.9", Run: "run-" + string(rune('0'+len(s.asked))), Close: func(context.Context) {
		s.mu.Lock()
		s.closed++
		s.mu.Unlock()
	}}, nil
}

func (s *scratchBoxes) counts() (int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.asked), s.closed
}

func computerFixture(t *testing.T) (*fixture, *fakeSeats, *scratchBoxes) {
	t.Helper()
	fx, seats := seatFixture(t)
	srv := httptest.NewServer((&workspace.Server{Root: fx.d.cfg.WorkDir}).Handler())
	t.Cleanup(srv.Close)
	boxes := &scratchBoxes{url: srv.URL}
	fx.d.boxes, fx.d.cfg.SandboxScratchTemplate = boxes, "graft-scratch"
	return fx, seats, boxes
}

func runSeat(t *testing.T, fx *fixture) {
	t.Helper()
	l := claude.Launch{Home: SeatHome("seat-turn-1"), Cwd: SeatHome("seat-turn-1")}
	if code, err := fx.d.RunSeat(context.Background(), "seat-turn-1", l, strings.NewReader(""), &strings.Builder{}); err != nil || code != 0 {
		t.Fatalf("turn: %d %v", code, err)
	}
}

func TestASeatThatNeverCallsItsComputerStartsNoSandbox(t *testing.T) {
	fx, seats, boxes := computerFixture(t)
	runSeat(t, fx)
	if got := seats.launched[0].Computer; got != "http://graft-handle:8082/computer" {
		t.Fatalf("the seat's computer is at the gate: %q", got)
	}
	if asked, _ := boxes.counts(); asked != 0 {
		t.Fatalf("a seat that called nothing started %d sandboxes", asked)
	}
}

func TestAnEstateWithNoScratchTemplateGivesSeatsNoComputer(t *testing.T) {
	fx, seats, _ := computerFixture(t)
	fx.d.cfg.SandboxScratchTemplate = ""
	runSeat(t, fx)
	if got := seats.launched[0].Computer; got != "" {
		t.Fatalf("no computer, yet %q", got)
	}
}

func TestTheFirstComputerCallStartsAScratchSandboxThatLaterCallsReuseAndTheSeatsEndEnds(t *testing.T) {
	fx, seats, boxes := computerFixture(t)
	var said []ComputerResult
	var secret string
	seats.during = func(ctx context.Context, l claude.Launch) {
		secret = l.Token
		for _, c := range []struct {
			tool string
			args map[string]any
		}{
			{"write_file", map[string]any{"path": "notes/a.txt", "content": "hello\n"}},
			{"run", map[string]any{"command": "tr a-z A-Z < notes/a.txt"}},
			{"read_file", map[string]any{"path": "notes/a.txt"}},
			{"list_files", map[string]any{"path": "notes"}},
			{"run", map[string]any{"command": "echo no >&2; exit 3"}},
			{"write_file", map[string]any{"path": "/etc/graft-test", "content": "x"}},
		} {
			res, err := fx.d.CallComputer(ctx, l.Token, c.tool, c.args)
			if err != nil {
				t.Errorf("%s: %v", c.tool, err)
			}
			said = append(said, res)
		}
	}
	runSeat(t, fx)
	if len(said) != 6 || said[1].Text != "HELLO\n\n[exit 0]" || said[2].Text != "hello\n" || !strings.Contains(said[3].Text, "a.txt") || !said[4].Error || !strings.HasSuffix(said[4].Text, "[exit 3]") {
		t.Fatalf("what the calls answered: %+v", said)
	}
	// A refusal says why in the log; a command that failed keeps what it printed out of it.
	if !said[5].Error || !strings.Contains(said[5].Reason, "outside") || said[4].Reason != "" {
		t.Fatalf("the reasons: %q and %q", said[5].Reason, said[4].Reason)
	}
	asked, closed := boxes.counts()
	if asked != 1 || closed != 1 {
		t.Fatalf("one sandbox for every call, shut with the seat: asked %d, shut %d", asked, closed)
	}
	f := boxes.asked[0]
	if !f.Scratch || f.For != "user@example.com" || f.Request != "seat:seat-turn-1" {
		t.Fatalf("the box asked for: %+v", f)
	}
	// Once the seat's process ends, its secret reaches no computer.
	if _, err := fx.d.CallComputer(context.Background(), secret, "run", map[string]any{"command": "true"}); !errors.Is(err, ErrNoHandle) {
		t.Fatalf("a call after the seat ended: %v", err)
	}
}

func TestAScratchSandboxHoldsNothingOfTheSeat(t *testing.T) {
	fx, seats, boxes := computerFixture(t)
	seats.during = func(ctx context.Context, l claude.Launch) {
		if _, err := fx.d.CallComputer(ctx, l.Token, "run", map[string]any{"command": "true"}); err != nil {
			t.Error(err)
		}
		// The gate knows no session at the sandbox's address: whatever
		// runs there presents nothing the gate takes.
		if owner, err := fx.d.SessionAt(ctx, "10.0.0.9"); !errors.Is(err, ErrNoHandle) {
			t.Errorf("the sandbox's address is bound to %q", owner)
		}
	}
	runSeat(t, fx)
	f := boxes.asked[0]
	if f.Secret != "" || f.Entity != "" || f.Template != "" || f.Image != "" || len(f.Reach) > 0 {
		t.Fatalf("a scratch box is handed no secret, entry, image, or reach: %+v", f)
	}
}

func TestAComputerNoCallUsedEndsAndTheNextCallStartsAnother(t *testing.T) {
	fx, seats, boxes := computerFixture(t)
	fx.d.cfg.SandboxIdle = 20 * time.Millisecond
	seats.during = func(ctx context.Context, l claude.Launch) {
		call := func() {
			if _, err := fx.d.CallComputer(ctx, l.Token, "run", map[string]any{"command": "true"}); err != nil {
				t.Error(err)
			}
		}
		call()
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			if _, closed := boxes.counts(); closed == 1 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the idle sandbox was never shut")
			}
		}
		call()
	}
	runSeat(t, fx)
	if asked, closed := boxes.counts(); asked != 2 || closed != 2 {
		t.Fatalf("asked %d, shut %d", asked, closed)
	}
}

func TestOnlyASeatsSecretReachesAComputer(t *testing.T) {
	fx, _, _ := computerFixture(t)
	ctx := context.Background()
	secret, err := fx.d.openSession(ctx, "r-1")
	if err != nil {
		t.Fatal(err)
	}
	var no ErrNoComputer
	if _, err := fx.d.CallComputer(ctx, secret, "run", map[string]any{"command": "true"}); !errors.As(err, &no) {
		t.Fatalf("a request's secret: %v", err)
	}
	if _, err := fx.d.CallComputer(ctx, "made-up", "run", nil); !errors.Is(err, ErrNoHandle) {
		t.Fatalf("no secret: %v", err)
	}
}

func TestTheSharedEngineStartsNoComputer(t *testing.T) {
	if _, err := (&Shared{}).Open(context.Background(), BoxFor{Scratch: true}); !errors.Is(err, ErrNoScratch) {
		t.Fatalf("open: %v", err)
	}
}
