// Package host is the runner: it speaks the host contract (ORC-0077
// point 3) for one person, on whatever computer it is started on, and
// runs each conversation it is handed in an agent's own session.
//
// A frame is one JSON object on one line. The hub's commands come in on
// the runner's input; its replies and each conversation's numbered events
// go out on its output. The contract's own repository holds the frames in
// words and the suite every host passes; this file is the runner's copy of
// the shapes.
package host

import (
	"bytes"
	"encoding/json"
)

// Contract is the version of the contract the runner speaks, as its hello
// says.
const Contract = 1

// OwnTurn begins the id of a turn the agent began itself.
const OwnTurn = "own_"

// A Refusal is why the runner refuses a command.
type Refusal string

const (
	NotYours       Refusal = "not-yours"
	NoConversation Refusal = "no-conversation"
	NoSession      Refusal = "no-session"
	Busy           Refusal = "busy"
	BadFrame       Refusal = "bad-frame"
	// NoTurn refuses a steer whose turn is not running: it ended first;
	// and an answer to a call no question waits on.
	NoTurn Refusal = "no-turn"
	// Cannot refuses a verb the agent has no way to do.
	Cannot Refusal = "cannot"
)

// Command is one command off the wire, whole: the fields its verb needs
// are filled.
type Command struct {
	Do           string
	ID           string
	Conversation string
	Person       string
	Name         string
	Session      string
	Turn         string
	Message      string
	Words        string
	After        int
	// Call and Answer are an answer's: the tool call its question waits
	// in, and the person's answer as the contract writes it.
	Call   string
	Answer json.RawMessage
}

// Answer is the person's answer to a question: each question's text to
// its answer, or a yes or no to a plan, with their own words beside it.
type Answer struct {
	Answers map[string]string `json:"answers,omitempty"`
	Allow   *bool             `json:"allow,omitempty"`
	Note    string            `json:"note,omitempty"`
}

// parseCommand reads one line as a command. A line that is not one, whole,
// answers false, with the id it named, if it named one, for the refusal.
func parseCommand(line []byte) (Command, string, bool) {
	var o map[string]json.RawMessage
	if json.Unmarshal(line, &o) != nil || o == nil {
		return Command{}, "", false
	}
	str := func(k string) (string, bool) {
		raw := bytes.TrimSpace(o[k])
		if len(raw) == 0 || raw[0] != '"' {
			return "", false
		}
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return "", false
		}
		return s, true
	}
	ok := true
	filled := func(k string) string {
		s, is := str(k)
		if !is || s == "" {
			ok = false
		}
		return s
	}
	text := func(k string) string {
		s, is := str(k)
		if !is {
			ok = false
		}
		return s
	}
	id, _ := str("id")
	c := Command{ID: filled("id"), Conversation: filled("conversation")}
	c.Do, _ = str("do")
	switch c.Do {
	case "start":
		c.Person, c.Name = filled("person"), text("name")
	case "resume":
		c.Person, c.Name, c.Session = filled("person"), text("name"), filled("session")
	case "send", "steer":
		c.Turn, c.Message, c.Words = filled("turn"), filled("message"), text("words")
	case "answer":
		c.Call = filled("call")
		var a *Answer
		raw := bytes.TrimSpace(o["answer"])
		if len(raw) == 0 || raw[0] != '{' || json.Unmarshal(raw, &a) != nil || a == nil {
			ok = false
		} else {
			c.Answer = raw
		}
	case "stream":
		var after *int
		if json.Unmarshal(o["after"], &after) != nil || after == nil || *after < 0 {
			ok = false
		} else {
			c.After = *after
		}
	case "interrupt", "stop":
	default:
		ok = false
	}
	return c, id, ok
}

// reply is the runner's answer to one command.
type reply struct {
	Re      string  `json:"re"`
	OK      bool    `json:"ok"`
	Session string  `json:"session,omitempty"`
	At      *int    `json:"at,omitempty"`
	Gap     bool    `json:"gap,omitempty"`
	Why     Refusal `json:"why,omitempty"`
	Says    string  `json:"says,omitempty"`
}

// hello is the runner's first frame. Cannot names the verbs its agent has
// no way to do.
type hello struct {
	Hello  int      `json:"hello"`
	Agent  string   `json:"agent"`
	Person string   `json:"person"`
	Cannot []string `json:"cannot,omitempty"`
}

// frame is one event on the wire: its conversation, and its place, which
// counts from 1 each time the conversation is opened.
type frame struct {
	Conversation string `json:"conversation"`
	N            int    `json:"n"`
	Event        Event  `json:"event"`
}

// Tokens are a turn's tokens.
type Tokens struct {
	Input      int `json:"input"`
	Output     int `json:"output"`
	CacheRead  int `json:"cacheRead"`
	CacheWrite int `json:"cacheWrite"`
}

// Todo is one line of the agent's list.
type Todo struct {
	Content    string `json:"content"`
	Status     string `json:"status"`
	ActiveForm string `json:"activeForm"`
}

// Ask is what the agent waits on its person for: its questions, or a yes
// to the plan it proposed.
type Ask struct {
	Kind      string     `json:"kind"`
	Questions []Question `json:"questions,omitempty"`
	Plan      *string    `json:"plan,omitempty"`
}

// Question is one question with its choices; the person may always answer
// in their own words.
type Question struct {
	Question    string   `json:"question"`
	Header      string   `json:"header"`
	Options     []Option `json:"options"`
	MultiSelect bool     `json:"multiSelect"`
}

// Option is one choice of a question.
type Option struct {
	Label       string `json:"label"`
	Description string `json:"description"`
}

// Event is one thing a conversation did. Each kind is its own type, so a
// field that must be on the wire is there when it is zero.
type Event interface{ kind() string }

// How a turn ended.
const (
	Done    = "done"
	Stopped = "stopped"
	Failed  = "failed"
)

// Why a session ended.
const (
	WhyStopped = "stopped"
	WhyIdle    = "idle"
	WhyExited  = "exited"
)

type (
	// TurnStarted begins a turn: the hub's, on the message it sent, or the
	// agent's own, with an id that starts OwnTurn and no message.
	TurnStarted struct {
		Turn    string
		Message string
		Model   string
	}
	// Text is more of the answer's text; Thinking is more of its thinking.
	Text struct {
		Turn  string
		Block int
		Delta string
	}
	Thinking Text
	// ToolStarted is a tool call; Parent is the call of the subagent it
	// runs under.
	ToolStarted struct {
		Turn   string
		Call   string
		Name   string
		Input  json.RawMessage
		Parent string
	}
	ToolEnded struct {
		Call   string
		Output string
		Error  bool
	}
	Todos struct {
		Turn  string
		Todos []Todo
	}
	// Asked says the agent waits on its person, in the tool call Call,
	// until an answer names it or the turn ends. Ask is the question or
	// the plan, as the contract writes it.
	Asked struct {
		Turn string
		Call string
		Ask  Ask
	}
	TurnEnded struct {
		Turn    string
		Outcome string
		Model   string
		Tokens  Tokens
		CostUSD float64
		Ms      int64
		Error   string
	}
	// Steered tells a steer's message: the agent read it in the turn
	// (Taken), or the turn ended before it did, and the hub sends it as the
	// next turn. Each steer is told once, before its turn ends.
	Steered struct {
		Message string
		Taken   bool
	}
	// SessionEnded says the session's process is gone.
	SessionEnded struct {
		Why   string
		Error string
	}
)

func (TurnStarted) kind() string  { return "turn.started" }
func (Text) kind() string         { return "text" }
func (Thinking) kind() string     { return "thinking" }
func (ToolStarted) kind() string  { return "tool.started" }
func (ToolEnded) kind() string    { return "tool.ended" }
func (Todos) kind() string        { return "todos" }
func (Asked) kind() string        { return "asked" }
func (TurnEnded) kind() string    { return "turn.ended" }
func (Steered) kind() string      { return "steered" }
func (SessionEnded) kind() string { return "session.ended" }

// wire is an event as the contract writes it.
func wire(e Event) map[string]any {
	m := map[string]any{"kind": e.kind()}
	switch e := e.(type) {
	case TurnStarted:
		m["turn"], m["message"], m["model"] = e.Turn, e.Message, e.Model
	case Text:
		m["turn"], m["block"], m["delta"] = e.Turn, e.Block, e.Delta
	case Thinking:
		m["turn"], m["block"], m["delta"] = e.Turn, e.Block, e.Delta
	case ToolStarted:
		m["turn"], m["call"], m["name"] = e.Turn, e.Call, e.Name
		m["input"] = e.Input
		if len(e.Input) == 0 {
			m["input"] = nil
		}
		if e.Parent != "" {
			m["parent"] = e.Parent
		}
	case ToolEnded:
		m["call"], m["output"], m["error"] = e.Call, e.Output, e.Error
	case Todos:
		m["turn"], m["todos"] = e.Turn, append([]Todo{}, e.Todos...)
	case Asked:
		m["turn"], m["call"], m["ask"] = e.Turn, e.Call, e.Ask
	case TurnEnded:
		m["turn"], m["outcome"], m["model"], m["tokens"], m["costUsd"], m["ms"] = e.Turn, e.Outcome, e.Model, e.Tokens, e.CostUSD, e.Ms
		if e.Error != "" {
			m["error"] = e.Error
		}
	case Steered:
		m["message"], m["taken"] = e.Message, e.Taken
	case SessionEnded:
		m["why"] = e.Why
		if e.Error != "" {
			m["error"] = e.Error
		}
	}
	return m
}

func (f frame) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Conversation string         `json:"conversation"`
		N            int            `json:"n"`
		Event        map[string]any `json:"event"`
	}{f.Conversation, f.N, wire(f.Event)})
}
