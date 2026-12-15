package desk

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"github.com/orchard-suite/graft/internal/shell"
	"github.com/orchard-suite/graft/internal/vantage"
)

// A sandbox is throwaway (ORC-0077 point 9). A conversation is its words,
// which the hub keeps, and its files, which Graft packs when its sandbox
// ends and the hub keeps beside the conversation. The runner keeps its
// sessions and Claude Code its own under the work folder, so the pack
// carries the session too, and the next sandbox resumes it.

// keepWait is the longest a conversation's files may take to pack and
// send, or to come back and unpack.
const keepWait = 10 * time.Minute

// conversationState is where a conversation's runner and agent keep their
// own state in its sandbox: inside what the pack carries.
func (d *Desk) conversationState() string {
	return filepath.Join(d.cfg.WorkDir, ".conversation")
}

// packPath is where a conversation's pack waits in its sandbox, outside
// what the pack carries.
func (d *Desk) packPath() string {
	return filepath.Join(d.cfg.WorkDir, ".pack", "conversation.tar.zst")
}

// restoreFiles unpacks the files a conversation kept into its new
// sandbox; a conversation that kept none starts empty.
func (d *Desk) restoreFiles(ctx context.Context, id string, ws Workspace) error {
	ctx, cancel := context.WithTimeout(ctx, keepWait)
	defer cancel()
	pack, err := d.vantage.KeptFiles(ctx, id)
	if errors.Is(err, vantage.ErrNoKept) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read its kept files: %w", err)
	}
	defer pack.Close()
	if err := ws.Put(ctx, d.packPath(), pack); err != nil {
		return fmt.Errorf("put its kept files in its sandbox: %w", err)
	}
	if _, err := ws.Run(ctx, io.Discard, shell.Cmd{Dir: d.cfg.WorkDir, Args: []string{"sh", "-c", `tar -C "$1" --zstd -xf "$2" && rm -f "$2"`, "unpack", d.cfg.WorkDir, d.packPath()}}); err != nil {
		return fmt.Errorf("unpack its kept files: %w", err)
	}
	return nil
}

// keepFiles packs what is in a conversation's work folder, with its
// session, and the hub keeps it in place of what it kept before. The pack
// holds what is inside the folder, never the folder itself: a sandbox's
// user may not change the mode or the time of a work folder it does not
// own, and unpacking the folder's own entry would try.
func (d *Desk) keepFiles(ctx context.Context, id string, ws Workspace) error {
	ctx, cancel := context.WithTimeout(ctx, keepWait)
	defer cancel()
	if _, err := ws.Run(ctx, io.Discard, shell.Cmd{Dir: d.cfg.WorkDir, Args: []string{"sh", "-c", `mkdir -p "$(dirname "$2")" && cd "$1" && find . -mindepth 1 -maxdepth 1 ! -name .pack -print0 | tar --null -T - --zstd -cf "$2"`, "pack", d.cfg.WorkDir, d.packPath()}}); err != nil {
		return fmt.Errorf("pack its files: %w", err)
	}
	r, w := io.Pipe()
	go func() { _ = w.CloseWithError(ws.Get(ctx, d.packPath(), w)) }()
	err := d.vantage.KeepFiles(ctx, id, r)
	_ = r.CloseWithError(err)
	return err
}
