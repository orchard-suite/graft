package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// t3Line is one socket to T3 Code's server on this machine, speaking T3
// Code's own protocol. A request is one JSON frame with an id of its own.
// Its answer is an Exit frame. A subscription's items come before that, in
// Chunk frames, and each chunk is acknowledged.
type t3Line struct {
	conn   *websocket.Conn
	ctx    context.Context
	cancel context.CancelFunc
	// gone closes when the socket does.
	gone chan struct{}

	out  sync.Mutex
	mu   sync.Mutex
	next int
	asks map[string]*t3Ask
	err  error
}

// t3Ask is one request the line waits on.
type t3Ask struct {
	// box holds a subscription's items, and its end, in the order they came.
	box *mailbox
	// done takes a call's answer.
	done chan t3Answer
}

type t3Answer struct {
	value json.RawMessage
	err   error
}

// t3Frame is a frame from the server.
type t3Frame struct {
	Tag       string            `json:"_tag"`
	RequestID string            `json:"requestId"`
	Values    []json.RawMessage `json:"values"`
	Exit      struct {
		Tag   string          `json:"_tag"`
		Value json.RawMessage `json:"value"`
		Cause json.RawMessage `json:"cause"`
	} `json:"exit"`
}

// t3Refused is T3 Code's own no to a request, in its words. Any other error
// of a request says only that no answer came.
type t3Refused string

func (r t3Refused) Error() string { return string(r) }

func refused(err error) bool {
	var no t3Refused
	return errors.As(err, &no)
}

// closed says whether the line is gone.
func (l *t3Line) closed() bool {
	select {
	case <-l.gone:
		return true
	default:
		return false
	}
}

// dialT3 opens the line: origin is the server's address, and token is a
// session of its own.
func dialT3(origin, token string) (*t3Line, error) {
	url := strings.Replace(origin, "http", "ws", 1) + "/ws?orchestrationProtocol=2"
	ctx, cancel := context.WithCancel(context.Background())
	dialing, stop := context.WithTimeout(ctx, 15*time.Second)
	defer stop()
	conn, _, err := websocket.Dial(dialing, url, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + token}}})
	if err != nil {
		cancel()
		return nil, err
	}
	// A thread's first item is the whole thread, which has no size limit.
	conn.SetReadLimit(-1)
	l := &t3Line{conn: conn, ctx: ctx, cancel: cancel, gone: make(chan struct{}), asks: map[string]*t3Ask{}}
	go l.read()
	go l.beat()
	return l, nil
}

func (l *t3Line) write(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	l.out.Lock()
	defer l.out.Unlock()
	ctx, stop := context.WithTimeout(l.ctx, 15*time.Second)
	defer stop()
	return l.conn.Write(ctx, websocket.MessageText, b)
}

// beat tells the server the line is held, the way its own clients do.
func (l *t3Line) beat() {
	t := time.NewTicker(20 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-l.gone:
			return
		case <-t.C:
			_ = l.write(map[string]string{"_tag": "Ping"})
		}
	}
}

func (l *t3Line) read() {
	var err error
	for {
		var b []byte
		if _, b, err = l.conn.Read(l.ctx); err != nil {
			break
		}
		for _, one := range strings.Split(string(b), "\n") {
			var f t3Frame
			if one != "" && json.Unmarshal([]byte(one), &f) == nil {
				l.take(f)
			}
		}
	}
	l.mu.Lock()
	l.err = fmt.Errorf("the line to T3 Code closed: %w", err)
	asks := l.asks
	l.asks = map[string]*t3Ask{}
	l.mu.Unlock()
	l.cancel()
	_ = l.conn.CloseNow()
	for _, a := range asks {
		a.end(l.err)
	}
	close(l.gone)
}

func (a *t3Ask) end(err error) {
	if a.box != nil {
		a.box.put(t3Answer{err: err})
		return
	}
	a.done <- t3Answer{err: err}
}

func (l *t3Line) take(f t3Frame) {
	l.mu.Lock()
	a := l.asks[f.RequestID]
	if f.Tag == "Exit" {
		delete(l.asks, f.RequestID)
	}
	l.mu.Unlock()
	if a == nil {
		return
	}
	switch f.Tag {
	case "Chunk":
		_ = l.write(map[string]string{"_tag": "Ack", "requestId": f.RequestID})
		for _, v := range f.Values {
			if a.box != nil {
				a.box.put(t3Answer{value: v})
			}
		}
	case "Exit":
		if f.Exit.Tag == "Success" {
			if a.box != nil {
				a.box.put(t3Answer{err: errors.New("T3 Code ended the subscription")})
				return
			}
			a.done <- t3Answer{value: f.Exit.Value}
			return
		}
		a.end(t3Refused(t3Why(f.Exit.Cause)))
	}
}

func (l *t3Line) ask(tag string, payload any, a *t3Ask) (string, error) {
	l.mu.Lock()
	if l.err != nil {
		l.mu.Unlock()
		return "", l.err
	}
	l.next++
	id := strconv.Itoa(l.next)
	l.asks[id] = a
	l.mu.Unlock()
	if err := l.write(map[string]any{"_tag": "Request", "id": id, "tag": tag, "payload": payload, "headers": []string{}}); err != nil {
		l.forget(id)
		return "", err
	}
	return id, nil
}

func (l *t3Line) forget(id string) {
	l.mu.Lock()
	delete(l.asks, id)
	l.mu.Unlock()
}

// call asks once and reads the answer into out, when out is given.
func (l *t3Line) call(tag string, payload, out any) error {
	a := &t3Ask{done: make(chan t3Answer, 1)}
	id, err := l.ask(tag, payload, a)
	if err != nil {
		return err
	}
	select {
	case got := <-a.done:
		if got.err != nil || out == nil {
			return got.err
		}
		return json.Unmarshal(got.value, out)
	case <-time.After(60 * time.Second):
		l.forget(id)
		return fmt.Errorf("T3 Code did not answer %s", tag)
	}
}

// subscribe asks for a stream. each takes its items one at a time, in
// order, and then how it ended, once, as an error with no item.
func (l *t3Line) subscribe(tag string, payload any, each func(item json.RawMessage, ended error)) (string, error) {
	a := &t3Ask{box: newMailbox()}
	id, err := l.ask(tag, payload, a)
	if err != nil {
		return "", err
	}
	go a.box.drain(func(got t3Answer) bool {
		each(got.value, got.err)
		return got.err == nil
	})
	return id, nil
}

// drop ends a subscription from this end: nothing more of it is told.
func (l *t3Line) drop(id string) {
	l.mu.Lock()
	a := l.asks[id]
	delete(l.asks, id)
	l.mu.Unlock()
	if a == nil {
		return
	}
	a.box.close()
	_ = l.write(map[string]string{"_tag": "Interrupt", "requestId": id})
}

func (l *t3Line) close() {
	l.cancel()
	<-l.gone
}

// t3Why reads why a request failed, in T3 Code's own words: the innermost
// reason it gave.
func t3Why(cause json.RawMessage) string {
	var causes []struct {
		Error  json.RawMessage `json:"error"`
		Defect json.RawMessage `json:"defect"`
	}
	if json.Unmarshal(cause, &causes) != nil || len(causes) == 0 {
		return "T3 Code refused the request"
	}
	at := causes[0].Error
	if len(at) == 0 {
		at = causes[0].Defect
	}
	why := "T3 Code refused the request"
	for len(at) > 0 {
		var text string
		if json.Unmarshal(at, &text) == nil {
			if text != "" {
				why = text
			}
			break
		}
		var deeper struct {
			Message string          `json:"message"`
			Cause   json.RawMessage `json:"cause"`
		}
		if json.Unmarshal(at, &deeper) != nil {
			break
		}
		if deeper.Message != "" {
			why = deeper.Message
		}
		at = deeper.Cause
	}
	if len(why) > 400 {
		why = why[:400]
	}
	return why
}

// mailbox hands what is put into it to one reader, in order, and never
// makes the putter wait: the line's reader must stay free to take the
// answer to a call the mailbox's reader makes.
type mailbox struct {
	mu     sync.Mutex
	more   *sync.Cond
	held   []t3Answer
	closed bool
}

func newMailbox() *mailbox {
	m := &mailbox{}
	m.more = sync.NewCond(&m.mu)
	return m
}

func (m *mailbox) put(a t3Answer) {
	m.mu.Lock()
	m.held = append(m.held, a)
	m.mu.Unlock()
	m.more.Signal()
}

func (m *mailbox) close() {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	m.more.Signal()
}

// drain reads until each answers false, or the mailbox is closed.
func (m *mailbox) drain(each func(t3Answer) bool) {
	for {
		m.mu.Lock()
		for len(m.held) == 0 && !m.closed {
			m.more.Wait()
		}
		if m.closed {
			m.mu.Unlock()
			return
		}
		a := m.held[0]
		m.held = m.held[1:]
		m.mu.Unlock()
		if !each(a) {
			return
		}
	}
}
