package host

import (
	"encoding/json"
	"hash/fnv"
	"slices"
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

	t3Place
	// ended is the run whose end was read last.
	ended string
}

// t3Place is how far a reader has read, which another reader goes on from.
type t3Place struct {
	// Sent is the message whose run has not begun.
	Sent *t3Sent           `json:"sent,omitempty"`
	Runs map[string]*t3Run `json:"runs,omitempty"`
	// Newest is the ordinal of the newest run read: a later one is new.
	Newest int `json:"newest"`
	// Agents are the subagents the thread started, by their task.
	Agents map[string]t3Agent `json:"agents,omitempty"`
}

type t3Sent struct {
	Turn    string `json:"turn"`
	Message string `json:"message"`
	ID      string `json:"id"`
}

type t3Run struct {
	Turn    string    `json:"turn"`
	Message string    `json:"message"`
	Model   string    `json:"model"`
	Began   time.Time `json:"began"`
	Started bool      `json:"started"`
	Tokens  Tokens    `json:"tokens"`
	Context *Context  `json:"context,omitempty"`
	Err     string    `json:"err,omitempty"`
	// Said is each answer and thinking item's block, and how much of its
	// text was told.
	Said   map[string]*t3Said `json:"said"`
	Blocks int                `json:"blocks"`
	// Calls is each tool item's call, by the item's id; Open is the ones
	// that have not ended.
	Calls map[string]string `json:"calls"`
	Open  map[string]bool   `json:"open"`
	// Told is the input each open call was told with, by the call.
	Told map[string]string `json:"told"`
}

// t3Said is a block of words told so far: how long it is, and its sum,
// which says whether a longer text goes on from it.
type t3Said struct {
	Block int    `json:"block"`
	Bytes int    `json:"bytes"`
	Sum   uint64 `json:"sum"`
}

// more is what a text adds to what was told, and nothing where it is not
// the same text gone on.
func (s *t3Said) more(text string) string {
	if len(text) <= s.Bytes || (s.Bytes > 0 && sumOf(text[:s.Bytes]) != s.Sum) {
		return ""
	}
	added := text[s.Bytes:]
	s.Bytes, s.Sum = len(text), sumOf(text)
	return added
}

func sumOf(text string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(text))
	return h.Sum64()
}

// t3Agent is a subagent a thread started: its own thread, on this machine
// or a linked one, and how it ended, empty while it works.
type t3Agent struct {
	Environment string `json:"environment,omitempty"`
	Thread      string `json:"thread,omitempty"`
	Over        string `json:"over,omitempty"`
}

// t3Thread is a thread as it stands, with all that was done in it.
type t3Thread struct {
	Thread struct {
		Model *t3Model `json:"modelSelection"`
	} `json:"thread"`
	Runs     []t3RunState `json:"runs"`
	Attempts []struct {
		ID    string `json:"id"`
		RunID string `json:"runId"`
	} `json:"attempts"`
	Turns    []t3Turn `json:"providerTurns"`
	Items    []t3Item `json:"turnItems"`
	Messages []struct {
		ID string `json:"id"`
	} `json:"messages"`
}

// t3Event is one event of a thread's stream.
type t3Event struct {
	Type    string          `json:"type"`
	RunID   string          `json:"runId"`
	Payload json.RawMessage `json:"payload"`
}

type t3RunState struct {
	ID             string `json:"id"`
	Ordinal        int    `json:"ordinal"`
	Status         string `json:"status"`
	UserMessageID  string `json:"userMessageId"`
	ModelSelection struct {
		Model string `json:"model"`
	} `json:"modelSelection"`
}

type t3Item struct {
	ID            string          `json:"id"`
	Ordinal       int             `json:"ordinal"`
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
	// Before and After are the tokens a compaction found and left.
	Before      int    `json:"beforeTokenCount"`
	After       *int   `json:"afterTokenCount"`
	Origin      string `json:"origin"`
	SubagentID  string `json:"subagentId"`
	ChildThread string `json:"childThreadId"`
	RemoteChild struct {
		Environment string `json:"environmentId"`
		Thread      string `json:"threadId"`
	} `json:"remoteChild"`
}

type t3Turn struct {
	RunID     string `json:"runId"`
	AttemptID string `json:"runAttemptId"`
	Model     string `json:"model"`
	Usage     *struct {
		Input      int `json:"inputTokens"`
		Output     int `json:"outputTokens"`
		CacheRead  int `json:"cachedInputTokens"`
		CacheWrite int `json:"cacheCreationTokens"`
	} `json:"turnTokenUsage"`
	// Holds is the session's context after the run's last answer.
	Holds *struct {
		Used    int `json:"usedTokens"`
		CacheMs int `json:"promptCacheTtlMs"`
	} `json:"tokenUsage"`
}

// begin says which turn the next message's run is.
func (r *t3Reader) begin(turn, message, id string) { r.Sent = &t3Sent{turn, message, id} }

// runOf is the run under way that is the turn, if one is.
func (r *t3Reader) runOf(turn string) string {
	for id, run := range r.Runs {
		if run.Turn == turn && run.Started {
			return id
		}
	}
	return ""
}

// under is every run that has not ended.
func (r *t3Reader) under() []string {
	ids := make([]string, 0, len(r.Runs))
	for id := range r.Runs {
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
		r.agent(item)
		if run := r.Runs[item.RunID]; run != nil && run.Started {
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
		r.used(turn)
	}
	return nil
}

// used takes the model a run ran on, and its tokens.
func (r *t3Reader) used(turn t3Turn) {
	run := r.Runs[turn.RunID]
	if run == nil {
		return
	}
	if turn.Model != "" {
		run.Model = turn.Model
	}
	if u := turn.Usage; u != nil {
		run.Tokens = Tokens{Input: max(0, u.Input-u.CacheRead-u.CacheWrite), Output: u.Output, CacheRead: u.CacheRead, CacheWrite: u.CacheWrite}
	}
	if h := turn.Holds; h != nil && h.Used > 0 && h.CacheMs > 0 {
		run.Context = &Context{Tokens: h.Used, CacheMs: h.CacheMs}
	}
}

// from takes the thread as it stands for the start: what was done in it
// before is not this reader's to tell.
func (r *t3Reader) from(t t3Thread) {
	for _, run := range t.Runs {
		r.Newest = max(r.Newest, run.Ordinal)
	}
	for _, it := range t.Items {
		r.agent(it)
	}
}

// catch tells what the thread did since the reader last read it, from the
// thread as it stands: the rest of each run it was telling, and each run
// that began since. T3 Code hands a thread whole to a reader that was away
// for more than a little.
func (r *t3Reader) catch(t t3Thread) []Event {
	runOf := make(map[string]string, len(t.Attempts))
	for _, a := range t.Attempts {
		runOf[a.ID] = a.RunID
	}
	items := map[string][]t3Item{}
	for _, it := range t.Items {
		r.agent(it)
		items[it.RunID] = append(items[it.RunID], it)
	}
	turns := map[string][]t3Turn{}
	for _, turn := range t.Turns {
		turn.RunID = firstOf(turn.RunID, runOf[turn.AttemptID])
		turns[turn.RunID] = append(turns[turn.RunID], turn)
	}
	slices.SortStableFunc(t.Runs, func(a, b t3RunState) int { return a.Ordinal - b.Ordinal })
	var out []Event
	for id := range r.Runs {
		if !slices.ContainsFunc(t.Runs, func(s t3RunState) bool { return s.ID == id }) {
			// Taken out of the thread, it ends no other way.
			out = append(out, r.run(t3RunState{ID: id, Status: "cancelled"}, false)...)
		}
	}
	for _, state := range t.Runs {
		had := r.Runs[state.ID] != nil
		if !had && (state.Ordinal <= r.Newest || state.Status == "rolled_back") {
			continue
		}
		if state.Status == "queued" || state.Status == "preparing" {
			out = append(out, r.run(state, true)...)
			continue
		}
		under := state
		under.Status = "running"
		out = append(out, r.run(under, true)...)
		run := r.Runs[state.ID]
		if run == nil {
			continue
		}
		did := items[state.ID]
		slices.SortStableFunc(did, func(a, b t3Item) int { return a.Ordinal - b.Ordinal })
		for _, it := range did {
			out = append(out, r.item(run, it)...)
		}
		for _, turn := range turns[state.ID] {
			r.used(turn)
		}
		out = append(out, r.run(state, true)...)
	}
	return out
}

// reached says the thread holds the message whose run has not begun, or
// that none waits.
func (r *t3Reader) reached(t t3Thread) bool {
	if r.Sent == nil {
		return true
	}
	for _, m := range t.Messages {
		if m.ID == r.Sent.ID {
			return true
		}
	}
	return false
}

// lost tells a message whose run never began as a turn that failed.
func (r *t3Reader) lost(why string) []Event {
	sent := r.Sent
	if sent == nil {
		return nil
	}
	r.Sent, r.ended = nil, ""
	return []Event{TurnStarted{Turn: sent.Turn, Message: sent.Message}, TurnEnded{Turn: sent.Turn, Outcome: Failed, Error: why}}
}

// agent keeps what an item says of a subagent the thread started.
func (r *t3Reader) agent(it t3Item) {
	if it.Type != "subagent" {
		return
	}
	// A task the thread handed out has an id of its own, and an agent's own
	// subagent is known by the agent's name for it.
	task := firstOf(it.NativeItemRef.NativeID, it.ID)
	if it.Origin == "app_owned" && it.SubagentID != "" {
		task = it.SubagentID
	}
	a := t3Agent{Thread: it.ChildThread}
	if a.Thread == "" {
		a.Environment, a.Thread = it.RemoteChild.Environment, it.RemoteChild.Thread
	}
	switch it.Status {
	case "completed":
		a.Over = "completed"
	case "failed":
		a.Over = "failed"
	case "interrupted", "cancelled":
		a.Over = "stopped"
	}
	if r.Agents == nil {
		r.Agents = map[string]t3Agent{}
	}
	r.Agents[task] = a
}

// run follows one run from its first word to its end. Only a run seen
// made is followed: one that was there before the reader began is not its
// to tell.
func (r *t3Reader) run(s t3RunState, made bool) []Event {
	run := r.Runs[s.ID]
	if run == nil {
		// One read before, told again by a stream that went back a little, was
		// told already.
		if !made || (s.Ordinal > 0 && s.Ordinal <= r.Newest) {
			return nil
		}
		run = &t3Run{Model: s.ModelSelection.Model, Said: map[string]*t3Said{}, Calls: map[string]string{}, Open: map[string]bool{}, Told: map[string]string{}}
		r.Newest = max(r.Newest, s.Ordinal)
		if r.Sent != nil && r.Sent.ID == s.UserMessageID {
			run.Turn, run.Message = r.Sent.Turn, r.Sent.Message
			r.Sent = nil
		} else if id, err := newID(); err == nil {
			run.Turn = OwnTurn + id
		} else {
			return nil
		}
		if r.Runs == nil {
			r.Runs = map[string]*t3Run{}
		}
		r.Runs[s.ID] = run
	}
	var out []Event
	start := func() {
		if !run.Started {
			run.Started, run.Began = true, r.now()
			out = append(out, TurnStarted{Turn: run.Turn, Message: run.Message, Model: run.Model})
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
	for call := range run.Open {
		out = append(out, ToolEnded{Call: call, Error: outcome != Done})
	}
	end := TurnEnded{Turn: run.Turn, Outcome: outcome, Model: run.Model, Tokens: run.Tokens, Ms: r.now().Sub(run.Began).Milliseconds(), Context: run.Context}
	if outcome == Failed {
		end.Error = run.Err
		if end.Error == "" {
			end.Error = "T3 Code said the run failed"
		}
	}
	delete(r.Runs, s.ID)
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
		said := run.Said[it.ID]
		if said == nil {
			said = &t3Said{Block: run.Blocks}
			run.Blocks++
			run.Said[it.ID] = said
		}
		// T3 Code sends the text so far each time, so what is new is its end.
		added := said.more(it.Text)
		if added == "" {
			return nil
		}
		more := Text{Turn: run.Turn, Block: said.Block, Delta: added}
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
		return []Event{Todos{Turn: run.Turn, Todos: todos}}
	case "compaction":
		if it.Status != "completed" || run.Calls[it.ID] != "" {
			return nil
		}
		run.Calls[it.ID] = it.Type
		// T3 Code does not say who asked for it.
		return []Event{Compacted{Trigger: "auto", Before: it.Before, After: it.After}}
	case "error":
		if it.Failure.Message != "" {
			run.Err = it.Failure.Message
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
	call := run.Calls[it.ID]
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
		run.Calls[it.ID], run.Open[call] = call, true
		if it.ToolName != "" {
			name = it.ToolName
		}
		out = append(out, ToolStarted{Turn: run.Turn, Call: call, Name: name, Input: input, Parent: run.Calls[it.ParentItemID]})
		run.Told[call] = string(input)
	}
	if !run.Open[call] || !over {
		return out
	}
	end := ToolEnded{Call: call, Output: r.answer(it), Error: it.Status != "completed"}
	if len(input) > 0 && string(input) != run.Told[call] {
		end.Input = input
	}
	delete(run.Open, call)
	delete(run.Told, call)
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
