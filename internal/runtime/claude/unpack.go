package claude

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"strings"

	"github.com/orchard-suite/graft/internal/shell"
)

// Files unpacked into a memory-backed work folder count against the
// container that writes them. The engine's container is the one sized for
// the agent's work, so the engine unpacks a conversation's kept files, and
// it reads the pack as it arrives: a pack laid down first would take room
// beside what comes out of it.

// Unpack unpacks a zstd tar into dir as it is read.
func (e *Engine) Unpack(ctx context.Context, dir string, pack io.Reader) error {
	var errs bytes.Buffer
	cmd := exec.CommandContext(ctx, "tar", "-C", dir, "--zstd", "-xf", "-")
	cmd.Stdin, cmd.Stderr = pack, &errs
	if err := cmd.Run(); err != nil {
		// One line, since it crosses back as a command's last one.
		return fmt.Errorf("tar: %w: %s", err, strings.Join(strings.Fields(shell.Tail(errs.String(), 1000)), " "))
	}
	return nil
}

// Unpack unpacks a zstd tar into dir in this process's engine.
func (l *Local) Unpack(ctx context.Context, dir string, pack io.Reader) error {
	return l.Engine.Unpack(ctx, dir, pack)
}

// serveUnpack unpacks the request's body into the folder it names.
func serveUnpack(w http.ResponseWriter, r *http.Request, e *Engine) {
	dir := r.URL.Query().Get("dir")
	if dir == "" {
		http.Error(w, "name the folder to unpack into", http.StatusBadRequest)
		return
	}
	if err := e.Unpack(r.Context(), dir, r.Body); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Unpack has the engine unpack a zstd tar into dir.
func (c *Client) Unpack(ctx context.Context, dir string, pack io.Reader) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://engine/unpack?dir="+url.QueryEscape(dir), pack)
	if err != nil {
		return err
	}
	resp, err := c.http().Do(req)
	if err != nil {
		return fmt.Errorf("claude code: no engine to unpack with: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return fmt.Errorf("claude code engine /unpack: %s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	return nil
}

// Unpack has the sandbox's own engine unpack a zstd tar into dir, through
// `graft engine unpack`, which reads it from its input.
func (c *Remote) Unpack(ctx context.Context, dir string, pack io.Reader) error {
	p, ok := c.In.(Pipes)
	if !ok {
		return errors.New("claude code: this sandbox's workspace cannot pipe a pack")
	}
	code, err := p.Pipe(ctx, shell.Cmd{Dir: c.Scratch, Args: []string{"graft", "engine", "unpack", dir}}, pack, io.Discard)
	if err == nil && code != 0 {
		return fmt.Errorf("graft engine unpack exited %d", code)
	}
	return err
}
