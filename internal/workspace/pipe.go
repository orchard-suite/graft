package workspace

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/orchard-suite/graft/internal/shell"
)

// A pipe is one command whose input and output cross while it runs: a
// conversation's process, which reads the person's messages from its
// stdin and answers on its stdout as it goes (ORC-0077). The request's
// first line is the command, the rest of its body the command's stdin;
// the answer is its stdout as it comes, its exit code in a trailer, and
// the last of its stderr in another.

// stderrTrailer carries the last line of a piped command's stderr.
const stderrTrailer = "Graft-Stderr"

// pipe runs one command with its stdin and stdout crossing as they come.
func (s *Server) pipe(w http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(w)
	_ = rc.EnableFullDuplex()
	body := bufio.NewReaderSize(r.Body, 64<<10)
	head, err := body.ReadBytes('\n')
	var req runRequest
	if err == nil {
		err = json.Unmarshal(head, &req)
	}
	if err != nil || len(req.Args) == 0 {
		http.Error(w, "the first line is {dir, args}", http.StatusBadRequest)
		return
	}
	dir, err := s.path(req.Dir)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	cmd := exec.CommandContext(r.Context(), req.Args[0], req.Args[1:]...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), req.Env...)
	out := &flushWriter{w: w, ready: make(chan struct{})}
	errs := &lastLine{}
	cmd.Stdout, cmd.Stderr = out, errs
	stdin, err := cmd.StdinPipe()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Trailer", exitTrailer+", "+stderrTrailer)
	w.Header().Set("Content-Type", "application/octet-stream")
	if err := cmd.Start(); err != nil {
		http.Error(w, fmt.Sprintf("%s: %v", req.Args[0], err), http.StatusBadRequest)
		return
	}
	out.start()
	go func() {
		_, _ = io.Copy(stdin, body)
		_ = stdin.Close()
	}()
	code := 0
	if err := cmd.Wait(); err != nil {
		code = cmd.ProcessState.ExitCode()
		if code == 0 {
			code = -1
		}
	}
	w.Header().Set(exitTrailer, strconv.Itoa(code))
	w.Header().Set(stderrTrailer, errs.String())
}

// lastLine keeps the last line a command wrote that was not blank.
type lastLine struct{ b []byte }

func (l *lastLine) Write(p []byte) (int, error) {
	l.b = append(l.b, p...)
	if len(l.b) > 8<<10 {
		l.b = l.b[len(l.b)-(8<<10):]
	}
	return len(p), nil
}

func (l *lastLine) String() string {
	lines := strings.Split(strings.TrimSpace(string(l.b)), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// Pipe runs a command in the workspace with in as its stdin and its stdout
// copied to out as it comes, and answers its exit code. A command that
// ended other than with 0 answers the last line of its stderr as the
// error, when it wrote one.
func (c *Client) Pipe(ctx context.Context, cmd shell.Cmd, in io.Reader, out io.Writer) (int, error) {
	head, err := json.Marshal(runRequest{Dir: cmd.Dir, Env: cmd.Env, Args: cmd.Args})
	if err != nil {
		return -1, err
	}
	// The request ends with ctx only once its body's read returns, and a
	// read of in waits until its writer writes or closes. The body is fed
	// from in, and cut off when ctx ends.
	body, feed := io.Pipe()
	go func() {
		_, err := io.Copy(feed, io.MultiReader(strings.NewReader(string(head)+"\n"), in))
		_ = feed.CloseWithError(err)
	}()
	stop := context.AfterFunc(ctx, func() { _ = feed.CloseWithError(ctx.Err()) })
	defer stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL+"/pipe", body)
	if err != nil {
		return -1, err
	}
	c.auth(req)
	res, err := c.HTTP.Do(req)
	if err != nil {
		return -1, fmt.Errorf("workspace: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
		return -1, fmt.Errorf("workspace: %s: %s", res.Status, strings.TrimSpace(string(msg)))
	}
	if _, err := io.Copy(out, res.Body); err != nil {
		return -1, fmt.Errorf("workspace: %w", err)
	}
	code, err := strconv.Atoi(res.Trailer.Get(exitTrailer))
	if err != nil {
		return -1, fmt.Errorf("workspace: %s ended without an exit code", cmd.Args[0])
	}
	if why := res.Trailer.Get(stderrTrailer); code != 0 && why != "" {
		return code, errors.New(why)
	}
	return code, nil
}
