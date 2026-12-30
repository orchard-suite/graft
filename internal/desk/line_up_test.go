package desk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func textLine(conversation string, n int, delta string) string {
	return fmt.Sprintf(`{"conversation":%q,"n":%d,"event":{"kind":"text","turn":"t1","block":0,"delta":%q}}`, conversation, n, delta)
}

func toolLine(conversation string, n int) string {
	return fmt.Sprintf(`{"conversation":%q,"n":%d,"event":{"kind":"tool.started","turn":"t1","call":"k1","name":"Bash"}}`, conversation, n)
}

// frameOf reads a line as the hub reads its frame.
func frameOf(t *testing.T, line string) (conversation string, from, n int, kind, delta string) {
	t.Helper()
	var f struct {
		Re           string `json:"re"`
		Conversation string `json:"conversation"`
		N            int    `json:"n"`
		From         int    `json:"from"`
		Event        struct {
			Kind  string `json:"kind"`
			Delta string `json:"delta"`
		} `json:"event"`
	}
	if err := json.Unmarshal([]byte(line), &f); err != nil {
		t.Fatalf("not a frame: %q", line)
	}
	if f.Re != "" {
		return "", 0, 0, "re:" + f.Re, ""
	}
	from = f.N
	if f.From > 0 {
		from = f.From
	}
	return f.Conversation, from, f.N, f.Event.Kind, f.Event.Delta
}

// While a conversation's lane waits, the pieces of one answer's text that
// follow each other merge into one frame, for a hub that takes them, and
// a piece of another block, another kind of event, or a hub that does not
// take them keeps each apart. A command's answer goes in its
// conversation's lane, in order with its events.
func TestTheLineUpMergesAConversationsTextWhileItWaits(t *testing.T) {
	u := newUpLine(func(string) bool { return false })
	u.add(textLine("a", 1, "x"))
	u.merges.Store(true)
	u.expect("c1", "a")
	u.add(`{"re":"c1","ok":true}`)
	for i, d := range []string{"F", "I", "G"} {
		u.add(textLine("a", 2+i, d))
	}
	u.add(toolLine("a", 5))
	u.add(textLine("a", 6, "!"))
	b := u.take()
	var got []string
	for _, l := range b.said() {
		_, from, n, kind, delta := frameOf(t, l)
		got = append(got, fmt.Sprintf("%s %d-%d %s", kind, from, n, delta))
	}
	if want := []string{"text 1-1 x", "re:c1 0-0 ", "text 2-4 FIG", "tool.started 5-5 ", "text 6-6 !"}; !slices.Equal(got, want) {
		t.Fatalf("the lane went up as %q, want %q", got, want)
	}

	u.landed(b, nil, nil)
	if u.merges.Load() {
		t.Fatal("a hub that named nothing still has its text merged")
	}
	u.add(textLine("a", 7, "y"))
	u.add(textLine("a", 8, "z"))
	if lines := u.take().said(); len(lines) != 2 {
		t.Fatalf("text merged for a hub that does not take it: %q", lines)
	}
}

// Each lane is on one batch at a time, so its frames land in order; a
// person's lane goes ahead of a job's; what names no conversation goes up
// alone once nothing else is on its way; and a batch the hub did not take
// goes again ahead of what came since.
func TestTheLineUpSendsEachLaneInOrderPeopleFirst(t *testing.T) {
	u := newUpLine(func(c string) bool { return c == "job" })
	u.add(textLine("job", 1, "j"))
	u.add(textLine("ana", 1, "a"))
	first := u.take()
	if c, _, _, _, _ := frameOf(t, first.said()[0]); c != "ana" || len(first.lanes) != 2 {
		t.Fatalf("a job's lane went ahead of a person's: %q", first.said())
	}
	u.add(textLine("ana", 2, "b"))
	if b := u.take(); b != nil {
		t.Fatalf("a lane on its way went up again beside itself: %q", b.said())
	}
	u.add(textLine("ben", 1, "c"))
	beside := u.take()
	if c, _, _, _, _ := frameOf(t, beside.said()[0]); c != "ben" || len(beside.lanes) != 1 {
		t.Fatalf("another conversation did not go up beside it: %q", beside.said())
	}
	u.landed(first, []string{hubMerges}, errors.New("the hub is down"))
	again := u.take()
	if lines := again.said(); len(lines) != 3 {
		t.Fatalf("what the hub did not take did not go again with what came since: %q", lines)
	}
	if _, from, _, _, _ := frameOf(t, again.said()[0]); from != 1 {
		t.Fatalf("what came since went ahead of what the hub did not take: %q", again.said())
	}
	u.add(`{"hello":1}`)
	if b := u.take(); b != nil {
		t.Fatalf("the hello went up while other batches were on their way: %q", b.said())
	}
	u.landed(again, nil, nil)
	u.landed(beside, nil, nil)
	if b := u.take(); len(b.said()) != 1 || b.said()[0] != `{"hello":1}` {
		t.Fatalf("the hello did not go up alone: %v", b)
	}
	u.add(textLine("ana", 3, "d"))
	if b := u.take(); b != nil {
		t.Fatal("a conversation's frame went up before the hello landed")
	}
}

// heldLine is a hub's line that holds each batch until the test lets it
// land, and keeps how many were on their way at once.
type heldLine struct {
	mu      sync.Mutex
	flying  int
	most    int
	batches [][]string
	land    chan struct{}
}

func (l *heldLine) Commands(ctx context.Context, _ func(string)) error {
	<-ctx.Done()
	return ctx.Err()
}

func (l *heldLine) Say(ctx context.Context, lines []string) ([]string, error) {
	l.mu.Lock()
	l.flying++
	l.most = max(l.most, l.flying)
	l.batches = append(l.batches, lines)
	l.mu.Unlock()
	select {
	case <-l.land:
	case <-ctx.Done():
	}
	l.mu.Lock()
	l.flying--
	l.mu.Unlock()
	return []string{hubMerges}, nil
}

// One busy conversation does not hold another back: the shared host sends
// several conversations' batches at once, each conversation's frames in
// their order, its text merged while it waits.
func TestOneBusyConversationDoesNotHoldAnotherBack(t *testing.T) {
	fx, _ := conversationFixture(t)
	line := &heldLine{land: make(chan struct{})}
	fx.d.line = line
	up := make(chan string, 100)
	u := newUpLine(func(string) bool { return false })
	u.merges.Store(true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go fx.d.sayUp(ctx, up, u)
	busy := func() int { line.mu.Lock(); defer line.mu.Unlock(); return line.flying }
	until := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); !ok(); time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal(what)
			}
		}
	}
	up <- textLine("a", 1, "a")
	until("the first batch never went", func() bool { return busy() == 1 })
	for i, d := range "bcdefg" {
		up <- textLine("a", 2+i, string(d))
	}
	up <- textLine("b", 1, "z")
	until("the other conversation waited on the busy one", func() bool { return busy() == 2 })
	// Both land; what waited of the busy one goes as one frame.
	line.land <- struct{}{}
	line.land <- struct{}{}
	until("what waited never went", func() bool { line.mu.Lock(); defer line.mu.Unlock(); return len(line.batches) == 3 })
	line.land <- struct{}{}

	line.mu.Lock()
	defer line.mu.Unlock()
	if line.most < 2 {
		t.Fatalf("never more than %d batch on its way at once", line.most)
	}
	next := map[string]int{"a": 1, "b": 1}
	merged := false
	for _, b := range line.batches {
		for _, l := range b {
			c, from, n, _, delta := frameOf(t, l)
			if from != next[c] {
				t.Fatalf("%s's frames went out of order: %d after %d", c, from, next[c]-1)
			}
			next[c] = n + 1
			merged = merged || (c == "a" && from == 2 && n == 7 && delta == "bcdefg")
		}
	}
	if !merged || next["a"] != 8 || next["b"] != 2 {
		t.Fatalf("the busy conversation's waiting text did not go as one frame: %q", line.batches)
	}
}

// roomy is a sandbox service that reads the room its sandboxes stand in.
type roomy struct{ Sandboxes }

func (roomy) RoomMoves(ctx context.Context, _ func()) { <-ctx.Done() }

func (roomy) Room(context.Context, bool) (*Room, error) {
	return &Room{Nodes: []RoomNode{{Name: "node-1", Ready: true}}, Boxes: []RoomBox{}, Shapes: []RoomShape{}}, nil
}

// The room goes up only to a hub that takes it, since an older one refuses
// the batch it is in, and it holds no conversation's words back.
func TestTheRoomGoesUpBesideTheConversationsToAHubThatTakesIt(t *testing.T) {
	fx, _ := conversationFixture(t)
	fx.d.boxes, fx.d.roomEvery = roomy{fx.d.boxes}, time.Millisecond
	fx.d.tellKill("cnv_1", "7Gi")
	u := newUpLine(func(string) bool { return false })
	up := make(chan string, 100)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go fx.d.tellRoom(ctx, up, u)
	u.landed(&batch{}, []string{hubMerges}, nil)
	select {
	case l := <-up:
		t.Fatalf("a hub that does not take the room was told %s", l)
	case <-time.After(20 * time.Millisecond):
	}
	u.landed(&batch{}, []string{hubMerges, hubRoom}, nil)
	line := <-up
	var said struct {
		Room Room `json:"room"`
	}
	if err := json.Unmarshal([]byte(line), &said); err != nil || len(said.Room.Nodes) != 1 || len(said.Room.Kills) != 1 || said.Room.Kills[0].Memory != 7<<30 || said.Room.At.IsZero() {
		t.Fatalf("the room %s %v", line, err)
	}
	u.add(line)
	first := u.take()
	u.add(textLine("ana", 1, "a"))
	u.add(line)
	u.add(line)
	if b := u.take(); b == nil || len(b.said()) != 1 || b.lanes[0].conversation != "ana" {
		t.Fatal("a conversation's words waited on the room")
	}
	u.landed(first, []string{hubRoom}, errors.New("away"))
	if b := u.take(); b == nil || len(b.said()) != 1 {
		t.Fatal("an old room went up beside the newest")
	}
}

// movingRoom is a room that says how it was read, and moves when told to.
type movingRoom struct {
	Sandboxes
	reads chan bool
	moves chan struct{}
	ended chan struct{}
}

func (m movingRoom) Room(_ context.Context, live bool) (*Room, error) {
	m.reads <- live
	return &Room{}, nil
}

func (m movingRoom) RoomMoves(ctx context.Context, moved func()) {
	for {
		select {
		case <-ctx.Done():
			close(m.ended)
			return
		case <-m.moves:
			moved()
		}
	}
}

// Nobody looks: the room rests on its slow clock. The hub's word that
// someone does reads it at once and again as it moves, and the word wears
// off by itself, or an unwatched page costs the cluster all night.
func TestTheRoomIsReadLiveOnlyWhileSomeoneLooks(t *testing.T) {
	fx, _ := conversationFixture(t)
	m := movingRoom{fx.d.boxes, make(chan bool, 8), make(chan struct{}), make(chan struct{})}
	fx.d.boxes, fx.d.roomEvery = m, time.Hour
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	up := make(chan string, 8)
	u := newUpLine(func(string) bool { return false })
	u.landed(&batch{}, []string{hubRoom}, nil)
	go fx.d.tellRoom(ctx, up, u)
	live := func(why string) {
		t.Helper()
		select {
		case l := <-m.reads:
			if !l {
				t.Fatalf("%s: read as if nobody looked", why)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: not read", why)
		}
	}
	fx.d.shared(ctx, `{"watched":{"room":60}}`, up)
	live("someone came")
	m.moves <- struct{}{}
	live("a box moved")
	fx.d.shared(ctx, `{"watched":{"room":0}}`, up)
	select {
	case <-m.ended:
	case <-time.After(10 * time.Second):
		t.Fatal("the cluster is still watched for nobody")
	}
	for len(up) > 0 {
		if l := <-up; !strings.HasPrefix(l, `{"room"`) {
			t.Fatalf("the hub's word was answered as a command: %s", l)
		}
	}
}
