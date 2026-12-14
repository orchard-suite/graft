package sandbox

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync/atomic"
	"time"

	"github.com/orchard-suite/graft/internal/desk"
	"github.com/orchard-suite/graft/internal/hub"
	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/runtime/claude"
	"github.com/orchard-suite/graft/internal/shell"
	"github.com/orchard-suite/graft/internal/workspace"
)

// Runs is what Starter asks the catalog hub: a run of a sandbox's job
// action, where its sandbox stands, and its end, suspend, and resume
// (ORY-4005). The hub client is one.
type Runs interface {
	DeclareSandbox(ctx context.Context, a hub.SandboxAction) error
	AskSandbox(ctx context.Context, action, entity, person string, inputs map[string]any) (string, error)
	SandboxRun(ctx context.Context, id string) (hub.SandboxRun, error)
	EndRun(ctx context.Context, id string, failed bool, summary string) error
	SuspendRun(ctx context.Context, id string) error
	ResumeRun(ctx context.Context, id string) error
	StandingRuns(ctx context.Context, action string) ([]hub.StandingRun, error)
	Withdraw(ctx context.Context, id, reason string) error
}

// Starter gets each session's sandbox from the hub's job starter
// (ORC-0060, ORY-4005). Graft asks a run of a sandbox's job action as
// itself, for the person; the starter starts the sandbox from the estate's
// own template, hands it no credential, and reports its address as an
// output of the run. Graft claims the sandbox's workspace with a token made
// for it alone, drives the agent through it, asks the run to suspend and
// resume the sandbox, and ends the run when the session ends. Graft holds
// no right to make a pod or a sandbox, and the estate keeps one launcher
// and one record of runs.
//
// Graft's own sessions are runs of one action, on its repositories'
// blueprints; every agent template's are runs of one other action, on the
// template's entry, which names the starter's template and the image
// (GRF-6010).
type Starter struct {
	Runs Runs
	Prog *program.Program
	// Source is the starter's source at the hub, and Template the starter's
	// template Graft's own sessions start from; an agent template's start
	// from Template-<discipline>, or the one it names (GRF-6010).
	Source   string
	Template string
	// Image is the image Graft's own sessions' engine starts from.
	Image string
	// Scratch is the starter's template a Sprout seat's computer starts
	// from (GRF-1004); empty starts none.
	Scratch string
	// ScratchImage is the image a seat's computer starts from; empty is
	// Image.
	ScratchImage string
	// Warm is the starter's template a repository's warm build starts
	// from (GRF-1006); empty starts none.
	Warm string
	// StartWait is how long a sandbox may take to be ready.
	StartWait time.Duration
	// Lives is the longest one of Graft's own sessions may live.
	Lives time.Duration
	// WorkDir is the work directory inside the sandbox.
	WorkDir string
	Log     *slog.Logger
	// every is how often a run is read while it is awaited; resolve finds
	// the addresses a sandbox's host name stands for. Tests set them.
	every   time.Duration
	resolve func(ctx context.Context, host string) ([]string, error)
}

var (
	_ desk.Suspends = (*Starter)(nil)
	_ desk.Strays   = (*Starter)(nil)
	_ desk.Rejoins  = (*Starter)(nil)
)

// action is the job action a session's sandbox is a run of: Graft's own
// sessions', the one every agent template's sandbox is (GRF-6010), or a
// seat's computer's (GRF-1004).
func (s *Starter) action(f desk.BoxFor) string {
	if f.Scratch {
		return s.Prog.ScratchSandboxAction()
	}
	if f.Warm {
		return s.Prog.WarmSandboxAction()
	}
	if f.Template == "" {
		return s.Prog.SandboxAction()
	}
	return s.Prog.AgentSandboxAction()
}

// actions are every sandbox action Graft declares.
func (s *Starter) actions() []string {
	out := []string{s.Prog.SandboxAction(), s.Prog.AgentSandboxAction()}
	if s.Scratch != "" {
		out = append(out, s.Prog.ScratchSandboxAction())
	}
	if s.Warm != "" {
		out = append(out, s.Prog.WarmSandboxAction())
	}
	return out
}

// Standing lists the runs of Graft's sandbox actions that have not ended
// (GRF-1004).
func (s *Starter) Standing(ctx context.Context) ([]desk.Standing, error) {
	var out []desk.Standing
	for _, action := range s.actions() {
		runs, err := s.Runs.StandingRuns(ctx, action)
		if err != nil {
			return nil, fmt.Errorf("the runs of %s: %w", action, err)
		}
		for _, r := range runs {
			out = append(out, desk.Standing{ID: r.ID, Asked: r.Asked})
		}
	}
	return out, nil
}

// EndStray ends a sandbox's run that no session holds; its starter then
// deletes the sandbox.
func (s *Starter) EndStray(ctx context.Context, id, why string) error {
	return s.Runs.EndRun(ctx, id, true, why)
}

// Declare puts each sandbox's job action on the hub: one for Graft's own
// sessions, and one for each agent template.
func (s *Starter) Declare(ctx context.Context) error {
	var bps []string
	seen := map[string]bool{}
	for _, r := range s.Prog.Repositories {
		bp, _, _ := strings.Cut(r.Entity, ":")
		if !seen[bp] {
			seen[bp] = true
			bps = append(bps, bp)
		}
	}
	if err := s.Runs.DeclareSandbox(ctx, hub.SandboxAction{ID: s.Prog.SandboxAction(), Title: fmt.Sprintf("Graft %s: an agent's sandbox", s.Prog.Name),
		Description: "One sandbox for one of Graft's agent sessions on a repository, which Graft asks for as itself, drives, and ends. It holds no credential.",
		Blueprints:  bps, Starter: s.Source, Template: s.Template, Image: s.Image, Ceiling: s.Lives}); err != nil {
		return err
	}
	// A repository's warm build runs on its entry, from the one template
	// that may write the warm archives (GRF-1006).
	if s.Warm != "" {
		if err := s.Runs.DeclareSandbox(ctx, hub.SandboxAction{ID: s.Prog.WarmSandboxAction(), Title: fmt.Sprintf("Graft %s: a repository's warm build", s.Prog.Name),
			Description: "One sandbox that builds a repository's main and keeps what it leaves, so every run on the repository starts warm. It runs no agent and holds no credential.",
			Blueprints:  bps, Starter: s.Source, Template: s.Warm, Image: s.Image, Ceiling: s.Lives}); err != nil {
			return err
		}
	}
	// Every agent template's sandbox is a run of one action, on the
	// template's entry, which names the starter's template and the image in
	// fields only Graft's source writes (GRF-6010). Its ceiling is the
	// longest any template's run may live and wait; Graft and the stray
	// sweep end a run sooner (GRF-1004).
	var ceiling time.Duration
	for _, t := range s.Prog.Agents {
		ceiling = max(ceiling, t.RunLives()+t.RunWaits()+time.Hour)
	}
	if ceiling == 0 {
		ceiling = s.Lives
	}
	if err := s.Runs.DeclareSandbox(ctx, hub.SandboxAction{ID: s.Prog.AgentSandboxAction(), Title: fmt.Sprintf("Graft %s: an agent template's sandbox", s.Prog.Name),
		Description: "One sandbox for one run of an agent template, which Graft asks for as itself, drives, suspends while the run waits for its person, and ends. The template's entry names the starter's template and the image. It holds no credential.",
		Blueprints:  []string{program.TemplateBlueprint}, Starter: s.Source, Template: "{{ entity.fields." + hub.SandboxField + " }}", Image: "{{ entity.fields." + hub.SandboxImageField + " }}",
		Ceiling: ceiling}); err != nil || s.Scratch == "" {
		return err
	}
	// A Sprout seat's computer is a run of one global action: the seat is on
	// no catalog entry, and the run's person is the seat's (GRF-1004). It
	// lives no longer than the seat's process, which the hub ends within a
	// day.
	return s.Runs.DeclareSandbox(ctx, hub.SandboxAction{ID: s.Prog.ScratchSandboxAction(), Title: fmt.Sprintf("Graft %s: a Sprout seat's computer", s.Prog.Name),
		Description: "One scratch sandbox for one Sprout seat, which Graft asks for as itself on the seat's first computer call and ends with the seat. It has no network and holds no credential.",
		Starter:     s.Source, Template: s.Scratch, Image: cmp.Or(s.ScratchImage, s.Image), Ceiling: s.Lives})
}

// await reads a run until its sandbox is ready, and answers its address.
func (s *Starter) await(ctx context.Context, id string) (string, error) {
	every := s.every
	if every == 0 {
		every = 2 * time.Second
	}
	wait, cancel := context.WithTimeout(ctx, s.StartWait)
	defer cancel()
	for {
		run, err := s.Runs.SandboxRun(wait, id)
		switch {
		case err != nil && wait.Err() == nil:
			s.Log.Warn("sandbox run not read; reading again", "run", id, "error", err)
		case err == nil && run.Awaits():
			// A run held for an approval never starts by itself: Graft's
			// token must ask it with none (GRF-6010).
			return "", &desk.Unready{Lacks: desk.LacksAccess, Err: errors.New("the hub holds the sandbox's run for an approval: give its action access that lets this Graft's machine token ask it, with no approval")}
		case err == nil && run.Over():
			// Ended before its sandbox was ready: the starter's word on
			// its template or its image.
			return "", &desk.Unready{Lacks: desk.LacksStarter, Err: fmt.Errorf("the sandbox's run ended %s: %s", run.State, run.Summary)}
		case err == nil && run.Sandbox == "ready" && run.Address != "":
			return run.Address, nil
		}
		select {
		case <-wait.Done():
			if err := ctx.Err(); err != nil {
				return "", err
			}
			return "", fmt.Errorf("the sandbox was not ready within %s", s.StartWait)
		case <-time.After(every):
		}
	}
}

// box is the box of a ready sandbox at address, whose workspace takes the
// token, or already took it.
func (s *Starter) box(ctx context.Context, id, address, token string) (*desk.Box, error) {
	ws := workspace.NewClient("http://" + address)
	ws.Token = token
	if _, err := ws.Run(ctx, io.Discard, shell.Cmd{Dir: s.WorkDir, Args: []string{"true"}}); err != nil {
		// A workspace that holds no token yet takes this one.
		if err := ws.Claim(ctx, token); err != nil {
			return nil, err
		}
	}
	ip, err := s.addressOf(ctx, address)
	if err != nil {
		return nil, err
	}
	// The run ends failed only where the sandbox itself stopped answering.
	var lost atomic.Bool
	watched := &watchedWorkspace{Client: ws, lost: &lost}
	held := map[string]string{"run": id, "token": token}
	return &desk.Box{WS: watched, RT: &claude.Remote{In: watched, Scratch: s.WorkDir}, Address: ip, Held: held, Timed: true, Run: id, Lost: lost.Load, Close: func(ctx context.Context) {
		summary := "the session ended"
		if lost.Load() {
			summary = "the sandbox stopped answering"
		}
		if err := s.Runs.EndRun(ctx, id, lost.Load(), summary); err != nil {
			s.Log.Error("sandbox run not ended", "run", id, "error", err)
		}
	}}, nil
}

// addressOf is the network address the gate knows the sandbox by: the
// first its host name stands for.
func (s *Starter) addressOf(ctx context.Context, address string) (string, error) {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return "", fmt.Errorf("the sandbox's address %q: %w", address, err)
	}
	if net.ParseIP(host) != nil {
		return host, nil
	}
	resolve := s.resolve
	if resolve == nil {
		resolve = net.DefaultResolver.LookupHost
	}
	ips, err := resolve(ctx, host)
	if err != nil || len(ips) == 0 {
		return "", fmt.Errorf("the sandbox's address %s stands for nothing: %v", host, err)
	}
	return ips[0], nil
}

// watchedWorkspace notes when the sandbox stops answering.
type watchedWorkspace struct {
	*workspace.Client
	lost *atomic.Bool
}

func (w *watchedWorkspace) Run(ctx context.Context, out io.Writer, c shell.Cmd) (shell.Result, error) {
	res, err := w.Client.Run(ctx, out, c)
	w.note(err)
	return res, err
}

func (w *watchedWorkspace) Pipe(ctx context.Context, c shell.Cmd, in io.Reader, out io.Writer) (int, error) {
	code, err := w.Client.Pipe(ctx, c, in, out)
	w.note(err)
	return code, err
}

func (w *watchedWorkspace) note(err error) {
	var net net.Error
	if errors.As(err, &net) {
		w.lost.Store(true)
	}
}

// Open asks a run for the session's sandbox and waits until it is ready.
func (s *Starter) Open(ctx context.Context, f desk.BoxFor) (*desk.Box, error) {
	switch {
	case f.Scratch && s.Scratch == "":
		return nil, desk.ErrNoScratch
	case f.Warm && s.Warm == "":
		return nil, desk.ErrNoWarm
	case f.Scratch && (f.Entity != "" || f.Secret != "" || len(f.Reach) > 0):
		// A seat's computer is on no entry and holds nothing of the seat's.
		return nil, errors.New("a scratch sandbox is on no entity, and is handed no secret and no reach")
	case !f.Scratch && f.Entity == "":
		return nil, errors.New("a sandbox's run is on an entity: the session names none")
	}
	id, err := s.Runs.AskSandbox(ctx, s.action(f), f.Entity, f.For, map[string]any{"request": f.Request, "stage": f.Stage})
	if errors.Is(err, hub.ErrMayNotAsk) {
		return nil, &desk.Unready{Lacks: desk.LacksAccess, Err: err}
	}
	if err != nil {
		return nil, fmt.Errorf("ask the sandbox's run: %w", err)
	}
	end := func(failed bool, summary string) {
		if err := s.Runs.EndRun(context.WithoutCancel(ctx), id, failed, summary); err != nil {
			s.Log.Error("sandbox run not ended", "run", id, "error", err)
		}
	}
	address, err := s.await(ctx, id)
	var unready *desk.Unready
	if errors.As(err, &unready) && unready.Lacks == desk.LacksAccess {
		// Nobody approves a sandbox: the run is withdrawn, not left to wait.
		if werr := s.Runs.Withdraw(context.WithoutCancel(ctx), id, "Graft asks a sandbox only with no approval"); werr != nil {
			s.Log.Error("sandbox run not withdrawn", "run", id, "error", werr)
		}
		return nil, err
	}
	if err != nil {
		end(true, "the sandbox was not ready")
		return nil, fmt.Errorf("sandbox run %s: %w", id, err)
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		end(true, "Graft could not make the workspace's token")
		return nil, err
	}
	box, err := s.box(ctx, id, address, hex.EncodeToString(b))
	if err != nil {
		end(true, "the sandbox's workspace did not take Graft's claim")
		return nil, fmt.Errorf("sandbox run %s: %w", id, err)
	}
	s.Log.Info("sandbox ready", "run", id, "stage", f.Stage, "template", f.Template)
	return box, nil
}

// Suspend asks the run to suspend its sandbox and waits until it is
// (GRF-1002). A starter that cannot suspend it refuses, and the run goes
// on to end as any other. The run's ceiling ends it should Graft not.
func (s *Starter) Suspend(ctx context.Context, held map[string]string, _ time.Time) error {
	id := held["run"]
	if id == "" {
		return errors.New("no sandbox run to suspend")
	}
	if err := s.Runs.SuspendRun(ctx, id); err != nil {
		return err
	}
	every := s.every
	if every == 0 {
		every = 2 * time.Second
	}
	wait, cancel := context.WithTimeout(ctx, s.StartWait)
	defer cancel()
	for {
		run, err := s.Runs.SandboxRun(wait, id)
		switch {
		case err == nil && run.Over():
			return fmt.Errorf("the sandbox's run ended %s while it was suspended", run.State)
		case err == nil && run.Sandbox == "suspended":
			s.Log.Info("sandbox suspended", "run", id)
			return nil
		case err == nil && run.Sandbox == "suspend-failed":
			// Its starter gave the suspend up and the sandbox runs on (ORY-4005).
			return errors.New("the sandbox could not be suspended; its run's log says why")
		}
		select {
		case <-wait.Done():
			return fmt.Errorf("the sandbox was not suspended within %s", s.StartWait)
		case <-time.After(every):
		}
	}
}

// Resume asks the run to bring the same sandbox back, and answers its box
// at the address the run reports now.
func (s *Starter) Resume(ctx context.Context, f desk.BoxFor, held map[string]string) (*desk.Box, error) {
	id, token := held["run"], held["token"]
	if id == "" || token == "" {
		return nil, errors.New("no suspended sandbox run to resume")
	}
	if err := s.Runs.ResumeRun(ctx, id); err != nil {
		return nil, err
	}
	address, err := s.await(ctx, id)
	if err != nil {
		return nil, err
	}
	box, err := s.box(ctx, id, address, token)
	if err != nil {
		return nil, err
	}
	s.Log.Info("sandbox resumed", "run", id, "stage", f.Stage)
	return box, nil
}

// Rejoin answers the box of a sandbox whose run still runs, as a stopping
// Graft left it (GRF-1005): at the address the run reports now, with the
// token its workspace already holds. A run that ended has no sandbox.
func (s *Starter) Rejoin(ctx context.Context, f desk.BoxFor, held map[string]string) (*desk.Box, error) {
	id, token := held["run"], held["token"]
	if id == "" || token == "" {
		return nil, errors.New("no sandbox run to rejoin")
	}
	run, err := s.Runs.SandboxRun(ctx, id)
	if err != nil {
		return nil, err
	}
	if run.Over() || run.Sandbox == "suspended" {
		return nil, fmt.Errorf("the sandbox's run is %s, not running", run.State)
	}
	address, err := s.await(ctx, id)
	if err != nil {
		return nil, err
	}
	box, err := s.box(ctx, id, address, token)
	if err != nil {
		return nil, err
	}
	s.Log.Info("sandbox rejoined", "run", id, "stage", f.Stage)
	return box, nil
}

// Drop ends a suspended sandbox's run; its starter deletes the sandbox and
// every snapshot of it.
func (s *Starter) Drop(ctx context.Context, held map[string]string) error {
	if held["run"] == "" {
		return nil
	}
	return s.Runs.EndRun(ctx, held["run"], false, "the run that waited ended")
}
