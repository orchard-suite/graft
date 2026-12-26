package host

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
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

func (k *Kept) write(conversation string, v kept) error {
	file := k.file(conversation)
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	b, _ := json.Marshal(v)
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
// held stays held.
func (k *Kept) Put(conversation, session string, begun bool) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	v, _ := k.read(conversation)
	return k.write(conversation, kept{Session: session, Begun: begun, Held: v.Held})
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
	files, err := filepath.Glob(filepath.Join(k.Dir, "sessions", "*.json"))
	if err != nil {
		return false
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		var v kept
		if err == nil && json.Unmarshal(b, &v) == nil && v.Session == session {
			return !v.Held
		}
	}
	return false
}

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
