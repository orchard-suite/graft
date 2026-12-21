package web

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"sync"

	"github.com/orchard-suite/graft/internal/store"
)

// The gate counts the tokens of each model call as its answer passes
// (GRF-6007), without holding the answer back: the meter reads the bytes
// the proxy copies to the sandbox, and reports once the answer is closed.

// maxPlainAnswer is the most of a plain answer the meter keeps to read its
// usage; past it, the usage is not read.
const maxPlainAnswer = 16 << 20

// answerUsage is the usage an answer carries, as the provider writes it.
// A field left out is nil, so a streamed message_delta changes only what
// it names.
type answerUsage struct {
	Input      *int64 `json:"input_tokens"`
	Output     *int64 `json:"output_tokens"`
	CacheRead  *int64 `json:"cache_read_input_tokens"`
	CacheWrite *int64 `json:"cache_creation_input_tokens"`
}

func (u *answerUsage) over(n answerUsage) {
	for _, p := range []struct{ to, from **int64 }{{&u.Input, &n.Input}, {&u.Output, &n.Output}, {&u.CacheRead, &n.CacheRead}, {&u.CacheWrite, &n.CacheWrite}} {
		if *p.from != nil {
			*p.to = *p.from
		}
	}
}

func (u answerUsage) tokens() store.Tokens {
	v := func(p *int64) int64 {
		if p == nil {
			return 0
		}
		return *p
	}
	return store.Tokens{Input: v(u.Input), Output: v(u.Output), CacheRead: v(u.CacheRead), CacheWrite: v(u.CacheWrite)}
}

// meter reads one answer's model and usage as it passes, and calls done
// once, when the answer is closed: with known false where its usage could
// not be read in full.
type meter struct {
	body   io.ReadCloser
	stream bool
	done   func(model string, t store.Tokens, known bool)
	once   sync.Once

	// plain is a plain answer so far; over says it grew past the cap.
	plain bytes.Buffer
	over  bool
	// line is a streamed answer's line not yet ended; started and ended
	// say its message_start and a message_delta with usage were read.
	line           []byte
	started, ended bool
	model          string
	usage          answerUsage
	// found is told the addresses each web search the model ran found
	// (GRF-2015); nil where nobody listens.
	found func(urls []string)
}

// meterAnswer wraps an answer's body, or answers false for one that is not
// the model's: an error status carries no usage and is no model call.
// found, where set, is told the addresses each web search in the answer
// found.
func meterAnswer(resp *http.Response, done func(model string, t store.Tokens, known bool), found func(urls []string)) bool {
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return false
	}
	kind, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	resp.Body = &meter{body: resp.Body, stream: kind == "text/event-stream", done: done, found: found}
	return true
}

func (m *meter) Read(p []byte) (int, error) {
	n, err := m.body.Read(p)
	if n > 0 {
		m.take(p[:n])
	}
	if err == io.EOF {
		m.finish()
	}
	return n, err
}

func (m *meter) Close() error {
	err := m.body.Close()
	m.finish()
	return err
}

func (m *meter) take(b []byte) {
	if !m.stream {
		if !m.over && m.plain.Len()+len(b) <= maxPlainAnswer {
			m.plain.Write(b)
		} else {
			m.over = true
			m.plain.Reset()
		}
		return
	}
	for len(b) > 0 {
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			if len(m.line)+len(b) <= maxPlainAnswer {
				m.line = append(m.line, b...)
			}
			return
		}
		m.event(append(m.line, b[:i]...))
		m.line, b = m.line[:0], b[i+1:]
	}
}

// event reads one line of a streamed answer: message_start carries the
// model and the input's usage, and each message_delta the usage so far.
func (m *meter) event(line []byte) {
	data, ok := bytes.CutPrefix(bytes.TrimRight(line, "\r"), []byte("data:"))
	if ok && bytes.Contains(data, []byte(`"web_search_tool_result"`)) {
		var ev struct {
			Block searchBlock `json:"content_block"`
		}
		if json.Unmarshal(bytes.TrimSpace(data), &ev) == nil {
			m.tell(ev.Block)
		}
		return
	}
	if !ok || (!bytes.Contains(data, []byte(`"message_start"`)) && !bytes.Contains(data, []byte(`"message_delta"`))) {
		return
	}
	var ev struct {
		Type    string `json:"type"`
		Message struct {
			Model string      `json:"model"`
			Usage answerUsage `json:"usage"`
		} `json:"message"`
		Usage *answerUsage `json:"usage"`
	}
	if json.Unmarshal(bytes.TrimSpace(data), &ev) != nil {
		return
	}
	switch ev.Type {
	case "message_start":
		m.started, m.model = true, ev.Message.Model
		m.usage.over(ev.Message.Usage)
	case "message_delta":
		if ev.Usage != nil && m.started {
			m.ended = true
			m.usage.over(*ev.Usage)
		}
	}
}

func (m *meter) finish() {
	m.once.Do(func() {
		if m.stream {
			if !m.started || !m.ended || m.usage.Input == nil || m.usage.Output == nil {
				// What a cut stream said so far is not its usage.
				m.done(m.model, store.Tokens{}, false)
				return
			}
			m.done(m.model, m.usage.tokens(), true)
			return
		}
		var answer struct {
			Model   string        `json:"model"`
			Usage   *answerUsage  `json:"usage"`
			Content []searchBlock `json:"content"`
		}
		read := !m.over && json.Unmarshal(m.plain.Bytes(), &answer) == nil
		for _, b := range answer.Content {
			m.tell(b)
		}
		if !read || answer.Usage == nil || answer.Usage.Input == nil || answer.Usage.Output == nil {
			m.done(answer.Model, store.Tokens{}, false)
			return
		}
		m.done(answer.Model, answer.Usage.tokens(), true)
	})
}

// searchBlock is a block of an answer as far as a web search's results
// go: a web_search_tool_result's content is its results, or an error.
type searchBlock struct {
	Type    string          `json:"type"`
	Content json.RawMessage `json:"content"`
}

// tell tells found the addresses a web search's results block holds. The
// results are the search provider's, never the agent's words, so the
// conversation may then fetch them (GRF-2015).
func (m *meter) tell(b searchBlock) {
	if m.found == nil || b.Type != "web_search_tool_result" {
		return
	}
	var results []struct {
		URL string `json:"url"`
	}
	if json.Unmarshal(b.Content, &results) != nil {
		return
	}
	urls := make([]string, 0, len(results))
	for _, r := range results {
		if r.URL != "" {
			urls = append(urls, r.URL)
		}
	}
	if len(urls) > 0 {
		m.found(urls)
	}
}
