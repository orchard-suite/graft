package claude

import (
	"bufio"
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// A seat's turn is Claude Code started by the hub's Agent SDK and run here
// (ORC-0071): the SDK keeps everything Sprout is, the tools, the cards,
// the limits, and the transcript, and speaks to the process over its
// stdin and stdout, which cross to the hub as they are. The engine runs
// it in a folder of its own with no computer: the built-in tools a launch
// may name need none, no path it names leaves its folder, it holds no
// credential but the seat's secret for the gate, and the folder goes when
// it ends. Where the runner gives the seat a computer, it is Graft's own
// tools, served at the gate under the same secret (GRF-1004): the engine
// adds them to the process's MCP servers as the server named computer.

// Launch is what the hub asks the engine to start for one turn.
type Launch struct {
	// Version is the Claude Code version the hub's SDK speaks. The engine
	// runs that version, kept once fetched; empty runs its own.
	Version string `json:"version"`
	// Home is the folder the SDK made the turn's files under, by its
	// absolute path, which the engine makes again here so every path the
	// arguments and the transcript name holds.
	Home string `json:"home"`
	// Roots are the other folders the SDK made for the turn, which the
	// engine makes too and removes with Home: the one it resumes a
	// transcript into is /tmp/claude-resume-<uuid>.
	Roots []string `json:"roots,omitempty"`
	// Cwd is Claude Code's working folder, inside Home.
	Cwd  string            `json:"cwd"`
	Args []string          `json:"args"`
	Env  map[string]string `json:"env"`
	// Files are what the SDK wrote before the start: the resumed
	// transcript, and the skills' plugin folders. A path is absolute,
	// inside Home or a root, or relative to Home.
	Files []File `json:"files"`
	// Gate and Token are the model's door and the seat's secret for it.
	// The runner sets them; a launch from the hub never carries them.
	Gate  string `json:"gate,omitempty"`
	Token string `json:"token,omitempty"`
	// Computer is the address of the seat's computer tools at the gate,
	// which take the same secret; empty gives the seat none. The runner
	// sets it too.
	Computer string `json:"computer,omitempty"`
	// MaxTurns is the most steps the process may take, when the hub sent
	// its turn to the background on a budget (ORC-0071 point 6); 0 holds it
	// to none. The runner sets it, in place of any the launch names.
	MaxTurns int `json:"max_turns,omitempty"`
}

// ComputerServer is the MCP server a seat's computer tools come from, so
// Claude Code names them mcp__computer__<tool>.
const ComputerServer = "computer"

// File is one file under a launch's Home.
type File struct {
	Path string `json:"path"`
	Data []byte `json:"data"`
}

// SeatTools are the built-in tools a seat may hold: none needs a computer.
// A computer comes as Graft's own tools, behind the gate (GRF-1004).
var SeatTools = []string{"AskUserQuestion", "ExitPlanMode", "TodoWrite", "Agent", "Skill", "WebSearch", "WebFetch"}

// ErrLaunch is a launch the engine refuses, with why.
type ErrLaunch string

func (e ErrLaunch) Error() string { return string(e) }

var (
	seatHome = regexp.MustCompile(`^/tmp/seat-[A-Za-z0-9_-]{6,64}$`)
	seatRoot = regexp.MustCompile(`^/tmp/claude-resume-[0-9a-f-]{36}$`)
	version  = regexp.MustCompile(`^[0-9]{1,4}\.[0-9]{1,4}\.[0-9]{1,6}$`)
	// unsafeEnv are names a launch never sets: a credential, or what
	// changes how the process itself loads.
	unsafeEnv = regexp.MustCompile(`(?i)(^ANTHROPIC_|^AWS_|^GOOGLE_|^AZURE_|TOKEN|SECRET|PASSWORD|_KEY$|^NODE_|^LD_|^DYLD_|^PATH$|^HOME$|^SHELL$|^BASH_ENV$|^ENV$)`)
)

// check says why the engine refuses a launch, or nothing. On a computer
// the seat may name any built-in tool: the sandbox is the fence.
func (l Launch) check(computer bool) error {
	inHome := func(p string) bool {
		p = filepath.Clean(p)
		for _, root := range append([]string{l.Home}, l.Roots...) {
			if p == root || strings.HasPrefix(p, root+"/") {
				return true
			}
		}
		return false
	}
	for _, root := range l.Roots {
		if !seatRoot.MatchString(root) {
			return ErrLaunch("a root is a folder /tmp/claude-resume-<uuid>")
		}
	}
	switch {
	case !seatHome.MatchString(l.Home):
		return ErrLaunch("home is a folder /tmp/seat-<id>")
	case !inHome(l.Cwd) || !filepath.IsAbs(l.Cwd):
		return ErrLaunch("cwd is inside home")
	case l.Version != "" && !version.MatchString(l.Version):
		return ErrLaunch("version is Claude Code's, as 2.1.300")
	}
	// A flag may carry its value after "=", as the Agent SDK writes
	// --tools: each is read as the flag and its value, so a check of
	// either holds in both forms.
	var args []string
	for _, a := range l.Args {
		if flag, value, ok := strings.Cut(a, "="); ok && strings.HasPrefix(flag, "--") {
			args = append(args, flag, value)
			continue
		}
		args = append(args, a)
	}
	tools := ""
	for i, a := range args {
		next := ""
		if i+1 < len(args) {
			next = args[i+1]
		}
		switch {
		case a == "--dangerously-skip-permissions" || a == "--allow-dangerously-skip-permissions":
			return ErrLaunch("a seat asks before every tool its hub has not given")
		case a == "--permission-mode" && next == "bypassPermissions":
			return ErrLaunch("a seat asks before every tool its hub has not given")
		case a == "--tools":
			tools = next
		case strings.HasPrefix(a, "/") && !inHome(a):
			return ErrLaunch("every path a launch names is inside home: " + a)
		}
	}
	if tools == "" && !slices.Contains(args, "--tools") {
		return ErrLaunch("a launch names its built-in tools with --tools")
	}
	for _, t := range strings.Split(tools, ",") {
		if t = strings.TrimSpace(t); t != "" && !computer && !slices.Contains(SeatTools, t) {
			return ErrLaunch("a seat's computer is Graft's tools, never a built-in one, so not " + t)
		}
	}
	for name, value := range l.Env {
		if unsafeEnv.MatchString(name) {
			return ErrLaunch("a launch never sets " + name)
		}
		if strings.HasPrefix(value, "/") && !inHome(value) {
			return ErrLaunch("every path a launch names is inside home: " + name)
		}
	}
	for _, f := range l.Files {
		if p := l.filePath(f); !inHome(p) || p == l.Home || slices.Contains(l.Roots, p) {
			return ErrLaunch("every file is inside home: " + f.Path)
		}
	}
	return nil
}

// argv is the process's arguments: the launch's, held to the runner's
// steps where it sets them, with the seat's computer added to the MCP
// servers its --mcp-config names, or in one of its own where it names none.
func (l Launch) argv() ([]string, error) {
	out := slices.Clone(l.Args)
	if l.MaxTurns > 0 {
		out = append(withoutFlag(out, "--max-turns"), "--max-turns", strconv.Itoa(l.MaxTurns))
	}
	if l.Computer == "" {
		return out, nil
	}
	server := map[string]any{"type": "http", "url": l.Computer, "headers": map[string]string{"Authorization": "Bearer " + l.Token}}
	for i, a := range out {
		value, joined := strings.CutPrefix(a, "--mcp-config=")
		at := i
		if !joined {
			if a != "--mcp-config" || i+1 >= len(out) {
				continue
			}
			value, at = out[i+1], i+1
		}
		var cfg map[string]any
		if err := json.Unmarshal([]byte(value), &cfg); err != nil {
			// A file's path: the server goes in a config of its own.
			continue
		}
		servers, _ := cfg["mcpServers"].(map[string]any)
		if servers == nil {
			servers = map[string]any{}
		}
		if _, taken := servers[ComputerServer]; taken {
			return nil, ErrLaunch("a launch names no MCP server " + ComputerServer + ": the seat's computer is Graft's")
		}
		servers[ComputerServer] = server
		cfg["mcpServers"] = servers
		b, err := json.Marshal(cfg)
		if err != nil {
			return nil, err
		}
		if joined {
			out[at] = "--mcp-config=" + string(b)
		} else {
			out[at] = string(b)
		}
		return out, nil
	}
	b, err := json.Marshal(map[string]any{"mcpServers": map[string]any{ComputerServer: server}})
	if err != nil {
		return nil, err
	}
	return append(out, "--mcp-config", string(b)), nil
}

// withoutFlag drops flag and its value from args, in either form.
func withoutFlag(args []string, flag string) []string {
	out := args[:0:0]
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == flag:
			i++
		case strings.HasPrefix(args[i], flag+"="):
		default:
			out = append(out, args[i])
		}
	}
	return out
}

// filePath is where a file goes: its own absolute path, or under Home.
func (l Launch) filePath(f File) string {
	if filepath.IsAbs(f.Path) {
		return filepath.Clean(f.Path)
	}
	return filepath.Join(l.Home, f.Path)
}

// seatEnv is the process's environment: the engine's own with no
// credential, the launch's, and the gate under the seat's secret. On a
// computer the gate is the one the sandbox was given, where the launch
// names none.
func (l Launch) seatEnv(computer bool) []string {
	out := []string{}
	gate := l.Gate
	for _, kv := range os.Environ() {
		name, value, _ := strings.Cut(kv, "=")
		switch {
		case name == "PATH" || name == "LANG" || name == "TZ" || name == "SSL_CERT_FILE" || name == "NODE_EXTRA_CA_CERTS":
			out = append(out, kv)
		case computer && gate == "" && name == "ANTHROPIC_BASE_URL":
			gate = value
		}
	}
	for name, value := range l.Env {
		out = append(out, name+"="+value)
	}
	out = append(out, "HOME="+l.Home)
	if gate != "" {
		out = append(out, "ANTHROPIC_BASE_URL="+gate, "ANTHROPIC_AUTH_TOKEN="+l.Token)
	}
	return out
}

// Seat runs one turn: it makes the launch's folder and files, starts
// Claude Code there, copies in to its stdin and its stdout to out as they
// come, and answers its exit code. A cancelled ctx, or in running dry,
// ends the process and all it started. The folder is gone when it
// answers.
func (e *Engine) Seat(ctx context.Context, l Launch, in io.Reader, out io.Writer) (int, error) {
	if err := l.check(e.Computer); err != nil {
		return -1, err
	}
	bin, err := e.cli(ctx, l.Version)
	if err != nil {
		return -1, err
	}
	if err := os.Mkdir(l.Home, 0o700); err != nil {
		return -1, fmt.Errorf("seat folder: %w", err)
	}
	defer os.RemoveAll(l.Home)
	for _, root := range l.Roots {
		if err := os.Mkdir(root, 0o700); err != nil {
			return -1, fmt.Errorf("seat folder: %w", err)
		}
		defer os.RemoveAll(root)
	}
	for _, f := range l.Files {
		p := l.filePath(f)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return -1, err
		}
		if err := os.WriteFile(p, f.Data, 0o600); err != nil {
			return -1, err
		}
	}
	if err := os.MkdirAll(l.Cwd, 0o700); err != nil {
		return -1, err
	}
	argv, err := l.argv()
	if err != nil {
		return -1, err
	}
	cmd := exec.Command(bin, argv...)
	cmd.Dir, cmd.Env, cmd.Stdout = l.Cwd, l.seatEnv(e.Computer), out
	stderr := &tail{}
	cmd.Stderr = stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// A child that left the group's stdout open never holds the turn past its end.
	cmd.WaitDelay = 5 * time.Second
	// The seat's input is copied here rather than by Wait, so a turn ends when
	// its process does, even while the caller's stream is still open.
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return -1, err
	}
	if err := cmd.Start(); err != nil {
		return -1, err
	}
	go func() {
		_, _ = io.Copy(stdin, in)
		_ = stdin.Close()
	}()
	ended := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
			select {
			case <-ended:
			case <-time.After(5 * time.Second):
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			}
		case <-ended:
		}
	}()
	err = cmd.Wait()
	close(ended)
	// What it started in its group ends with it.
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0, nil
	case errors.As(err, &exit):
		if t := strings.TrimSpace(stderr.String()); t != "" && exit.ExitCode() != 0 {
			return exit.ExitCode(), fmt.Errorf("claude code: %s", lastLine(t))
		}
		return exit.ExitCode(), nil
	}
	return -1, err
}

// cli is the Claude Code binary for a version: the engine's own for
// none, else one it fetched once and keeps under its folder.
func (e *Engine) cli(ctx context.Context, v string) (string, error) {
	if v == "" {
		return e.Binary, nil
	}
	dir := filepath.Join(e.Dir, "cli", v)
	bin := filepath.Join(dir, "node_modules", ".bin", "claude")
	e.fetching.Lock()
	defer e.fetching.Unlock()
	if _, err := os.Stat(bin); err == nil {
		return bin, nil
	}
	tmp, err := os.MkdirTemp(e.Dir, "cli-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	fetch := exec.CommandContext(ctx, e.NPM, "install", "--no-audit", "--no-fund", "--prefix", tmp, "@anthropic-ai/claude-code@"+v)
	if b, err := fetch.CombinedOutput(); err != nil {
		return "", fmt.Errorf("claude code %s could not be fetched: %w: %s", v, err, lastLine(strings.TrimSpace(string(b))))
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, dir); err != nil {
		return "", err
	}
	return bin, nil
}

// seatExit is the trailer a seat's response ends with: the process's exit
// code, or the engine's refusal.
const (
	seatExit  = "Seat-Exit"
	seatError = "Seat-Error"
)

// serveSeat runs a seat's turn for the runner: the request's first line
// is the launch, the rest of its body the process's stdin; the response
// is its stdout as it comes, and the exit in a trailer.
func serveSeat(w http.ResponseWriter, r *http.Request, e *Engine) {
	rc := http.NewResponseController(w)
	_ = rc.EnableFullDuplex()
	body := bufio.NewReaderSize(r.Body, 64<<10)
	head, err := body.ReadBytes('\n')
	var l Launch
	if err == nil {
		err = json.Unmarshal(head, &l)
	}
	if err != nil {
		http.Error(w, "the first line is the launch", http.StatusBadRequest)
		return
	}
	if err := l.check(e.Computer); err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	w.Header().Set("Trailer", seatExit+", "+seatError)
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	_ = rc.Flush()
	code, err := e.Seat(r.Context(), l, body, flusher{w})
	w.Header().Set(seatExit, strconv.Itoa(code))
	if err != nil {
		w.Header().Set(seatError, firstLine(err.Error()))
	}
}

// Seat runs a seat's turn on the engine: in goes to the process's stdin
// and its stdout to out as it comes. It answers the exit code.
func (c *Client) Seat(ctx context.Context, l Launch, in io.Reader, out io.Writer) (int, error) {
	head, err := json.Marshal(l)
	if err != nil {
		return -1, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://engine/seat", io.MultiReader(bytes.NewReader(append(head, '\n')), in))
	if err != nil {
		return -1, err
	}
	c.authorize(req)
	resp, err := c.http().Do(req)
	if err != nil {
		return -1, fmt.Errorf("claude code: no engine for the seat: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		if resp.StatusCode == http.StatusForbidden {
			return -1, ErrLaunch(strings.TrimSpace(string(msg)))
		}
		return -1, fmt.Errorf("claude code engine /seat: %s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	if _, err := io.Copy(out, resp.Body); err != nil {
		return -1, err
	}
	code, err := strconv.Atoi(resp.Trailer.Get(seatExit))
	if err != nil {
		return -1, errors.New("claude code engine: the seat ended with no exit")
	}
	if why := resp.Trailer.Get(seatError); why != "" {
		return code, errors.New(why)
	}
	return code, nil
}

// Seat runs a seat's turn in this process's engine.
func (l *Local) Seat(ctx context.Context, launch Launch, in io.Reader, out io.Writer) (int, error) {
	return l.Engine.Seat(ctx, launch, in, out)
}

// sameSecret compares two secrets in constant time.
func sameSecret(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}
