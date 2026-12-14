package desk

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/orchard-suite/platformkit/v3/orrery"

	"github.com/orchard-suite/graft/internal/runtime"
	"github.com/orchard-suite/graft/internal/store"
)

// rejoining is a sandbox service whose sandboxes run on without Graft and
// are found again by what they hold. A box it hands out never closes
// unless Graft closes it.
type rejoining struct {
	Sandboxes
	mu       sync.Mutex
	opened   int
	rejoined []string
	closed   int
	// gone makes every sandbox left going gone when Graft looks again.
	gone bool
}

func (s *rejoining) Open(ctx context.Context, f BoxFor) (*Box, error) {
	s.mu.Lock()
	s.opened++
	s.mu.Unlock()
	return s.box(ctx, f, map[string]string{"run": "sbx-" + f.Key, "token": "t"})
}

func (s *rejoining) Rejoin(ctx context.Context, f BoxFor, held map[string]string) (*Box, error) {
	s.mu.Lock()
	s.rejoined = append(s.rejoined, held["run"])
	gone := s.gone
	s.mu.Unlock()
	if gone {
		return nil, errors.New("the sandbox's run is over, not running")
	}
	return s.box(ctx, f, held)
}

func (s *rejoining) box(ctx context.Context, f BoxFor, held map[string]string) (*Box, error) {
	box, err := s.Sandboxes.Open(ctx, f)
	if err != nil {
		return nil, err
	}
	shut := box.Close
	box.Held, box.Timed, box.Run = held, true, held["run"]
	box.Close = func(ctx context.Context) {
		s.mu.Lock()
		s.closed++
		s.mu.Unlock()
		shut(ctx)
	}
	return box, nil
}

// A builder round goes on while Graft stops and starts again: the next
// Graft finds its sandbox, reads it on from where the last one stopped,
// and the build ends done with each line of the run kept once (GRF-1005).
func TestABuildKeepsRunningWhileGraftStopsAndStartsAgain(t *testing.T) {
	stopMidBuild(t, false)
}

// A round whose sandbox is gone when the next Graft looks starts again,
// in a new sandbox, from the work kept.
func TestARoundWhoseSandboxIsGoneStartsAgainFromTheWorkKept(t *testing.T) {
	stopMidBuild(t, true)
}

func stopMidBuild(t *testing.T, gone bool) {
	fx := newFixtureOf(t, testProgram)
	boxes := &rejoining{Sandboxes: fx.d.boxes}
	fx.d.boxes = boxes
	fx.findings(feature(), featurePlan("a.txt"))
	r := fx.work(fx.submit("user", "please add a second line to the orders file"))
	fx.hub.decide(r.Run, orrery.RunQueued, "lead@example.com", "")
	fx.d.SweepItems(context.Background())
	if err := fx.d.Poll(context.Background(), r); err != nil {
		t.Fatal(err)
	}

	graft, stop := context.WithCancel(context.Background())
	fx.rt.print = func(s runtime.Session) string {
		if !strings.HasSuffix(s.Key, "-build") {
			return ""
		}
		if s.Attach {
			return "the rest of the round\n"
		}
		return "the first half of the round\n"
	}
	builds := 0
	fx.rt.build = func(dir, _ string) error {
		builds++
		if builds == 1 {
			// Graft stops while the builder works; the run goes on.
			stop()
			return context.Canceled
		}
		return fx.commitTwo(dir)
	}
	closedBefore, openedBefore := boxes.closed, boxes.opened
	fx.d.Run(graft, r.ID)
	r = fx.reread(r)
	if r.LetGo == nil || r.LetGo.Read != int64(len("the first half of the round\n")) || r.LetGo.Box["run"] == "" || boxes.closed != closedBefore {
		t.Fatalf("the run left going: %+v, sandboxes closed %d", r.LetGo, boxes.closed)
	}
	kept, err := fx.st.KeptSandboxes(context.Background())
	if err != nil || !kept[r.LetGo.Box["run"]] {
		t.Fatalf("the stray sweep may take the sandbox of the run left going: %v %v", kept, err)
	}
	if runs, _ := fx.st.AgentRuns(context.Background(), r.ID); runs[len(runs)-1].Stage == store.SpendBuild {
		t.Fatalf("a round still running was kept as ended: %+v", runs[len(runs)-1])
	}

	// The next Graft, on the same store.
	boxes.gone = gone
	fx.d = New(fx.d.cfg, Deps{Store: fx.st, Forge: fx.forge, Vantage: fx.vantage, Sandboxes: boxes, Hub: fx.hub, Incidents: fx.inc,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	r = fx.work(r)
	if r.State != store.StateReleased || r.LetGo != nil {
		t.Fatalf("state %s, left going %+v", r.State, r.LetGo)
	}
	log, _ := fx.d.Log(context.Background(), r.ID)
	if gone {
		// A new sandbox, a new round, and nothing read on.
		if boxes.opened != openedBefore+2 || len(fx.rt.attaches) != 0 || r.Rounds != 2 || strings.Count(log, "the first half of the round") != 2 {
			t.Fatalf("opened %d, attached %v, rounds %d\n%s", boxes.opened, fx.rt.attaches, r.Rounds, log)
		}
		return
	}
	// The one sandbox the build opened, found again.
	if boxes.opened != openedBefore+1 || len(boxes.rejoined) != 1 || len(fx.rt.attaches) != 1 || fx.rt.attaches[0] != int64(len("the first half of the round\n")) {
		t.Fatalf("opened %d, rejoined %v, attached from %v", boxes.opened, boxes.rejoined, fx.rt.attaches)
	}
	if r.Rounds != 1 {
		t.Fatalf("rounds %d", r.Rounds)
	}
	if strings.Count(log, "the first half of the round") != 1 || strings.Count(log, "the rest of the round") != 1 || !strings.Contains(log, "its run goes on in its sandbox") {
		t.Fatalf("the request's log:\n%s", log)
	}
}
