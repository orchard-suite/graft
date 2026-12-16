package claude

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// A conversation's Claude Code keeps its sessions in the conversation's own
// folder, so they travel with it to the next sandbox. Its configuration is
// the image's: the instructions, settings, skills, commands, and plugins an
// estate installs where Claude Code reads them by default. carryConfig
// links each of those into the conversation's folder, so the agent loads
// the image's toolkit as it would on a laptop. What the image holds wins:
// a name the image ships is linked again at every start, so a conversation
// carried to a sandbox on a newer image reads the newer toolkit.

// ownConfig is the folder Claude Code reads where nothing moves it: the
// engine's own CLAUDE_CONFIG_DIR, else ~/.claude. Empty when there is no
// home to find it in.
func ownConfig() string {
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".claude")
}

// carryConfig links each entry of own into conv, in place of whatever conv
// holds at that name. An own folder that is missing carries nothing.
func carryConfig(own, conv string) error {
	if own == "" || filepath.Clean(own) == filepath.Clean(conv) {
		return nil
	}
	entries, err := os.ReadDir(own)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := os.MkdirAll(conv, 0o700); err != nil {
		return err
	}
	for _, e := range entries {
		from, at := filepath.Join(own, e.Name()), filepath.Join(conv, e.Name())
		if link, err := os.Readlink(at); err == nil && link == from {
			continue
		}
		if err := os.RemoveAll(at); err != nil {
			return err
		}
		if err := os.Symlink(from, at); err != nil {
			return err
		}
	}
	return nil
}
