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
	// shared are the conversations on the shared host it holds.
	shared map[string]Shared
	// kept is each conversation's kept files.
	kept map[string][]byte
	// held is each conversation's acts that wait for its person.
	held     map[string][]Held
	progress map[string][]Progress
	// strongest is the model its estate calls strongest.
	strongest string
	// files are the files people sent and the pictures tools handed, by
	// path; sprout each conversation's messages to Sprout's own tools.
	files  map[string][]byte
	sprout map[string][]string
	// announced is each list of templates it was told.
	announced []Templates
	// Runs is the copy of a template the hub says runs, where the install,
	// the switch, or the conversation put on it names none.
	Runs func(template string) *Served
	// on is the template each conversation put with PutSharedOn runs on.
	on map[string]string
	// Down says the hub takes nothing.
	Down bool
}

// FakeAgent is the id of the agent Graft's token signs in on the fake.
const FakeAgent = "agt_graft"

var errDown = errors.New("the hub is down")

// runs is what Runs says of a template, unless said already.
func (f *Fake) runs(said *Served, template string) *Served {
	if said != nil || f.Runs == nil || template == "" {
		return said
	}
	return f.Runs(template)
}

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

// PutShared keeps a conversation on the shared host on the fake.
func (f *Fake) PutShared(s Shared) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.shared == nil {
		f.shared = map[string]Shared{}
	}
	f.shared[s.ID] = s
}

// PutSharedOn keeps a conversation that runs on a template, at the copy
// Runs names when it is read.
func (f *Fake) PutSharedOn(s Shared, template string) {
	f.PutShared(s)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.on == nil {
		f.on = map[string]string{}
	}
	f.on[s.ID] = template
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
