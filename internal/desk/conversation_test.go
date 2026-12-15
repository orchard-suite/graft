package desk

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/runtime"
	"github.com/orchard-suite/graft/internal/runtime/claude"
	"github.com/orchard-suite/graft/internal/vantage"
	"github.com/orchard-suite/graft/internal/workspace"
)

// conversationBoxes opens a sandbox of its own for each conversation, and
// keeps what each was asked for, which ran a turn, and which were shut.
type conversationBoxes struct {
	// work, when set, is every sandbox's work folder, served as its
	// workspace and empty at each open, as a new sandbox's is.
	work   string
	mu     sync.Mutex
	asked  []BoxFor
	ran    []string
	closed []string
	// runners are the starts each runner was given.
	runners []claude.RunnerStart
}

func (c *conversationBoxes) Open(_ context.Context, f BoxFor) (*Box, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asked = append(c.asked, f)
	id := fmt.Sprintf("box-%d", len(c.asked))
	var ws Workspace = noWorkspace{}
	closeWS := func() {}
	if c.work != "" {
		if err := os.RemoveAll(c.work); err != nil {
			return nil, err
		}
		if err := os.MkdirAll(c.work, 0o755); err != nil {
			return nil, err
		}
		srv := httptest.NewServer((&workspace.Server{Root: c.work}).Handler())
		ws, closeWS = workspace.NewClient(srv.URL), srv.Close
	}
	return &Box{WS: ws, RT: seatBox{c, id}, Run: id, Close: func(context.Context) {
		closeWS()
		c.mu.Lock()
		c.closed = append(c.closed, id)
		c.mu.Unlock()
	}}, nil
}

func (c *conversationBoxes) seen() ([]BoxFor, []string, []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]BoxFor(nil), c.asked...), append([]string(nil), c.ran...), append([]string(nil), c.closed...)
}

// seatBox is a sandbox's engine that runs a seat's turn and says which
// sandbox ran it.
type seatBox struct {
	c  *conversationBoxes
	id string
}

func (s seatBox) Name() string                               { return "fake" }
func (s seatBox) Stop(context.Context, string) error         { return nil }
func (s seatBox) Tell(context.Context, string, string) error { return nil }
func (s seatBox) Run(context.Context, runtime.Session, io.Writer) (runtime.Usage, error) {
	return runtime.Usage{}, nil
}
func (s seatBox) Ask(context.Context, runtime.Session) (string, runtime.Usage, error) {
	return "", runtime.Usage{}, nil
}
func (s seatBox) Seat(_ context.Context, l claude.Launch, in io.Reader, out io.Writer) (int, error) {
	s.c.mu.Lock()
	s.c.ran = append(s.c.ran, s.id)
	s.c.mu.Unlock()
	words, _ := io.ReadAll(in)
	fmt.Fprintf(out, "%s got %s gate=%q", s.id, words, l.Gate)
	return 0, nil
}

// sandboxSeatFixture is a desk whose Sprout turns run on the brief
// writer's template, each conversation in a sandbox of its own.
func sandboxSeatFixture(t *testing.T) (*fixture, *conversationBoxes) {
	t.Helper()
	fx, _ := workFixture(t, true)
	boxes := &conversationBoxes{}
	fx.d.boxes, fx.d.cfg.SeatTemplate = boxes, "brief-writer"
	for seat, conv := range map[string]string{"seat-one-1": "conv-a", "seat-one-2": "conv-a", "seat-two-1": "conv-b"} {
		fx.vantage.PutSeat(vantage.Seat{ID: seat, Person: "user@example.com", Conversation: conv, Running: true, BudgetUSD: 1})
	}
	return fx, boxes
}

func turn(t *testing.T, fx *fixture, seat, words string) string {
	t.Helper()
	var out strings.Builder
	l := claude.Launch{Home: SeatHome(seat), Cwd: SeatHome(seat) + "/work", Gate: "http://elsewhere"}
	if code, err := fx.d.RunSeat(context.Background(), seat, l, strings.NewReader(words), &out); err != nil || code != 0 {
		t.Fatalf("%s: %d %v", seat, code, err)
	}
	return out.String()
}

// A Sprout chat and a run on an item start their sandboxes through the
// same path: from their template's entry, and each start is kept as the
// template's (ORC-0077 point 1).
func TestAChatAndARunOnAnItemStartThroughOnePath(t *testing.T) {
	fx, boxes := sandboxSeatFixture(t)
	ctx := context.Background()
	tmpl := fx.d.prog.Template("brief-writer")
	_, r := fx.hand("lead@example.com")
	if r == nil {
		t.Fatal("the handed item made no request")
	}
	if err := fx.d.enterBox(ctx, r, "work", tmpl); err != nil {
		t.Fatal(err)
	}
	fx.d.shut(ctx, r)
	if err := fx.st.SetMark(ctx, startMark("brief-writer"), 0); err != nil {
		t.Fatal(err)
	}
	turn(t, fx, "seat-one-1", "hello")
	if went, _ := fx.st.Mark(ctx, startMark("brief-writer")); went != startedFine {
		t.Fatalf("the chat's start was not kept as the template's: %d", went)
	}
	asked, _, _ := boxes.seen()
	var run, chat *BoxFor
	for i := range asked {
		switch asked[i].Stage {
		case "work":
			run = &asked[i]
		case "seat":
			chat = &asked[i]
		}
	}
	if run == nil || chat == nil {
		t.Fatalf("a run and a chat each opened a sandbox: %+v", asked)
	}
	for _, f := range []*BoxFor{run, chat} {
		if f.Template != "brief-writer" || f.Entity != program.TemplateEntity("brief-writer") || f.Image != tmpl.Image || f.For == "" {
			t.Errorf("%s did not start from its template's entry: %+v", f.Stage, *f)
		}
	}
}

// A conversation keeps its own sandbox across its turns; another
// conversation never shares it (ORC-0077 point 2).
func TestEachConversationRunsInASandboxOfItsOwn(t *testing.T) {
	fx, boxes := sandboxSeatFixture(t)
	first := turn(t, fx, "seat-one-1", "hello")
	second := turn(t, fx, "seat-one-2", "again")
	other := turn(t, fx, "seat-two-1", "hi")
	if !strings.HasPrefix(first, "box-1 got hello") || !strings.HasPrefix(second, "box-1 got again") || !strings.HasPrefix(other, "box-2 got hi") {
		t.Fatalf("turns ran in %q, %q, %q", first, second, other)
	}
	if !strings.Contains(first, `gate=""`) {
		t.Fatalf("the turn reaches the gate its sandbox was given, not the launch's: %q", first)
	}
	asked, _, _ := boxes.seen()
	if len(asked) != 2 || asked[0].Key == asked[1].Key || asked[0].Secret != "" {
		t.Fatalf("two conversations, two sandboxes, each its own, holding no secret: %+v", asked)
	}
}

func TestAConversationsSandboxEndsOnceItIsIdle(t *testing.T) {
	fx, boxes := sandboxSeatFixture(t)
	fx.d.cfg.SandboxIdle = 20 * time.Millisecond
	turn(t, fx, "seat-one-1", "hello")
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, _, closed := boxes.seen(); len(closed) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the idle sandbox was never ended")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if out := turn(t, fx, "seat-one-2", "back"); !strings.HasPrefix(out, "box-2 got back") {
		t.Fatalf("the next turn opens another sandbox: %q", out)
	}
}

func TestAChatOnATemplateTheProgramDoesNotHoldIsRefused(t *testing.T) {
	fx, boxes := sandboxSeatFixture(t)
	fx.d.cfg.SeatTemplate = "nobody"
	l := claude.Launch{Home: SeatHome("seat-one-1"), Cwd: SeatHome("seat-one-1")}
	_, err := fx.d.RunSeat(context.Background(), "seat-one-1", l, strings.NewReader(""), io.Discard)
	if !errors.As(err, new(ErrLiveRefused)) {
		t.Fatalf("want a refusal, got %v", err)
	}
	if asked, _, _ := boxes.seen(); len(asked) != 0 {
		t.Fatalf("a refused turn opened a sandbox: %+v", asked)
	}
}
