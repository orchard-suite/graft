package claude

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/orchard-suite/graft/internal/runtime"
)

// events are the event lines of a run's output, each event as text.
func events(t *testing.T, out string) []string {
	t.Helper()
	var got []string
	sc := bufio.NewScanner(strings.NewReader(out))
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		line, ok := strings.CutPrefix(sc.Text(), string(EventMark))
		if !ok {
			continue
		}
		var e Event
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("an event line is no event: %v: %s", err, line)
		}
		got = append(got, string(e.Event))
	}
	return got
}

func TestARunKeepsEveryEventWholeAndSweptOfSecrets(t *testing.T) {
	e, _ := engine(t)
	var out strings.Builder
	s := runtime.Session{Dir: t.TempDir(), Key: "graft-r1-build", Model: "claude-sonnet-5-5", Timeout: time.Minute, Prompt: "find the bug", Events: true}
	if _, err := (&Local{Engine: e}).Run(context.Background(), s, &out); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(events(t, out.String()), "\n")
	for _, want := range []string{
		`"text":"find the bug"`,               // the prompt, replayed
		`"input":{"command":"go test ./..."}`, // a tool call's whole input
		"a subagent's words",                  // a subagent's turn
		`"type":"tool_result"`,                // a tool's result
		"[removed: github-token]",             // swept
		`"inputTokens":100`,                   // each call's usage
	} {
		if !strings.Contains(all, want) {
			t.Errorf("the kept events lack %s:\n%s", want, all)
		}
	}
	if strings.Contains(all, "ghp_") {
		t.Error("a secret was kept")
	}
	if log := strings.Join(nonEvents(out.String()), "\n"); strings.Contains(log, "tool_result") {
		t.Errorf("an event reached the log's lines:\n%s", log)
	}
}

func nonEvents(out string) []string {
	var got []string
	for _, l := range strings.Split(out, "\n") {
		if !strings.HasPrefix(l, string(EventMark)) {
			got = append(got, l)
		}
	}
	return got
}

func TestAPrivateRunKeepsOnlyItsEventsShape(t *testing.T) {
	e, _ := engine(t)
	var out strings.Builder
	s := runtime.Session{Dir: t.TempDir(), Key: "graft-r1-job", Model: "claude-sonnet-5-5", Timeout: time.Minute, Prompt: "read my mail", Private: true, Events: true}
	if _, err := (&Local{Engine: e}).Run(context.Background(), s, &out); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(events(t, out.String()), "\n")
	for _, never := range []string{"read my mail", "go test", "a subagent's words", "the token is"} {
		if strings.Contains(all, never) {
			t.Errorf("a private run kept %q:\n%s", never, all)
		}
	}
	for _, want := range []string{`"name":"Bash"`, `"type":"tool_result"`, `"inputTokens":100`} {
		if !strings.Contains(all, want) {
			t.Errorf("a private run's shape lacks %s:\n%s", want, all)
		}
	}
}

func TestARunGivenMoreTimeEndsAtItsNewLimit(t *testing.T) {
	e, _ := engine(t)
	start := time.Now()
	go func() {
		time.Sleep(200 * time.Millisecond)
		if _, err := e.Extend("graft-r1-build", 400*time.Millisecond); err != nil {
			t.Error(err)
		}
	}()
	rep := e.Run(context.Background(), Request{Dir: t.TempDir(), Key: "graft-r1-build", Model: "claude-sonnet-5-5", Timeout: 500 * time.Millisecond, Prompt: "HANG"}, &strings.Builder{})
	if took := time.Since(start); rep.End != EndTimeout || took < 850*time.Millisecond {
		t.Errorf("ended %s after %s, want a timeout after its new limit", rep.End, took)
	}
	if _, err := e.Extend("graft-r1-build", time.Minute); err == nil {
		t.Error("more time for a run that ended")
	}
}

func TestTheEngineReadsItsContainersLoad(t *testing.T) {
	dir := t.TempDir()
	was := cgroupRoot
	cgroupRoot = dir
	t.Cleanup(func() { cgroupRoot = was })
	if _, err := readLoad(); err == nil {
		t.Error("a load read with no cgroup")
	}
	_ = os.WriteFile(filepath.Join(dir, "memory.current"), []byte("524288000\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "cpu.stat"), []byte("usage_usec 1234567\nuser_usec 1000000\n"), 0o600)
	l, err := readLoad()
	if err != nil || l.MemoryBytes != 524288000 || l.CPUMicros != 1234567 {
		t.Errorf("load %+v, %v", l, err)
	}
}
