package claude

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/orchard-suite/graft/internal/host"
)

// sandboxMemory is where a container reads its own memory (cgroup v2).
const sandboxMemory host.Memory = "/sys/fs/cgroup"

// commandsFirst is the kernel's word that a process goes before others
// when memory runs out: added to its size in thousandths of the memory. It
// is the most there is, since a cluster gives every process of a pod a word
// of its own (900 and up for one that asks for little), and a process may
// raise its word but never lower it.
const commandsFirst = "1000"

// spareAgent is the environment under which every shell command the agent
// runs, and all it starts, is killed for want of memory before the agent
// is. The kernel picks by size, and Claude Code is often the largest
// single process while a build of many small ones fills the sandbox: left
// alone, a build kills the agent that started it, and the turn with it.
// Bash reads the file BASH_ENV names before each command, and a process
// may always raise its own word. An image's own BASH_ENV is still read.
// SHLVL says another shell came before: Claude Code hands each command a
// socket for its input, which the first bash of all takes for a remote
// login, and then it reads no BASH_ENV.
func (e *Engine) spareAgent() ([]string, error) {
	if e.Dir == "" {
		return nil, nil
	}
	at := filepath.Join(e.Dir, "commands.sh")
	words := "{ echo " + commandsFirst + " > /proc/self/oom_score_adj; } 2>/dev/null || :\n"
	if own := os.Getenv("BASH_ENV"); own != "" && own != at {
		words += ". '" + strings.ReplaceAll(own, "'", `'\''`) + "'\n"
	}
	if err := os.MkdirAll(e.Dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(at, []byte(words), 0o644); err != nil {
		return nil, err
	}
	return []string{"BASH_ENV=" + at, "SHLVL=1"}, nil
}
