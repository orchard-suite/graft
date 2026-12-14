package sandbox

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/orchard-suite/graft/internal/desk"
	"github.com/orchard-suite/graft/internal/hub"
	"github.com/orchard-suite/graft/internal/shell"
)

func TestASeatsComputerIsARunOfAGlobalScratchActionOnNoEntry(t *testing.T) {
	s, f := newStarter(t)
	s.Scratch = "graft-scratch"
	ctx := context.Background()
	if err := s.Declare(ctx); err != nil {
		t.Fatal(err)
	}
	scratch := f.declared[len(f.declared)-1]
	if len(f.declared) != 3 || scratch.ID != "graft_acme_sandbox_scratch" || scratch.Template != "graft-scratch" || len(scratch.Blueprints) != 0 || scratch.Starter != "job-starter" {
		t.Fatalf("declared %+v", f.declared)
	}
	box, err := s.Open(ctx, desk.BoxFor{Request: "seat:seat-turn-1", Stage: "scratch", For: "user@example.com", Scratch: true})
	if err != nil {
		t.Fatal(err)
	}
	if want := "graft_acme_sandbox_scratch  user@example.com seat:seat-turn-1 scratch"; f.asked[0] != want {
		t.Fatalf("asked %q", f.asked)
	}
	if res, err := box.WS.Run(ctx, io.Discard, shell.Cmd{Dir: f.work, Args: []string{"sh", "-c", "echo scratch"}}); err != nil || strings.TrimSpace(res.Output) != "scratch" {
		t.Fatalf("run: %q %v", res.Output, err)
	}
	// The stray sweep sees a seat's computer too.
	standing, err := s.Standing(ctx)
	if err != nil || len(standing) != 1 || standing[0].ID != "run1" || standing[0].Asked.After(time.Now()) {
		t.Fatalf("standing %+v %v", standing, err)
	}
	box.Close(ctx)
}

func TestAScratchSandboxIsHandedNothingOfTheSeat(t *testing.T) {
	s, f := newStarter(t)
	s.Scratch = "graft-scratch"
	for name, b := range map[string]desk.BoxFor{
		"secret": {Scratch: true, Secret: "the-seats-own"},
		"entry":  {Scratch: true, Entity: "repository:acme/web"},
		"reach":  {Scratch: true, Reach: []string{"example.com"}},
	} {
		if _, err := s.Open(context.Background(), b); err == nil {
			t.Errorf("%s: a scratch box took it", name)
		}
	}
	if len(f.asked) != 0 {
		t.Fatalf("asked %q", f.asked)
	}
}

func TestAStarterWithNoScratchTemplateStartsNoComputer(t *testing.T) {
	s, f := newStarter(t)
	if _, err := s.Open(context.Background(), desk.BoxFor{Scratch: true}); !errors.Is(err, desk.ErrNoScratch) {
		t.Fatalf("open: %v", err)
	}
	if err := s.Declare(context.Background()); err != nil || len(f.declared) != 2 {
		t.Fatalf("declared %d: %v", len(f.declared), err)
	}
}

func TestASeatsComputerStartsFromItsOwnImageWhereOneIsNamed(t *testing.T) {
	for want, scratch := range map[string]string{"registry.example.com/graft-runtime:19": "registry.example.com/graft-runtime:19", "": ""} {
		s, f := newStarter(t)
		s.Scratch, s.ScratchImage = "graft-scratch", scratch
		if err := s.Declare(context.Background()); err != nil {
			t.Fatal(err)
		}
		if want == "" {
			want = s.Image
		}
		if got := f.declared[len(f.declared)-1].Image; got != want {
			t.Errorf("a seat's computer starts from %q, want %q", got, want)
		}
	}
}

func TestAWarmBuildRunsFromTheOneTemplateThatWritesTheArchives(t *testing.T) {
	s, f := newStarter(t)
	if _, err := s.Open(context.Background(), desk.BoxFor{Request: "warm-acme-api", Stage: "warm", Entity: "repository:acme-api", For: "graft@example.com", Warm: true}); !errors.Is(err, desk.ErrNoWarm) {
		t.Fatalf("a warm build with no warm template: %v", err)
	}
	s.Warm = "graft-warm"
	if err := s.Declare(context.Background()); err != nil {
		t.Fatal(err)
	}
	var warm *hub.SandboxAction
	for i, a := range f.declared {
		if a.ID == "graft_acme_sandbox_warm" {
			warm = &f.declared[i]
		}
	}
	if warm == nil || warm.Template != "graft-warm" || warm.Image != "registry.example.com/graft:10" || warm.Blueprints[0] != "repository" {
		t.Fatalf("declared %+v", f.declared)
	}
	box, err := s.Open(context.Background(), desk.BoxFor{Request: "warm-acme-api", Stage: "warm", Entity: "repository:acme-api", For: "graft@example.com", Warm: true})
	if err != nil {
		t.Fatal(err)
	}
	defer box.Close(context.Background())
	if got := f.asked[len(f.asked)-1]; got != "graft_acme_sandbox_warm repository:acme-api graft@example.com warm-acme-api warm" {
		t.Errorf("asked %s", got)
	}
	if got := s.actions(); got[len(got)-1] != "graft_acme_sandbox_warm" {
		t.Errorf("the stray sweep reads %v", got)
	}
}
