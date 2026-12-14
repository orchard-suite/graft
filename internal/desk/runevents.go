package desk

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/orchard-suite/graft/internal/runtime/claude"
	"github.com/orchard-suite/graft/internal/store"
)

// A run's whole conversation is kept (GRF-6011): the engine writes each
// event as an event line among what it prints, and the desk takes those
// lines out before the log sees them. Each event is kept as it comes, and
// its time is the run's last sign of life (GRF-6011 point 4).

// firstEvent is how long a run takes to its first event: its sandbox's
// start and its agent's first word, by stage.
var firstEvent, _ = otel.Meter("graft").Float64Histogram("graft.runs.first_event",
	metric.WithUnit("s"),
	metric.WithDescription("Seconds from an agent run's start to its first event, by stage."))

// eventSplit passes a run's output to its log, and hands each event line
// to keep in place of writing it.
type eventSplit struct {
	log  io.Writer
	keep func(at time.Time, event json.RawMessage)
	// inEvent says the bytes since the last line's end are an event's.
	inEvent bool
	start   bool
	event   []byte
}

func newEventSplit(log io.Writer, keep func(time.Time, json.RawMessage)) *eventSplit {
	return &eventSplit{log: log, keep: keep, start: true}
}

func (e *eventSplit) Write(p []byte) (int, error) {
	for rest := p; len(rest) > 0; {
		if e.start {
			e.start = false
			e.inEvent = rest[0] == claude.EventMark
		}
		i := bytes.IndexByte(rest, '\n')
		line := rest
		if i >= 0 {
			line, rest = rest[:i+1], rest[i+1:]
			e.start = true
		} else {
			rest = nil
		}
		if !e.inEvent {
			if _, err := e.log.Write(line); err != nil {
				return len(p), err
			}
			continue
		}
		e.event = append(e.event, line...)
		if e.start {
			e.take()
		}
	}
	return len(p), nil
}

// take hands on the event line held.
func (e *eventSplit) take() {
	var ev claude.Event
	if json.Unmarshal(bytes.TrimPrefix(bytes.TrimSpace(e.event), []byte{claude.EventMark}), &ev) == nil && len(ev.Event) > 0 {
		e.keep(ev.At, ev.Event)
	}
	e.event = e.event[:0]
}

// sessionName is what a run's events are kept under: its session's key, or
// its stage and round for a run with none.
func sessionName(p agentPart, key string) string {
	if key != "" {
		return key
	}
	return fmt.Sprintf("%s-%d", p.stage, p.round)
}

// signs is what the desk knows of a run's life as it works: when it began,
// its last event, and the tool it called last, with nothing back yet.
type signs struct {
	mu      sync.Mutex
	began   time.Time
	last    time.Time
	events  int
	waiting string
	// limit is the run's time limit; until its end after more time.
	limit time.Duration
	until time.Time
	// stopped is a person's stop of the run, once one stopped it.
	stopped *Stopped
	// quiet is when the run was found quiet, zero while it is not.
	quiet time.Time
	// load is its computer's last read; cpu the CPU it used since the one
	// before, in thousandths of a core, and memory what it holds.
	load   load
	cpu    int64
	memory int64
}

func (s *signs) stoppedBy() *Stopped {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopped
}

// saw takes one event of the run, and says whether it was the first.
func (s *signs) saw(at time.Time, event json.RawMessage) bool {
	var ev struct {
		Type    string `json:"type"`
		Message struct {
			Content []struct {
				Type string `json:"type"`
				Name string `json:"name"`
			} `json:"content"`
		} `json:"message"`
	}
	_ = json.Unmarshal(event, &ev)
	s.mu.Lock()
	defer s.mu.Unlock()
	if at.After(s.last) {
		s.last = at
	}
	s.events++
	first := s.events == 1
	for _, c := range ev.Message.Content {
		switch {
		case ev.Type == "assistant" && c.Type == "tool_use":
			s.waiting = c.Name
		case ev.Type == "user" && c.Type == "tool_result":
			s.waiting = ""
		}
	}
	return first
}

// Signs is a run's life as the desk sees it now.
type Signs struct {
	Began   time.Time `json:"began"`
	Last    time.Time `json:"last,omitzero"`
	Events  int       `json:"events"`
	Waiting string    `json:"waiting,omitempty"`
	// Until is when its time limit ends, zero with none.
	Until time.Time `json:"until,omitzero"`
	// Quiet is since when it has been quiet, zero while it is not.
	Quiet time.Time `json:"quiet,omitzero"`
	// CPU is its sandbox's CPU now, in thousandths of a core, and Memory
	// its memory in bytes; both zero when not read.
	CPU    int64 `json:"cpuMillicores,omitempty"`
	Memory int64 `json:"memoryBytes,omitempty"`
}

func (s *signs) now() Signs {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Signs{Began: s.began, Last: s.last, Events: s.events, Waiting: s.waiting, Until: s.until, Quiet: s.quiet, CPU: s.cpu, Memory: s.memory}
}

// keepEvents is the writer a run's output goes through: event lines to the
// store and to the run's signs, the rest to log. close writes what is held.
func (d *Desk) keepEvents(ctx context.Context, r *store.Request, p agentPart, key string, log io.Writer, sg *signs) (io.Writer, func()) {
	kept := d.store.RunEventWriter(ctx, r.ID, sessionName(p, key), d.fenced(r))
	split := newEventSplit(log, func(at time.Time, ev json.RawMessage) {
		kept.Keep(at, ev)
		if sg.saw(at, ev) {
			firstEvent.Record(ctx, at.Sub(sg.began).Seconds(), metric.WithAttributes(attribute.String("stage", p.stage)))
		}
	})
	return split, func() {
		if err := kept.Close(); err != nil {
			d.log.Warn("a run's events were not all kept", "request", r.ID, "error", err)
		}
	}
}

// RunSigns is the life of the agent run now working the request, if one is.
func (d *Desk) RunSigns(request string) (Signs, bool) {
	lv := d.running(request)
	if lv == nil {
		return Signs{}, false
	}
	lv.mu.Lock()
	a := lv.agent
	lv.mu.Unlock()
	if a == nil || a.signs == nil {
		return Signs{}, false
	}
	return a.signs.now(), true
}
