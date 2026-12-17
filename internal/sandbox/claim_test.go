package sandbox

import (
	"context"
	"io"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/orchard-suite/graft/internal/shell"
	"github.com/orchard-suite/graft/internal/workspace"
)

// A sandbox whose pipe ended because Graft stopped still stands: the next
// Graft picks its conversation up, so it is not lost.
func TestAStoppedPipeDoesNotLoseItsSandbox(t *testing.T) {
	root := t.TempDir()
	srv := httptest.NewServer((&workspace.Server{Root: root}).Handler())
	t.Cleanup(srv.Close)
	w := &watchedWorkspace{Client: workspace.NewClient(srv.URL), lost: &atomic.Bool{}}
	ctx, cancel := context.WithCancel(context.Background())
	in, feed := io.Pipe()
	defer feed.Close()
	go func() {
		time.Sleep(200 * time.Millisecond)
		cancel()
	}()
	if _, err := w.Pipe(ctx, shell.Cmd{Dir: root, Args: []string{"sh", "-c", "cat >/dev/null"}}, in, io.Discard); err == nil {
		t.Fatal("a pipe its context ended answers an error")
	}
	if w.lost.Load() {
		t.Fatal("a pipe Graft stopped marked its sandbox lost")
	}
}

// A sandbox that stops answering is lost.
func TestAnUnansweredPipeLosesItsSandbox(t *testing.T) {
	srv := httptest.NewServer(nil)
	url := srv.URL
	srv.Close()
	w := &watchedWorkspace{Client: workspace.NewClient(url), lost: &atomic.Bool{}}
	if _, err := w.Pipe(context.Background(), shell.Cmd{Args: []string{"true"}}, io.MultiReader(), io.Discard); err == nil {
		t.Fatal("a pipe to no sandbox answers an error")
	}
	if !w.lost.Load() {
		t.Fatal("a sandbox that does not answer is lost")
	}
}
