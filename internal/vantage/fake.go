package vantage

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
)

// Fake is a hub in memory, for tests: one work kind, its items, and the
// change feed. What Graft does on an item is a change by an agent; what a
// test says on one as a person is a change by that person.
type Fake struct {
	mu    sync.Mutex
	kind  Kind
	items map[string]*FakeItem
	order []string
	feed  []Change
	files map[string][]byte
	// names are each file's name, and fetched the files Graft read.
	names   map[string]string
	fetched []string
	// Down says the hub takes nothing.
	Down bool
}

// FakeAgent is the id of the agent Graft's token signs in on the fake.
const FakeAgent = "agt_graft"

// FakeItem is one item as the fake keeps it.
type FakeItem struct {
	Key, Ref, Title, Body, State, Owner string
	// Said are the notes people wrote on it before it was handed over.
	Said []string
	// Notes are Graft's notes, and Asked its questions, in order.
	Notes, Asked []string
	// Claims counts Graft's claims and renewals; Claimed says it holds one.
	Claims  int
	Claimed bool
	// Moves are the states it moved to, in order.
	Moves []string
	// Files are the files Graft attached, by name.
	Files map[string][]byte
}

// WorkKind is a work kind as an estate draws one on the hub's shipped work
// item: open, doing, review, waiting on a question (parked, as the shipped
// kind draws it), done, and dropped, with a drop from each open state.
func WorkKind(prefix string) Kind {
	return Kind{Prefix: prefix,
		States: []State{{ID: "open", Class: NotStarted}, {ID: "doing", Class: InProgress}, {ID: "review", Class: InProgress}, {ID: "waiting", Class: Parked, Waits: true}, {ID: "done", Class: Done}, {ID: "dropped", Class: Parked}},
		Moves: []Move{{From: "open", To: "doing"}, {From: "doing", To: "review", Who: []string{"holder"}, Needs: []string{"note"}},
			{From: "review", To: "done", Who: []string{"author", "owner"}, Approval: true}, {From: "review", To: "doing", Needs: []string{"note"}},
			{From: "doing", To: "waiting", Who: []string{"holder"}, Needs: []string{"note"}},
			{From: "waiting", To: "doing", Who: []string{"author", "asker", "owner"}, Needs: []string{"note"}}, {From: "doing", To: "done", Who: []string{"holder"}},
			{From: "open", To: "dropped", Needs: []string{"note"}}, {From: "doing", To: "dropped", Needs: []string{"note"}}, {From: "waiting", To: "dropped", Needs: []string{"note"}},
			{From: "done", To: "doing", Needs: []string{"note"}}, {From: "dropped", To: "doing", Needs: []string{"note"}}}}
}

// NewFake is a hub with one work kind.
func NewFake(kind Kind) *Fake {
	return &Fake{kind: kind, items: map[string]*FakeItem{}, files: map[string][]byte{}, names: map[string]string{}}
}

var errDown = errors.New("the hub is down")

// Item is the item key names, or nil.
func (f *Fake) Item(key string) *FakeItem {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.items[key]
}

// Items are the items filed, in order.
func (f *Fake) Items() []*FakeItem {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]*FakeItem, 0, len(f.order))
	for _, k := range f.order {
		out = append(out, f.items[k])
	}
	return out
}

// AllNotes are every note Graft wrote, on every item, in order.
func (f *Fake) AllNotes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.feed {
		if c.Type == "noted" && c.ActorKind == "agent" {
			out = append(out, c.Data.Text)
		}
	}
	return out
}

// Say is a person writing a note on an item.
func (f *Fake) Say(key, who, text string) {
	f.add(Change{Item: key, Type: "noted", Actor: who, ActorKind: "person", Data: Data{Text: text}})
}

// SayAsAgent is an agent writing a note on an item for a person.
func (f *Fake) SayAsAgent(key, who, text string) {
	f.add(Change{Item: key, Type: "noted", Actor: who, Agent: "an agent", ActorKind: "agent", Data: Data{Text: text}})
}

// Answer is a person answering an item's question: a move back to work,
// with their note.
func (f *Fake) Answer(key, who, text string) {
	f.mu.Lock()
	f.items[key].State = "doing"
	f.mu.Unlock()
	f.add(Change{Item: key, Type: "moved", Actor: who, ActorKind: "person", Data: Data{Note: text}})
}

// Forget loses a file a person attached, as a store that no longer has it.
func (f *Fake) Forget(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for id, n := range f.names {
		if n == name {
			delete(f.files, id)
		}
	}
}

// Fetched are the ids of the files Graft read, in order.
func (f *Fake) Fetched() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.fetched...)
}

// AttachAs is a person attaching a file to an item.
func (f *Fake) AttachAs(key, who, name string, data []byte) {
	f.mu.Lock()
	id := fmt.Sprintf("file-%d", len(f.names)+1)
	f.files[id], f.names[id] = data, name
	f.mu.Unlock()
	f.add(Change{Item: key, Type: "attached", Actor: who, ActorKind: "person", Data: Data{FileID: id, Name: name}})
}

func (f *Fake) add(c Change) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c.Position = int64(len(f.feed) + 1)
	c.Kind = f.kind.Prefix
	if c.At == "" {
		c.At = fmt.Sprintf("2026-01-02T03:04:%02dZ", c.Position%60)
	}
	f.feed = append(f.feed, c)
}

// graft is a change Graft makes, as its own agent.
func (f *Fake) graft(key, typ string, d Data) {
	f.add(Change{Item: key, Type: typ, Actor: "owner@example.com", Agent: "Graft", ActorKind: "agent", Data: d})
}

func (f *Fake) URL(key string) string { return "https://vantage.example.com/w/work/work/" + key }

func (f *Fake) Agent() string { return FakeAgent }

// Put is a person filing an item of their own in state, with notes.
func (f *Fake) Put(owner, title, body, state string, notes ...string) string {
	f.mu.Lock()
	key := fmt.Sprintf("%s-%d", f.kind.Prefix, len(f.items)+1)
	f.items[key] = &FakeItem{Key: key, Title: title, Body: body, State: state, Owner: owner, Said: notes, Files: map[string][]byte{}}
	f.order = append(f.order, key)
	f.mu.Unlock()
	f.add(Change{Item: key, Type: "created", Actor: owner, ActorKind: "person"})
	return key
}

// Delegate is who handing the item to the agent with id agent.
func (f *Fake) Delegate(key, who, agent string) {
	to := fmt.Sprintf(`{"agentId":%q,"userId":"u1","by":"u1"}`, agent)
	f.add(Change{Item: key, Type: "delegated", Actor: who, ActorKind: "person", Data: Data{To: []byte(to)}})
}

// MoveAs is a person moving the item to state.
func (f *Fake) MoveAs(key, who, state string) {
	f.mu.Lock()
	f.items[key].State = state
	f.mu.Unlock()
	f.add(Change{Item: key, Type: "moved", Actor: who, ActorKind: "person", Data: Data{To: []byte(fmt.Sprintf("%q", state))}})
}

func (f *Fake) Read(_ context.Context, key string) (Text, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	it, err := f.find(key)
	if err != nil {
		return Text{}, err
	}
	t := Text{Title: it.Title, Body: it.Body, State: it.State, Owner: it.Owner}
	for _, n := range it.Said {
		t.Notes = append(t.Notes, "### "+it.Owner+"\n\n"+n)
	}
	for _, c := range f.feed {
		if c.Item == key {
			t.Version = c.Position
		}
	}
	return t, nil
}

func (f *Fake) File(_ context.Context, kind, ref, title, body string) (Item, error) {
	f.mu.Lock()
	if f.Down {
		f.mu.Unlock()
		return Item{}, errDown
	}
	if kind != f.kind.Prefix {
		f.mu.Unlock()
		return Item{}, fmt.Errorf("no kind %s", kind)
	}
	for _, it := range f.items {
		if it.Ref == ref {
			f.mu.Unlock()
			return Item{Key: it.Key, URL: f.URL(it.Key)}, nil
		}
	}
	key := fmt.Sprintf("%s-%d", kind, len(f.items)+1)
	f.items[key] = &FakeItem{Key: key, Ref: ref, Title: title, Body: body, State: f.kind.States[0].ID, Files: map[string][]byte{}}
	f.order = append(f.order, key)
	f.mu.Unlock()
	f.graft(key, "created", Data{})
	return Item{Key: key, URL: f.URL(key)}, nil
}

func (f *Fake) find(key string) (*FakeItem, error) {
	if f.Down {
		return nil, errDown
	}
	it := f.items[key]
	if it == nil {
		return nil, fmt.Errorf("no item %s", key)
	}
	return it, nil
}

func (f *Fake) Describe(_ context.Context, key, body string) error {
	f.mu.Lock()
	it, err := f.find(key)
	if err == nil {
		it.Body = body
	}
	f.mu.Unlock()
	if err == nil {
		f.graft(key, "changed", Data{})
	}
	return err
}

func (f *Fake) Note(_ context.Context, key, text string) error {
	f.mu.Lock()
	it, err := f.find(key)
	if err == nil && len(text) > NoteMax {
		err = fmt.Errorf("a note is at most %d characters", NoteMax)
	}
	if err == nil {
		it.Notes = append(it.Notes, text)
	}
	f.mu.Unlock()
	if err == nil {
		f.graft(key, "noted", Data{Text: text})
	}
	return err
}

func (f *Fake) Attach(_ context.Context, key, name, _ string, data []byte) (string, error) {
	f.mu.Lock()
	it, err := f.find(key)
	if err == nil {
		it.Files[name] = data
	}
	f.mu.Unlock()
	if err != nil {
		return "", err
	}
	f.graft(key, "attached", Data{Name: name})
	return f.URL(key) + "/files/" + name, nil
}

func (f *Fake) Download(_ context.Context, key, id string, max int64) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, err := f.find(key); err != nil {
		return nil, err
	}
	f.fetched = append(f.fetched, id)
	data, ok := f.files[id]
	if !ok {
		return nil, &Error{Method: "GET", Path: "/items/" + key + "/files/" + id, Status: 404, Body: "no such file on this item"}
	}
	if int64(len(data)) > max {
		data = data[:max]
	}
	return data, nil
}

// Claim takes the item as the hub does: an item that waits on a question
// has no work to claim.
func (f *Fake) Claim(_ context.Context, key string, _ int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	it, err := f.find(key)
	if err != nil {
		return err
	}
	if s := f.kind.StateOf(it.State); s != nil && s.Waits {
		return &Error{Method: "POST", Path: "/items/" + key + "/claim", Status: 409, Body: key + " is waiting; there is no work to claim"}
	}
	it.Claims++
	it.Claimed = true
	return nil
}

func (f *Fake) Release(_ context.Context, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	it, err := f.find(key)
	if err == nil {
		it.Claimed = false
	}
	return err
}

func (f *Fake) Ask(_ context.Context, key, question string) error {
	f.mu.Lock()
	it, err := f.find(key)
	var to string
	if err == nil {
		for _, m := range f.kind.Moves {
			if s := f.kind.StateOf(m.To); m.From == it.State && s != nil && s.Waits {
				to = m.To
			}
		}
		if to == "" {
			err = fmt.Errorf("%s's lifecycle draws no move from %s to a state that waits for a person", key, it.State)
		} else {
			it.State, it.Asked, it.Moves = to, append(it.Asked, question), append(it.Moves, to)
		}
	}
	f.mu.Unlock()
	if err == nil {
		f.graft(key, "moved", Data{Note: question, Question: true})
	}
	return err
}

func (f *Fake) Move(_ context.Context, key, to, note string) error {
	f.mu.Lock()
	it, err := f.find(key)
	if err == nil {
		ok, holder := false, false
		for _, m := range f.kind.Moves {
			if m.From == it.State && m.To == to {
				ok = !strings.Contains(strings.Join(m.Needs, ","), "note") || note != ""
				holder = len(m.Who) == 1 && m.Who[0] == "holder"
			}
		}
		switch {
		case ok && holder && !it.Claimed:
			err = &Error{Method: "POST", Path: "/items/" + key + "/move", Status: 403, Body: to + " is for holder"}
		case !ok:
			err = fmt.Errorf("%s did not move from %s to %s", key, it.State, to)
		default:
			it.State, it.Moves = to, append(it.Moves, to)
		}
	}
	f.mu.Unlock()
	if err == nil {
		f.graft(key, "moved", Data{Note: note})
	}
	return err
}

func (f *Fake) State(_ context.Context, key string) (string, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	it, err := f.find(key)
	if err != nil {
		return "", 0, err
	}
	var version int64
	for _, c := range f.feed {
		if c.Item == key {
			version = c.Position
		}
	}
	return it.State, version, nil
}

func (f *Fake) Kind(_ context.Context, prefix string) (Kind, error) {
	if prefix != f.kind.Prefix {
		return Kind{}, fmt.Errorf("no kind %s", prefix)
	}
	return f.kind, nil
}

// pageSize is how many changes the fake answers a page, small so a reader
// must carry on.
const pageSize = 3

func (f *Fake) Changes(_ context.Context, after int64, kinds []string) ([]Change, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Down {
		return nil, after, errDown
	}
	var out []Change
	for _, c := range f.feed {
		if c.Position > after && (len(kinds) == 0 || kinds[0] == c.Kind) {
			out = append(out, c)
			if len(out) == pageSize {
				break
			}
		}
	}
	next := after
	if len(out) > 0 {
		next = out[len(out)-1].Position
	}
	return out, next, nil
}
