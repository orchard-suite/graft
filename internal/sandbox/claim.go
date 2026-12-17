package sandbox

import (
	"context"
	"errors"
	"io"
	"net"
	"sync/atomic"

	"github.com/orchard-suite/graft/internal/shell"
	"github.com/orchard-suite/graft/internal/workspace"
)

// claim is the workspace of a ready sandbox at url, which holds token: one
// that holds no token yet takes this one. The workspace notes when the
// sandbox stops answering.
func claim(ctx context.Context, url, token, workDir string) (*watchedWorkspace, error) {
	ws := workspace.NewClient(url)
	ws.Token = token
	if _, err := ws.Run(ctx, io.Discard, shell.Cmd{Dir: workDir, Args: []string{"true"}}); err != nil {
		if err := ws.Claim(ctx, token); err != nil {
			return nil, err
		}
	}
	return &watchedWorkspace{Client: ws, lost: &atomic.Bool{}}, nil
}

// watchedWorkspace notes when the sandbox stops answering.
type watchedWorkspace struct {
	*workspace.Client
	lost *atomic.Bool
}

func (w *watchedWorkspace) Run(ctx context.Context, out io.Writer, c shell.Cmd) (shell.Result, error) {
	res, err := w.Client.Run(ctx, out, c)
	w.note(ctx, err)
	return res, err
}

func (w *watchedWorkspace) Pipe(ctx context.Context, c shell.Cmd, in io.Reader, out io.Writer) (int, error) {
	code, err := w.Client.Pipe(ctx, c, in, out)
	w.note(ctx, err)
	return code, err
}

// note marks the sandbox lost on a network error, unless the call ended
// because its context did: a stopping Graft's calls end that way, and
// their sandbox still stands for the next Graft.
func (w *watchedWorkspace) note(ctx context.Context, err error) {
	var net net.Error
	if ctx.Err() == nil && errors.As(err, &net) {
		w.lost.Store(true)
	}
}
