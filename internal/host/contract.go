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
	"strings"
)

// Contract is the contract's number, as the runner's hello says it. It
// moves only on a break no host could pass over: what the runner can do it
// names in its hello's can, and each side passes over what it does not
// know, so a hub and a runner of different releases still run a
// conversation together.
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
	// Mark is the emoji that leads the conversation's name where its person
	// sees it: what kind of conversation it is; to a runner that named names.
	Mark string
	// Repository is the repository a start or a resume says its
	// conversation builds in, as host/owner/name; to a runner that named
	// worktree.
	Repository string
	// Model and Effort are what a start or a resume says its conversation
	// runs on, as the hub decided them: a model by its id or by a family's
	// name, such as opus for the newest one, and how hard it thinks. Empty
	// is no word of the hub's; to a runner that named model and effort.
	Model  string
	Effort string
	// Stack is every instruction a start's or a resume's conversation reads,
	// as one text, where they are not its person's own; to a runner that
	// named stack.
	Stack   string
	Session string
	Turn    string
	Message string
	Words   string
	// Files are those a send carries, each by its path at the hub, to a
	// runner that named files.
	Files []File
	After int
	// Call and Answer are an answer's: the tool call its question waits
	// in, and the person's answer as the contract writes it.
	Call   string
	Answer json.RawMessage
	// From is where a resume goes on from, nil for where its session
	// stands; to a runner that named rewind or fork.
	From *From
	// Limits are what a send's turn may take, nil for no limit of the
	// hub's; to a runner that named limits.
	Limits *TurnLimits
	// Hold is a send to an item's builder: its conversation stays in its
	// person's list while it rests, until a settle; to a runner that named
	// hold.
	Hold bool
	// Runs is what a send's turn runs on, nil for what the conversation runs
	// on already; to a runner that named switch.
	Runs *Runs
}

// Runs is the whole of what a turn runs on, as the hub decided it: its
// model, empty for the host's own, and how hard it thinks, empty for the
// model's own level.
type Runs struct {
	Model  string `json:"model"`
	Effort string `json:"effort"`
}

// From is where a resume goes on from: At, an entry of the session, where
// the person went back to, empty for its end; and Fork, the conversation
// whose session it is, for a copy that goes on in a session of its own.
type From struct {
	At   string `json:"at"`
	Fork string `json:"fork,omitempty"`
}

// TurnLimits are what one turn may take: its cost in US dollars, which
// the meter of the host's model holds it to, and its steps, which the
// runner counts: a step is one answer of the agent's own, with every tool
// it calls. More is the bigger budget the turn moves to by itself when it
// nears a limit and is still getting somewhere, nil for none; to a runner
// that named grow.
type TurnLimits struct {
	USD   float64     `json:"usd"`
	Steps int         `json:"steps"`
	More  *TurnLimits `json:"more"`
}

// fits says whether the limits are ones a turn can be held to.
func (l TurnLimits) fits() bool {
	return l.USD >= 0 && l.Steps >= 0 && (l.More == nil || (l.More.More == nil && l.More.fits()))
}

// File is a file on the wire: never its bytes, which would hold back every
// conversation the line carries, but its path at the hub, which the other
// side fetches, or stores to, under its own token.
type File struct {
	Name string `json:"name"`
	Type string `json:"type"`
	Size int64  `json:"size"`
	Path string `json:"path"`
}

// files reads a send's files: none, or a list of files whole, each by a
// path at the hub and none with its bytes.
func files(raw json.RawMessage) ([]File, bool) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, true
	}
	var each []map[string]json.RawMessage
	if json.Unmarshal(raw, &each) != nil || each == nil {
		return nil, false
	}
	out := make([]File, 0, len(each))
	for _, o := range each {
		var f File
		if _, has := o["data"]; has || o == nil {
			return nil, false
		}
		b, _ := json.Marshal(o)
		if json.Unmarshal(b, &f) != nil || f.Name == "" || f.Size < 0 || !strings.HasPrefix(f.Path, "/") {
			return nil, false
		}
		out = append(out, f)
	}
	return out, true
}

// Answer is the person's answer to a question: each question's text to
// its answer, a yes or no to a plan, or whether a secret was saved, with
// their own words beside it.
type Answer struct {
	Answers map[string]string `json:"answers,omitempty"`
	Allow   *bool             `json:"allow,omitempty"`
	Saved   *bool             `json:"saved,omitempty"`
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
	mark := func() string {
		if len(o["mark"]) == 0 {
			return ""
		}
		return filled("mark")
	}
	id, _ := str("id")
	c := Command{ID: filled("id"), Conversation: filled("conversation")}
	c.Do, _ = str("do")
	switch c.Do {
	case "start":
		c.Person, c.Name, c.Mark = filled("person"), text("name"), mark()
		c.Repository, _ = str("repository")
		c.Model, _ = str("model")
		c.Effort, _ = str("effort")
		c.Stack, _ = str("stack")
	case "resume":
		c.Person, c.Name, c.Mark, c.Session = filled("person"), text("name"), mark(), filled("session")
		c.Repository, _ = str("repository")
		c.Model, _ = str("model")
		c.Effort, _ = str("effort")
		c.Stack, _ = str("stack")
		if raw := bytes.TrimSpace(o["from"]); len(raw) > 0 {
			var f struct {
				At   *string `json:"at"`
				Fork string  `json:"fork"`
			}
			if raw[0] != '{' || json.Unmarshal(raw, &f) != nil {
				ok = false
			} else {
				c.From = &From{Fork: f.Fork}
				if f.At != nil {
					c.From.At = *f.At
				}
			}
		}
	case "send", "steer":
		c.Turn, c.Message, c.Words = filled("turn"), filled("message"), text("words")
		if c.Do == "send" {
			var fits bool
			if c.Files, fits = files(o["files"]); !fits {
				ok = false
			}
			if raw := bytes.TrimSpace(o["limits"]); len(raw) > 0 {
				var l TurnLimits
				if raw[0] != '{' || json.Unmarshal(raw, &l) != nil || !l.fits() {
					ok = false
				} else {
					c.Limits = &l
				}
			}
			if raw := bytes.TrimSpace(o["hold"]); len(raw) > 0 {
				if string(raw) != "true" {
					ok = false
				}
				c.Hold = true
			}
			if raw := bytes.TrimSpace(o["runs"]); len(raw) > 0 {
				if raw[0] != '{' || json.Unmarshal(raw, &c.Runs) != nil {
					ok = false
				}
			}
		}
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
	case "wind-down":
		c.Turn = filled("turn")
	case "rename":
		c.Name, c.Mark = filled("name"), filled("mark")
	case "interrupt", "settle", "stop":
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

// hello is the runner's first frame. Can names what its agent can do
// beyond the contract's verbs, and Cannot the verbs it has no way to do.
// Holds are the conversations it goes on with from the runner before it.
type hello struct {
	Hello  int      `json:"hello"`
	Agent  string   `json:"agent"`
	Person string   `json:"person"`
	Can    []string `json:"can,omitempty"`
	Cannot []string `json:"cannot,omitempty"`
	Holds  []string `json:"holds,omitempty"`
}

// frame is one event on the wire: its conversation, and its place, which
// counts from 1 each time the conversation is opened.
type frame struct {
	Conversation string `json:"conversation"`
	N            int    `json:"n"`
	Event        Event  `json:"event"`
}

// named says its person named a conversation themself, on this machine. It
// is no event: the conversation need not be open.
type named struct {
	Named struct {
		Conversation string `json:"conversation"`
		Name         string `json:"name"`
	} `json:"named"`
}

// Tokens are a turn's tokens.
type Tokens struct {
	Input      int `json:"input"`
	Output     int `json:"output"`
	CacheRead  int `json:"cacheRead"`
	CacheWrite int `json:"cacheWrite"`
}

// Context is what the agent's session held when a turn ended, and how long
// the model keeps it cached: the hub has a quiet conversation summed up
// before that ends, and only it knows which are quiet.
type Context struct {
	Tokens  int `json:"tokens"`
	CacheMs int `json:"cacheMs"`
}

// How long the model keeps what it was asked to cache for an hour, and for
// five minutes.
const (
	hourMs        = 3_600_000
	fiveMinutesMs = 300_000
)

// Todo is one line of the agent's list.
type Todo struct {
	Content    string `json:"content"`
	Status     string `json:"status"`
	ActiveForm string `json:"activeForm"`
}

// Ask is what the agent waits on its person for: its questions, a yes to
// the plan it proposed, or a secret its person types into a private card,
// which the hub stores under Name and the agent never sees.
type Ask struct {
	Kind      string     `json:"kind"`
	Questions []Question `json:"questions,omitempty"`
	Plan      *string    `json:"plan,omitempty"`
	Name      string     `json:"name,omitempty"`
	Label     string     `json:"label,omitempty"`
	Reason    *string    `json:"reason,omitempty"`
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
		// Answer is the agent's answer the call came in, where the agent names
		// them: calls of one answer are one step. It stays off the wire.
		Answer string
	}
	// ToolEnded is a call's end, with each picture it handed the agent, by
	// a path the other side fetches: on the runner's own line, where the
	// runner put it on its computer; on the hub's, where the hub keeps it.
	// Input is the call's whole input, where its start was told before the
	// agent had written all of it.
	ToolEnded struct {
		Call     string
		Input    json.RawMessage
		Output   string
		Error    bool
		Pictures []File
	}
	// Pushed is a push the agent's shell made: the repository as
	// host/owner/name, the branch it went to, and the commits it put there,
	// oldest first, so the hub knows whose work each is before a forge
	// says so.
	Pushed struct {
		Repository string
		Branch     string
		Commits    []PushedCommit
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
	// TurnGrew says the turn neared the limit Why and went on, on the
	// bigger budget its send allowed.
	TurnGrew struct {
		Turn  string
		Why   string
		USD   float64
		Steps int
	}
	// TurnEnded ends a turn: Point is the session's newest entry the turn
	// wrote, where a resume may go on from; Limit the limit that ended it;
	// Resumable a turn the host cut short, which its person may go on
	// with; and Running says work the agent left going still runs.
	TurnEnded struct {
		Turn      string
		Outcome   string
		Model     string
		Tokens    Tokens
		CostUSD   float64
		Ms        int64
		Error     string
		Point     string
		Limit     string
		Resumable bool
		Running   bool
		// Context is nil where the agent's app did not say.
		Context *Context
	}
	// Suggestion is what the person might say next, after the turn that
	// ended.
	Suggestion struct {
		Turn string
		Text string
	}
	// TaskStarted and TaskEnded are work the agent set going on its own, in
	// the background or in a subagent. Link opens the agent's own
	// conversation on its person's machine, where it has one there.
	TaskStarted struct {
		Task        string
		Description string
		Call        string
		Background  bool
		Link        string
	}
	TaskEnded struct {
		Task    string
		Status  string
		Summary string
	}
	// Compacted says the agent's context was summed up, by itself or when
	// asked, and its size before and after.
	Compacted struct {
		Trigger string
		Before  int
		After   *int
	}
	// Limits are the model's usage limits for the credential the host
	// spends, when they change.
	Limits struct {
		Status   string
		Window   string
		Used     *float64
		ResetsAt string
	}
	// Steered tells a steer's message: the agent read it in the turn
	// (Taken), or the turn ended before it did, and the hub sends it as the
	// next turn. Each steer is told once, before its turn ends.
	Steered struct {
		Message string
		Taken   bool
	}
	// SessionEnded says the session's process is gone. Ceiling says it was
	// killed because its sandbox passed its memory ceiling, for the shared
	// host to hear; the hub reads Error.
	SessionEnded struct {
		Why     string
		Error   string
		Ceiling bool
	}
)

func (TurnStarted) kind() string  { return "turn.started" }
func (Text) kind() string         { return "text" }
func (Thinking) kind() string     { return "thinking" }
func (ToolStarted) kind() string  { return "tool.started" }
func (ToolEnded) kind() string    { return "tool.ended" }
func (Pushed) kind() string       { return "pushed" }
func (Todos) kind() string        { return "todos" }
func (Asked) kind() string        { return "asked" }
func (TurnGrew) kind() string     { return "turn.grew" }
func (TurnEnded) kind() string    { return "turn.ended" }
func (Steered) kind() string      { return "steered" }
func (SessionEnded) kind() string { return "session.ended" }
func (Suggestion) kind() string   { return "suggestion" }
func (TaskStarted) kind() string  { return "task.started" }
func (TaskEnded) kind() string    { return "task.ended" }
func (Compacted) kind() string    { return "compacted" }
func (Limits) kind() string       { return "limits" }

// Limit names a turn's end at a limit.
const (
	LimitCost  = "cost"
	LimitSteps = "steps"
)

// A PushedCommit is one commit of a push: its whole hash, its message, and
// the files it changed.
type PushedCommit struct {
	Sha     string   `json:"sha"`
	Message string   `json:"message"`
	Files   []string `json:"files"`
}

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
		if len(e.Input) > 0 {
			m["input"] = e.Input
		}
		if len(e.Pictures) > 0 {
			m["pictures"] = e.Pictures
		}
	case Pushed:
		m["repository"], m["branch"], m["commits"] = e.Repository, e.Branch, e.Commits
	case Todos:
		m["turn"], m["todos"] = e.Turn, append([]Todo{}, e.Todos...)
	case Asked:
		m["turn"], m["call"], m["ask"] = e.Turn, e.Call, e.Ask
	case TurnGrew:
		m["turn"], m["why"], m["usd"], m["steps"] = e.Turn, e.Why, e.USD, e.Steps
	case TurnEnded:
		m["turn"], m["outcome"], m["model"], m["tokens"], m["costUsd"], m["ms"] = e.Turn, e.Outcome, e.Model, e.Tokens, e.CostUSD, e.Ms
		if e.Error != "" {
			m["error"] = e.Error
		}
		if e.Point != "" {
			m["point"] = e.Point
		}
		if e.Limit != "" {
			m["limit"] = e.Limit
		}
		if e.Resumable {
			m["resumable"] = true
		}
		if e.Running {
			m["running"] = true
		}
		if e.Context != nil {
			m["context"] = e.Context
		}
	case Suggestion:
		m["turn"], m["text"] = e.Turn, e.Text
	case TaskStarted:
		m["task"], m["description"], m["background"] = e.Task, e.Description, e.Background
		if e.Call != "" {
			m["call"] = e.Call
		}
		if e.Link != "" {
			m["link"] = e.Link
		}
	case TaskEnded:
		m["task"], m["status"], m["summary"] = e.Task, e.Status, e.Summary
	case Compacted:
		m["trigger"], m["before"] = e.Trigger, e.Before
		if e.After != nil {
			m["after"] = *e.After
		}
	case Limits:
		m["status"] = e.Status
		if e.Window != "" {
			m["window"] = e.Window
		}
		if e.Used != nil {
			m["used"] = *e.Used
		}
		if e.ResetsAt != "" {
			m["resetsAt"] = e.ResetsAt
		}
	case Steered:
		m["message"], m["taken"] = e.Message, e.Taken
	case SessionEnded:
		m["why"] = e.Why
		if e.Error != "" {
			m["error"] = e.Error
		}
		if e.Ceiling {
			m["ceiling"] = true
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
