// Package claude is the agent runtime crossing's Claude Code adapter
// (GRF-4001). The engine runs Claude Code without a screen, one process
// for each prompt, where the agent's clone and tools are: in a sandbox's
// engine container, behind a socket (`graft engine serve`). Graft reaches
// it there through the socket, or through the sandbox's workspace, which
// runs `graft engine run` beside it.
//
// Claude Code reads its prompt as stream-json, so words a person writes
// to a running session reach it at its next turn; it writes stream-json,
// which the engine reads for what it did and its result. Each keyed
// session keeps Claude Code's own session id, which the engine names
// itself, and a later prompt resumes it.
package claude

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Engine runs Claude Code for keyed sessions. Dir keeps each key's
// session id.
type Engine struct {
	Binary string
	Dir    string
	// NPM fetches a Claude Code version a seat's launch names.
	NPM string
	// Computer says the engine runs in a conversation's own sandbox, which
	// is its computer (ORC-0077 point 2): a seat's turn here may hold every
	// built-in tool, and reaches the model at the gate the sandbox was
	// given. An engine with none, as the seats' engine is, holds a seat to
	// SeatTools.
	Computer bool

	mu   sync.Mutex
	live map[string]*session
	// running are the keyed runs Start began, each closed as it ends.
	running map[string]chan struct{}
	// fetching is held while a version is fetched, so two turns never
	// fetch one at once.
	fetching sync.Mutex
}

// NewEngine runs the claude binary, keeping session ids, and the Claude
// Code versions seats asked for, under dir.
func NewEngine(dir string) *Engine {
	return &Engine{Binary: "claude", Dir: dir, NPM: "npm", live: map[string]*session{}}
}

// session is a keyed prompt's run while it runs: its input, and how many
// messages it was sent that it has not answered.
type session struct {
	mu      sync.Mutex
	stdin   io.WriteCloser
	pending int
	closed  bool
	stop    func()
	limit   *limit
}

// send writes one user message to the run, unless its input is closed.
func (s *session) send(words string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false, nil
	}
	if _, err := s.stdin.Write(userMessage(words)); err != nil {
		return false, err
	}
	s.pending++
	return true, nil
}

// answered counts one result; with nothing left to answer the run's input
// closes, and Claude Code ends.
func (s *session) answered() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending > 0 {
		s.pending--
	}
	if s.pending == 0 && !s.closed {
		s.closed = true
		_ = s.stdin.Close()
	}
}

func (s *session) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.closed = true
		_ = s.stdin.Close()
	}
}

// userMessage is one user message as stream-json input.
func userMessage(words string) []byte {
	b, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": []map[string]string{{"type": "text", "text": words}}}})
	return append(b, '\n')
}

// gateHelper gives Claude Code a key that is no credential, where it holds
// none: it starts with no login, and the gate, which knows the sandbox by
// its address, takes the call (GRF-2009).
const gateHelper = `{"apiKeyHelper":"echo graft-gate"}`

// args are Claude Code's arguments for one prompt: no screen, stream-json
// both ways, no permission prompts (the sandbox is the fence), and the
// session to start or resume.
func (e *Engine) args(r Request, id string, resume bool, keyless bool) []string {
	a := []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
		"--model", r.Model, "--permission-mode", "bypassPermissions"}
	if r.MaxTurns > 0 {
		a = append(a, "--max-turns", strconv.Itoa(r.MaxTurns))
	}
	if r.Events {
		// The prompt and the words a person sends come back as events, so
		// the kept conversation holds both sides (GRF-6011).
		a = append(a, "--replay-user-messages")
	}
	switch {
	case id == "":
		a = append(a, "--no-session-persistence")
	case resume:
		a = append(a, "--resume", id)
	default:
		a = append(a, "--session-id", id)
	}
	if keyless {
		a = append(a, "--settings", gateHelper)
	}
	return a
}

// quiet keeps Claude Code to the model's calls the run makes: no session
// title, no telemetry, no update check. A sandbox reaches only the gate,
// and the gate counts every call against the run, so a call the run did
// not make would only cost it.
const quiet = "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1"

// env is the run's environment: the engine's own, kept quiet, with the
// session's secret as its key to the gate where the request carries one,
// and the variables the request gives the agent.
// It says whether Claude Code holds no key at all.
func env(r Request) ([]string, bool) {
	out := make([]string, 0, len(os.Environ())+2)
	keyless := true
	for _, kv := range os.Environ() {
		name, value, _ := strings.Cut(kv, "=")
		if r.Token != "" && name == "ANTHROPIC_AUTH_TOKEN" {
			continue
		}
		if (name == "ANTHROPIC_AUTH_TOKEN" || name == "ANTHROPIC_API_KEY") && value != "" {
			keyless = false
		}
		out = append(out, kv)
	}
	if r.Token != "" {
		out = append(out, "ANTHROPIC_AUTH_TOKEN="+r.Token)
		keyless = false
	}
	names := make([]string, 0, len(r.Env))
	for name := range r.Env {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		out = append(out, name+"="+r.Env[name])
	}
	return append(out, quiet), keyless
}

// ErrBusy is a prompt to a session that runs one already.
var ErrBusy = errors.New("claude code: the session runs a prompt already")

// Run runs one prompt, writing what the agent does to out as it goes and
// the run's report as the last line, and answers the report. A prompt
// with a key starts that key's session, or resumes it.
func (e *Engine) Run(ctx context.Context, r Request, out io.Writer) Report {
	start := time.Now()
	rep := Report{End: EndFailed}
	finish := func() Report {
		rep.DurationMs = time.Since(start).Milliseconds()
		_, _ = io.WriteString(out, rep.line())
		return rep
	}
	id, resume, err := e.sessionID(r.Key)
	if err != nil {
		rep.Error = err.Error()
		return finish()
	}
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	// The time limit is a timer, so a person may give the run more time
	// while it works (GRF-6011 point 5).
	lim := &limit{}
	if r.Timeout > 0 {
		lim.start(r.Timeout, stop)
		defer lim.end()
	}
	environ, keyless := env(r)
	cmd := exec.Command(e.Binary, e.args(r, id, resume, keyless)...)
	cmd.Dir, cmd.Env = r.Dir, environ
	// Its own process group, so a stop ends every command it started.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		rep.Error = err.Error()
		return finish()
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		rep.Error = err.Error()
		return finish()
	}
	stderr := &tail{}
	cmd.Stderr = stderr
	s := &session{stdin: stdin, stop: stop, limit: lim}
	if r.Key != "" {
		e.mu.Lock()
		if e.live[r.Key] != nil {
			e.mu.Unlock()
			rep.Error = ErrBusy.Error()
			return finish()
		}
		e.live[r.Key] = s
		e.mu.Unlock()
		defer func() {
			e.mu.Lock()
			delete(e.live, r.Key)
			e.mu.Unlock()
		}()
	}
	if err := cmd.Start(); err != nil {
		rep.Error = err.Error()
		return finish()
	}
	ended := make(chan struct{})
	go func() {
		select {
		case <-runCtx.Done():
			// A stop or the time limit ends the whole group: the agent and
			// every command it started.
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
			select {
			case <-ended:
			case <-time.After(5 * time.Second):
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			}
		case <-ended:
		}
	}()
	var last result
	read := newReader(out, r.Private, &rep, func(res result) {
		last = res
		if id != "" && !resume && res.SessionID == id {
			// The session exists once Claude Code answered in it.
			if err := e.keepSession(r.Key, id); err != nil {
				fmt.Fprintf(out, "the session's id was not kept: %v\n", err)
			}
			resume = true
		}
		s.answered()
	})
	read.events = r.Events
	if _, err := s.send(r.Prompt); err != nil {
		rep.Error = err.Error()
	}
	read.all(stdout)
	s.close()
	waitErr := cmd.Wait()
	close(ended)
	switch {
	case lim.passed():
		rep.End, rep.Error = EndTimeout, fmt.Sprintf("the run passed its time limit of %s", r.Timeout)
	case runCtx.Err() != nil:
		rep.Error = "the session was stopped"
	case rep.Results == 0:
		rep.Error = "Claude Code ended with no result"
		if waitErr != nil {
			rep.Error += ": " + waitErr.Error()
		}
		if t := strings.TrimSpace(stderr.String()); t != "" {
			rep.Error += ": " + lastLine(t)
		}
	case last.IsError && last.Subtype != "error_max_turns":
		rep.Error = firstLine(last.Result)
		if rep.Error == "" {
			rep.Error = last.Subtype
		}
	default:
		rep.End, rep.Error = EndDone, ""
	}
	return finish()
}

// Tell hands words to the key's running prompt, which reads them at its
// next turn. A session that runs nothing, or whose run is ending, drops
// them.
func (e *Engine) Tell(key, words string) error {
	e.mu.Lock()
	s := e.live[key]
	e.mu.Unlock()
	if s == nil {
		return nil
	}
	_, err := s.send(words)
	return err
}

// ErrNoLimit is more time asked for a run with no time limit, or none
// running under the key.
var ErrNoLimit = errors.New("no run with a time limit works under this key")

// Extend moves the time limit of the key's running prompt by more, and
// answers the new end.
func (e *Engine) Extend(key string, more time.Duration) (time.Time, error) {
	e.mu.Lock()
	s := e.live[key]
	e.mu.Unlock()
	if s == nil {
		return time.Time{}, ErrNoLimit
	}
	return s.limit.extend(more)
}

// Stop ends the key's running prompt and every command it started. It is
// safe for a session that runs nothing. The session stays, for a later
// prompt to resume.
func (e *Engine) Stop(key string) {
	e.mu.Lock()
	s := e.live[key]
	e.mu.Unlock()
	if s != nil {
		s.stop()
	}
}

// sessionID is the key's Claude Code session id, and whether it exists to
// resume; a key with none gets a new one. A prompt with no key keeps no
// session.
func (e *Engine) sessionID(key string) (string, bool, error) {
	if key == "" {
		return "", false, nil
	}
	b, err := os.ReadFile(e.sessionFile(key))
	if err == nil {
		return strings.TrimSpace(string(b)), true, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", false, err
	}
	id, err := newID()
	return id, false, err
}

func (e *Engine) keepSession(key, id string) error {
	if err := os.MkdirAll(filepath.Join(e.Dir, "sessions"), 0o700); err != nil {
		return err
	}
	return os.WriteFile(e.sessionFile(key), []byte(id+"\n"), 0o600)
}

func (e *Engine) sessionFile(key string) string {
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(e.Dir, "sessions", hex.EncodeToString(sum[:16]))
}

// newID is a random UUID, the shape Claude Code takes as a session id.
func newID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	h := hex.EncodeToString(b[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:], nil
}

// tail keeps the last few kilobytes written to it.
type tail struct {
	mu sync.Mutex
	b  []byte
}

const tailMax = 4 << 10

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > tailMax {
		t.b = append(t.b[:0], t.b[len(t.b)-tailMax:]...)
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.b)
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return s
}

func lastLine(s string) string {
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		return s[i+1:]
	}
	return s
}

// reader reads Claude Code's stream-json output: it writes what the agent
// says and does to out, adds each result's usage to the report, and hands
// each result on.
type reader struct {
	out io.Writer
	// private writes only the tools called, never the agent's words or a
	// tool's inputs (GRF-5014).
	private bool
	// events writes every event whole as an event line (GRF-6011).
	events bool
	rep    *Report
	result func(result)
	models map[string]int
}

func newReader(out io.Writer, private bool, rep *Report, onResult func(result)) *reader {
	return &reader{out: out, private: private, rep: rep, result: onResult, models: map[string]int{}}
}

// result is the part of Claude Code's result event the engine reads.
type result struct {
	Subtype    string              `json:"subtype"`
	IsError    bool                `json:"is_error"`
	NumTurns   int                 `json:"num_turns"`
	Result     string              `json:"result"`
	SessionID  string              `json:"session_id"`
	StopReason string              `json:"stop_reason"`
	Terminal   string              `json:"terminal_reason"`
	Since      map[string]modelUse `json:"model_usage_since_last_result"`
}

// modelUse is one model's usage in a result.
type modelUse struct {
	InputTokens              int     `json:"inputTokens"`
	OutputTokens             int     `json:"outputTokens"`
	CacheReadInputTokens     int     `json:"cacheReadInputTokens"`
	CacheCreationInputTokens int     `json:"cacheCreationInputTokens"`
	CostUSD                  float64 `json:"costUSD"`
}

// event is the part of any stream-json line the engine reads.
type event struct {
	Type    string `json:"type"`
	Message struct {
		Content []struct {
			Type  string          `json:"type"`
			Text  string          `json:"text"`
			Name  string          `json:"name"`
			Input json.RawMessage `json:"input"`
		} `json:"content"`
	} `json:"message"`
	ParentToolUseID *string `json:"parent_tool_use_id"`
}

func (rd *reader) all(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 64<<20)
	for sc.Scan() {
		rd.line(sc.Bytes())
	}
}

func (rd *reader) line(b []byte) {
	rd.keep(b)
	var ev event
	if json.Unmarshal(b, &ev) != nil {
		return
	}
	switch ev.Type {
	case "assistant":
		if ev.ParentToolUseID != nil {
			return
		}
		for _, c := range ev.Message.Content {
			switch c.Type {
			case "text":
				if t := strings.TrimSpace(c.Text); t != "" && !rd.private {
					fmt.Fprintln(rd.out, t)
				}
			case "tool_use":
				if rd.private {
					fmt.Fprintf(rd.out, "» %s\n", c.Name)
				} else {
					fmt.Fprintf(rd.out, "» %s %s\n", c.Name, clip(string(c.Input), 200))
				}
			}
		}
	case "result":
		var res result
		if json.Unmarshal(b, &res) != nil {
			return
		}
		rep := rd.rep
		rep.Results++
		rep.Turns += res.NumTurns
		rep.Reason, rep.Answer = res.Subtype, res.Result
		for name, u := range res.Since {
			rep.InputTokens += u.InputTokens
			rep.OutputTokens += u.OutputTokens
			rep.CacheReadTokens += u.CacheReadInputTokens
			rep.CacheCreationTokens += u.CacheCreationInputTokens
			rep.CostUSD += u.CostUSD
			rd.models[name] += u.OutputTokens + 1
		}
		// The run's model is the one that wrote the most.
		most := -1
		for name, n := range rd.models {
			if n > most || (n == most && name < rep.Model) {
				rep.Model, most = name, n
			}
		}
		if res.IsError {
			if rd.private {
				fmt.Fprintf(rd.out, "the run's turn ended in an error (%s)\n", res.Subtype)
			} else {
				fmt.Fprintf(rd.out, "the run's turn ended in an error: %s\n", clip(firstLine(res.Result), 300))
			}
		}
		rd.result(res)
	}
}

func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
