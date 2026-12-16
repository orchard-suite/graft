package claude

import (
	"bufio"
	"context"
	"errors"
	"io"
	"sync"
)

// ErrNoKept is an attach to a key no runner runs under: it ended while no
// caller was there.
var ErrNoKept = errors.New("no runner runs under that key")

// A release never stops a conversation (GRF-1005). A keyed runner runs in
// the engine, not in its caller: when the caller goes, as Graft's does
// when Graft stops, the runner and its turn go on, and holds what it says
// meanwhile. The next caller with its key attaches, takes what was held,
// and carries the runner's commands and frames from there. Only the
// sandbox's end ends a kept runner.

// heldMost is how much a kept runner holds of what it said with no caller:
// past it the oldest frames go, and the hub asks the runner for the events
// it missed by their number.
const heldMost = 8 << 20

// kept is a keyed runner while it runs.
type kept struct {
	mu sync.Mutex
	// in carries every caller's commands to the runner, a whole line at a
	// time.
	in *io.PipeWriter
	// out is the caller attached now, nil while none; caller counts
	// attaches, so a caller that goes lets go only of itself.
	out    io.Writer
	caller int
	// held is what the runner said while no caller took it, oldest first.
	held      [][]byte
	heldBytes int
	done      chan struct{}
	err       error
}

// Write is the runner's frames: to the caller, or held for the next.
func (k *kept) Write(p []byte) (int, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.out != nil {
		if _, err := k.out.Write(p); err == nil {
			return len(p), nil
		}
		k.out = nil
	}
	k.held = append(k.held, append([]byte(nil), p...))
	k.heldBytes += len(p)
	for k.heldBytes > heldMost && len(k.held) > 1 {
		k.heldBytes -= len(k.held[0])
		k.held = k.held[1:]
	}
	return len(p), nil
}

// attach makes out the runner's caller, first giving it what was held.
func (k *kept) attach(out io.Writer) int {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.caller++
	k.out = out
	for len(k.held) > 0 {
		if _, err := out.Write(k.held[0]); err != nil {
			k.out = nil
			break
		}
		k.heldBytes -= len(k.held[0])
		k.held = k.held[1:]
	}
	return k.caller
}

// detach lets go of caller, if it is still the one attached.
func (k *kept) detach(caller int) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.caller == caller {
		k.out = nil
	}
}

// Keeper keeps the keyed runners of one engine. Its zero value is ready.
type Keeper struct {
	mu   sync.Mutex
	kept map[string]*kept
}

// Run attaches the caller to the key's runner, starting it with run where
// none runs unless the start only attaches, and carries its commands and
// frames until the caller goes or the runner ends.
func (p *Keeper) Run(ctx context.Context, s RunnerStart, in io.Reader, out io.Writer, run func(RunnerStart, io.Reader, io.Writer) error) error {
	p.mu.Lock()
	k := p.kept[s.Key]
	if k == nil && s.Attach {
		p.mu.Unlock()
		return ErrNoKept
	}
	if k == nil {
		r, w := io.Pipe()
		k = &kept{in: w, done: make(chan struct{})}
		if p.kept == nil {
			p.kept = map[string]*kept{}
		}
		p.kept[s.Key] = k
		go func() {
			err := run(s, r, k)
			_ = r.CloseWithError(io.ErrClosedPipe)
			k.mu.Lock()
			k.err = err
			k.mu.Unlock()
			p.mu.Lock()
			if p.kept[s.Key] == k {
				delete(p.kept, s.Key)
			}
			p.mu.Unlock()
			close(k.done)
		}()
	}
	p.mu.Unlock()
	caller := k.attach(out)
	defer k.detach(caller)
	fed := make(chan struct{})
	go func() {
		defer close(fed)
		lines := bufio.NewScanner(in)
		lines.Buffer(make([]byte, 64<<10), 64<<20)
		for lines.Scan() {
			line := append(append(make([]byte, 0, len(lines.Bytes())+1), lines.Bytes()...), '\n')
			if _, err := k.in.Write(line); err != nil {
				return
			}
		}
	}()
	select {
	case <-k.done:
		k.mu.Lock()
		defer k.mu.Unlock()
		return k.err
	case <-fed:
	case <-ctx.Done():
	}
	return nil
}
