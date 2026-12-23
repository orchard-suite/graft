package desk

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/orchard-suite/graft/internal/runtime/claude"
	"github.com/orchard-suite/graft/internal/vantage"
)

// A served tool whose shelf entry names a card shows each call on a live
// card in its conversation (ORC-0085). The gate tells the hub the call
// began, with the card read from the call's input, then each step the
// product tells: a plain product as `event: progress` frames of an event
// stream it ends with one `event: answer`, an MCP server as
// notifications/progress. The hub is told in order and off the call's
// path, so a slow hub never slows a tool.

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
)

// Feed tells the hub one carded call's facts. A nil Feed tells nothing.
type Feed struct {
	mu     sync.Mutex
	queue  chan vantage.Progress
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
		As: c.As, Limit: limit.Milliseconds(), Cap: claude.MCPToolWait.Milliseconds()}
	f := &Feed{queue: make(chan vantage.Progress, feedQueue)}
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
