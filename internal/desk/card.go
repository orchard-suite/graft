package desk

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/runtime/claude"
	"github.com/orchard-suite/graft/internal/vantage"
)

// A served tool whose shelf entry names a card shows each call on a live
// card in its conversation (ORC-0085). The gate tells the hub the call
// began, with the card read from the call's input, then each step the
// product tells: a plain product as `event: progress` frames of an event
// stream it ends with one `event: answer`, an MCP server as
// notifications/progress. Once a plain product answered, the hub is told
// the rows its answer holds, where the shelf entry names them. The hub is
// told in order and off the call's path, so a slow hub never slows a tool.

const (
	// feedSteps is the most steps one call tells the hub; feedQueue the
	// most that wait to be told.
	feedSteps = 50
	feedQueue = 64
	// feedWait bounds each telling, past the call's own end.
	feedWait = 5 * time.Second
	// Bounds on what one step carries.
	stepWords   = 300
	stepMasked  = 50
	stepColumns = 20
	stepRows    = 10
	stepCell    = 200
	cardInput   = 8 << 10
	// Bounds on the rows an answer tells.
	resultColumns = 100
	resultRows    = 10_000
	resultWords   = 2000
)

// Feed tells the hub one carded call's facts. A nil Feed tells nothing.
type Feed struct {
	mu     sync.Mutex
	queue  chan vantage.Progress
	rows   *program.CardRows
	steps  int
	closed bool
}

// CardFeed is the feed of a call of the session's tool id, or nil when the
// call shows on no card: the tool names none, the session is no
// conversation, or the call carries no id from the agent's runtime.
func (d *Desk) CardFeed(ctx context.Context, session, id, call string, input map[string]any) *Feed {
	conversation, ok := strings.CutPrefix(session, hostedSession)
	if !ok || call == "" {
		return nil
	}
	tool, err := d.ServedTool(ctx, session, id)
	if err != nil || tool.Card == nil {
		return nil
	}
	c := tool.Card
	limit, _ := c.LimitOf()
	card := &vantage.Card{Tool: id, Label: strings.TrimSpace(c.Label), Title: clip(c.Read(input, c.Title), stepWords), Shows: clip(c.Read(input, c.Shows), cardInput),
		As: c.As, Limit: limit.Milliseconds(), Cap: claude.MCPToolWait.Milliseconds(), Product: strings.TrimSpace(c.Product)}
	f := &Feed{queue: make(chan vantage.Progress, feedQueue), rows: c.Rows}
	tell := context.WithoutCancel(ctx)
	go func() {
		for p := range f.queue {
			at, cancel := context.WithTimeout(tell, feedWait)
			if err := d.vantage.ToolProgress(at, conversation, call, p); err != nil {
				d.log.WarnContext(at, "live card not told", "tool", id, "call", call, "error", err)
			}
			cancel()
		}
	}()
	f.queue <- vantage.Progress{Card: card}
	return f
}

// Step tells the hub one step, bounded. Past the steps one call may tell,
// or while the hub is behind, a step is dropped.
func (f *Feed) Step(s vantage.Step) {
	if f == nil || strings.TrimSpace(s.Message) == "" {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed || f.steps >= feedSteps {
		return
	}
	f.steps++
	s = bounded(s)
	select {
	case f.queue <- vantage.Progress{Step: &s}:
	default:
	}
}

// Answer tells the hub the rows a call's answer holds, where the tool's
// shelf entry names them, once. An answer that failed, is cut, or holds
// no rows where the entry says tells nothing.
func (f *Feed) Answer(status int, raw []byte) {
	if f == nil || f.rows == nil || status >= 300 {
		return
	}
	r := answerRows(f.rows, raw)
	if r == nil {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return
	}
	// The queue holds the card, every step, and this, so it is never full here.
	select {
	case f.queue <- vantage.Progress{Result: r}:
	default:
	}
}

// answerRows reads an answer's rows at the paths named, bounded: rows as
// lists of cells in the columns' order, or as objects by column.
func answerRows(at *program.CardRows, raw []byte) *vantage.Result {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var answer any
	if dec.Decode(&answer) != nil {
		return nil
	}
	names, _ := program.At(answer, at.Columns).([]any)
	list, ok := program.At(answer, at.Rows).([]any)
	if len(names) == 0 || !ok {
		return nil
	}
	r := &vantage.Result{Columns: make([]string, 0, min(len(names), resultColumns)), Rows: make([][]any, 0, min(len(list), resultRows))}
	for _, n := range names[:min(len(names), resultColumns)] {
		s, ok := n.(string)
		if !ok {
			return nil
		}
		r.Columns = append(r.Columns, clip(s, stepCell))
	}
	for _, row := range list {
		if len(r.Rows) == resultRows {
			r.More = true
			break
		}
		cells := make([]any, len(r.Columns))
		switch v := row.(type) {
		case []any:
			for i := range cells {
				if i < len(v) {
					cells[i] = answerCell(v[i])
				}
			}
		case map[string]any:
			for i, name := range r.Columns {
				cells[i] = answerCell(v[name])
			}
		default:
			return nil
		}
		r.Rows = append(r.Rows, cells)
	}
	if more, _ := program.At(answer, at.More).(bool); more && at.More != "" {
		r.More = true
	}
	return r
}

// answerCell is one cell of an answer's rows: a number as a number while
// it stays exact, a plain value as it is, a longer string cut, and
// anything else as its JSON, cut.
func answerCell(v any) any {
	switch c := v.(type) {
	case nil, bool:
		return c
	case json.Number:
		if n, err := c.Int64(); err == nil && n > -1<<53 && n < 1<<53 {
			return n
		}
		if f, err := c.Float64(); err == nil && strings.ContainsAny(c.String(), ".eE") {
			return f
		}
		return c.String()
	case string:
		return clip(c, resultWords)
	default:
		raw, _ := json.Marshal(c)
		return clip(string(raw), resultWords)
	}
}

// Close ends the feed once the call has ended; what waits is still told.
func (f *Feed) Close() {
	if f == nil {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.closed {
		f.closed = true
		close(f.queue)
	}
}

// bounded is s cut to what one step may carry.
func bounded(s vantage.Step) vantage.Step {
	s.Message = clip(strings.TrimSpace(s.Message), stepWords)
	switch s.Tone {
	case "ok", "warn", "fail":
	default:
		s.Tone = ""
	}
	if len(s.Masked) > stepMasked {
		s.Masked = s.Masked[:stepMasked]
	}
	for i, m := range s.Masked {
		s.Masked[i] = clip(m, stepCell)
	}
	if p := s.Preview; p != nil {
		if len(p.Columns) == 0 {
			s.Preview = nil
			return s
		}
		cols := min(len(p.Columns), stepColumns)
		out := &vantage.Preview{Columns: make([]string, cols), Rows: [][]any{}}
		for i := range cols {
			out.Columns[i] = clip(p.Columns[i], stepCell)
		}
		for _, row := range p.Rows[:min(len(p.Rows), stepRows)] {
			cells := make([]any, cols)
			for i := range cols {
				if i < len(row) {
					cells[i] = cell(row[i])
				}
			}
			out.Rows = append(out.Rows, cells)
		}
		s.Preview = out
	}
	return s
}

// cell is one preview cell as the card shows it: a plain value as it is,
// a longer string cut, and anything else as its JSON, cut.
func cell(v any) any {
	switch c := v.(type) {
	case nil, bool, float64, int, int64:
		return c
	case string:
		return clip(c, stepCell)
	default:
		raw, _ := json.Marshal(c)
		return clip(string(raw), stepCell)
	}
}

// streamed is a plain product's answer told as an event stream: each
// `progress` frame is told to feed as it comes, and the `answer` frame is
// the answer, as its status and body. ok is false when the stream ended
// with no answer.
func streamed(body io.Reader, feed *Feed) (status int, raw []byte, ok bool) {
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 0, 64<<10), maxAnswer+(64<<10))
	event, data := "", []string{}
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if event == "progress" {
				var s vantage.Step
				if json.Unmarshal([]byte(strings.Join(data, "\n")), &s) == nil {
					feed.Step(s)
				}
			}
			if event == "answer" {
				var a struct {
					Status int             `json:"status"`
					Body   json.RawMessage `json:"body"`
				}
				if json.Unmarshal([]byte(strings.Join(data, "\n")), &a) == nil && a.Status > 0 {
					status, raw, ok = a.Status, a.Body, true
				}
			}
			event, data = "", data[:0]
		case strings.HasPrefix(line, ":"):
		case strings.HasPrefix(line, "event:"):
			event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
	}
	return status, raw, ok
}

// MCPProgress tells feed each notifications/progress an MCP server's
// event stream carries, as it passes on to the client whole.
func MCPProgress(body io.ReadCloser, feed *Feed) io.ReadCloser {
	pr, pw := io.Pipe()
	go func() {
		defer feed.Close()
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
		for sc.Scan() {
			data, ok := strings.CutPrefix(sc.Text(), "data:")
			if !ok {
				continue
			}
			var m struct {
				Method string `json:"method"`
				Params struct {
					Message  string   `json:"message"`
					Progress *float64 `json:"progress"`
					Total    *float64 `json:"total"`
					Meta     struct {
						Step *vantage.Step `json:"orchard/step"`
					} `json:"_meta"`
				} `json:"params"`
			}
			if json.Unmarshal([]byte(strings.TrimSpace(data)), &m) != nil || m.Method != "notifications/progress" {
				continue
			}
			s := vantage.Step{}
			if m.Params.Meta.Step != nil {
				s = *m.Params.Meta.Step
			}
			s.Message, s.Progress, s.Total = m.Params.Message, m.Params.Progress, m.Params.Total
			feed.Step(s)
		}
		_, _ = io.Copy(io.Discard, pr)
	}()
	return &teeCloser{Reader: io.TeeReader(body, pw), body: body, pw: pw}
}

// teeCloser is a body that hands what it reads to a pipe, and ends the
// pipe when it is closed or read to its end.
type teeCloser struct {
	io.Reader
	body io.ReadCloser
	pw   *io.PipeWriter
	once sync.Once
}

func (t *teeCloser) Read(p []byte) (int, error) {
	n, err := t.Reader.Read(p)
	if err != nil {
		t.end()
	}
	return n, err
}

func (t *teeCloser) Close() error {
	t.end()
	return t.body.Close()
}

func (t *teeCloser) end() { t.once.Do(func() { _ = t.pw.Close() }) }
