package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/orchard-suite/graft/internal/runtime/claude"
)

const engineUsage = `graft engine serve | seats | run | attach | seat | runner | tell | extend | load | stop | health

The agents' engine (GRF-4001): it runs Claude Code for each prompt, in this
container, behind the socket GRAFT_ENGINE_SOCKET.

  serve    answer the socket
  seats    answer Sprout's seats on GRAFT_SEAT_LISTEN, to the token in
           GRAFT_SEAT_TOKEN_FILE alone, with no sandbox (ORC-0071)
  run      run the prompt read from stdin (a request as JSON), print what
           the agent does, and end with the run's report; a keyed run
           goes on if this command ends
  attach   follow {"key","from"} from stdin: the key's run, from that
           byte of what it printed, to its report
  seat     run one Sprout turn on this sandbox's engine (ORC-0077): the
           launch is stdin's first line, the rest the process's input
  runner   run one conversation's runner on this sandbox's engine, for
           the shared host (ORC-0077): its start is stdin's first line,
           the rest the host contract's commands
  tell     hand {"Key","Words"} from stdin to a running session
  extend   move the time limit of {"key","seconds"} from stdin's running
           prompt by that many seconds, and print its new end
  load     print the engine's container's CPU used and memory held
  stop     stop {"Key"} from stdin and every command it started
  health   say whether the engine answers`

// engineCommand is the engine's side: its socket, and the commands the
// workspace runs against it from beside it.
func engineCommand(args []string, in io.Reader, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(engineUsage)
	}
	if args[0] == "seats" {
		return seatsCommand(out)
	}
	socket := os.Getenv("GRAFT_ENGINE_SOCKET")
	if socket == "" {
		return errors.New("GRAFT_ENGINE_SOCKET is unset: the engine's socket")
	}
	c := &claude.Client{Socket: socket}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	switch args[0] {
	case "serve":
		_ = os.Remove(socket)
		l, err := net.Listen("unix", socket)
		if err != nil {
			return err
		}
		defer l.Close()
		fmt.Fprintf(out, "engine: answering %s\n", socket)
		// An engine on a socket runs in a sandbox, or beside Graft in the
		// shared kind: either way it is its sessions' computer.
		e := claude.NewEngine(filepath.Dir(socket))
		e.Computer = true
		return claude.Serve(ctx, l, e)
	case "run", "attach":
		t := &lastWriter{}
		var err error
		if args[0] == "run" {
			var r claude.Request
			if err := json.NewDecoder(in).Decode(&r); err != nil {
				return fmt.Errorf("engine run: the request: %w", err)
			}
			err = c.Stream(ctx, r, io.MultiWriter(out, t))
		} else {
			var a claude.Attach
			if err := json.NewDecoder(in).Decode(&a); err != nil {
				return fmt.Errorf("engine attach: %w", err)
			}
			err = c.Attach(ctx, a, io.MultiWriter(out, t))
		}
		if err != nil {
			return err
		}
		switch t.end() {
		case claude.EndDone:
			return nil
		case claude.EndTimeout:
			os.Exit(124)
		}
		os.Exit(1)
	case "tell":
		var t struct{ Key, Words string }
		if err := json.NewDecoder(in).Decode(&t); err != nil {
			return err
		}
		return c.Tell(ctx, t.Key, t.Words)
	case "extend":
		var x claude.Extend
		if err := json.NewDecoder(in).Decode(&x); err != nil {
			return fmt.Errorf("engine extend: %w", err)
		}
		until, err := c.Extend(ctx, x.Key, time.Duration(x.Seconds)*time.Second)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(claude.Extended{Until: until})
	case "load":
		l, err := c.Load(ctx)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(l)
	case "stop":
		var t struct{ Key string }
		if err := json.NewDecoder(in).Decode(&t); err != nil {
			return err
		}
		return c.Stop(ctx, t.Key)
	case "seat":
		// One seat's turn on this sandbox's engine (ORC-0077): the launch
		// is the first line, the rest the process's stdin.
		body := bufio.NewReaderSize(in, 64<<10)
		head, err := body.ReadBytes('\n')
		var l claude.Launch
		if err == nil {
			err = json.Unmarshal(head, &l)
		}
		if err != nil {
			return fmt.Errorf("engine seat: the first line is the launch: %w", err)
		}
		code, err := c.Seat(ctx, l, body, out)
		var refused claude.ErrLaunch
		if errors.As(err, &refused) {
			fmt.Fprintln(os.Stderr, refused.Error())
			os.Exit(claude.RefusedExit)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err.Error())
		}
		if code != 0 || err != nil {
			os.Exit(max(code, 1))
		}
		return nil
	case "runner":
		// A conversation's runner on this sandbox's engine (ORC-0077): its
		// start is the first line, the rest the contract's commands.
		body := bufio.NewReaderSize(in, 64<<10)
		head, err := body.ReadBytes('\n')
		var s claude.RunnerStart
		if err == nil {
			err = json.Unmarshal(head, &s)
		}
		if err != nil {
			return fmt.Errorf("engine runner: the first line is the runner's start: %w", err)
		}
		return c.Runner(ctx, s, body, out)
	case "health":
		return c.Health(ctx)
	}
	return errors.New(engineUsage)
}

// lastWriter keeps the last line written to it: the run's report.
type lastWriter struct{ b []byte }

func (w *lastWriter) Write(p []byte) (int, error) {
	w.b = append(w.b, p...)
	if len(w.b) > 64<<10 {
		w.b = append(w.b[:0], w.b[len(w.b)-(64<<10):]...)
	}
	return len(p), nil
}

func (w *lastWriter) end() string {
	r, ok := claude.ReportOf(string(w.b))
	if !ok {
		return claude.EndFailed
	}
	return r.End
}

// seatsCommand answers Sprout's seats over the network: each turn runs in
// a folder of its own under /tmp, and the engine keeps only the Claude
// Code versions it fetched, under GRAFT_SEAT_DIR.
func seatsCommand(out io.Writer) error {
	listen, tokenFile := os.Getenv("GRAFT_SEAT_LISTEN"), os.Getenv("GRAFT_SEAT_TOKEN_FILE")
	if listen == "" || tokenFile == "" {
		return errors.New("GRAFT_SEAT_LISTEN and GRAFT_SEAT_TOKEN_FILE: where the seats' engine answers, and the token it takes")
	}
	token, err := os.ReadFile(tokenFile)
	if err != nil || len(strings.TrimSpace(string(token))) < 32 {
		return fmt.Errorf("the seats' engine token in %s must hold at least 32 characters: %v", tokenFile, err)
	}
	dir := os.Getenv("GRAFT_SEAT_DIR")
	if dir == "" {
		dir = filepath.Join(os.TempDir(), "graft-seats")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	l, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	defer l.Close()
	fmt.Fprintf(out, "engine: answering seats on %s\n", listen)
	return claude.ServeWith(ctx, l, claude.NewEngine(dir), strings.TrimSpace(string(token)))
}
