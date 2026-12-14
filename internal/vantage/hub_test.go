package vantage

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// TestTheItemPathAgainstARealHub files an item in a real hub's work kind
// and walks it the way a request does: claim, move to work, note, attach,
// ask, read the feed, and drop it. It runs only where a hub is named, with
// a token made as the runbook says (an automation token that signs in an
// agent):
//
//	GRAFT_VANTAGE_IT_URL=https://vantage.example.com GRAFT_VANTAGE_IT_TOKEN_FILE=... GRAFT_VANTAGE_IT_KIND=WORK go test ./internal/vantage -run RealHub
func TestTheItemPathAgainstARealHub(t *testing.T) {
	base, file, kind := os.Getenv("GRAFT_VANTAGE_IT_URL"), os.Getenv("GRAFT_VANTAGE_IT_TOKEN_FILE"), os.Getenv("GRAFT_VANTAGE_IT_KIND")
	if base == "" || file == "" || kind == "" {
		t.Skip("no hub named: set GRAFT_VANTAGE_IT_URL, GRAFT_VANTAGE_IT_TOKEN_FILE, and GRAFT_VANTAGE_IT_KIND")
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	c := New(base, strings.TrimSpace(string(raw)))
	if err := c.Open(ctx); err != nil {
		t.Fatal(err)
	}
	k, err := c.Kind(ctx, kind)
	if err != nil {
		t.Fatal(err)
	}
	ref := "graft-it-" + time.Now().UTC().Format("20060102T150405")
	it, err := c.File(ctx, kind, ref, Filing{Title: "Graft's integration test: the item path", Body: "Graft files, claims, notes, asks on, and drops this item to prove its crossing. Nothing is built."})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("filed %s", it.URL)
	if c.Agent() == "" {
		t.Error("the token's agent is not known")
	}
	if text, err := c.Read(ctx, it.Key); err != nil || text.Title != "Graft's integration test: the item path" {
		t.Errorf("read %+v: %v", text, err)
	}
	again, err := c.File(ctx, kind, ref, Filing{Title: "Graft's integration test: the item path", Body: "again"})
	if err != nil || again.Key != it.Key {
		t.Errorf("filing twice by the same key made %q: %v", again.Key, err)
	}
	_, mark, err := c.State(ctx, it.Key)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Claim(ctx, it.Key, 10); err != nil {
		t.Fatal(err)
	}
	move := func(want func(State) bool, note string) {
		t.Helper()
		at, _, err := c.State(ctx, it.Key)
		if err != nil {
			t.Fatal(err)
		}
		if s := k.StateOf(at); s != nil && want(*s) {
			return
		}
		for s := k.StateOf(at); s == nil || !want(*s); s = k.StateOf(at) {
			open, err := c.Moves(ctx, it.Key)
			if err != nil {
				t.Fatal(err)
			}
			tries, held := k.Toward(at, want, open, true)
			if len(tries) == 0 {
				t.Fatalf("%s opens Graft no move from %s (held %q)", kind, at, held)
			}
			if err := c.Move(ctx, it.Key, tries[0].To, note); err != nil {
				t.Fatal(err)
			}
			at = tries[0].To
		}
	}
	move(func(s State) bool { return s.Class == InProgress && !s.Waits }, "Graft is investigating.")
	if err := c.Note(ctx, it.Key, "### Round 1 of the plan: the investigation\n\n**Done** in 0s."); err != nil {
		t.Fatal(err)
	}
	shot, err := c.Attach(ctx, it.Key, ref+"-orders-after.png", "image/png", []byte("\x89PNG\r\n\x1a\n graft integration test"), Picture{Screen: "Orders", When: "after", Data: "the integration fixture"})
	if err != nil || !strings.Contains(shot, "/api/v1/items/"+it.Key+"/files/") {
		t.Errorf("attached at %q: %v", shot, err)
	}
	if err := c.Ask(ctx, it.Key, "Round 1 of the plan waits for its decision. This is a test: nothing waits.", nil); err != nil {
		t.Fatal(err)
	}
	at, _, err := c.State(ctx, it.Key)
	if s := k.StateOf(at); err != nil || s == nil || !s.Waits {
		t.Errorf("asked, it is in %q: %v", at, err)
	}
	if err := c.Release(ctx, it.Key); err != nil {
		t.Fatal(err)
	}
	// The feed carries what Graft did as its agent, each with who it acts for.
	var types []string
	for after := mark; ; {
		changes, next, err := c.Changes(ctx, after, []string{kind})
		if err != nil {
			t.Fatal(err)
		}
		for _, ch := range changes {
			if ch.Item != it.Key {
				continue
			}
			types = append(types, ch.Type)
			if ch.Person() || ch.ActorKind != "agent" || ch.Agent == "" || ch.Actor == "" {
				t.Errorf("Graft's change reads as %s %q for %q, want its agent", ch.ActorKind, ch.Agent, ch.Actor)
			}
		}
		if len(changes) == 0 || next <= after {
			break
		}
		after = next
	}
	if got := strings.Join(types, " "); !strings.Contains(got, "noted") || !strings.Contains(got, "attached") || !strings.Contains(got, "moved") {
		t.Errorf("the feed after filing: %s", got)
	}
	move(func(s State) bool { return s.Class == Parked && !s.Waits }, "Graft's integration test is done; nothing was asked for.")
	if at, _, err := c.State(ctx, it.Key); err != nil || k.StateOf(at) == nil || k.StateOf(at).Class != Parked || k.StateOf(at).Waits {
		t.Errorf("dropped, it is in %q: %v", at, err)
	}
}
