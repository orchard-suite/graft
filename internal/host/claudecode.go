package host

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
	// Effort is how hard the model thinks (Claude Code's --effort); empty
	// is the model's own.
	Effort string
	// System is added to Claude Code's own instructions for every turn: an
	// agent template's, where the conversation runs on one.
	System string
	// Env is the process's environment; nil is the runner's own.
	Env []string
	// MCPConfig is the MCP servers every session adds to its own, as
	// Claude Code's --mcp-config JSON; empty adds none.
	MCPConfig string
	// Settings are Claude Code settings every session takes over its own,
	// as --settings JSON; empty takes none.
	Settings string
	// Plugins are folders that each hold a plugin every session loads
	// beside the installed ones (Claude Code's --plugin-dir).
	Plugins []string
	// Handed says System holds the person's whole stack from the hub, so
	// their own instructions are read from no file here.
	Handed bool
	// Pictures is the folder each picture a tool hands the agent is put
	// in, which a tool's end names it by; empty tells none.
	Pictures string
	// Memory is the sandbox's own memory; empty on a person's machine.
	Memory Memory
}

// NoMemory keeps Claude Code from a memory of its own, the one it writes
// for a folder and the one an organization's sessions share. Each is on
// unless this is set. What an agent keeps goes where its layers say, where
// a person can read it. Whatever starts Claude Code sets these last, so no
// image has to, and nothing the session is given turns one back.
var NoMemory = []string{"CLAUDE_CODE_DISABLE_AUTO_MEMORY=1", "CLAUDE_CODE_DISABLE_ORG_MEMORY=1"}

// environ is the process's environment: the one the session is given, else
// the runner's own, with Claude Code's memory off.
func (a *ClaudeCode) environ(st Start) []string {
	vars := a.Env
	if vars == nil {
		vars = os.Environ()
	}
	vars = slices.Clip(vars)
	if st.Stack != "" {
		vars = append(vars, handedVar+"=1")
	}
	return append(vars, NoMemory...)
}

// home is the session's home folder and Claude Code's own in it; empty
// where there is none.
func (a *ClaudeCode) home() (home, folder string) {
	for _, kv := range a.Env {
		if v, ok := strings.CutPrefix(kv, "HOME="); ok {
			home = v
		}
		if v, ok := strings.CutPrefix(kv, "CLAUDE_CONFIG_DIR="); ok {
			folder = v
		}
	}
	if a.Env == nil {
		home, _ = os.UserHomeDir()
		folder = os.Getenv("CLAUDE_CONFIG_DIR")
	}
	return home, folder
}

func (a *ClaudeCode) Name() string { return "claude-code" }

// Can names what a session can do beyond the contract's verbs: it runs on
// the model and the effort the hub names, moves to others between two
// turns, and reads the words the hub sends
// it in place of its person's own.
func (a *ClaudeCode) Can() []string { return []string{"model", "effort", "switch", "stack"} }

// Questions says its sessions put a question to their person.
func (a *ClaudeCode) Questions() {}

// ownInstructions are the person's own instructions, in AGENTS.md under
// Claude Code's folder in their home, which Claude Code does not read
// itself: their own conversations on the machine carry it (ORC-0074), so
// every session here does too. Empty where there is none, where their
// CLAUDE.md there brings it already, as one that is a link to it does, and
// where the hub handed the session the person's whole stack, which holds
// them.
func (a *ClaudeCode) ownInstructions() string {
	if a.Handed {
		return ""
	}
	home, folder := a.home()
	if home == "" {
		return ""
	}
	path := filepath.Join(home, ".claude", "AGENTS.md")
	b, err := os.ReadFile(path)
	if err != nil || len(strings.TrimSpace(string(b))) == 0 {
		return ""
	}
	memory, _ := os.ReadFile(filepath.Join(firstOf(folder, filepath.Join(home, ".claude")), "CLAUDE.md"))
	if strings.Contains(string(memory), "@AGENTS.md") || strings.Contains(string(memory), strings.TrimSpace(string(b))) {
		return ""
	}
	return "Contents of " + path + " (the person's own instructions):\n\n" + string(b)
}

// args are Claude Code's arguments for one session. Claude Code asks the
// session whether a tool may run, on its own output, and the session lets
// every tool run but the two that wait on the person: a question, and a
// plan to take, which go to the person as an Asked.
func (a *ClaudeCode) args(st Start) []string {
	args := []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
		"--include-partial-messages", "--replay-user-messages",
		"--permission-mode", "bypassPermissions", "--permission-prompt-tool", "stdio"}
	// The hub's word on the conversation comes before the machine's own.
	on := a.runs(Runs{Model: st.Model, Effort: st.Effort})
	if on.Model != "" {
		args = append(args, "--model", on.Model)
	}
	if on.Effort != "" {
		args = append(args, "--effort", on.Effort)
	}
	// What the person might say next comes after each turn.
	args = append(args, "--prompt-suggestions")
	// The hub's words for the conversation stand in for its person's own.
	system, settings := a.System+"\n\n"+st.Stack, a.Settings
	if st.Stack == "" {
		system = a.ownInstructions() + "\n\n" + a.System
	} else {
		home, folder := a.home()
		if left, err := without(settings, ownFiles(home, folder)); err == nil {
			settings = left
		}
	}
	if system = strings.TrimSpace(system); system != "" {
		args = append(args, "--append-system-prompt", system)
	}
	if a.MCPConfig != "" {
		args = append(args, "--mcp-config", a.MCPConfig)
	}
	if settings != "" {
		args = append(args, "--settings", settings)
	}
	for _, dir := range a.Plugins {
		args = append(args, "--plugin-dir", dir)
	}
	if st.Name != "" {
		args = append(args, "--name", st.Name)
	}
	if st.Fork != "" {
		// A copy of another session from its point, under an id of its own.
		return append(args, "--resume", st.Fork, "--fork-session", "--session-id", st.ID, "--resume-session-at", st.At)
	}
	if st.Resume {
		args = append(args, "--resume", st.ID)
		if st.At != "" {
			args = append(args, "--resume-session-at", st.At)
		}
		return args
	}
	return append(args, "--session-id", st.ID)
}

// runs is what a session runs on where the hub says want: the machine's
// own fills what the hub leaves empty.
func (a *ClaudeCode) runs(want Runs) Runs {
	return Runs{Model: firstOf(want.Model, a.Model), Effort: firstOf(want.Effort, a.Effort)}
}

func (a *ClaudeCode) Open(st Start) (Session, error) {
	cmd := exec.Command(a.Binary, a.args(st)...)
	cmd.Dir, cmd.Env = a.Dir, a.environ(st)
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
	killed := a.Memory.kills()
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	s := &claudeSession{a: a, st: st, on: a.runs(Runs{Model: st.Model, Effort: st.Effort}), cmd: cmd, stdin: stdin, gone: make(chan struct{}), pictures: a.Pictures}
	// Claude Code asks before each tool call from here on, whatever its
	// permissions let run. A process already gone tells so on its own.
	_ = s.write(map[string]any{"type": "control_request", "request_id": "initialize", "request": map[string]any{
		"subtype": "initialize", "hooks": map[string]any{"PreToolUse": []map[string]any{{"hookCallbackIds": []string{"before-tool"}}}}}})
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
		if sig, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && sig.Signal() == syscall.SIGKILL && a.Memory.kills() > killed {
			st.Exited(CeilingWhy(a.Memory.ceiling()), true)
			return
		}
		why := errs.last()
		if why == "" && err != nil {
			why = err.Error()
		}
		if why == "" {
			why = "Claude Code ended"
		}
		st.Exited(why, false)
	}()
	return s, nil
}

type claudeSession struct {
	a     *ClaudeCode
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
	// on is what Claude Code was last told to run on. moving is a sent
	// message that waits until Claude Code runs on what its turn asked for.
	on     Runs
	moving *move
	// cost is Claude Code's running total at the last result.
	cost    float64
	closing bool
	// ended is the last turn that ended, which a suggestion follows; limits
	// are the usage limits last told; pictures is ClaudeCode.Pictures.
	ended, limits, pictures string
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
	// context is what the session held at the turn's newest answer.
	context *Context
	// asks are the tool calls that wait on the person, by call.
	asks map[string]waiting
	// wmu holds Claude Code's input for one line at a time.
	wmu sync.Mutex
}

// waiting is a tool call Claude Code asked about that waits on the
// person: Claude Code's request, the tool, and what it was called with.
type waiting struct {
	request, tool string
	input         json.RawMessage
}

// The tools that wait on the person.
const (
	questionTool = "AskUserQuestion"
	planTool     = "ExitPlanMode"
	// secretTool is Sprout's own secret ask, which a conversation on the
	// shared host holds: its person types the value into a private card,
	// and the call goes on once the hub saved it.
	secretTool = "mcp__sprout__request_secret"
)

// waits is whether a call of the tool waits on the person.
func waits(tool string) bool { return tool == questionTool || tool == planTool || tool == secretTool }

// sentMessage is a message whose turn has not begun.
type sentMessage struct{ turn, message, uuid string }

// move is Claude Code going onto another model or level: what its turn
// runs on, the requests it has not answered, and the message that goes
// once it answered them all.
type move struct {
	to     Runs
	waits  map[string]bool
	prompt any
}

func (s *claudeSession) write(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	_, err = s.stdin.Write(append(b, '\n'))
	return err
}

// permit answers Claude Code's ask whether a tool may run: allow it with
// what it is called with, or deny it with why.
func (s *claudeSession) permit(request string, input json.RawMessage, deny string) {
	answer := map[string]any{"behavior": "allow", "updatedInput": input}
	if deny != "" {
		answer = map[string]any{"behavior": "deny", "message": deny}
	}
	_ = s.write(map[string]any{"type": "control_response",
		"response": map[string]any{"subtype": "success", "request_id": request, "response": answer}})
}

// Refuses says each tool call is asked of the host before it runs.
func (s *claudeSession) Refuses() {}

// beforeTool answers Claude Code's hook before a tool call: nothing to
// say, or deny it with why, which the agent reads as the call's result.
func (s *claudeSession) beforeTool(request, deny string) {
	answer := map[string]any{}
	if deny != "" {
		answer["hookSpecificOutput"] = map[string]any{"hookEventName": "PreToolUse", "permissionDecision": "deny", "permissionDecisionReason": deny}
	}
	_ = s.write(map[string]any{"type": "control_response",
		"response": map[string]any{"subtype": "success", "request_id": request, "response": answer}})
}

// control reads one of Claude Code's own requests. A turn at its limit has
// every tool refused. A tool that waits on the person is told as an Asked
// and waits for the answer; every other tool runs. The caller holds mu, so
// the answer is written after.
func (s *claudeSession) control(l line) {
	r := l.Request
	if r.Subtype == "hook_callback" {
		go s.beforeTool(l.RequestID, s.st.Refuse())
		return
	}
	if r.Subtype != "can_use_tool" {
		return
	}
	if r.ToolUseID != "" && s.turn != nil && waits(r.ToolName) {
		if ask, ok := askOf(r.ToolName, r.Input); ok {
			if s.asks == nil {
				s.asks = map[string]waiting{}
			}
			s.asks[r.ToolUseID] = waiting{request: l.RequestID, tool: r.ToolName, input: r.Input}
			s.st.Emit(Asked{Turn: s.turn.turn, Call: r.ToolUseID, Ask: ask})
			return
		}
	}
	input := r.Input
	if len(input) == 0 {
		input = json.RawMessage("{}")
	}
	go s.permit(l.RequestID, input, "")
}

// askOf is what a tool that waits on the person asks: its questions, its
// plan, or a secret.
func askOf(tool string, input json.RawMessage) (Ask, bool) {
	if tool == secretTool {
		var in struct {
			Name   string `json:"name"`
			Label  string `json:"label"`
			Reason string `json:"reason"`
		}
		_ = json.Unmarshal(input, &in)
		return Ask{Kind: "secret", Name: in.Name, Label: in.Label, Reason: &in.Reason}, in.Name != "" && in.Label != ""
	}
	if tool == planTool {
		var in struct {
			Plan string `json:"plan"`
		}
		_ = json.Unmarshal(input, &in)
		return Ask{Kind: "plan", Plan: &in.Plan}, true
	}
	var in struct {
		Questions []Question `json:"questions"`
	}
	_ = json.Unmarshal(input, &in)
	var qs []Question
	for _, q := range in.Questions {
		if q.Question == "" {
			continue
		}
		if q.Options == nil {
			q.Options = []Option{}
		}
		qs = append(qs, q)
	}
	return Ask{Kind: "question", Questions: qs}, len(qs) > 0
}

// Answer goes on with the call that waits on the person: a question with
// the person's answers, a plan taken or turned down.
func (s *claudeSession) Answer(call string, a Answer) error {
	s.mu.Lock()
	w, ok := s.asks[call]
	delete(s.asks, call)
	s.mu.Unlock()
	if !ok {
		return errors.New("no question waits on that call")
	}
	if w.tool == secretTool {
		if a.Saved == nil || !*a.Saved {
			why := "The person did not give it. Nothing was stored."
			if a.Note != "" {
				why = "The person did not give it: " + a.Note
			}
			s.permit(w.request, nil, why)
			return nil
		}
		s.permit(w.request, w.input, "")
		return nil
	}
	if w.tool == planTool {
		if a.Allow == nil || !*a.Allow {
			why := "The person did not take the plan."
			if a.Note != "" {
				why = "The person wants the plan changed: " + a.Note
			}
			s.permit(w.request, nil, why)
			return nil
		}
		s.permit(w.request, w.input, "")
		return nil
	}
	if len(a.Answers) == 0 && a.Note == "" {
		s.permit(w.request, nil, "The person did not answer.")
		return nil
	}
	var input map[string]any
	if json.Unmarshal(w.input, &input) != nil || input == nil {
		input = map[string]any{}
	}
	input["answers"] = a.Answers
	if a.Answers == nil {
		input["answers"] = map[string]string{}
	}
	if a.Note != "" {
		input["response"] = a.Note
	}
	b, err := json.Marshal(input)
	if err != nil {
		return err
	}
	s.permit(w.request, b, "")
	return nil
}

func (s *claudeSession) Send(turn, message, words string, runs *Runs) error {
	uuid, err := newID()
	if err != nil {
		return err
	}
	prompt := map[string]any{"type": "user", "uuid": uuid,
		"message": map[string]any{"role": "user", "content": []map[string]string{{"type": "text", "text": words}}}}
	s.mu.Lock()
	s.sent, s.stopped = &sentMessage{turn: turn, message: message, uuid: uuid}, false
	var asks []map[string]any
	if runs != nil {
		asks = s.moves(s.a.runs(*runs), uuid, prompt)
	}
	s.mu.Unlock()
	if len(asks) == 0 {
		return s.write(prompt)
	}
	for _, ask := range asks {
		if err := s.write(ask); err != nil {
			return err
		}
	}
	return nil
}

// moves has the session go onto to, and answers what Claude Code is asked
// for it: none where it runs on that already. The process stays, and what
// it left running with it. The caller holds mu.
func (s *claudeSession) moves(to Runs, id string, prompt any) []map[string]any {
	var asks []map[string]any
	waits := map[string]bool{}
	ask := func(name string, request map[string]any) {
		waits[name+id] = true
		asks = append(asks, map[string]any{"type": "control_request", "request_id": name + id, "request": request})
	}
	if to.Model != s.on.Model {
		// Claude Code's own word for no pick.
		ask(moveModel, map[string]any{"subtype": "set_model", "model": firstOf(to.Model, "default")})
	}
	if to.Effort != s.on.Effort {
		var level any
		if to.Effort != "" {
			level = to.Effort
		}
		ask("effort-", map[string]any{"subtype": "apply_flag_settings", "settings": map[string]any{"effortLevel": level}})
	}
	if len(asks) > 0 {
		s.moving = &move{to: to, waits: waits, prompt: prompt}
	}
	return asks
}

// moveModel begins the id of the request that moves the model.
const moveModel = "model-"

// moved reads Claude Code's answer to one request of a move. The message
// goes once all are answered; a refused one fails its turn, which would
// have run on another model unsaid. The caller holds mu.
func (s *claudeSession) moved(l line) {
	m := s.moving
	if m == nil || !m.waits[l.Response.RequestID] {
		return
	}
	sent := s.sent
	if sent == nil {
		s.moving = nil
		return
	}
	if l.Response.Subtype != "success" {
		s.moving, s.sent, s.stopped = nil, nil, false
		// Half of the move may have been made: the next send says all of it.
		s.on = Runs{Model: unknown, Effort: unknown}
		s.st.Emit(TurnStarted{Turn: sent.turn, Message: sent.message, Model: s.model})
		s.st.Emit(TurnEnded{Turn: sent.turn, Outcome: Failed, Model: s.model, Error: "the model could not be changed: " + l.Response.Error})
		return
	}
	if strings.HasPrefix(l.Response.RequestID, moveModel) {
		s.model = firstOf(l.Response.Response.Model, m.to.Model)
	}
	delete(m.waits, l.Response.RequestID)
	if len(m.waits) > 0 {
		return
	}
	s.moving, s.on = nil, m.to
	if s.stopped {
		// It was stopped before its message went.
		s.sent, s.stopped = nil, false
		s.st.Emit(TurnStarted{Turn: sent.turn, Message: sent.message, Model: s.model})
		s.st.Emit(TurnEnded{Turn: sent.turn, Outcome: Stopped, Model: s.model})
		return
	}
	go func() { _ = s.write(m.prompt) }()
}

// unknown stands for a model or a level Claude Code may not be on.
const unknown = "?"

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
	// A request of Claude Code's own, and the id its answer names.
	RequestID string `json:"request_id"`
	Request   struct {
		Subtype   string          `json:"subtype"`
		ToolName  string          `json:"tool_name"`
		Input     json.RawMessage `json:"input"`
		ToolUseID string          `json:"tool_use_id"`
		RequestID string          `json:"request_id"`
	} `json:"request"`
	// Claude Code's answer to a request of the session's own.
	Response struct {
		Subtype   string `json:"subtype"`
		RequestID string `json:"request_id"`
		Error     string `json:"error"`
		Response  struct {
			Model string `json:"model"`
		} `json:"response"`
	} `json:"response"`
	Message struct {
		// ID is the model's answer the line is a part of.
		ID      string          `json:"id"`
		Content json.RawMessage `json:"content"`
		// Usage is the answer's own call to the model.
		Usage struct {
			Input         int `json:"input_tokens"`
			Output        int `json:"output_tokens"`
			CacheRead     int `json:"cache_read_input_tokens"`
			CacheWrite    int `json:"cache_creation_input_tokens"`
			CacheCreation struct {
				Hour        int `json:"ephemeral_1h_input_tokens"`
				FiveMinutes int `json:"ephemeral_5m_input_tokens"`
			} `json:"cache_creation"`
		} `json:"usage"`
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
	// A task's start and end, and a compaction's, as system lines.
	TaskID          string `json:"task_id"`
	Description     string `json:"description"`
	ToolUseID       string `json:"tool_use_id"`
	IsBackgrounded  bool   `json:"is_backgrounded"`
	Status          string `json:"status"`
	Summary         string `json:"summary"`
	CompactMetadata *struct {
		Trigger    string `json:"trigger"`
		PreTokens  int    `json:"pre_tokens"`
		PostTokens *int   `json:"post_tokens"`
	} `json:"compact_metadata"`
	RateLimitInfo *struct {
		Status        string   `json:"status"`
		RateLimitType string   `json:"rateLimitType"`
		Utilization   *float64 `json:"utilization"`
		ResetsAt      int64    `json:"resetsAt"`
	} `json:"rate_limit_info"`
	Suggestion string `json:"suggestion"`
}

// systemEvent is what a system line of Claude Code's tells: a task's start
// or end, or a compaction; nil for any other.
func systemEvent(l line) Event {
	switch l.Subtype {
	case "task_started":
		return TaskStarted{Task: l.TaskID, Description: l.Description, Call: l.ToolUseID, Background: l.IsBackgrounded}
	case "task_notification":
		if l.Status == "completed" || l.Status == "failed" || l.Status == "stopped" {
			return TaskEnded{Task: l.TaskID, Status: l.Status, Summary: l.Summary}
		}
	case "compact_boundary":
		if m := l.CompactMetadata; m != nil && (m.Trigger == "manual" || m.Trigger == "auto") {
			return Compacted{Trigger: m.Trigger, Before: m.PreTokens, After: m.PostTokens}
		}
	}
	return nil
}

// limitsOf is a rate limit line as the usage limits it tells, and the
// same as words, to tell only a change.
func limitsOf(l line) (Limits, string) {
	i := l.RateLimitInfo
	if i == nil || (i.Status != "allowed" && i.Status != "allowed_warning" && i.Status != "rejected") {
		return Limits{}, ""
	}
	e := Limits{Status: i.Status, Window: i.RateLimitType, Used: i.Utilization}
	if i.ResetsAt > 0 {
		e.ResetsAt = time.Unix(i.ResetsAt, 0).UTC().Format(time.RFC3339)
	}
	b, _ := json.Marshal(wire(e))
	return e, string(b)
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
	s.turn = &turnReader{turn: turn, began: time.Now(), pictures: s.pictures}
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
		if e := systemEvent(l); e != nil {
			if _, ok := e.(Compacted); ok {
				// What it holds now is told by the next answer.
				s.context = nil
			}
			s.st.Emit(e)
		}
		return
	case "rate_limit_event":
		if e, said := limitsOf(l); said != "" && said != s.limits {
			s.limits = said
			s.st.Emit(e)
		}
		return
	case "prompt_suggestion":
		if text := strings.TrimSpace(l.Suggestion); text != "" && s.ended != "" && s.turn == nil {
			s.st.Emit(Suggestion{Turn: s.ended, Text: text})
		}
		return
	case "control_request":
		s.control(l)
		return
	case "control_response":
		s.moved(l)
		return
	case "control_cancel_request":
		// Claude Code let a question go: its turn was stopped.
		for call, w := range s.asks {
			if w.request == l.RequestID {
				delete(s.asks, call)
			}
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
	if (l.Type == "assistant" || l.Type == "user") && l.ParentToolUseID == nil && l.UUID != "" {
		// The newest entry of the session's own chain: where its person may
		// go back to.
		s.turn.last = l.UUID
	}
	if l.Type == "assistant" && l.ParentToolUseID == nil {
		s.holds(l)
	}
	for _, e := range s.turn.read(l) {
		s.st.Emit(e)
	}
}

// holds takes what the session holds from an answer's own call. An answer
// that wrote nothing to the cache says no life of it, so the last one said
// stands. The caller holds mu.
func (s *claudeSession) holds(l line) {
	u := l.Message.Usage
	cacheMs := 0
	switch {
	case u.CacheCreation.Hour > 0:
		cacheMs = hourMs
	case u.CacheCreation.FiveMinutes > 0:
		cacheMs = fiveMinutesMs
	case s.context != nil:
		cacheMs = s.context.CacheMs
	}
	if held := u.Input + u.CacheRead + u.CacheWrite + u.Output; held > 0 && cacheMs > 0 {
		s.context = &Context{Tokens: held, CacheMs: cacheMs}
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
		CostUSD: max(0, l.TotalCostUSD-s.cost), Point: t.last, Context: s.context}
	s.ended = t.turn
	// A steer still waiting is the hub's to send as the next turn.
	for _, message := range s.steers {
		s.st.Emit(Steered{Message: message})
	}
	s.steers, s.steered, s.held, s.spent, s.asks, s.context = nil, false, nil, Tokens{}, nil, nil
	s.cost = l.TotalCostUSD
	// The model that answered, which is not always the one asked for. The
	// result's own counts cannot say: they hold what Claude Code wrote
	// between turns too. The session's name for a model may say more than
	// the answer's, such as the size of its window, so it stands.
	if !strings.HasPrefix(s.model, t.model) {
		end.Model = t.model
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
