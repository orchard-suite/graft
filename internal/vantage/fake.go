package vantage

import (
	"errors"
	"sync"
)

// Fake is a hub in memory, for tests: what Graft reads back from the hub
// it hosts for, and the files it keeps there.
type Fake struct {
	mu sync.Mutex
	// installs are the jobs' installs it holds.
	installs map[string]fakeInstall
	// lives are the live sessions it holds.
	lives map[string]Live
	// switches are the organization's switches it holds, by template.
	switches map[string]fakeSwitch
	// seats are the Sprout seats it holds.
	seats map[string]Seat
	// shared are the conversations on the shared host it holds.
	shared map[string]Shared
	// kept is each conversation's kept files.
	kept map[string][]byte
	// strongest is the model its estate calls strongest.
	strongest string
	// Down says the hub takes nothing.
	Down bool
}

// FakeAgent is the id of the agent Graft's token signs in on the fake.
const FakeAgent = "agt_graft"

var errDown = errors.New("the hub is down")

// PutInstall keeps an install on the fake, with the people it names and
// whether each is on.
func (f *Fake) PutInstall(in Install, people map[string]bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.installs == nil {
		f.installs = map[string]fakeInstall{}
	}
	f.installs[in.ID] = fakeInstall{in: in, people: people}
}

// PutLive keeps a live session on the fake.
func (f *Fake) PutLive(l Live) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.lives == nil {
		f.lives = map[string]Live{}
	}
	f.lives[l.ID] = l
}

// PutSeat keeps a seat on the fake.
func (f *Fake) PutSeat(s Seat) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.seats == nil {
		f.seats = map[string]Seat{}
	}
	f.seats[s.ID] = s
}

// PutShared keeps a conversation on the shared host on the fake.
func (f *Fake) PutShared(s Shared) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.shared == nil {
		f.shared = map[string]Shared{}
	}
	f.shared[s.ID] = s
}

// PutSwitch keeps an organization's switch on the fake. It covers every
// person but those named outside.
func (f *Fake) PutSwitch(sw Switch, outside ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.switches == nil {
		f.switches = map[string]fakeSwitch{}
	}
	f.switches[sw.Template] = fakeSwitch{sw: sw, outside: outside}
}
