package host

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// Kept remembers each conversation's session on disk, so a session
// outlives the runner's process and a resume of one the runner never held
// is refused.
type Kept struct {
	Dir string

	mu sync.Mutex
}

type kept struct {
	Session string `json:"session"`
	// Begun says the agent answered in the session, so it is there to
	// resume.
	Begun bool `json:"begun"`
	// Held says the hub knows what the conversation waits for, so it stays
	// in its person's list while it rests, until the hub settles it.
	Held bool `json:"held,omitempty"`
	// Name is what the hub calls the conversation, and Mark the emoji that
	// leads it; empty for one whose hub names no mark. Shown is the title
	// the session has in its person's list, as the runner last knew it.
	// The conversation's id is kept with its name, since the file's own
	// name is a sum of it.
	Conversation string `json:"conversation,omitempty"`
	Name         string `json:"name,omitempty"`
	Mark         string `json:"mark,omitempty"`
	Shown        string `json:"shown,omitempty"`
}

func (k *Kept) file(conversation string) string {
	sum := sha256.Sum256([]byte(conversation))
	return filepath.Join(k.Dir, "sessions", hex.EncodeToString(sum[:16])+".json")
}

// read is what is kept of a conversation; nothing for one that is not.
func (k *Kept) read(conversation string) (kept, error) {
	var v kept
	b, err := os.ReadFile(k.file(conversation))
	if errors.Is(err, os.ErrNotExist) {
		return v, nil
	}
	if err != nil {
		return v, err
	}
	return v, json.Unmarshal(b, &v)
}

// each reads all that is kept.
func (k *Kept) each(do func(kept)) {
	files, err := filepath.Glob(filepath.Join(k.Dir, "sessions", "*.json"))
	if err != nil {
		return
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		var v kept
		if err == nil && json.Unmarshal(b, &v) == nil {
			do(v)
		}
	}
}

func (k *Kept) write(conversation string, v kept) error {
	b, _ := json.Marshal(v)
	return writeWhole(k.file(conversation), b)
}

// writeWhole puts a file in place all at once: whoever reads it finds the
// old one or the new one.
func writeWhole(file string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	tmp := file + ".new"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, file)
}

// Get answers a conversation's session, and whether it began; none is "".
func (k *Kept) Get(conversation string) (string, bool, error) {
	v, err := k.read(conversation)
	return v.Session, v.Begun, err
}

// Put keeps a conversation's session, in place of any it had. One that is
// held stays held, and keeps its name.
func (k *Kept) Put(conversation, session string, begun bool) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	v, _ := k.read(conversation)
	if v.Session != session {
		v.Shown = ""
	}
	v.Session, v.Begun = session, begun
	return k.write(conversation, v)
}

// change changes what is kept of a conversation. One with no session keeps
// nothing.
func (k *Kept) change(conversation string, to func(*kept)) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	v, err := k.read(conversation)
	if err != nil || v.Session == "" {
		return err
	}
	was := v
	if to(&v); v == was {
		return nil
	}
	return k.write(conversation, v)
}

// Named keeps what a conversation is called.
func (k *Kept) Named(conversation, name, mark string) error {
	return k.change(conversation, func(v *kept) { v.Conversation, v.Name, v.Mark = conversation, name, mark })
}

// Shows keeps the title a conversation's session has in its person's list.
func (k *Kept) Shows(conversation, title string) error {
	return k.change(conversation, func(v *kept) { v.Shown = title })
}

// Hold keeps whether a conversation is held, and answers its session. One
// with no session keeps nothing.
func (k *Kept) Hold(conversation string, held bool) (string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	v, err := k.read(conversation)
	if err != nil || v.Session == "" || v.Held == held {
		return v.Session, err
	}
	v.Held = held
	return v.Session, k.write(conversation, v)
}

// Rests says whether a session is one the runner keeps for a conversation
// that is not held.
func (k *Kept) Rests(session string) bool {
	rests := false
	k.each(func(v kept) {
		if v.Session == session {
			rests = !v.Held
		}
	})
	return rests
}

// named is every conversation that has a name, by its id.
func (k *Kept) named() map[string]kept {
	all := map[string]kept{}
	k.each(func(v kept) {
		if v.Name != "" && v.Conversation != "" {
			all[v.Conversation] = v
		}
	})
	return all
}

// complain says on the runner's own log what went wrong where no command
// waits to hear it.
func complain(what string, err error) { fmt.Fprintf(os.Stderr, "%s: %v\n", what, err) }

// Drop forgets a conversation's session.
func (k *Kept) Drop(conversation string) error {
	err := os.Remove(k.file(conversation))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// newID is a random UUID, the shape an agent takes as a session id.
func newID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	h := hex.EncodeToString(b[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:], nil
}
