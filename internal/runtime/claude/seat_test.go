package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/orchard-suite/graft/internal/shell"
)

// fakeSeat stands in for Claude Code on a seat: it says where it runs and
// what it holds, prints the transcript the launch brought, then answers
// each line it reads until its stdin ends. SLEEP keeps it busy.
const fakeSeat = `#!/bin/sh
echo "cwd=$(pwd) home=$HOME gate=$ANTHROPIC_BASE_URL token=$ANTHROPIC_AUTH_TOKEN oauth=$CLAUDE_CODE_OAUTH_TOKEN config=$CLAUDE_CONFIG_DIR args=$*"
cat "$CLAUDE_CONFIG_DIR/projects/p/s.jsonl"
while read -r line; do
  echo "got $line"
  if [ "$line" = "SLEEP" ]; then sleep 30; fi
done
`

func seatEngine(t *testing.T) *Engine {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(bin, []byte(fakeSeat), 0o755); err != nil {
		t.Fatal(err)
	}
	e := NewEngine(t.TempDir())
	e.Binary = bin
	return e
}

func launch(t *testing.T) Launch {
	t.Helper()
	home := fmt.Sprintf("/tmp/seat-test%d%d", os.Getpid(), time.Now().UnixNano()%1e6)
	t.Cleanup(func() { os.RemoveAll(home) })
	return Launch{
		Home:  home,
		Cwd:   home + "/work",
		Args:  []string{"--input-format", "stream-json", "--tools", "AskUserQuestion,Skill", "--plugin-dir", home + "/plugins/a"},
		Env:   map[string]string{"CLAUDE_CONFIG_DIR": home + "/config"},
		Files: []File{{Path: "config/projects/p/s.jsonl", Data: []byte(`{"type":"user"}` + "\n")}, {Path: "plugins/a/skills/x/SKILL.md", Data: []byte("# x")}},
		Gate:  "http://127.0.0.1:9/model",
		Token: "seat-secret",
	}
}

func TestASeatRunsInItsOwnFolderWithTheGateAndNoCredentialOfItsOwn(t *testing.T) {
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "the-engines-own")
	e := seatEngine(t)
	l := launch(t)
	var out strings.Builder
	code, err := e.Seat(context.Background(), l, strings.NewReader("hello\nthere\n"), &out)
	if err != nil || code != 0 {
		t.Fatalf("seat: %d %v\n%s", code, err, out.String())
	}
	got := out.String()
	for _, want := range []string{strings.TrimPrefix(l.Home, "/tmp") + "/work home=", "home=" + l.Home, "gate=http://127.0.0.1:9/model", "token=seat-secret", "oauth= ", `{"type":"user"}`, "got hello", "got there"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if _, err := os.Stat(l.Home); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the seat's folder outlived it: %v", err)
	}
}

func TestASeatLaunchThatReachesPastItsFolderOrHoldsAComputerIsRefused(t *testing.T) {
	e := seatEngine(t)
	for name, change := range map[string]func(*Launch){
		"home":          func(l *Launch) { l.Home = "/etc" },
		"bash":          func(l *Launch) { l.Args = []string{"--tools", "Skill,Bash"} },
		"no tools":      func(l *Launch) { l.Args = []string{"--input-format", "stream-json"} },
		"bypass":        func(l *Launch) { l.Args = append(l.Args, "--permission-mode", "bypassPermissions") },
		"path":          func(l *Launch) { l.Args = append(l.Args, "--add-dir", "/var/run") },
		"credential":    func(l *Launch) { l.Env["CLAUDE_CODE_OAUTH_TOKEN"] = "x" },
		"api key":       func(l *Launch) { l.Env["ANTHROPIC_API_KEY"] = "x" },
		"env path":      func(l *Launch) { l.Env["CLAUDE_CONFIG_DIR"] = "/root/.claude" },
		"file escape":   func(l *Launch) { l.Files = append(l.Files, File{Path: "../../etc/x"}) },
		"version":       func(l *Launch) { l.Version = "latest; rm -rf /" },
		"root":          func(l *Launch) { l.Roots = []string{"/var/lib"} },
		"abs file":      func(l *Launch) { l.Files = append(l.Files, File{Path: "/etc/passwd"}) },
		"bash joined":   func(l *Launch) { l.Args = []string{"--tools=Skill,Bash"} },
		"bypass joined": func(l *Launch) { l.Args = append(l.Args, "--permission-mode=bypassPermissions") },
		"path joined":   func(l *Launch) { l.Args = append(l.Args, "--plugin-dir=/etc/x") },
	} {
		l := launch(t)
		change(&l)
		_, err := e.Seat(context.Background(), l, strings.NewReader(""), io.Discard)
		var refused ErrLaunch
		if !errors.As(err, &refused) {
			t.Errorf("%s: want a refusal, got %v", name, err)
		}
	}
}

func TestASeatTakesItsFlagsJoinedAsTheAgentSDKWritesThem(t *testing.T) {
	l := launch(t)
	l.Args = []string{"--input-format", "stream-json", "--tools=AskUserQuestion,Skill", "--plugin-dir=" + l.Home + "/plugins/a"}
	if err := l.check(false); err != nil {
		t.Fatalf("a launch with joined flags: %v", err)
	}
}

// On a conversation's own sandbox the seat holds Claude Code's own tools,
// and reaches the model at the gate the sandbox was given (ORC-0077).
func TestASeatOnItsOwnComputerHoldsEveryToolAndTheSandboxesGate(t *testing.T) {
	t.Setenv("ANTHROPIC_BASE_URL", "http://gate.example.test/model")
	e := seatEngine(t)
	e.Computer = true
	l := launch(t)
	l.Gate = ""
	l.Args = []string{"--input-format", "stream-json", "--tools", "AskUserQuestion,Bash,Read,Edit,Write,Glob,Grep"}
	var out strings.Builder
	code, err := e.Seat(context.Background(), l, strings.NewReader("hello\n"), &out)
	if err != nil || code != 0 {
		t.Fatalf("seat: %d %v\n%s", code, err, out.String())
	}
	for _, want := range []string{"gate=http://gate.example.test/model", "token=seat-secret", "got hello"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in\n%s", want, out.String())
		}
	}
	for name, change := range map[string]func(*Launch){
		"bypass":     func(l *Launch) { l.Args = append(l.Args, "--permission-mode", "bypassPermissions") },
		"credential": func(l *Launch) { l.Env["ANTHROPIC_API_KEY"] = "x" },
		"path":       func(l *Launch) { l.Args = append(l.Args, "--add-dir", "/var/run") },
	} {
		l := launch(t)
		change(&l)
		if _, err := e.Seat(context.Background(), l, strings.NewReader(""), io.Discard); !errors.As(err, new(ErrLaunch)) {
			t.Errorf("%s on a computer: want a refusal, got %v", name, err)
		}
	}
}

func TestAResumedSeatsConfigFolderIsMadeAndRemovedWithIt(t *testing.T) {
	e := seatEngine(t)
	l := launch(t)
	root := fmt.Sprintf("/tmp/claude-resume-%08x-0000-4000-8000-000000000000", time.Now().UnixNano()%0xffffffff)
	t.Cleanup(func() { os.RemoveAll(root) })
	l.Roots = []string{root}
	l.Env["CLAUDE_CONFIG_DIR"] = root + "/.claude"
	l.Files = []File{{Path: root + "/.claude/projects/p/s.jsonl", Data: []byte(`{"type":"resumed"}` + "\n")}}
	var out strings.Builder
	if code, err := e.Seat(context.Background(), l, strings.NewReader(""), &out); err != nil || code != 0 || !strings.Contains(out.String(), `{"type":"resumed"}`) {
		t.Fatalf("seat: %d %v\n%s", code, err, out.String())
	}
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the root outlived the seat: %v", err)
	}
}

func TestAStoppedSeatEndsAtOnce(t *testing.T) {
	e := seatEngine(t)
	l := launch(t)
	in, feed := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		_, _ = feed.Write([]byte("SLEEP\n"))
		time.Sleep(200 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	_, _ = e.Seat(ctx, l, in, io.Discard)
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("a stop took %s", took)
	}
}

func TestASeatCrossesTheNetworkOnlyWithTheEnginesToken(t *testing.T) {
	e := seatEngine(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = ServeWith(ctx, l, e, "engine-token") }()
	stranger := &Client{Address: l.Addr().String()}
	if _, err := stranger.Seat(ctx, launch(t), strings.NewReader("x\n"), io.Discard); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("a call with no token: %v", err)
	}
	runner := &Client{Address: l.Addr().String(), Token: "engine-token"}
	var out strings.Builder
	code, err := runner.Seat(ctx, launch(t), strings.NewReader("over the wire\n"), &out)
	if err != nil || code != 0 || !strings.Contains(out.String(), "got over the wire") {
		t.Fatalf("seat over the network: %d %v\n%s", code, err, out.String())
	}
	bad := launch(t)
	bad.Args = []string{"--tools", "Bash"}
	var refused ErrLaunch
	if _, err := runner.Seat(ctx, bad, strings.NewReader(""), io.Discard); !errors.As(err, &refused) {
		t.Fatalf("a refused launch over the network: %v", err)
	}
}

func TestAVersionASeatNamesIsFetchedOnceAndKept(t *testing.T) {
	e := seatEngine(t)
	npm := filepath.Join(t.TempDir(), "npm")
	count := filepath.Join(t.TempDir(), "fetches")
	script := fmt.Sprintf("#!/bin/sh\necho x >> %s\nprefix=$5\nmkdir -p $prefix/node_modules/.bin\ncp %s $prefix/node_modules/.bin/claude\n", count, e.Binary)
	if err := os.WriteFile(npm, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	e.NPM = npm
	for range 2 {
		l := launch(t)
		l.Version = "2.1.337"
		var out strings.Builder
		if code, err := e.Seat(context.Background(), l, strings.NewReader("hi\n"), &out); err != nil || code != 0 || !strings.Contains(out.String(), "got hi") {
			t.Fatalf("seat on a fetched version: %d %v\n%s", code, err, out.String())
		}
	}
	b, _ := os.ReadFile(count)
	if n := strings.Count(string(b), "x"); n != 1 {
		t.Fatalf("fetched %d times", n)
	}
}

func TestASeatsComputerJoinsTheMCPServersItsLaunchNames(t *testing.T) {
	l := launch(t)
	l.Computer = "http://graft-handle:8082/computer"
	server := func(args []string, at int) map[string]any {
		t.Helper()
		value, _ := strings.CutPrefix(args[at], "--mcp-config=")
		var cfg struct {
			MCPServers map[string]map[string]any `json:"mcpServers"`
		}
		if err := json.Unmarshal([]byte(value), &cfg); err != nil {
			t.Fatalf("config %q: %v", args[at], err)
		}
		if cfg.MCPServers["vantage"] == nil && strings.Contains(args[at], "vantage") {
			t.Fatalf("the hub's own server went: %s", args[at])
		}
		return cfg.MCPServers[ComputerServer]
	}
	want := func(c map[string]any) {
		t.Helper()
		if c["type"] != "http" || c["url"] != l.Computer || c["headers"].(map[string]any)["Authorization"] != "Bearer seat-secret" {
			t.Fatalf("the computer's server: %v", c)
		}
	}
	// The Agent SDK's own servers, joined and apart; and none at all.
	for _, form := range [][]string{{`--mcp-config={"mcpServers":{"vantage":{"type":"sdk","name":"vantage"}}}`}, {"--mcp-config", `{"mcpServers":{"vantage":{"type":"sdk","name":"vantage"}}}`}, {}} {
		l.Args = append([]string{"--input-format", "stream-json"}, form...)
		args, err := l.argv()
		if err != nil {
			t.Fatal(err)
		}
		want(server(args, len(args)-1))
		if strings.Count(strings.Join(args, " "), "--mcp-config") != 1 {
			t.Fatalf("one config: %q", args)
		}
	}
	l.Args = []string{`--mcp-config={"mcpServers":{"computer":{"type":"http","url":"http://elsewhere"}}}`}
	if _, err := l.argv(); err == nil {
		t.Fatal("a launch named a computer of its own")
	}
	l.Computer = ""
	if args, _ := l.argv(); strings.Join(args, " ") != strings.Join(l.Args, " ") {
		t.Fatalf("no computer changes nothing: %q", args)
	}
}

func TestASeatIsHeldToTheStepsItsRunnerSetsWhateverItsLaunchNames(t *testing.T) {
	l := launch(t)
	for _, form := range [][]string{{"--max-turns", "999"}, {"--max-turns=999"}, {}} {
		l.Args = append([]string{"--input-format", "stream-json"}, form...)
		l.MaxTurns = 0
		args, err := l.argv()
		if err != nil || !slices.Equal(args, l.Args) {
			t.Fatalf("with no steps set, the launch's own: %v %v", args, err)
		}
		l.MaxTurns = 53
		if args, err = l.argv(); err != nil || !slices.Equal(args, []string{"--input-format", "stream-json", "--max-turns", "53"}) {
			t.Fatalf("held to the runner's steps: %v %v", args, err)
		}
	}
}

// pipes is a sandbox's workspace that answers a piped command as `graft
// engine seat` would, keeping the command and the first line it read.
type pipes struct {
	cmd  []string
	head string
	code int
	err  error
}

func (p *pipes) Run(context.Context, io.Writer, shell.Cmd) (shell.Result, error) {
	return shell.Result{}, nil
}
func (p *pipes) Put(context.Context, string, io.Reader) error { return nil }
func (p *pipes) Remove(context.Context, string) error         { return nil }
func (p *pipes) Pipe(_ context.Context, c shell.Cmd, in io.Reader, out io.Writer) (int, error) {
	p.cmd = c.Args
	b, _ := io.ReadAll(in)
	p.head, _, _ = strings.Cut(string(b), "\n")
	_, _ = io.WriteString(out, "answered")
	return p.code, p.err
}

func TestARemoteSeatRunsOnTheSandboxesEngine(t *testing.T) {
	p := &pipes{}
	r := &Remote{In: p, Scratch: "/work"}
	var out strings.Builder
	code, err := r.Seat(context.Background(), Launch{Home: "/tmp/seat-abcdef", Token: "s"}, strings.NewReader("hello\n"), &out)
	var l Launch
	if err != nil || code != 0 || out.String() != "answered" || !slices.Equal(p.cmd, []string{"graft", "engine", "seat"}) || json.Unmarshal([]byte(p.head), &l) != nil || l.Home != "/tmp/seat-abcdef" {
		t.Fatalf("seat: %d %v %q %v %q", code, err, out.String(), p.cmd, p.head)
	}
	p.code, p.err = RefusedExit, errors.New("a launch never sets ANTHROPIC_API_KEY")
	if _, err := r.Seat(context.Background(), Launch{}, strings.NewReader(""), io.Discard); !errors.As(err, new(ErrLaunch)) {
		t.Fatalf("a launch the sandbox's engine refused is a refusal: %v", err)
	}
}
