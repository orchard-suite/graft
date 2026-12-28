package claude

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// PluginRepository is a repository whose top folder is a plugin.
type PluginRepository struct {
	URL string `json:"url"`
	// Ref is the branch or tag to load; empty is the default branch.
	Ref string `json:"ref,omitempty"`
}

// pluginWait is how long one plugin's fetch may hold a session's start.
const pluginWait = 20 * time.Second

// fetchPlugins fetches each plugin with the conversation's own git, which
// reaches the forge as its person, and answers the folders that hold one.
// They are fetched again at each start and never kept with the
// conversation, so one a person may read no longer is gone from their next
// session. One that does not come is left out with a line in the log: the
// person may not read it, or has not signed in at the forge.
func fetchPlugins(secret string, from []PluginRepository, vars []string) []string {
	if len(from) == 0 {
		return nil
	}
	dir, err := ownDir("graft-plugins", secret)
	if err != nil {
		slog.Warn("a conversation starts without its template's plugins", "error", err)
		return nil
	}
	got := make([]string, len(from))
	var wait sync.WaitGroup
	for i, p := range from {
		at := filepath.Join(dir, strconv.Itoa(i))
		wait.Go(func() {
			if why := fetchPlugin(p, at, vars); why != "" {
				_ = os.RemoveAll(at)
				slog.Warn("a conversation starts without a plugin", "repository", p.URL, "why", why)
				return
			}
			got[i] = at
		})
	}
	wait.Wait()
	var out []string
	for _, at := range got {
		if at != "" {
			out = append(out, at)
		}
	}
	return out
}

// fetchPlugin puts p's plugin in the folder at, or says why not.
func fetchPlugin(p PluginRepository, at string, vars []string) string {
	if err := os.RemoveAll(at); err != nil {
		return err.Error()
	}
	ctx, stop := context.WithTimeout(context.Background(), pluginWait)
	defer stop()
	args := []string{"clone", "--quiet", "--depth", "1"}
	if p.Ref != "" {
		args = append(args, "--branch", p.Ref)
	}
	cmd := exec.CommandContext(ctx, "git", append(args, "--", p.URL, at)...)
	cmd.Env = append(append([]string(nil), vars...), "GIT_TERMINAL_PROMPT=0")
	cmd.WaitDelay = time.Second
	said, err := cmd.CombinedOutput()
	switch {
	case ctx.Err() != nil:
		return "the forge did not answer in " + pluginWait.String()
	case err != nil:
		return strings.TrimSpace(string(said) + " " + err.Error())
	}
	if _, err := os.Stat(filepath.Join(at, ".claude-plugin", "plugin.json")); err != nil {
		return "the repository holds no plugin: " + err.Error()
	}
	return ""
}
