package claude

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/orchard-suite/graft/internal/runtime"
)

// The test binary stands in for Claude Code when GRAFT_FAKE_CLAUDE names a
// file: it writes its arguments and its key there, and answers each user
// message it reads as Claude Code 2.1.331 does in stream-json, one result a
// message, with the usage of that message alone. A message that says SLOW
// takes a while; one that says REFUSED ends its turn as the gate's refusal
// does.
func TestMain(m *testing.M) {
	if file := os.Getenv("GRAFT_FAKE_CLAUDE"); file != "" {
		fakeClaude(file)
		return
	}
	os.Exit(m.Run())
}

func fakeClaude(file string) {
	args := strings.Join(os.Args[1:], " ")
	id := ""
	for i, a := range os.Args {
		if (a == "--session-id" || a == "--resume") && i+1 < len(os.Args) {
			id = os.Args[i+1]
		}
	}
	if id == "" {
		id = "00000000-0000-4000-8000-00000000000f"
	}
	f, _ := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	fmt.Fprintf(f, "args: %s\nkey: %s\nquiet: %s\n", args, os.Getenv("ANTHROPIC_AUTH_TOKEN"), os.Getenv("CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC"))
	if v := os.Getenv("DRIVE_URL"); v != "" {
		fmt.Fprintf(f, "served: %s %s\n", v, os.Getenv("DRIVE_TOKEN"))
	}
	emit := func(v any) {
		b, _ := json.Marshal(v)
		os.Stdout.Write(append(b, '\n'))
	}
	emit(map[string]any{"type": "system", "subtype": "init", "session_id": id, "model": "claude-sonnet-5-5"})
	replay := strings.Contains(args, "--replay-user-messages")
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		if replay {
			os.Stdout.Write(append(append([]byte{}, sc.Bytes()...), '\n'))
		}
		var msg struct {
			Message struct {
				Content []struct{ Text string } `json:"content"`
			} `json:"message"`
		}
		_ = json.Unmarshal(sc.Bytes(), &msg)
		words := msg.Message.Content[0].Text
		fmt.Fprintf(f, "read: %s\n", words)
		if strings.Contains(words, "SLOW") {
			time.Sleep(time.Second)
		}
		if strings.Contains(words, "HANG") {
			time.Sleep(time.Minute)
		}
		if strings.Contains(words, "REFUSED") {
			emit(map[string]any{"type": "result", "subtype": "success", "is_error": true, "num_turns": 1, "session_id": id,
				"result": "API Error: 400 Graft: this run's budget is spent: $1.60 of $1.60.", "model_usage_since_last_result": map[string]any{}})
			continue
		}
		emit(map[string]any{"type": "assistant", "parent_tool_use_id": nil, "message": map[string]any{"content": []map[string]any{
			{"type": "text", "text": "Reading: " + words},
			{"type": "tool_use", "name": "Bash", "input": map[string]string{"command": "go test ./..."}},
		}}})
		emit(map[string]any{"type": "assistant", "parent_tool_use_id": "toolu_1", "message": map[string]any{"content": []map[string]any{{"type": "text", "text": "a subagent's words"}}}})
		emit(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": []map[string]any{
			{"type": "tool_result", "tool_use_id": "toolu_1", "content": "ok, and the token is ghp_" + strings.Repeat("a", 36)}}}})
		emit(map[string]any{"type": "result", "subtype": "success", "is_error": false, "num_turns": 2, "session_id": id, "result": "Answered: " + words,
			"total_cost_usd": 99.0,
			"model_usage_since_last_result": map[string]any{"claude-sonnet-5-5": map[string]any{
				"inputTokens": 100, "outputTokens": 20, "cacheReadInputTokens": 1000, "cacheCreationInputTokens": 50, "costUSD": 0.25}}})
	}
	f.Close()
}

// engine is an engine whose Claude Code is the test binary, writing what
// it was given to the file it answers.
func engine(t *testing.T) (*Engine, string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "fake.log")
	t.Setenv("GRAFT_FAKE_CLAUDE", file)
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	e := NewEngine(t.TempDir())
	e.Binary = os.Args[0]
	return e, file
}

func read(t *testing.T, file string) string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestAPromptStreamsWhatTheAgentDoesAndEndsWithWhatItSpent(t *testing.T) {
	e, file := engine(t)
	l := &Local{Engine: e}
	var out strings.Builder
	use, err := l.Run(context.Background(), runtime.Session{Dir: t.TempDir(), Key: "graft-r1-investigate", Model: "claude-sonnet-5-5", MaxTurns: 40, Timeout: time.Minute, Token: "s3cret", Prompt: "find the bug"}, &out)
	if err != nil {
		t.Fatal(err)
	}
	want := runtime.Usage{From: runtime.FromRun, Model: "claude-sonnet-5-5", CostUSD: 0.25, Turns: 2, InputTokens: 100, OutputTokens: 20, CacheReadTokens: 1000, CacheCreationTokens: 50, Reason: "success"}
	use.Duration = 0
	if use != want {
		t.Errorf("usage %+v, want %+v", use, want)
	}
	got := out.String()
	for _, w := range []string{"Reading: find the bug\n", `» Bash {"command":"go test ./..."}`, "\nRun: {"} {
		if !strings.Contains(got, w) {
			t.Errorf("the run's output lacks %q:\n%s", w, got)
		}
	}
	if strings.Contains(got, "a subagent's words") {
		t.Error("a subagent's words reached the run's output")
	}
	args := read(t, file)
	for _, w := range []string{"-p --input-format stream-json --output-format stream-json --verbose --model claude-sonnet-5-5 --permission-mode bypassPermissions --max-turns 40 --session-id ", "key: s3cret\n", "quiet: 1\n"} {
		if !strings.Contains(args, w) {
			t.Errorf("Claude Code was started with %q, lacking %q", args, w)
		}
	}
	if strings.Contains(args, "apiKeyHelper") {
		t.Error("a session with its secret was given the gate's keyless helper")
	}
}

func TestAPrivateRunsLogNamesOnlyTheToolsItCalled(t *testing.T) {
	e, _ := engine(t)
	l := &Local{Engine: e}
	var out strings.Builder
	use, err := l.Run(context.Background(), runtime.Session{Dir: t.TempDir(), Key: "graft-r1-work", Model: "claude-sonnet-5-5", Timeout: time.Minute, Prompt: "find the bug", Private: true}, &out)
	if err != nil {
		t.Fatal(err)
	}
	if use.Reason != "success" {
		t.Errorf("a private run's usage was not read: %+v", use)
	}
	got := out.String()
	if !strings.Contains(got, "» Bash\n") {
		t.Errorf("the log does not name the tool called:\n%s", got)
	}
	for _, w := range []string{"Reading: find the bug", "go test"} {
		if strings.Contains(got, w) {
			t.Errorf("a private run's log holds %q:\n%s", w, got)
		}
	}
}

func TestALaterPromptResumesTheSessionByTheIdGraftKept(t *testing.T) {
	e, file := engine(t)
	l := &Local{Engine: e}
	s := runtime.Session{Dir: t.TempDir(), Key: "graft-r1-build", Model: "claude-sonnet-5-5", Timeout: time.Minute, Prompt: "build"}
	for range 2 {
		if _, err := l.Run(context.Background(), s, &strings.Builder{}); err != nil {
			t.Fatal(err)
		}
	}
	lines := strings.Split(read(t, file), "\n")
	var first, second string
	for _, line := range lines {
		if strings.HasPrefix(line, "args: ") {
			if first == "" {
				first = line
			} else {
				second = line
			}
		}
	}
	_, id, ok := strings.Cut(first, "--session-id ")
	id, _, _ = strings.Cut(id, " ")
	if !ok || len(id) != 36 {
		t.Fatalf("the first prompt named no session id: %q", first)
	}
	if !strings.Contains(second, "--resume "+id) || strings.Contains(second, "--session-id") {
		t.Fatalf("the second prompt did not resume %s: %q", id, second)
	}
	// An Ask keeps no session.
	if _, _, err := l.Ask(context.Background(), runtime.Session{Dir: t.TempDir(), Model: "claude-haiku-5-5", Timeout: time.Minute, Prompt: "sort it"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read(t, file), "--no-session-persistence") {
		t.Error("an Ask kept a session")
	}
}

func TestWordsToldReachTheRunningSessionAtItsNextTurn(t *testing.T) {
	e, file := engine(t)
	l := &Local{Engine: e}
	ctx := context.Background()
	key := "graft-r1-work"
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for !strings.Contains(readSoft(file), "read: SLOW work") {
			time.Sleep(10 * time.Millisecond)
		}
		if err := l.Tell(ctx, key, "the person says: shorter, please"); err != nil {
			t.Error(err)
		}
	}()
	var out strings.Builder
	use, err := l.Run(ctx, runtime.Session{Dir: t.TempDir(), Key: key, Model: "claude-sonnet-5-5", Timeout: time.Minute, Prompt: "SLOW work"}, &out)
	wg.Wait()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read(t, file), "read: the person says: shorter, please") || !strings.Contains(out.String(), "Reading: the person says: shorter, please") {
		t.Fatalf("the words never reached the run:\n%s", out.String())
	}
	// Both turns' usage is the run's, read from each result once.
	if use.Turns != 4 || use.InputTokens != 200 || use.CostUSD != 0.5 {
		t.Errorf("usage %+v: want two results' worth", use)
	}
	// Words for a session that runs nothing reach nobody, safely.
	if err := l.Tell(ctx, key, "too late"); err != nil {
		t.Fatal(err)
	}
}

func readSoft(file string) string {
	b, _ := os.ReadFile(file)
	return string(b)
}

func TestWithNoKeyClaudeCodeStartsOnTheGatesHelperAndNoLogin(t *testing.T) {
	e, file := engine(t)
	if _, err := (&Local{Engine: e}).Run(context.Background(), runtime.Session{Dir: t.TempDir(), Model: "claude-sonnet-5-5", Timeout: time.Minute, Prompt: "hi"}, &strings.Builder{}); err != nil {
		t.Fatal(err)
	}
	got := read(t, file)
	if !strings.Contains(got, `--settings {"apiKeyHelper":"echo graft-gate"}`) || !strings.Contains(got, "key: \n") {
		t.Fatalf("a keyless engine started Claude Code with: %s", got)
	}
	// A key in the engine's own environment stands.
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "from-the-pod")
	if _, err := (&Local{Engine: e}).Run(context.Background(), runtime.Session{Dir: t.TempDir(), Model: "claude-sonnet-5-5", Timeout: time.Minute, Prompt: "hi"}, &strings.Builder{}); err != nil {
		t.Fatal(err)
	}
	if last := read(t, file); strings.Count(last, "apiKeyHelper") != 1 || !strings.Contains(last, "key: from-the-pod\n") {
		t.Fatalf("the pod's key did not stand: %s", last)
	}
}

func TestATurnTheGateRefusedEndsTheRunInItsWords(t *testing.T) {
	e, _ := engine(t)
	_, err := (&Local{Engine: e}).Run(context.Background(), runtime.Session{Dir: t.TempDir(), Model: "claude-sonnet-5-5", Timeout: time.Minute, Prompt: "REFUSED"}, &strings.Builder{})
	if err == nil || !strings.Contains(err.Error(), "budget is spent") {
		t.Fatalf("err = %v", err)
	}
}

func TestARunPastItsTimeLimitIsStoppedAndSaysSo(t *testing.T) {
	e, _ := engine(t)
	start := time.Now()
	_, err := (&Local{Engine: e}).Run(context.Background(), runtime.Session{Dir: t.TempDir(), Key: "k", Model: "claude-sonnet-5-5", Timeout: 300 * time.Millisecond, Prompt: "HANG"}, &strings.Builder{})
	if err != runtime.ErrTimeout || time.Since(start) > 10*time.Second {
		t.Fatalf("err = %v after %s", err, time.Since(start))
	}
}

func TestAStopEndsTheRunningPrompt(t *testing.T) {
	e, file := engine(t)
	l := &Local{Engine: e}
	go func() {
		for !strings.Contains(readSoft(file), "read: HANG") {
			time.Sleep(10 * time.Millisecond)
		}
		_ = l.Stop(context.Background(), "k")
	}()
	start := time.Now()
	_, err := l.Run(context.Background(), runtime.Session{Dir: t.TempDir(), Key: "k", Model: "claude-sonnet-5-5", Timeout: time.Minute, Prompt: "HANG"}, &strings.Builder{})
	if err == nil || !strings.Contains(err.Error(), "stopped") || time.Since(start) > 10*time.Second {
		t.Fatalf("err = %v after %s", err, time.Since(start))
	}
}

func TestTheEnginesSocketServesARunTellAndStop(t *testing.T) {
	e, file := engine(t)
	socket := filepath.Join(os.TempDir(), fmt.Sprintf("graft-engine-%d.sock", os.Getpid()))
	t.Cleanup(func() { os.Remove(socket) })
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = Serve(ctx, l, e) }()
	c := &Client{Socket: socket}
	if err := c.Health(ctx); err != nil {
		t.Fatal(err)
	}
	go func() {
		for !strings.Contains(readSoft(file), "read: SLOW") {
			time.Sleep(10 * time.Millisecond)
		}
		_ = c.Tell(ctx, "k", "more")
	}()
	var out strings.Builder
	use, err := c.Run(ctx, runtime.Session{Dir: t.TempDir(), Key: "k", Model: "claude-sonnet-5-5", Timeout: time.Minute, Prompt: "SLOW"}, &out)
	if err != nil || use.Turns != 4 || !strings.Contains(out.String(), "Reading: more") {
		t.Fatalf("over the socket: %+v %v\n%s", use, err, out.String())
	}
	answer, _, err := c.Ask(ctx, runtime.Session{Dir: t.TempDir(), Model: "claude-haiku-5-5", Timeout: time.Minute, Prompt: "sort it"})
	if err != nil || answer != "Answered: sort it" {
		t.Fatalf("ask: %q %v", answer, err)
	}
	if err := c.Stop(ctx, "nobody"); err != nil {
		t.Fatal(err)
	}
}

func TestTheAgentIsToldWhereEachServedToolIs(t *testing.T) {
	e, file := engine(t)
	s := runtime.Session{Dir: t.TempDir(), Model: "claude-sonnet-5-5", Timeout: time.Minute, Prompt: "hi",
		Env: map[string]string{"DRIVE_URL": "http://gate/serve/files", "DRIVE_TOKEN": "s3cret"}}
	if _, err := (&Local{Engine: e}).Run(context.Background(), s, &strings.Builder{}); err != nil {
		t.Fatal(err)
	}
	if got := read(t, file); !strings.Contains(got, "served: http://gate/serve/files s3cret\n") {
		t.Fatalf("the agent was not told: %s", got)
	}
}
