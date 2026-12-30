package desk

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/orchard-suite/graft/internal/runtime"
	"github.com/orchard-suite/graft/internal/runtime/claude"
	"github.com/orchard-suite/graft/internal/workspace"
)

// conversationBoxes opens a sandbox of its own for each conversation, and
// keeps what each was asked for, which ran a turn, and which were shut.
type conversationBoxes struct {
	// work, when set, is every sandbox's work folder, served as its
	// workspace and empty at each open, as a new sandbox's is.
	work   string
	mu     sync.Mutex
	asked  []BoxFor
	ran    []string
	closed []string
	// runners are the starts each runner was given.
	runners []claude.RunnerStart
	// tick is the scripted agent's pause between two pieces of an answer.
	tick time.Duration
	// keeper keeps keyed runners across their callers, as a sandbox's
	// engine does, and standing are the sandboxes not shut yet.
	keeper   claude.Keeper
	standing map[string]*Box
	// lost says each sandbox is lost: one that ends keeps nothing of its own.
	lost bool
}

// Rejoin finds a sandbox still standing again, as the sandbox service does
// after a Graft stops.
func (c *conversationBoxes) Rejoin(_ context.Context, f BoxFor, held map[string]string) (*Box, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	box := c.standing[held["run"]]
	if box == nil {
		return nil, fmt.Errorf("no sandbox %s stands", held["run"])
	}
	c.asked = append(c.asked, f)
	return box, nil
}

func (c *conversationBoxes) Open(_ context.Context, f BoxFor) (*Box, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asked = append(c.asked, f)
	id := fmt.Sprintf("box-%d", len(c.asked))
	var ws Workspace = noWorkspace{}
	closeWS := func() {}
	if c.work != "" {
		// The last sandbox may still write, so its folder is moved aside
		// whole, never emptied under it.
		if err := os.Rename(c.work, c.work+"-before-"+id); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		if err := os.MkdirAll(c.work, 0o755); err != nil {
			return nil, err
		}
		srv := httptest.NewServer((&workspace.Server{Root: c.work}).Handler())
		ws, closeWS = workspace.NewClient(srv.URL), srv.Close
	}
	lost := func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.lost }
	box := &Box{WS: ws, RT: boxEngine{c, id}, Run: id, Held: map[string]string{"run": id}, Lost: lost, Close: func(context.Context) {
		closeWS()
		c.mu.Lock()
		c.closed = append(c.closed, id)
		delete(c.standing, id)
		c.mu.Unlock()
	}}
	if c.standing == nil {
		c.standing = map[string]*Box{}
	}
	c.standing[id] = box
	return box, nil
}

func (c *conversationBoxes) seen() ([]BoxFor, []string, []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]BoxFor(nil), c.asked...), append([]string(nil), c.ran...), append([]string(nil), c.closed...)
}

// boxEngine is a sandbox's engine that runs a conversation's runner and
// says which sandbox ran it.
type boxEngine struct {
	c  *conversationBoxes
	id string
}

func (s boxEngine) Name() string                       { return "fake" }
func (s boxEngine) Stop(context.Context, string) error { return nil }
func (s boxEngine) Run(context.Context, runtime.Session, io.Writer) (runtime.Usage, error) {
	return runtime.Usage{}, nil
}

// conversationFixture is a desk whose conversations each run in a
// sandbox of their own.
func conversationFixture(t *testing.T) (*fixture, *conversationBoxes) {
	t.Helper()
	fx, _ := workFixture(t, true)
	boxes := &conversationBoxes{}
	fx.d.boxes = boxes
	return fx, boxes
}
