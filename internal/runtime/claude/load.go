package claude

import (
	"bufio"
	"errors"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/orchard-suite/graft/internal/runtime"
)

// ErrNoLoad is a load asked of an engine that cannot read its own: one not
// in a container with cgroup v2 at its root.
var ErrNoLoad = errors.New("the engine cannot read its container's CPU and memory here")

// cgroupRoot is where a container sees its own cgroup.
var cgroupRoot = "/sys/fs/cgroup"

// readLoad reads the engine's container: the CPU it has used and the memory
// it holds now. The agent and every command it starts run in it.
func readLoad() (runtime.Load, error) {
	mem, err := os.ReadFile(cgroupRoot + "/memory.current")
	if err != nil {
		return runtime.Load{}, ErrNoLoad
	}
	f, err := os.Open(cgroupRoot + "/cpu.stat")
	if err != nil {
		return runtime.Load{}, ErrNoLoad
	}
	defer f.Close()
	l := runtime.Load{At: time.Now().UTC()}
	if l.MemoryBytes, err = strconv.ParseInt(strings.TrimSpace(string(mem)), 10, 64); err != nil {
		return runtime.Load{}, ErrNoLoad
	}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "usage_usec "); ok {
			l.CPUMicros, err = strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			if err != nil {
				return runtime.Load{}, ErrNoLoad
			}
			return l, nil
		}
	}
	return runtime.Load{}, ErrNoLoad
}
