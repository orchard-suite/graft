package host

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

const usage = `graft-runner --person <address> [--agent claude-code|scripted] [--dir <folder>] [--state <folder>] [--model <name>] [--idle <time>]

The runner (ORC-0077): it speaks the host contract for one person, on
this computer. The hub's commands are read from its input, one JSON frame
to a line, and its replies and each conversation's events are written to
its output the same way. It runs only its own person's conversations,
each in an agent session of its own, and ends them when its input ends.

  --person  who the runner runs for, by sign-in address
  --agent   claude-code, the claude command on this machine as the person
            who started the runner; or scripted, the agent the contract's
            suite runs against, which calls no model
  --dir     the folder the sessions work in (the person's home)
  --state   where the runner keeps each conversation's session
            (~/.config/graft/runner)
  --model   the model to ask Claude Code for (the person's own default)
  --idle    end a session no turn has run in for this long (15m; 0 never)`

// Run is the runner as a command: its flags, then the contract on in
// and out.
func Run(args []string, in io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("graft-runner", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	person := fs.String("person", "", "")
	agent := fs.String("agent", "claude-code", "")
	dir := fs.String("dir", "", "")
	state := fs.String("state", "", "")
	model := fs.String("model", "", "")
	idle := fs.Duration("idle", 15*time.Minute, "")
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
	h := &Host{Person: *person, Kept: &Kept{Dir: *state}, Idle: *idle}
	switch *agent {
	case "claude-code":
		binary, err := findClaude()
		if err != nil {
			return err
		}
		h.Agent = &ClaudeCode{Binary: binary, Dir: *dir, Model: *model}
	case "scripted":
		h.Agent = &Scripted{Dir: *state, Tick: 2 * time.Millisecond, Later: scriptedLater()}
	default:
		return errors.New(usage)
	}
	return h.Serve(in, out)
}

// scriptedLater is how long the scripted agent's left-running work takes:
// the contract's three seconds, or GRAFT_SCRIPTED_LATER for a quick run.
func scriptedLater() time.Duration {
	if d, err := time.ParseDuration(os.Getenv("GRAFT_SCRIPTED_LATER")); err == nil && d > 0 {
		return d
	}
	return 3 * time.Second
}
