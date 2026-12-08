package desk

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/orchard-suite/graft/internal/store"
)

// standingBoxes is a sandbox service that lists what stands and ends a
// stray when asked.
type standingBoxes struct {
	Sandboxes
	mu       sync.Mutex
	standing []Standing
	ended    map[string]string
}

func (s *standingBoxes) Standing(context.Context) ([]Standing, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Standing
	for _, sb := range s.standing {
		if _, gone := s.ended[sb.ID]; !gone {
			out = append(out, sb)
		}
	}
	return out, nil
}

func (s *standingBoxes) EndStray(_ context.Context, id, why string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ended[id] = why
	return nil
}

func TestASandboxNothingHoldsEndsPastTheIdleLimitAndAHeldOneStays(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 8, 1, 23, 0, 0, time.UTC)
	fx.d.now = func() time.Time { return now }
	old := now.Add(-time.Hour)
	boxes := &standingBoxes{Sandboxes: fx.d.boxes, ended: map[string]string{}, standing: []Standing{
		{ID: "stray", Asked: old},
		{ID: "session", Asked: old},
		{ID: "test", Asked: old},
		{ID: "suspended", Asked: old},
		{ID: "starting", Asked: now.Add(-time.Minute)},
	}}
	fx.d.boxes = boxes

	// A request's session holds one; a template's tests hold another.
	fx.d.open["req"] = &Box{Run: "session", Close: func(context.Context) {}}
	fx.d.holdLoose("test")
	// A run that waits for its person keeps its sandbox suspended (GRF-1002).
	r := &store.Request{Person: "lead@example.com", Repo: "acme/api", Doc: store.Doc{Text: "Write a brief",
		Work: &store.Work{Suspended: &store.Suspended{Held: map[string]string{"run": "suspended"}, At: old, Until: now.Add(time.Hour)}}}}
	if err := fx.st.Create(ctx, r); err != nil {
		t.Fatal(err)
	}

	if n := fx.d.EndStrays(ctx); n != 1 {
		t.Fatalf("ended %d, want 1: %v", n, boxes.ended)
	}
	if why := boxes.ended["stray"]; why != strayWhy {
		t.Fatalf("the stray ended with %q, want %q", why, strayWhy)
	}

	// Once its session lets go, a held sandbox past the limit is a stray too.
	delete(fx.d.open, "req")
	fx.d.letGoLoose("test")
	if n := fx.d.EndStrays(ctx); n != 2 {
		t.Fatalf("ended %d after the sessions let go, want 2: %v", n, boxes.ended)
	}
	for _, kept := range []string{"suspended", "starting"} {
		if _, gone := boxes.ended[kept]; gone {
			t.Errorf("%s was ended, and something keeps it", kept)
		}
	}

	// One still starting ends once it stands past the limit with nothing
	// holding it.
	now = now.Add(15 * time.Minute)
	if n := fx.d.EndStrays(ctx); n != 1 || boxes.ended["starting"] == "" {
		t.Fatalf("ended %d, want the one that never got a session: %v", n, boxes.ended)
	}
}

func TestATemplatesTestSandboxIsHeldWhileItsTestsRun(t *testing.T) {
	fx, _ := workFixture(t, false)
	ctx := context.Background()
	boxes := &standingBoxes{Sandboxes: runNamed{fx.d.boxes}, ended: map[string]string{}}
	fx.d.boxes = boxes
	var heldDuring bool
	fx.rt.work = func(dir, prompt string) error {
		heldDuring = fx.d.held()["run-test"]
		write(t, dir, "out/answer.md", "hi")
		return nil
	}
	tmpl := fx.d.prog.Agents[0]
	if _, err := fx.d.testTemplate(ctx, tmpl); err != nil {
		t.Fatal(err)
	}
	if !heldDuring {
		t.Error("the test's sandbox was not held while its tests ran")
	}
	if fx.d.held()["run-test"] {
		t.Error("the test's sandbox is still held after its tests")
	}
}

// runNamed names each box's run after its stage.
type runNamed struct{ Sandboxes }

func (r runNamed) Open(ctx context.Context, f BoxFor) (*Box, error) {
	box, err := r.Sandboxes.Open(ctx, f)
	if err != nil {
		return nil, err
	}
	box.Run = "run-" + f.Stage
	return box, nil
}
