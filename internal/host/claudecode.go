package host

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// ClaudeCode runs each session as one Claude Code process with no
// screen, which lives across the session's turns: messages go in as
// stream-json and what the agent does comes back the same way. It runs as
// the person who started the runner, with their own sign-ins and
// settings, and asks no permission: on a person's own machine the person
// is the fence, and in a sandbox the sandbox is.
type ClaudeCode struct {
	// Binary is the claude command.
	Binary string
	// Dir is the folder every session works in. Claude Code keeps a
	// session under the folder it began in, so a resume needs the same
	// one.
	Dir string
	// Model is the model to ask for; empty takes the person's own default.
	Model string
	// System is added to Claude Code's own instructions for every turn: an
	// agent template's, where the conversation runs on one.
	System string
	// Env is the process's environment; nil is the runner's own.
	Env []string
}

func (a *ClaudeCode) Name() string { return "claude-code" }

// ownInstructions are the person's own instructions, in AGENTS.md under
// Claude Code's folder in their home, which Claude Code does not read
// itself: their own conversations on the machine carry it (ORC-0074), so
// every session here does too. Empty where there is none.
func (a *ClaudeCode) ownInstructions() string {
	home := ""
	for _, kv := range a.Env {
		if v, ok := strings.CutPrefix(kv, "HOME="); ok {
			home = v
		}
	}
	if home == "" && a.Env == nil {
		home, _ = os.UserHomeDir()
	}
	if home == "" {
		return ""
	}
	path := filepath.Join(home, ".claude", "AGENTS.md")
	b, err := os.ReadFile(path)
	if err != nil || len(strings.TrimSpace(string(b))) == 0 {
		return ""
	}
	return "Contents of " + path + " (the person's own instructions):\n\n" + string(b)
}

// args are Claude Code's arguments for one session. A session with no
// screen cannot put a question to its person, so the tool that does is
// off, and the agent asks in words.
func (a *ClaudeCode) args(st Start) []string {
	args := []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
		"--include-partial-messages", "--replay-user-messages",
		"--permission-mode", "bypassPermissions", "--disallowedTools", "AskUserQuestion"}
	if a.Model != "" {
		args = append(args, "--model", a.Model)
	}
	if system := strings.TrimSpace(a.ownInstructions() + "\n\n" + a.System); system != "" {
		args = append(args, "--append-system-prompt", system)
	}
	if st.Name != "" {
		args = append(args, "--name", st.Name)
	}
	if st.Resume {
		return append(args, "--resume", st.ID)
	}
	return append(args, "--session-id", st.ID)
}

func (a *ClaudeCode) Open(st Start) (Session, error) {
	cmd := exec.Command(a.Binary, a.args(st)...)
	cmd.Dir, cmd.Env = a.Dir, a.Env
	// Its own process group, so ending the session ends every command it
	// started.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	errs := &lastLines{}
	cmd.Stderr = errs
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	s := &claudeSession{st: st, cmd: cmd, stdin: stdin, gone: make(chan struct{})}
	go func() {
		s.read(stdout)
		err := cmd.Wait()
		close(s.gone)
		s.mu.Lock()
		closing := s.closing
		s.mu.Unlock()
		if closing {
			return
		}
		why := errs.last()
		if why == "" && err != nil {
			why = err.Error()
		}
		if why == "" {
			why = "Claude Code ended"
		}
		st.Exited(why)
	}()
	return s, nil
}

type claudeSession struct {
	st    Start
	cmd   *exec.Cmd
	stdin io.WriteCloser
	gone  chan struct{}

	mu sync.Mutex
	// sent is the message whose turn has not begun: Claude Code says it
	// back when it takes it up.
	sent *sentMessage
	// turn reads the turn under way.
	turn *turnReader
	// stopped says the turn under way, or the one sent, was interrupted.
	stopped bool
	model   string
	// cost is Claude Code's running total at the last result.
	cost    float64
	closing bool
	// steers are the messages written into the turn under way that Claude
	// Code has not taken up yet, by the uuid each was written with. steered
	// says the turn took a steer. held is a result that ended the turn while
	// a steer still waited: the turn goes on if Claude Code takes it up, and
	// ends on held if it drops it. spent is what the turn's earlier parts
	// used, before a steer cut in.
	steers  map[string]string
	steered bool
	held    *line
	spent   Tokens
}

type sentMessage struct{ turn, message, uuid string }

func (s *claudeSession) write(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = s.stdin.Write(append(b, '\n'))
	return err
}

func (s *claudeSession) Send(turn, message, words string) error {
	uuid, err := newID()
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.sent, s.stopped = &sentMessage{turn, message, uuid}, false
	s.mu.Unlock()
	return s.write(map[string]any{"type": "user", "uuid": uuid,
		"message": map[string]any{"role": "user", "content": []map[string]string{{"type": "text", "text": words}}}})
}

// Steer writes the message into the turn under way, ahead of the rest, as
// Claude Code reads a message a person types while it works: between its
// steps.
func (s *claudeSession) Steer(turn, message, words string) error {
	uuid, err := newID()
	if err != nil {
		return err
	}
	s.mu.Lock()
	if s.turn == nil || s.turn.turn != turn {
		s.mu.Unlock()
		return errors.New("that turn is not running")
	}
	if s.steers == nil {
		s.steers = map[string]string{}
	}
	s.steers[uuid], s.steered = message, true
	s.mu.Unlock()
	return s.write(map[string]any{"type": "user", "uuid": uuid, "priority": "next",
		"message": map[string]any{"role": "user", "content": []map[string]string{{"type": "text", "text": words}}}})
}

// took tells a steer Claude Code took up: the turn answers it now. The
// caller holds mu.
func (s *claudeSession) took(uuid string) {
	message, ok := s.steers[uuid]
	if !ok {
		return
	}
	delete(s.steers, uuid)
	s.st.Emit(Steered{Message: message, Taken: true})
	if s.held != nil {
		// The turn goes on past the result that seemed to end it.
		s.absorb(*s.held)
		s.held = nil
	}
}

// dropped tells a steer Claude Code let go unread; the hub sends it as the
// next turn. A turn held only for it ends. The caller holds mu.
func (s *claudeSession) dropped(uuid string) {
	message, ok := s.steers[uuid]
	if !ok {
		return
	}
	delete(s.steers, uuid)
	s.st.Emit(Steered{Message: message})
	if len(s.steers) == 0 && s.held != nil {
		held := *s.held
		s.held = nil
		s.end(held)
	}
}

// absorb counts a part of the turn that a steer cut off. The caller holds
// mu.
func (s *claudeSession) absorb(l line) {
	s.spent.Input += l.Usage.Input
	s.spent.Output += l.Usage.Output
	s.spent.CacheRead += l.Usage.CacheRead
	s.spent.CacheWrite += l.Usage.CacheWrite
}

func (s *claudeSession) Interrupt() error {
	s.mu.Lock()
	if s.sent == nil && s.turn == nil {
		s.mu.Unlock()
		return nil
	}
	s.stopped = true
	s.mu.Unlock()
	id, err := newID()
	if err != nil {
		return err
	}
	return s.write(map[string]any{"type": "control_request", "request_id": id, "request": map[string]string{"subtype": "interrupt"}})
}

// Close ends Claude Code and every command it started. With its input
// closed it ends by itself when no turn runs; one that does not is ended.
func (s *claudeSession) Close() {
	s.mu.Lock()
	s.closing = true
	resting := s.sent == nil && s.turn == nil
	s.mu.Unlock()
	_ = s.stdin.Close()
	if resting {
		select {
		case <-s.gone:
			return
		case <-time.After(3 * time.Second):
		}
	}
	_ = syscall.Kill(-s.cmd.Process.Pid, syscall.SIGTERM)
	select {
	case <-s.gone:
	case <-time.After(5 * time.Second):
		_ = syscall.Kill(-s.cmd.Process.Pid, syscall.SIGKILL)
		<-s.gone
	}
}

// line is the part of a stream-json line the session reads.
type line struct {
	Type            string          `json:"type"`
	Subtype         string          `json:"subtype"`
	UUID            string          `json:"uuid"`
	IsReplay        bool            `json:"isReplay"`
	ParentToolUseID *string         `json:"parent_tool_use_id"`
	Model           string          `json:"model"`
	Event           json.RawMessage `json:"event"`
	Message         struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	IsError        bool     `json:"is_error"`
	Result         string   `json:"result"`
	Errors         []string `json:"errors"`
	TerminalReason string   `json:"terminal_reason"`
	// A command's place in Claude Code's own queue: started, or let go as
	// cancelled, discarded, or refused.
	CommandUUID string `json:"command_uuid"`
	State       string `json:"state"`
	// The messages a result answered.
	UserMessageUUIDs []string `json:"user_message_uuids"`
	TotalCostUSD     float64  `json:"total_cost_usd"`
	Usage            struct {
		Input      int `json:"input_tokens"`
		Output     int `json:"output_tokens"`
		CacheRead  int `json:"cache_read_input_tokens"`
		CacheWrite int `json:"cache_creation_input_tokens"`
	} `json:"usage"`
	ModelUsage map[string]struct {
		OutputTokens int `json:"outputTokens"`
	} `json:"modelUsage"`
}

func (s *claudeSession) read(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 64<<20)
	for sc.Scan() {
		var l line
		if json.Unmarshal(sc.Bytes(), &l) == nil {
			s.take(l)
		}
	}
}

// begin starts reading a turn and says it started. The caller holds mu.
func (s *claudeSession) begin(turn, message string) {
	s.turn = &turnReader{turn: turn, began: time.Now()}
	s.st.Emit(TurnStarted{Turn: turn, Message: message, Model: s.model})
}

// take reads one line. A turn the hub sent begins where Claude Code says
// its message back; anything the agent does with no turn under way is a
// turn it began itself, as when work it left running ends.
func (s *claudeSession) take(l line) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return
	}
	switch l.Type {
	case "system":
		if l.Subtype == "init" && l.Model != "" {
			s.model = l.Model
		}
		return
	case "command_lifecycle":
		switch l.State {
		case "started":
			s.took(l.CommandUUID)
		case "cancelled", "discarded", "refused":
			s.dropped(l.CommandUUID)
		}
		return
	case "user":
		if l.IsReplay {
			s.took(l.UUID)
			if s.sent != nil && l.UUID == s.sent.uuid {
				sent := s.sent
				s.sent = nil
				s.begin(sent.turn, sent.message)
			}
			return
		}
		// A tool's answer belongs to the turn that called it.
		if s.turn == nil {
			return
		}
	case "stream_event", "assistant":
	case "result":
		s.result(l)
		return
	default:
		return
	}
	if s.turn == nil {
		id, err := newID()
		if err != nil {
			return
		}
		s.stopped = false
		s.begin(OwnTurn+id, "")
	}
	for _, e := range s.turn.read(l) {
		s.st.Emit(e)
	}
}

// result ends the turn under way, unless a steer goes on with it. The
// caller holds mu.
func (s *claudeSession) result(l line) {
	for _, uuid := range l.UserMessageUUIDs {
		s.took(uuid)
	}
	if s.turn != nil && s.steered && !s.stopped && (l.TerminalReason == "aborted_streaming" || l.TerminalReason == "aborted_tools") {
		// A steer cut the answer off: the turn goes on with it.
		s.absorb(l)
		return
	}
	if s.turn != nil && len(s.steers) > 0 && len(l.UserMessageUUIDs) > 0 && !s.stopped && l.Subtype == "success" && !l.IsError {
		// Claude Code answers a steer it has not read yet as a turn of its
		// own, which ends this one only if it drops the steer.
		s.held = &l
		return
	}
	s.end(l)
}

// end ends the turn under way as its last result says. The caller holds
// mu.
func (s *claudeSession) end(l line) {
	if s.turn == nil {
		if s.sent == nil {
			return
		}
		// Claude Code answered a message it never took up: its turn ends as
		// this result says.
		sent := s.sent
		s.sent = nil
		s.begin(sent.turn, sent.message)
	}
	t := s.turn
	s.turn = nil
	s.absorb(l)
	end := TurnEnded{Turn: t.turn, Outcome: Done, Model: s.model, Ms: time.Since(t.began).Milliseconds(), Tokens: s.spent,
		CostUSD: max(0, l.TotalCostUSD-s.cost)}
	// A steer still waiting is the hub's to send as the next turn.
	for _, message := range s.steers {
		s.st.Emit(Steered{Message: message})
	}
	s.steers, s.steered, s.held, s.spent = nil, false, nil, Tokens{}
	s.cost = l.TotalCostUSD
	// The turn's model is the one that wrote the most of it.
	most := -1
	for name, u := range l.ModelUsage {
		if u.OutputTokens > most || (u.OutputTokens == most && name < end.Model) {
			end.Model, most = name, u.OutputTokens
		}
	}
	switch {
	case s.stopped || strings.HasPrefix(l.TerminalReason, "aborted"):
		end.Outcome = Stopped
	case l.Subtype != "success" || l.IsError:
		end.Outcome = Failed
		end.Error = strings.Join(l.Errors, "; ")
		if end.Error == "" {
			end.Error = l.Result
		}
		if end.Error == "" {
			end.Error = l.Subtype
		}
	}
	s.stopped = false
	s.st.Emit(end)
}

// lastLines keeps the end of what a process wrote to its errors.
type lastLines struct {
	mu sync.Mutex
	b  []byte
}

func (t *lastLines) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > 4<<10 {
		t.b = append(t.b[:0], t.b[len(t.b)-(4<<10):]...)
	}
	return len(p), nil
}

// last is the last line written.
func (t *lastLines) last() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := strings.TrimSpace(string(t.b))
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	return s
}

// findClaude is the claude command on this machine.
func findClaude() (string, error) {
	if p := os.Getenv("GRAFT_CLAUDE"); p != "" {
		return p, nil
	}
	p, err := exec.LookPath("claude")
	if err != nil {
		return "", errors.New("no claude command on this machine's path; GRAFT_CLAUDE names one")
	}
	return p, nil
}
