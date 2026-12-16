package host

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

// outputLimit cuts a tool's output; the model still saw it whole.
const outputLimit = 20000

// todoTool is the tool whose call is told as the agent's list.
const todoTool = "TodoWrite"

// turnReader reads one turn of Claude Code's stream-json as the
// contract's events. The answer's text and thinking come from the stream
// as they grow; a tool call comes whole from the assistant's message, and
// its end from the result Claude Code hands back.
type turnReader struct {
	turn  string
	began time.Time
	// blocks are the answer's parts so far, across every model call of the
	// turn; parts maps this model call's content index to the turn's part.
	blocks int
	parts  map[int]part
	// hidden are calls told as something other than a tool call.
	hidden map[string]bool
}

type part struct {
	block    int
	thinking bool
}

type streamEvent struct {
	Type         string `json:"type"`
	Index        int    `json:"index"`
	ContentBlock struct {
		Type string `json:"type"`
	} `json:"content_block"`
	Delta struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		Thinking string `json:"thinking"`
	} `json:"delta"`
}

type block struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
	Text      string          `json:"text"`
}

func (t *turnReader) read(l line) []Event {
	switch l.Type {
	case "stream_event":
		if l.ParentToolUseID != nil {
			return nil
		}
		return t.stream(l.Event)
	case "assistant":
		return t.calls(l)
	case "user":
		return t.results(l)
	}
	return nil
}

func (t *turnReader) stream(raw json.RawMessage) []Event {
	var e streamEvent
	if json.Unmarshal(raw, &e) != nil {
		return nil
	}
	switch e.Type {
	case "message_start":
		t.parts = map[int]part{}
	case "content_block_start":
		if kind := e.ContentBlock.Type; kind == "text" || kind == "thinking" {
			if t.parts == nil {
				t.parts = map[int]part{}
			}
			t.parts[e.Index] = part{block: t.blocks, thinking: kind == "thinking"}
			t.blocks++
		}
	case "content_block_delta":
		p, ok := t.parts[e.Index]
		if !ok {
			return nil
		}
		// A thinking part may arrive with nothing in it when its text is not
		// shown; nothing is told for it.
		if e.Delta.Type == "text_delta" && !p.thinking && e.Delta.Text != "" {
			return []Event{Text{Turn: t.turn, Block: p.block, Delta: e.Delta.Text}}
		}
		if e.Delta.Type == "thinking_delta" && p.thinking && e.Delta.Thinking != "" {
			return []Event{Thinking{Turn: t.turn, Block: p.block, Delta: e.Delta.Thinking}}
		}
	}
	return nil
}

func blocks(raw json.RawMessage) []block {
	var bs []block
	_ = json.Unmarshal(raw, &bs)
	return bs
}

func (t *turnReader) calls(l line) []Event {
	var out []Event
	for _, b := range blocks(l.Message.Content) {
		if b.Type != "tool_use" && b.Type != "server_tool_use" && b.Type != "mcp_tool_use" {
			continue
		}
		if (b.Name == questionTool || b.Name == planTool) && l.ParentToolUseID == nil {
			// It is told as the Asked its call waits in.
			if t.hidden == nil {
				t.hidden = map[string]bool{}
			}
			t.hidden[b.ID] = true
			continue
		}
		if b.Name == todoTool {
			if t.hidden == nil {
				t.hidden = map[string]bool{}
			}
			t.hidden[b.ID] = true
			// A subagent's own list is its own.
			if l.ParentToolUseID == nil {
				out = append(out, Todos{Turn: t.turn, Todos: todosOf(b.Input)})
			}
			continue
		}
		call := ToolStarted{Turn: t.turn, Call: b.ID, Name: b.Name, Input: b.Input}
		if l.ParentToolUseID != nil {
			call.Parent = *l.ParentToolUseID
		}
		out = append(out, call)
	}
	return out
}

func (t *turnReader) results(l line) []Event {
	var out []Event
	for _, b := range blocks(l.Message.Content) {
		if b.Type != "tool_result" || t.hidden[b.ToolUseID] {
			continue
		}
		out = append(out, ToolEnded{Call: b.ToolUseID, Output: outputText(b.Content), Error: b.IsError})
	}
	return out
}

// outputText is a tool's output as text: its text parts joined, anything
// else named, cut at outputLimit.
func outputText(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) != nil {
		var lines []string
		for _, p := range blocks(raw) {
			if p.Type == "text" {
				lines = append(lines, p.Text)
			} else {
				lines = append(lines, "["+p.Type+"]")
			}
		}
		text = strings.Join(lines, "\n")
	}
	return cutOutput(text)
}

// cutOutput cuts a tool's output at outputLimit, and says so.
func cutOutput(text string) string {
	if r := []rune(text); len(r) > outputLimit {
		return string(r[:outputLimit]) + "\n[cut at " + strconv.Itoa(outputLimit) + " characters]"
	}
	return text
}

func todosOf(input json.RawMessage) []Todo {
	var in struct {
		Todos []Todo `json:"todos"`
	}
	_ = json.Unmarshal(input, &in)
	out := []Todo{}
	for _, t := range in.Todos {
		if t.ActiveForm == "" {
			t.ActiveForm = t.Content
		}
		if t.Content != "" && (t.Status == "pending" || t.Status == "in_progress" || t.Status == "completed") {
			out = append(out, t)
		}
	}
	return out
}
