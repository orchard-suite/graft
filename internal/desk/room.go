package desk

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"time"

	"github.com/orchard-suite/graft/internal/program"
)

// The room the shared host's conversations run in, as it tells the hub
// (Vantage's host contract, "The room the conversations run in"): the
// nodes, each box on them, the shapes kept warm, and whether the cluster
// adds a node. It names a box by its conversation and never by its person:
// the hub knows whose it is. CPU is in cores, memory in bytes.

const (
	// hubRoom is what a hub names, in its answer to a batch, when it takes
	// the room.
	hubRoom = "room"
	// roomEvery is how often the room goes up while nobody looks at it, as
	// often as a cluster's meter moves; roomLive is how often while someone
	// does, as often as a node reads itself; and roomWait is how long one
	// reading of it may take.
	roomEvery = time.Minute
	roomLive  = 10 * time.Second
	roomWait  = 20 * time.Second
	// roomSettles is how long a change waits for those that come with it,
	// and roomApart the least time between two readings.
	roomSettles = 300 * time.Millisecond
	roomApart   = time.Second
	// roomAsks is how soon a hub that has not said it takes the room is
	// looked at again.
	roomAsks = 5 * time.Second
	// killsKept is how long a kill at the ceiling is told again: the hub
	// may have been away when it happened, and takes one it holds as told.
	killsKept = 24 * time.Hour
)

// Room is what the conversations' sandboxes run on now.
type Room struct {
	At    time.Time  `json:"at"`
	Nodes []RoomNode `json:"nodes"`
	Boxes []RoomBox  `json:"boxes"`
	// Shapes are what a start makes now: every agent of one shape shares
	// its warm boxes (GRF-1008).
	Shapes []RoomShape `json:"shapes"`
	Spares *RoomSpares `json:"spares,omitempty"`
	// Scale is nil where the cluster adds and removes no node by itself.
	Scale *RoomScale `json:"scale,omitempty"`
	Kills []RoomKill `json:"kills,omitempty"`
	// Unread names what the cluster did not let Graft read.
	Unread []string `json:"unread,omitempty"`
}

// What a room may lack.
const (
	RoomNodes  = "nodes"
	RoomOthers = "others"
	RoomUse    = "use"
	RoomScaled = "scale"
)

// RoomNode is one node a sandbox may stand on. Other is what the pods
// that are no box here keep on it, and Shared says that is more than what
// every node runs.
type RoomNode struct {
	Name        string   `json:"name"`
	Ready       bool     `json:"ready"`
	CPU         float64  `json:"cpu"`
	Memory      float64  `json:"memory"`
	UsedCPU     *float64 `json:"usedCpu,omitempty"`
	UsedMemory  *float64 `json:"usedMemory,omitempty"`
	OtherCPU    *float64 `json:"otherCpu,omitempty"`
	OtherMemory *float64 `json:"otherMemory,omitempty"`
	Shared      bool     `json:"shared,omitempty"`
}

// What a box is for.
const (
	BoxConversation = "conversation"
	BoxSpare        = "spare"
	BoxOther        = "other"
)

// RoomBox is one sandbox: what it keeps on its node, used or not, and
// what it uses. One with no node waits for one.
type RoomBox struct {
	ID           string    `json:"id"`
	Node         string    `json:"node,omitempty"`
	Kind         string    `json:"kind"`
	Conversation string    `json:"conversation,omitempty"`
	Shape        string    `json:"shape,omitempty"`
	Since        time.Time `json:"since"`
	KeepCPU      float64   `json:"keepCpu"`
	KeepMemory   float64   `json:"keepMemory"`
	UsedCPU      *float64  `json:"usedCpu,omitempty"`
	UsedMemory   *float64  `json:"usedMemory,omitempty"`
	AgentMemory  *float64  `json:"agentMemory,omitempty"`
	AgentLimit   *float64  `json:"agentLimit,omitempty"`
	CPULimit     *float64  `json:"cpuLimit,omitempty"`
}

// RoomShape is what a start on any of its agents makes, empty for a
// conversation on none, with the boxes people hold of it and the warm ones
// wanted beside them.
type RoomShape struct {
	Mark   string   `json:"mark"`
	Agents []string `json:"agents"`
	CPU    float64  `json:"cpu"`
	Memory float64  `json:"memory"`
	Held   int      `json:"held"`
	Want   int      `json:"want"`
}

// RoomSpares is how many warm boxes a shape keeps: at least Floor, and
// Share percent of those held.
type RoomSpares struct {
	Floor int `json:"floor"`
	Share int `json:"share"`
}

// What the cluster does about its number of nodes.
const (
	ScaleSteady   = "steady"
	ScaleAdding   = "adding"
	ScaleRemoving = "removing"
	ScaleRefused  = "refused"
)

// RoomScale is the cluster's own adding and removing of nodes.
type RoomScale struct {
	Min    int        `json:"min"`
	Max    int        `json:"max"`
	Target int        `json:"target"`
	State  string     `json:"state"`
	Since  *time.Time `json:"since,omitempty"`
}

// RoomKill is a conversation whose agent was killed at its memory ceiling.
type RoomKill struct {
	Conversation string    `json:"conversation"`
	At           time.Time `json:"at"`
	Memory       float64   `json:"memory,omitempty"`
}

// Rooms is a sandbox service that reads the room its sandboxes stand in.
// A service that cannot leaves this out, and the hub is told of none.
type Rooms interface {
	// Room reads the room; live, what is used is as new as can be had.
	Room(ctx context.Context, live bool) (*Room, error)
	// RoomMoves calls moved each time the room may have changed, until ctx
	// ends.
	RoomMoves(ctx context.Context, moved func())
}

// lookers is whether someone looks at the room now. The hub says for how
// long, and says it again while they do, so the word wears off by itself.
type lookers struct {
	until atomic.Int64
	came  chan struct{}
}

func (l *lookers) look(lasts time.Duration) {
	l.until.Store(time.Now().Add(lasts).UnixNano())
	select {
	case l.came <- struct{}{}:
	default:
	}
}

func (l *lookers) here() bool { return time.Now().UnixNano() < l.until.Load() }

// tellRoom says the room up the line, for as long as ctx lives, to a hub
// that takes it: on a slow clock while nobody looks, and while someone
// does, on a quick one and as soon as something in it moves.
func (d *Desk) tellRoom(ctx context.Context, up chan<- string, u *upLine) {
	r, ok := d.boxes.(Rooms)
	if !ok {
		return
	}
	moved := make(chan struct{}, 1)
	unwatch := func() {}
	defer func() { unwatch() }()
	live, last := false, time.Now()
	for {
		wait := d.roomEvery
		if live {
			wait = min(wait, roomLive)
		} else if !u.room.Load() {
			wait = min(wait, roomAsks)
		}
		due := time.NewTimer(time.Until(last.Add(wait)))
		came, stirred := false, false
		select {
		case <-ctx.Done():
			due.Stop()
			return
		case <-due.C:
		case <-d.lookers.came:
			came = true
		case <-moved:
			stirred = true
		}
		due.Stop()
		was := live
		live = d.lookers.here()
		switch {
		case live && !was:
			watch, stop := context.WithCancel(ctx)
			unwatch = stop
			go r.RoomMoves(watch, func() {
				select {
				case moved <- struct{}{}:
				default:
				}
			})
		case was && !live:
			unwatch()
		}
		if came && was {
			// They still look: the clock goes on as it was.
			continue
		}
		if stirred {
			select {
			case <-ctx.Done():
				return
			case <-time.After(max(roomSettles, time.Until(last.Add(roomApart)))):
			}
		}
		last = time.Now()
		if !u.room.Load() {
			continue
		}
		// What moved until now is in the reading that starts here.
		select {
		case <-moved:
		default:
		}
		read, cancel := context.WithTimeout(ctx, roomWait)
		room, err := r.Room(read, live)
		cancel()
		if err != nil {
			if ctx.Err() == nil {
				d.log.Warn("the room the conversations run in was not read; reading it again", "error", err)
			}
			continue
		}
		room.At, room.Kills = d.now().UTC(), d.lateKills()
		line, err := json.Marshal(map[string]*Room{hubRoom: room})
		if err != nil {
			d.log.Error("the room is no frame", "error", err)
			continue
		}
		send(ctx, up, string(line))
	}
}

// tellKill keeps a kill at the ceiling for the room. The caller holds mu.
func (d *Desk) tellKill(conversation, memory string) {
	most, _ := program.Quantity(memory)
	d.kills = append(d.kills, RoomKill{Conversation: conversation, At: d.now().UTC(), Memory: most})
}

// lateKills are the kills still told, the older ones forgotten.
func (d *Desk) lateKills() []RoomKill {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []RoomKill
	for _, k := range d.kills {
		if d.now().Sub(k.At) < killsKept {
			out = append(out, k)
		}
	}
	d.kills = out
	return out
}
