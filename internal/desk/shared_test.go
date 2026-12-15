package desk

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/orchard-suite/graft/internal/host"
	"github.com/orchard-suite/graft/internal/runtime/claude"
	"github.com/orchard-suite/graft/internal/vantage"
)

// Runner runs the contract's runner in the fake sandbox, on the scripted
// agent, as a sandbox's engine does. With no secret its agent could not
// reach the model, so it refuses, as Claude Code does.
func (s seatBox) Runner(_ context.Context, st claude.RunnerStart, in io.Reader, out io.Writer) error {
	if st.Token == "" {
		return errors.New("not logged in: the runner was given no secret for the gate")
	}
	dir, err := os.MkdirTemp("", "runner-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	h := &host.Host{Person: st.Person, Kept: &host.Kept{Dir: dir}, Agent: &host.Scripted{Dir: dir}}
	return h.Serve(in, out)
}

// sharedLine is the hub's end of the shared line.
type sharedLine struct {
	down chan string
	up   chan string
}

func (l *sharedLine) Commands(ctx context.Context, each func(string)) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case f := <-l.down:
			each(f)
		}
	}
}

func (l *sharedLine) Say(_ context.Context, lines []string) error {
	for _, f := range lines {
		l.up <- f
	}
	return nil
}

// heard reads what came up the line until a frame matches, and answers it.
func (l *sharedLine) heard(t *testing.T, match func(map[string]any) bool) map[string]any {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case f := <-l.up:
			var m map[string]any
			if err := json.Unmarshal([]byte(f), &m); err != nil {
				t.Fatalf("not a frame: %q", f)
			}
			if match(m) {
				return m
			}
		case <-deadline:
			t.Fatal("the shared host never said it")
		}
	}
}

func re(id string) func(map[string]any) bool {
	return func(m map[string]any) bool { return m["re"] == id }
}

func eventOf(conversation, kind string) func(map[string]any) bool {
	return func(m map[string]any) bool {
		e, _ := m["event"].(map[string]any)
		return m["conversation"] == conversation && e != nil && e["kind"] == kind
	}
}

// The shared host runs each conversation's runner in a sandbox of its own,
// opened under a secret of its own for the person the hub reads back, and
// closes it when its session ends; it opens none for a conversation the
// hub says is another person's (ORC-0077 point 4).
func TestTheSharedHostRunsEachConversationInASandboxOfItsOwnForItsPerson(t *testing.T) {
	fx, boxes := sandboxSeatFixture(t)
	line := &sharedLine{down: make(chan string), up: make(chan string, 1000)}
	fx.d.line, fx.d.cfg.SharedHost, fx.d.cfg.WorkDir = line, true, "/work"
	fx.vantage.PutShared(vantage.Shared{ID: "conv-a", Person: "ana@example.com", Open: true, BudgetUSD: 2})
	fx.vantage.PutShared(vantage.Shared{ID: "conv-b", Person: "ben@example.com", Open: true, BudgetUSD: 2})
	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		fx.d.workers.Wait()
	}()
	go fx.d.HostShared(ctx)

	hello := line.heard(t, func(m map[string]any) bool { _, ok := m["hello"]; return ok })
	if hello["person"] != "" {
		t.Fatalf("the shared host's hello names a person: %v", hello)
	}
	line.down <- `{"id":"c1","do":"start","conversation":"conv-a","person":"ana@example.com","name":""}`
	if r := line.heard(t, re("c1")); r["ok"] != true || r["session"] == "" {
		t.Fatalf("the start was not taken: %v", r)
	}
	line.down <- `{"id":"c2","do":"send","conversation":"conv-a","turn":"t1","message":"m1","words":"Reply with exactly this one word and nothing else: FIG"}`
	line.heard(t, re("c2"))
	if e := line.heard(t, eventOf("conv-a", "turn.ended")); e["event"].(map[string]any)["outcome"] != "done" {
		t.Fatalf("the turn did not end done: %v", e)
	}
	line.down <- `{"id":"c3","do":"start","conversation":"conv-b","person":"ana@example.com","name":""}`
	if r := line.heard(t, re("c3")); r["ok"] != false || r["why"] != "failed" {
		t.Fatalf("a conversation the hub says is another person's was opened: %v", r)
	}
	line.down <- `{"id":"c4","do":"send","conversation":"conv-x","turn":"t1","message":"m1","words":"hi"}`
	if r := line.heard(t, re("c4")); r["why"] != "no-conversation" {
		t.Fatalf("a command for a conversation nothing holds: %v", r)
	}
	line.down <- `{"id":"c5","do":"stop","conversation":"conv-a"}`
	line.heard(t, eventOf("conv-a", "session.ended"))

	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, _, closed := boxes.seen(); len(closed) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the ended conversation's sandbox was never closed")
		}
		time.Sleep(5 * time.Millisecond)
	}
	asked, _, _ := boxes.seen()
	if len(asked) != 1 || asked[0].Secret == "" || asked[0].For != "ana@example.com" || asked[0].Template != "" || asked[0].Image != "" || !strings.HasPrefix(asked[0].Request, "conversation:conv-a") {
		t.Fatalf("one sandbox, for its person, under a secret of its own, on the estate's own image: %+v", asked)
	}
	if owner, err := fx.d.Session(ctx, asked[0].Secret); err == nil {
		t.Fatalf("the ended conversation's secret still opens the gate, for %s", owner)
	}
}
