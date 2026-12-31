package host

import (
	"fmt"
	"os"
	"strings"
	"time"
)

// What a conversation is called has one owner, the hub: its name there, led
// by the mark of its kind, is the title its person sees on this machine. The
// hub says a new one with a rename. A title the person types here goes to
// the hub as the conversation's name, and comes back behind its mark.

// ownMark leads the title of a conversation whose hub names no mark, so
// its person tells it from one they started themselves.
const ownMark = "🐝"

// marked is a conversation's title: its name behind its mark, once.
func marked(mark, name string) string {
	if mark == "" {
		mark = ownMark
	}
	if name = unmarked(mark, name); name == "" {
		name = "A conversation"
	}
	return mark + " " + name
}

// unmarked is the name in a title.
func unmarked(mark, title string) string {
	return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(title), mark))
}

// A Namer is an agent whose person sees its sessions by title in a list of
// their own. Entitle puts a title on one.
type Namer interface {
	Entitle(session, title string) error
}

// Titled is a session's title in its person's list, and when the list last
// changed what it says of the session.
type Titled struct {
	Title string
	At    time.Time
}

// rename takes what the hub calls a conversation now, open or not.
func (h *Host) rename(c Command) {
	if err := h.Kept.Named(c.Conversation, c.Name, c.Mark); err != nil {
		h.refuse(c.ID, Cannot, "This host could not keep that name: "+err.Error())
		return
	}
	h.write(reply{Re: c.ID, OK: true})
	go h.entitle(c.Conversation)
}

// entitle puts a conversation's title on its session, where it is not there
// yet. One the agent does not take, as when its app is closed, is put again
// when the person's list is next read.
func (h *Host) entitle(conversation string) {
	agent, can := h.Agent.(Namer)
	if !can {
		return
	}
	h.naming.Lock()
	defer h.naming.Unlock()
	v, err := h.Kept.read(conversation)
	if err != nil || v.Session == "" || v.Name == "" || v.Shown == marked(v.Mark, v.Name) {
		return
	}
	title := marked(v.Mark, v.Name)
	if err := agent.Entitle(v.Session, title); err != nil {
		fmt.Fprintf(os.Stderr, "session %s did not take its title: %v\n", v.Session, err)
		return
	}
	h.put.Store(v.Session, time.Now())
	_ = h.Kept.Shows(conversation, title)
}

// titled reads the person's list: a title that is not the one the runner
// put on a session is the person's own, and goes to the hub.
func (h *Host) titled(list map[string]Titled) {
	for conversation, v := range h.Kept.named() {
		t, listed := list[v.Session]
		title := strings.TrimSpace(t.Title)
		// One the runner has yet to put a title on says nothing of its person.
		if !listed || title == "" || v.Shown == "" {
			continue
		}
		// What the list said before the runner's own last word on it is old.
		if at, ok := h.put.Load(v.Session); ok && !t.At.IsZero() && t.At.Before(at.(time.Time)) {
			continue
		}
		name := unmarked(v.Mark, title)
		if title != v.Shown {
			_ = h.Kept.Shows(conversation, title)
			if name != "" && name != v.Name {
				_ = h.Kept.Named(conversation, name, v.Mark)
				var f named
				f.Named.Conversation, f.Named.Name = conversation, name
				h.write(f)
			}
		}
		if title != marked(v.Mark, v.Name) {
			go h.entitle(conversation)
		}
	}
}
