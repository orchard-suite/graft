package claude

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// A keyed run belongs to the sandbox, not to whoever asked for it
// (GRF-1005). The engine runs it to its end with no caller connected,
// writes everything it prints to the key's run log beside the socket,
// and serves that log from any byte. A Graft that stops lets go of the
// run, and the next one reads on from the byte it had reached.

// ErrNoRun is an attach to a key with no run log: it never ran here.
var ErrNoRun = errors.New("claude code: no run under this key")

// followEvery is how often a reader of a running log looks for more.
const followEvery = 200 * time.Millisecond

// runLog is the file the key's newest run writes to.
func (e *Engine) runLog(key string) string {
	return filepath.Join(e.Dir, "runs", strings.NewReplacer("/", "_", "..", "_").Replace(key)+".log")
}

// Start runs a keyed prompt in the background, to its end, writing all it
// prints to the key's run log, which it starts afresh. A key that runs a
// prompt already is busy.
func (e *Engine) Start(r Request) error {
	if r.Key == "" {
		return errors.New("claude code: only a keyed run outlives its caller")
	}
	e.mu.Lock()
	if e.running == nil {
		e.running = map[string]chan struct{}{}
	}
	if e.running[r.Key] != nil {
		e.mu.Unlock()
		return ErrBusy
	}
	done := make(chan struct{})
	e.running[r.Key] = done
	e.mu.Unlock()
	finished := func() {
		e.mu.Lock()
		delete(e.running, r.Key)
		e.mu.Unlock()
		close(done)
	}
	p := e.runLog(r.Key)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		finished()
		return err
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		finished()
		return err
	}
	go func() {
		defer finished()
		defer f.Close()
		e.Run(context.Background(), r, f)
	}()
	return nil
}

// Follow copies the key's run log to out from byte from: what is there,
// then each line as the run writes it, until the run ends with its report.
// A run that ended before is read to its end at once. The run goes on
// whatever happens to the reader.
func (e *Engine) Follow(ctx context.Context, key string, from int64, out io.Writer) error {
	f, err := os.Open(e.runLog(key))
	if errors.Is(err, os.ErrNotExist) {
		return ErrNoRun
	}
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Seek(from, io.SeekStart); err != nil {
		return err
	}
	e.mu.Lock()
	done := e.running[key]
	e.mu.Unlock()
	for {
		if _, err := io.Copy(out, f); err != nil {
			return err
		}
		if done == nil {
			return nil
		}
		select {
		case <-done:
			// What the run wrote as it ended is read before Follow ends.
			_, err := io.Copy(out, f)
			return err
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(followEvery):
		}
	}
}

// startAndFollow starts a keyed run and follows it from its start; one it
// cannot start ends with a failed report.
func (e *Engine) startAndFollow(ctx context.Context, r Request, out io.Writer) error {
	if err := e.Start(r); err != nil {
		_, werr := io.WriteString(out, Report{End: EndFailed, Error: err.Error()}.line())
		return werr
	}
	return e.Follow(ctx, r.Key, 0, out)
}

// attach follows the key's run from byte from; a key with no run ends
// with a failed report that says so.
func (e *Engine) attach(ctx context.Context, key string, from int64, out io.Writer) error {
	err := e.Follow(ctx, key, from, out)
	if errors.Is(err, ErrNoRun) {
		_, werr := io.WriteString(out, Report{End: EndFailed, Error: fmt.Sprintf("%v: %s", err, key)}.line())
		return werr
	}
	return err
}
