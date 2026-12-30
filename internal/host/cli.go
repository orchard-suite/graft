package host

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const usage = `graft-runner --person <address> [--agent auto|t3-code|claude-code|scripted] [--dir <folder>] [--state <folder>] [--model <name>] [--effort <level>] [--instructions <file>] [--mcp-config <file>] [--idle <time>] [--work <time>]

The runner (ORC-0077): it speaks the host contract for one person, on
this computer. The hub's commands are read from its input, one JSON frame
to a line, and its replies and each conversation's events are written to
its output the same way. It runs only its own person's conversations,
each in an agent session of its own. When its input ends, a Claude Code
session ends with it. A thread of T3 Code goes on, and the next runner
goes on telling it from where this one stopped. When a new release
replaces its program, it ends the same way, once no Claude Code turn is
under way, so the host's listener starts the new one.

  --person  who the runner runs for, by sign-in address
  --agent   auto (the default): t3-code where T3 Code is on this
            machine, else claude-code. t3-code runs each conversation as
            a named thread of T3 Code, the app the person uses (ORC-0077
            point 5); claude-code runs the claude command as the person
            who started the runner; scripted is the agent the contract's
            suite runs against, which calls no model
  --dir     the folder Claude Code's sessions work in (the person's
            home); a T3 Code thread works where T3 Code puts it
  --state   where the runner keeps each conversation's session
            (~/.config/graft/runner)
  --model   the model to ask for when the hub names none (the person's
            own default)
  --effort  how hard the model thinks when the hub does not say (the
            model's own)
  --instructions
            a file whose words claude-code adds to the agent's own
            instructions in every session, as an agent's runner in a
            sandbox is handed its chat's (Sprout's evals run it so)
  --mcp-config
            MCP servers every claude-code session adds to its own, as
            Claude Code's --mcp-config JSON, in a file
  --idle    end a session no turn has run in for this long (15m; 0 never)
  --work    how long a command a turn left running keeps a Claude Code
            session from resting out (2h; 0 for as long as it takes). T3
            Code says itself when such work is over, so it has no limit
            there`

// Run is the runner as a command: its flags, then the contract on in
// and out.
func Run(args []string, in io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("graft-runner", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	person := fs.String("person", "", "")
	agent := fs.String("agent", "auto", "")
	dir := fs.String("dir", "", "")
	state := fs.String("state", "", "")
	model := fs.String("model", "", "")
	effort := fs.String("effort", "", "")
	instructions := fs.String("instructions", "", "")
	mcpConfig := fs.String("mcp-config", "", "")
	idle := fs.Duration("idle", 15*time.Minute, "")
	work := fs.Duration("work", 2*time.Hour, "")
	if err := fs.Parse(args); err != nil || *person == "" || fs.NArg() > 0 {
		return errors.New(usage)
	}
	home, err := os.UserHomeDir()
	if err != nil && (*dir == "" || *state == "") {
		return fmt.Errorf("no home folder to work in: %w", err)
	}
	if *dir == "" {
		*dir = home
	}
	if *state == "" {
		*state = filepath.Join(home, ".config", "graft", "runner")
	}
	h := &Host{Person: *person, Kept: &Kept{Dir: *state}, Idle: *idle, Work: *work, Program: program()}
	if *agent == "auto" {
		*agent = "claude-code"
		if _, _, err := findT3(); err == nil {
			*agent = "t3-code"
		}
	}
	switch *agent {
	case "t3-code":
		binary, t3home, err := findT3()
		if err != nil {
			return err
		}
		h.Agent = &T3Code{Binary: binary, Home: t3home, Model: *model}
	case "claude-code":
		binary, err := findClaude()
		if err != nil {
			return err
		}
		system := ""
		if *instructions != "" {
			b, err := os.ReadFile(*instructions)
			if err != nil {
				return fmt.Errorf("the instructions: %w", err)
			}
			system = string(b)
		}
		if *mcpConfig != "" {
			if _, err := os.Stat(*mcpConfig); err != nil {
				return fmt.Errorf("the MCP servers: %w", err)
			}
		}
		h.Agent = &ClaudeCode{Binary: binary, Dir: *dir, Model: *model, Effort: *effort, System: system, MCPConfig: *mcpConfig}
	case "scripted":
		h.Agent = &Scripted{Dir: *state, Tick: 2 * time.Millisecond, Later: scriptedLater(), Names: scriptedNames()}
	default:
		return errors.New(usage)
	}
	// Told to end, as when the computer shuts down, it ends as when its input
	// does: every conversation is written down first.
	quit, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	h.Quit = quit.Done()
	return h.Serve(in, out)
}

// program is the runner's own program on disk, through any link, or empty.
func program() string {
	p, err := os.Executable()
	if err != nil {
		return ""
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	return p
}

// scriptedNames are the abilities the scripted agent names, from
// GRAFT_SCRIPTED_CAN, by commas: none by default.
func scriptedNames() []string {
	var names []string
	for _, n := range strings.Split(os.Getenv("GRAFT_SCRIPTED_CAN"), ",") {
		if n = strings.TrimSpace(n); n != "" {
			names = append(names, n)
		}
	}
	return names
}

// scriptedLater is how long the scripted agent's left-running work takes:
// the contract's three seconds, or GRAFT_SCRIPTED_LATER for a quick run.
func scriptedLater() time.Duration {
	if d, err := time.ParseDuration(os.Getenv("GRAFT_SCRIPTED_LATER")); err == nil && d > 0 {
		return d
	}
	return 3 * time.Second
}
