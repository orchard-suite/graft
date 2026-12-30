package host

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Memory is the memory of the container a session runs in, as the kernel
// counts it (cgroup v2) in the folder it names. Empty reads nothing, as on
// a person's own machine.
//
// A container under a virtual machine is not killed whole when it passes
// its ceiling: the kernel kills one process, the rest go on, and the
// cluster is told nothing. So the runner reads the count itself.
type Memory string

// kills is how many processes the kernel killed here for want of memory.
func (m Memory) kills() int {
	for _, line := range strings.Split(m.read("memory.events"), "\n") {
		if n, ok := strings.CutPrefix(line, "oom_kill "); ok {
			v, _ := strconv.Atoi(n)
			return v
		}
	}
	return 0
}

// ceiling is the most the container may hold, in bytes; zero for none.
func (m Memory) ceiling() float64 {
	v, _ := strconv.ParseFloat(m.read("memory.max"), 64)
	return v
}

func (m Memory) read(name string) string {
	if m == "" {
		return ""
	}
	b, _ := os.ReadFile(filepath.Join(string(m), name))
	return strings.TrimSpace(string(b))
}

// CeilingWhy is what a person reads when their conversation's agent was
// killed because its sandbox passed its memory ceiling, in bytes.
func CeilingWhy(ceiling float64) string {
	most := ""
	if ceiling > 0 {
		most = fmt.Sprintf(" of %.3g GB", ceiling/(1<<30))
	}
	return "The sandbox used all its memory" + most + ", so the agent in it was stopped. Its files are kept. Resume it, or send a message, and it goes on in a fresh sandbox."
}
