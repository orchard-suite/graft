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
	"syscall"

	"github.com/orchard-suite/graft/internal/runtime/claude"
)

const engineUsage = `graft engine serve | run | runner | unpack | stop | health

The agents' engine (GRF-4001): it runs Claude Code for each prompt, in this
container, behind the socket GRAFT_ENGINE_SOCKET.

  serve    answer the socket
  run      run the prompt read from stdin (a request as JSON), print what
           the agent does, and end with the run's report
  runner   run one conversation's runner on this sandbox's engine, for
           the shared host (ORC-0077): its start is stdin's first line,
           the rest the host contract's commands
  unpack   unpack the zstd tar on stdin into the folder it names
  stop     stop {"Key"} from stdin and every command it started
  health   say whether the engine answers`

// engineCommand is the engine's side: its socket, and the commands the
// workspace runs against it from beside it.
func engineCommand(args []string, in io.Reader, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(engineUsage)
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
		return claude.Serve(ctx, l, e)
	case "run":
		t := &lastWriter{}
		var r claude.Request
		if err := json.NewDecoder(in).Decode(&r); err != nil {
			return fmt.Errorf("engine run: the request: %w", err)
		}
		if err := c.Stream(ctx, r, io.MultiWriter(out, t)); err != nil {
			return err
		}
		switch t.end() {
		case claude.EndDone:
			return nil
		case claude.EndTimeout:
			os.Exit(124)
		}
		os.Exit(1)
	case "stop":
		var t struct{ Key string }
		if err := json.NewDecoder(in).Decode(&t); err != nil {
			return err
		}
		return c.Stop(ctx, t.Key)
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
	case "unpack":
		if len(args) != 2 {
			return errors.New("engine unpack: name the folder to unpack into")
		}
		return c.Unpack(ctx, args[1], in)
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
