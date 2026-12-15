// Package shell runs commands for the pipeline, with their output copied to
// the job's log.
package shell

import (
	"fmt"
	"strings"
)

// Cmd describes one command. Env entries are added to the process
// environment; Stdin, when set, is fed to the process.
type Cmd struct {
	Dir   string
	Env   []string
	Stdin string
	Args  []string
}

// Result is what a finished command left behind.
type Result struct {
	Output   string
	ExitCode int
}

// Error is a command that exited non-zero.
type Error struct {
	Args []string
	Code int
	Tail string
}

func (e *Error) Error() string {
	return fmt.Sprintf("%s exited %d:\n%s", strings.Join(e.Args, " "), e.Code, e.Tail)
}

// Tail returns the last n bytes of s, cut at a line boundary.
func Tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[len(s)-n:]
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	return s
}
