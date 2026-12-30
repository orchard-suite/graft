package desk

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// The shared line up (ORC-0077, "The conversation is the line's unit").
// Order matters only inside one conversation, so what the shared host says
// waits in a lane for each conversation, and several conversations' lanes
// go up side by side, each lane on one batch at a time so its frames land
// in order. While a lane waits, the small pieces of one answer's text that
// follow each other merge into one frame, where the hub said it takes
// them: a busy hub gets fewer, larger frames, and an idle one each piece
// as it comes. A person's lane goes ahead of a job's. What names no
// conversation, the hello first, goes up alone, before anything after it;
// the room the conversations run in has a lane of its own, after people's.

const (
	// sayAtOnce is how many batches go up the line at once.
	sayAtOnce = 4
	// sayMost is the most lines one batch carries.
	sayMost = 500
	// hubMerges is what a hub names, in its answer to a batch, when it
	// takes one conversation's text pieces merged into one frame.
	hubMerges = "merged"
	// roomLane is the lane of the room, which is no conversation's: it
	// goes beside theirs, so a person's words never wait on it.
	roomLane = " room"
)

// waitingLine is one line that waits in its lane: a text piece keeps what
// it says, so the next piece of its turn and block can join it.
type waitingLine struct {
	raw  string
	text *textPiece
}

// textPiece is one or more pieces of an answer's text, from the event
// numbered from to the one numbered n.
type textPiece struct {
	conversation, turn string
	block, from, n     int
	delta              strings.Builder
}

func (p *textPiece) line() string {
	b, _ := json.Marshal(map[string]any{"conversation": p.conversation, "n": p.n, "from": p.from, "event": map[string]any{"kind": "text", "turn": p.turn, "block": p.block, "delta": p.delta.String()}})
	return string(b)
}

func (w waitingLine) line() string {
	if w.text != nil && w.text.from != w.text.n {
		return w.text.line()
	}
	return w.raw
}

// lane is one conversation's lines that wait, and whether a batch of it
// is on its way.
type lane struct {
	conversation string
	job          bool
	lines        []waitingLine
	flying       bool
}

// upLine holds what waits to go up the shared line.
type upLine struct {
	mu      sync.Mutex
	lanes   map[string]*lane
	order   []*lane
	replies map[string]string
	merges  atomic.Bool
	// room says the hub takes the room (tellRoom).
	room  atomic.Bool
	isJob func(conversation string) bool
}

func newUpLine(isJob func(string) bool) *upLine {
	return &upLine{lanes: map[string]*lane{}, replies: map[string]string{}, isJob: isJob}
}

// expect says which conversation a command is of, so its answer goes up
// in that conversation's lane, in order with its events.
func (u *upLine) expect(command, conversation string) {
	if command == "" || conversation == "" {
		return
	}
	u.mu.Lock()
	u.replies[command] = conversation
	u.mu.Unlock()
}

// add puts one line in its conversation's lane, merged into the text
// before it where it follows on.
func (u *upLine) add(line string) {
	var f struct {
		Re           string `json:"re"`
		Conversation string `json:"conversation"`
		N            int    `json:"n"`
		From         int    `json:"from"`
		Event        struct {
			Kind  string `json:"kind"`
			Turn  string `json:"turn"`
			Block *int   `json:"block"`
			Delta string `json:"delta"`
		} `json:"event"`
		Room json.RawMessage `json:"room"`
	}
	_ = json.Unmarshal([]byte(line), &f)
	u.mu.Lock()
	defer u.mu.Unlock()
	conversation := f.Conversation
	if f.Re != "" {
		conversation = u.replies[f.Re]
		delete(u.replies, f.Re)
	}
	if f.Room != nil {
		conversation = roomLane
	}
	l := u.lanes[conversation]
	if l == nil {
		l = &lane{conversation: conversation, job: conversation == roomLane || conversation != "" && u.isJob(conversation)}
		u.lanes[conversation] = l
		u.order = append(u.order, l)
	}
	w := waitingLine{raw: line}
	if conversation == roomLane {
		// Only the newest room is worth telling.
		l.lines = []waitingLine{w}
		return
	}
	if f.Event.Kind == "text" && f.N > 0 && f.Event.Block != nil {
		from := f.N
		if f.From > 0 {
			from = f.From
		}
		if n := len(l.lines); n > 0 && u.merges.Load() {
			if last := l.lines[n-1].text; last != nil && last.turn == f.Event.Turn && last.block == *f.Event.Block && last.n+1 == from {
				last.delta.WriteString(f.Event.Delta)
				last.n = f.N
				return
			}
		}
		w.text = &textPiece{conversation: conversation, turn: f.Event.Turn, block: *f.Event.Block, from: from, n: f.N}
		w.text.delta.WriteString(f.Event.Delta)
	}
	l.lines = append(l.lines, w)
}

// batch is what one send carries: the lines of each lane it took.
type batch struct {
	lanes []*lane
	lines [][]waitingLine
}

func (b *batch) said() []string {
	out := []string{}
	for _, ls := range b.lines {
		for _, w := range ls {
			out = append(out, w.line())
		}
	}
	return out
}

// take is the next batch: what names no conversation alone, once nothing
// else is on its way; else people's lanes, then jobs', oldest first, of
// those with no batch on its way. None when nothing may go now.
func (u *upLine) take() *batch {
	u.mu.Lock()
	defer u.mu.Unlock()
	if l := u.lanes[""]; l != nil && (len(l.lines) > 0 || l.flying) {
		if l.flying || slices.ContainsFunc(u.order, func(o *lane) bool { return o.flying }) {
			return nil
		}
		return u.took(&batch{}, l, sayMost)
	}
	b := &batch{}
	room := sayMost
	for _, jobs := range []bool{false, true} {
		for _, l := range u.order {
			if room == 0 {
				break
			}
			if l.job == jobs && !l.flying && len(l.lines) > 0 {
				room -= len(u.took(b, l, room).lines[len(b.lines)-1])
			}
		}
	}
	if len(b.lanes) == 0 {
		return nil
	}
	return b
}

// took moves up to room of a lane's lines into the batch. The caller holds mu.
func (u *upLine) took(b *batch, l *lane, room int) *batch {
	n := min(room, len(l.lines))
	b.lanes = append(b.lanes, l)
	b.lines = append(b.lines, slices.Clone(l.lines[:n]))
	l.lines = slices.Delete(l.lines, 0, n)
	l.flying = true
	return b
}

// landed lets each of a batch's lanes go on; one the hub did not take
// puts its lines back ahead of what came since. It keeps whether the hub
// takes text merged, and the room.
func (u *upLine) landed(b *batch, takes []string, err error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if err == nil {
		u.merges.Store(slices.Contains(takes, hubMerges))
		u.room.Store(slices.Contains(takes, hubRoom))
	}
	for i, l := range b.lanes {
		l.flying = false
		if err != nil && !(l.conversation == roomLane && len(l.lines) > 0) {
			l.lines = append(b.lines[i], l.lines...)
		}
		if len(l.lines) == 0 {
			delete(u.lanes, l.conversation)
			u.order = slices.DeleteFunc(u.order, func(o *lane) bool { return o == l })
		}
	}
}

// sayUp sends what the shared host says, lane by lane as it comes, and a
// beat when nothing else went for a while. A batch the hub did not take
// goes again with what came since.
func (d *Desk) sayUp(ctx context.Context, up <-chan string, u *upLine) {
	beat := time.NewTicker(sharedBeat)
	defer beat.Stop()
	back := make(chan error, sayAtOnce)
	flying := 0
	beatDue := false
	for {
		// A batch the hub did not take waits for what comes next, or the beat, to go again.
		failed := false
		select {
		case <-ctx.Done():
			return
		case l := <-up:
			u.add(l)
		drain:
			for range sayMost {
				select {
				case l := <-up:
					u.add(l)
				default:
					break drain
				}
			}
		case err := <-back:
			flying--
			failed = err != nil
		case <-beat.C:
			beatDue = flying == 0
		}
		for !failed && flying < sayAtOnce {
			b := u.take()
			if b == nil && !beatDue {
				break
			}
			if b == nil {
				b = &batch{}
			}
			beatDue = false
			beat.Reset(sharedBeat)
			flying++
			go func() {
				takes, err := d.line.Say(ctx, b.said())
				if err != nil && ctx.Err() == nil {
					d.log.Warn("the shared line did not take what was said", "lines", len(b.said()), "error", err)
				}
				u.landed(b, takes, err)
				back <- err
			}()
		}
	}
}
