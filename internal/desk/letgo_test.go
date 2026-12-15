package desk

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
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
	stopMidBuild(t, false, false)
}

// A Graft that dies or hangs before it lets go still leaves the round to
// the next: the round was kept as going from its start, and the next
// Graft reads it on from the last mark.
func TestABuildOutlivesAGraftThatDiesBeforeItLetsGo(t *testing.T) {
	stopMidBuild(t, false, true)
}

// A round whose sandbox is gone when the next Graft looks starts again,
// in a new sandbox, from the work kept.
func TestARoundWhoseSandboxIsGoneStartsAgainFromTheWorkKept(t *testing.T) {
	stopMidBuild(t, true, false)
}

func stopMidBuild(t *testing.T, gone, dies bool) {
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
	var atStart *store.LetGo
	fx.rt.build = func(dir, _ string) error {
		builds++
		if builds == 1 {
			// What a Graft that dies now leaves on the request.
			got, err := fx.st.Get(context.Background(), r.ID)
			if err != nil {
				t.Fatal(err)
			}
			atStart = got.LetGo
			// Graft stops while the builder works; the run goes on.
			stop()
			return context.Canceled
		}
		return fx.commitTwo(dir)
	}
	closedBefore, openedBefore := boxes.closed, boxes.opened
	fx.d.Run(graft, r.ID)
	if atStart == nil || atStart.Box["run"] == "" {
		t.Fatalf("the round was not kept as going from its start: %+v", atStart)
	}
	r = fx.reread(r)
	if dies {
		// It never let go: the request holds only what the round's start kept.
		r.LetGo = atStart
		if err := fx.st.Save(context.Background(), r); err != nil {
			t.Fatal(err)
		}
	}
	// The mark moved as Graft read, so even the Graft that died is read
	// on from where it was.
	want := int64(len("the first half of the round\n"))
	if atStart.Read != want {
		t.Fatalf("the round's mark did not move as Graft read: %d", atStart.Read)
	}
	if r.LetGo == nil || r.LetGo.Read != want || r.LetGo.Box["run"] == "" || boxes.closed != closedBefore {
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
	if boxes.opened != openedBefore+1 || len(boxes.rejoined) != 1 || len(fx.rt.attaches) != 1 || fx.rt.attaches[0] != want {
		t.Fatalf("opened %d, rejoined %v, attached from %v", boxes.opened, boxes.rejoined, fx.rt.attaches)
	}
	if r.Rounds != 1 {
		t.Fatalf("rounds %d", r.Rounds)
	}
	if strings.Count(log, "the first half of the round") != 1 || strings.Count(log, "the rest of the round") != 1 || !strings.Contains(log, "its run goes on in its sandbox") {
		t.Fatalf("the request's log:\n%s", log)
	}
}

// The agent's commits outlive the runner's clone: a restart empties the
// runner's volume, and a landing from the clone made again still holds
// them. A clone that holds none lands nothing and says so, never reporting
// main's own head as the change.
func TestTheAgentsCommitsOutliveTheRunnersCloneAndAnEmptyLandingFails(t *testing.T) {
	fx := newFixtureOf(t, testProgram)
	ctx := context.Background()
	dir, _ := fx.seeded(ctx, "kept")
	r := &store.Request{ID: "kept", Repo: "acme/api", Reverting: true}
	if err := fx.commitTwo(dir); err != nil {
		t.Fatal(err)
	}
	head := strings.TrimSpace(run(t, dir, "git", "rev-parse", "HEAD"))
	if err := fx.d.takeCommits(ctx, r, io.Discard, head); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(fx.d.repoDir(r)); err != nil {
		t.Fatal(err)
	}
	if err := fx.d.ensureRepo(ctx, r, io.Discard); err != nil {
		t.Fatal(err)
	}
	if got, _ := fx.d.rev(ctx, r, io.Discard, "HEAD"); got != head {
		t.Fatalf("the runner's clone made again is at %s, not the agent's %s", got, head)
	}

	if err := fx.st.DropCommits(ctx, r.ID); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(fx.d.repoDir(r)); err != nil {
		t.Fatal(err)
	}
	if err := fx.d.land(ctx, r, io.Discard); err == nil || !strings.Contains(err.Error(), "nothing to land") || r.Commit != "" {
		t.Fatalf("a landing with no commits: %v, commit %q", err, r.Commit)
	}
}
