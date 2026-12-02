package store_test

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	. "github.com/orchard-suite/graft/internal/store"
	"github.com/orchard-suite/graft/internal/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

func open(t *testing.T) *Store { return storetest.Open(t) }

func TestRequestKeepsItsDocument(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	r := &Request{Person: "a@example.com", Repo: "acme/api", App: "acme-web", Doc: Doc{Text: "the page is blank", Lane: "user",
		Context: &Context{URL: "https://app.example.com/orders"}, HandleHash: "abc", Feedback: "fix it", AnnalsKey: "k1"}}
	if err := s.Create(ctx, r); err != nil {
		t.Fatal(err)
	}
	if r.State != StateReceived || r.ID == "" {
		t.Fatalf("created: %+v", r)
	}
	r.State, r.Verdict = StatePlanning, &Verdict{Verdict: VerdictDefect, Facts: []Fact{{Text: "nil map", Evidence: []int{1}}}}
	if err := s.Save(ctx, r); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != StatePlanning || got.Verdict.Facts[0].Evidence[0] != 1 || got.Feedback != "fix it" || got.HandleHash != "abc" || got.AnnalsKey != "k1" || got.Context.URL == "" {
		t.Fatalf("read back: %+v", got)
	}
	if by, err := s.ByHandle(ctx, "abc"); err != nil || by.ID != r.ID {
		t.Fatalf("by handle: %v %v", by, err)
	}
	if _, err := s.ByHandle(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
	if _, err := s.Get(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestSaveIfLetsTheFirstMoveWin(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	r := &Request{Person: "a@example.com", Repo: "acme/api", App: "graft"}
	if err := s.Create(ctx, r); err != nil {
		t.Fatal(err)
	}
	other, _ := s.Get(ctx, r.ID)
	r.State = StateScreening
	if err := s.SaveIf(ctx, r, StateReceived); err != nil {
		t.Fatal(err)
	}
	other.State = StateDeclined
	if err := s.SaveIf(ctx, other, StateReceived); !errors.Is(err, ErrConflict) {
		t.Fatalf("want ErrConflict, got %v", err)
	}
}

func TestListFilters(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	mk := func(person, repo string) *Request {
		r := &Request{Person: person, Repo: repo, App: "graft"}
		if err := s.Create(ctx, r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	mk("a@example.com", "acme/api")
	mk("b@example.com", "acme/api")
	done := mk("b@example.com", "acme/web")
	done.State = StateAnswered
	if err := s.Save(ctx, done); err != nil {
		t.Fatal(err)
	}
	count := func(f Filter) int {
		got, err := s.List(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		return len(got)
	}
	if n := count(Filter{}); n != 3 {
		t.Errorf("all = %d", n)
	}
	if n := count(Filter{Person: "a@example.com"}); n != 1 {
		t.Errorf("a's = %d", n)
	}
	if n := count(Filter{Person: "a@example.com", Repos: []string{"acme/web"}}); n != 2 {
		t.Errorf("a's and web's = %d", n)
	}
	if n := count(Filter{States: WorkStates}); n != 2 {
		t.Errorf("working = %d", n)
	}
	if n, err := s.CountSince(ctx, "b@example.com", time.Now().Add(-time.Hour)); err != nil || n != 2 {
		t.Errorf("b's in the hour = %d %v", n, err)
	}
}

func TestEvidenceIsNumberedPerRequest(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	a := &Request{Person: "a@example.com", Repo: "acme/api", App: "graft"}
	b := &Request{Person: "a@example.com", Repo: "acme/api", App: "graft"}
	for _, r := range []*Request{a, b} {
		if err := s.Create(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	for i, want := range []int{1, 2} {
		n, err := s.AddEvidence(ctx, a.ID, "tool", "queue-depth", "7")
		if err != nil || n != want {
			t.Fatalf("evidence %d: n=%d %v", i, n, err)
		}
	}
	if n, err := s.AddEvidence(ctx, b.ID, "code", "main.go:10", "the nil map"); err != nil || n != 1 {
		t.Fatalf("another request starts at 1: %d %v", n, err)
	}
	ev, err := s.Evidence(ctx, a.ID)
	if err != nil || len(ev) != 2 || ev[1].N != 2 {
		t.Fatalf("evidence: %+v %v", ev, err)
	}
}

func TestContextExpires(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	r := &Request{Person: "a@example.com", Repo: "acme/api", App: "acme-web", Doc: Doc{Text: "blank", Context: &Context{URL: "https://app.example.com"}}}
	if err := s.Create(ctx, r); err != nil {
		t.Fatal(err)
	}
	if n, err := s.ExpireContext(ctx, time.Now().Add(-time.Hour)); err != nil || n != 0 {
		t.Fatalf("too young to drop: %d %v", n, err)
	}
	if n, err := s.ExpireContext(ctx, time.Now().Add(time.Hour)); err != nil || n != 1 {
		t.Fatalf("dropped %d %v", n, err)
	}
	got, _ := s.Get(ctx, r.ID)
	if got.Context != nil || got.Text != "blank" {
		t.Fatalf("after expiry: %+v", got.Doc)
	}
}

func TestSwitchReleasesAndTools(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	if sw, err := s.Switch(ctx, "acme/api"); err != nil || sw.Stopped {
		t.Fatalf("a repository starts on: %+v %v", sw, err)
	}
	if err := s.SetSwitch(ctx, Switch{Repo: "acme/api", Stopped: true, Reason: "incident:42", By: "graft"}); err != nil {
		t.Fatal(err)
	}
	if sw, _ := s.Switch(ctx, "acme/api"); !sw.Stopped || sw.Reason != "incident:42" {
		t.Fatalf("stopped: %+v", sw)
	}
	if at, _, err := s.LastRelease(ctx, "acme/api"); err != nil || !at.IsZero() {
		t.Fatalf("no release yet: %v %v", at, err)
	}
	if err := s.AddRelease(ctx, "acme/api", "r1", "abc"); err != nil {
		t.Fatal(err)
	}
	if at, req, _ := s.LastRelease(ctx, "acme/api"); at.IsZero() || req != "r1" {
		t.Fatalf("last release: %v %s", at, req)
	}
	if err := s.SetDeclaredTools(ctx, "acme/api", []string{"b", "a"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetDeclaredTools(ctx, "acme/api", []string{"c"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.DeclaredTools(ctx, "acme/api"); len(got) != 1 || got[0] != "c" {
		t.Fatalf("declared: %v", got)
	}
}

func TestARequestHeldInMemoryCarriesTheTimesItsReadGives(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	r := &Request{Person: "a@example.com", Repo: "acme/api", App: "graft"}
	if err := s.Create(ctx, r); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(ctx, r); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, r.ID)
	if err != nil || !got.CreatedAt.Equal(r.CreatedAt) || !got.UpdatedAt.Equal(r.UpdatedAt) {
		t.Fatalf("held %v %v, read %v %v (%v)", r.CreatedAt, r.UpdatedAt, got.CreatedAt, got.UpdatedAt, err)
	}
}
