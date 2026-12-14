package claude

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/orchard-suite/graft/internal/sweep"
)

// A run's whole conversation is kept (GRF-6011): with Request.Events set,
// the engine writes every stream-json event Claude Code prints, the user
// messages it replays among them, to the run's output as an event line. An event line
// opens with EventMark and holds one JSON object; a reader that keeps the
// conversation takes those lines, and a log never shows them.

// EventMark opens an event line of a run's output.
const EventMark = '\x1e'

// maxEventString is the most of one string an event keeps; a longer one,
// such as a big file a tool read, keeps its start and says how much more
// there was.
const maxEventString = 64 << 10

// Event is one kept event: when the engine read it, and the event.
type Event struct {
	At    time.Time       `json:"at"`
	Event json.RawMessage `json:"event"`
}

// keep writes one event line for a stream-json line, swept of secrets. A
// private run's event keeps its shape only (GRF-5014): its type, the tools
// it called, and its usage, never a word the agent wrote or read.
func (rd *reader) keep(b []byte) {
	if !rd.events {
		return
	}
	var v any
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if d.Decode(&v) != nil {
		return
	}
	if rd.private {
		v = shapeOf(v)
	} else {
		v = swept(v)
	}
	writeEvent(rd.out, v)
}

func writeEvent(out io.Writer, v any) {
	var b bytes.Buffer
	b.WriteByte(EventMark)
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if e.Encode(Event{At: time.Now().UTC(), Event: mustJSON(v)}) != nil {
		return
	}
	_, _ = out.Write(b.Bytes())
}

func mustJSON(v any) json.RawMessage {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if e.Encode(v) != nil {
		return json.RawMessage(`null`)
	}
	return bytes.TrimRight(b.Bytes(), "\n")
}

// swept is v with every string swept of secrets and clipped.
func swept(v any) any {
	switch t := v.(type) {
	case string:
		_, clean := sweep.Scan(t)
		if len(clean) > maxEventString {
			clean = fmt.Sprintf("%s\n[%d more bytes not kept]", clean[:maxEventString], len(clean)-maxEventString)
		}
		return clean
	case []any:
		for i := range t {
			t[i] = swept(t[i])
		}
	case map[string]any:
		for k := range t {
			t[k] = swept(t[k])
		}
	}
	return v
}

// namesKeys are the fields a private run's event keeps word for word:
// what kind of event it is and what it called. countKeys hold only
// numbers, its usage, and are kept whole. shapeKeys are the fields it keeps
// the shape of; every other field is dropped.
var (
	namesKeys = map[string]bool{
		"type": true, "subtype": true, "name": true, "id": true, "tool_use_id": true,
		"parent_tool_use_id": true, "session_id": true, "model": true, "role": true,
		"stop_reason": true, "terminal_reason": true,
	}
	countKeys = map[string]bool{
		"usage": true, "model_usage_since_last_result": true, "num_turns": true,
		"is_error": true, "duration_ms": true, "total_cost_usd": true,
	}
	shapeKeys = map[string]bool{
		"message": true, "content": true, "text": true, "input": true,
	}
)

// shapeOf is v with only its shape: a name kept as it is, a string's size
// in place of its words, and every other field dropped.
func shapeOf(v any) any {
	switch t := v.(type) {
	case string:
		return fmt.Sprintf("[%d bytes kept with its person]", len(t))
	case []any:
		for i := range t {
			t[i] = shapeOf(t[i])
		}
	case map[string]any:
		for k, x := range t {
			switch {
			case namesKeys[k]:
				if _, ok := x.(string); !ok {
					delete(t, k)
				}
			case countKeys[k]:
			case shapeKeys[k]:
				if k == "input" {
					// A tool's input is what the agent sent it: its size only.
					t[k] = fmt.Sprintf("[%d bytes kept with its person]", len(mustJSON(x)))
					continue
				}
				t[k] = shapeOf(x)
			default:
				delete(t, k)
			}
		}
	}
	return v
}
