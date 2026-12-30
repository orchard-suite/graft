package host

import (
	"encoding/json"
	"strings"
	"time"
)

// t3Reader turns what one T3 Code thread does into the contract's events.
// T3 Code calls a turn a run. A run that begins with the message the
// runner sent is the hub's turn. Any other run is a turn the agent, or its
// person at the app, began: work left running that ended, or words typed
// into the thread there.
type t3Reader struct {
	// output reads a finished call's answer, where the stream left it out.
	output func(item string) string
	now    func() time.Time

	// sent is the message whose run has not begun.
	sent *t3Sent
	runs map[string]*t3Run
	// ended is the run whose end was read last.
	ended string
}

type t3Sent struct{ turn, message, id string }

type t3Run struct {
	turn, message, model string
	began                time.Time
	started              bool
	tokens               Tokens
	err                  string
	// said is each answer and thinking item's block, and how much of its
	// text was told.
	said   map[string]*t3Said
	blocks int
	// calls is each tool item's call, by the item's id; open is the ones
	// that have not ended.
	calls map[string]string
	open  map[string]bool
	// told is the input each open call was told with, by the call.
	told map[string]string
}

type t3Said struct {
	block int
	text  string
}

// t3Event is one event of a thread's stream.
type t3Event struct {
	Type    string          `json:"type"`
	RunID   string          `json:"runId"`
	Payload json.RawMessage `json:"payload"`
}

type t3RunState struct {
	ID             string `json:"id"`
	Status         string `json:"status"`
	UserMessageID  string `json:"userMessageId"`
	ModelSelection struct {
		Model string `json:"model"`
	} `json:"modelSelection"`
}

type t3Item struct {
	ID            string          `json:"id"`
	RunID         string          `json:"runId"`
	Type          string          `json:"type"`
	Status        string          `json:"status"`
	Text          string          `json:"text"`
	Input         json.RawMessage `json:"input"`
	Output        json.RawMessage `json:"output"`
	OutputOmitted bool            `json:"outputOmitted"`
	ToolName      string          `json:"toolName"`
	FileName      string          `json:"fileName"`
	Pattern       string          `json:"pattern"`
	Patterns      []string        `json:"patterns"`
	Prompt        string          `json:"prompt"`
	Result        *string         `json:"result"`
	ParentItemID  string          `json:"parentItemId"`
	NativeItemRef struct {
		NativeID string `json:"nativeId"`
	} `json:"nativeItemRef"`
	Steps []struct {
		Text   string `json:"text"`
		Status string `json:"status"`
	} `json:"steps"`
	Failure struct {
		Message string `json:"message"`
	} `json:"failure"`
}

type t3Turn struct {
	RunID string `json:"runId"`
	Model string `json:"model"`
	Usage *struct {
		Input      int `json:"inputTokens"`
		Output     int `json:"outputTokens"`
		CacheRead  int `json:"cachedInputTokens"`
		CacheWrite int `json:"cacheCreationTokens"`
	} `json:"turnTokenUsage"`
}

// begin says which turn the next message's run is.
func (r *t3Reader) begin(turn, message, id string) { r.sent = &t3Sent{turn, message, id} }

// runOf is the run under way that is the turn, if one is.
func (r *t3Reader) runOf(turn string) string {
	for id, run := range r.runs {
		if run.turn == turn && run.started {
			return id
		}
	}
	return ""
}

// under is every run that has not ended.
func (r *t3Reader) under() []string {
	ids := make([]string, 0, len(r.runs))
	for id := range r.runs {
		ids = append(ids, id)
	}
	return ids
}

func (r *t3Reader) take(e t3Event) []Event {
	switch e.Type {
	case "run.created", "run.updated":
		var run t3RunState
		if json.Unmarshal(e.Payload, &run) != nil || run.ID == "" {
			return nil
		}
		return r.run(run, e.Type == "run.created")
	case "turn-item.updated":
		var item t3Item
		if json.Unmarshal(e.Payload, &item) != nil {
			return nil
		}
		if item.RunID == "" {
			item.RunID = e.RunID
		}
		if run := r.runs[item.RunID]; run != nil && run.started {
			return r.item(run, item)
		}
	case "provider-turn.updated":
		var turn t3Turn
		if json.Unmarshal(e.Payload, &turn) != nil {
			return nil
		}
		if turn.RunID == "" {
			turn.RunID = e.RunID
		}
		if run := r.runs[turn.RunID]; run != nil {
			if turn.Model != "" {
				run.model = turn.Model
			}
			if u := turn.Usage; u != nil {
				run.tokens = Tokens{Input: max(0, u.Input-u.CacheRead-u.CacheWrite), Output: u.Output, CacheRead: u.CacheRead, CacheWrite: u.CacheWrite}
			}
		}
	}
	return nil
}

// run follows one run from its first word to its end. Only a run seen
// made is followed: one that was there before the reader began is not its
// to tell.
func (r *t3Reader) run(s t3RunState, made bool) []Event {
	run := r.runs[s.ID]
	if run == nil {
		if !made {
			return nil
		}
		run = &t3Run{model: s.ModelSelection.Model, said: map[string]*t3Said{}, calls: map[string]string{}, open: map[string]bool{}, told: map[string]string{}}
		if r.sent != nil && r.sent.id == s.UserMessageID {
			run.turn, run.message = r.sent.turn, r.sent.message
			r.sent = nil
		} else if id, err := newID(); err == nil {
			run.turn = OwnTurn + id
		} else {
			return nil
		}
		if r.runs == nil {
			r.runs = map[string]*t3Run{}
		}
		r.runs[s.ID] = run
	}
	var out []Event
	start := func() {
		if !run.started {
			run.started, run.began = true, r.now()
			out = append(out, TurnStarted{Turn: run.turn, Message: run.message, Model: run.model})
		}
	}
	outcome := ""
	switch s.Status {
	case "starting", "running", "waiting":
		start()
	case "completed":
		outcome = Done
	case "interrupted", "cancelled", "rolled_back":
		outcome = Stopped
	case "failed":
		outcome = Failed
	}
	if outcome == "" {
		return out
	}
	// A run that ended before it was seen running still began and ended.
	start()
	for call := range run.open {
		out = append(out, ToolEnded{Call: call, Error: outcome != Done})
	}
	end := TurnEnded{Turn: run.turn, Outcome: outcome, Model: run.model, Tokens: run.tokens, Ms: r.now().Sub(run.began).Milliseconds()}
	if outcome == Failed {
		end.Error = run.err
		if end.Error == "" {
			end.Error = "T3 Code said the run failed"
		}
	}
	delete(r.runs, s.ID)
	r.ended = s.ID
	return append(out, end)
}

// t3Tools is the item types that are a tool call, and the name each is
// told under where the item names no tool of its own.
var t3Tools = map[string]string{
	"command_execution": "Bash",
	"dynamic_tool":      "Tool",
	"file_change":       "Edit",
	"file_search":       "Search",
	"web_search":        "WebSearch",
	"subagent":          "Agent",
}

func (r *t3Reader) item(run *t3Run, it t3Item) []Event {
	switch it.Type {
	case "assistant_message", "reasoning":
		said := run.said[it.ID]
		if said == nil {
			said = &t3Said{block: run.blocks}
			run.blocks++
			run.said[it.ID] = said
		}
		// T3 Code sends the text so far each time, so what is new is its end.
		if len(it.Text) <= len(said.text) || !strings.HasPrefix(it.Text, said.text) {
			return nil
		}
		more := Text{Turn: run.turn, Block: said.block, Delta: it.Text[len(said.text):]}
		said.text = it.Text
		if it.Type == "reasoning" {
			return []Event{Thinking(more)}
		}
		return []Event{more}
	case "todo_list":
		todos := make([]Todo, 0, len(it.Steps))
		for _, s := range it.Steps {
			status := s.Status
			if status == "running" {
				status = "in_progress"
			}
			todos = append(todos, Todo{Content: s.Text, Status: status, ActiveForm: s.Text})
		}
		return []Event{Todos{Turn: run.turn, Todos: todos}}
	case "error":
		if it.Failure.Message != "" {
			run.err = it.Failure.Message
		}
		return nil
	}
	name, tool := t3Tools[it.Type]
	if !tool {
		return nil
	}
	var out []Event
	over := it.Status != "running" && it.Status != "pending"
	input := t3Input(it)
	call := run.calls[it.ID]
	if call == "" {
		// T3 Code tells a call as the agent begins to write it, before any of
		// its input is there. It is told here once it asks for something.
		if !over && t3Unwritten(it) {
			return nil
		}
		call = it.NativeItemRef.NativeID
		if call == "" {
			call = it.ID
		}
		run.calls[it.ID], run.open[call] = call, true
		if it.ToolName != "" {
			name = it.ToolName
		}
		out = append(out, ToolStarted{Turn: run.turn, Call: call, Name: name, Input: input, Parent: run.calls[it.ParentItemID]})
		run.told[call] = string(input)
	}
	if !run.open[call] || !over {
		return out
	}
	end := ToolEnded{Call: call, Output: r.answer(it), Error: it.Status != "completed"}
	if len(input) > 0 && string(input) != run.told[call] {
		end.Input = input
	}
	delete(run.open, call)
	delete(run.told, call)
	return append(out, end)
}

// t3Unwritten says whether a call has none of its input yet.
func t3Unwritten(it t3Item) bool {
	switch it.Type {
	case "command_execution":
		return string(it.Input) == `""`
	case "dynamic_tool":
		return string(it.Input) == "{}"
	case "file_change":
		// The name T3 Code writes for a file it does not know yet.
		return it.FileName == "file"
	}
	return false
}

// t3Input is a call's input as the contract carries it: an object.
func t3Input(it t3Item) json.RawMessage {
	var in any
	switch it.Type {
	case "command_execution":
		var command string
		_ = json.Unmarshal(it.Input, &command)
		in = map[string]string{"command": command}
	case "file_change":
		in = map[string]string{"file_path": it.FileName}
	case "file_search":
		in = map[string]string{"pattern": it.Pattern}
	case "web_search":
		in = map[string][]string{"patterns": it.Patterns}
	case "subagent":
		in = map[string]string{"prompt": it.Prompt}
	default:
		if len(it.Input) > 0 && it.Input[0] == '{' {
			return it.Input
		}
		return nil
	}
	b, _ := json.Marshal(in)
	return b
}

// answer is what a finished call said, cut where it is very long.
func (r *t3Reader) answer(it t3Item) string {
	text := ""
	switch {
	case it.Result != nil:
		text = *it.Result
	case len(it.Output) > 0:
		text = t3Text(it.Output)
	case it.OutputOmitted && r.output != nil:
		text = r.output(it.ID)
	}
	return cutOutput(unwrapped(text))
}

// unwrapped is an answer out of the list of parts a tool server wraps it in:
// the words of each part, as an agent's own answers are told. Any other
// text stands as it is.
func unwrapped(text string) string {
	var parts []struct {
		Type string  `json:"type"`
		Text *string `json:"text"`
	}
	if !strings.HasPrefix(text, `[{"`) || json.Unmarshal([]byte(text), &parts) != nil {
		return text
	}
	lines := make([]string, 0, len(parts))
	for _, p := range parts {
		switch {
		case p.Type == "text" && p.Text != nil:
			lines = append(lines, *p.Text)
		case p.Type == "image" || p.Type == "resource" || p.Type == "resource_link":
			lines = append(lines, "["+p.Type+"]")
		default:
			return text
		}
	}
	return strings.Join(lines, "\n")
}

// t3Text is a call's answer as text: its words where it is words, and its
// JSON where it is not.
func t3Text(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	return string(raw)
}
