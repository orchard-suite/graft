package host

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

// Kept remembers each conversation's session on disk, so a session
// outlives the runner's process and a resume of one the runner never held
// is refused.
type Kept struct{ Dir string }

type kept struct {
	Session string `json:"session"`
	// Begun says the agent answered in the session, so it is there to
	// resume.
	Begun bool `json:"begun"`
}

func (k *Kept) file(conversation string) string {
	sum := sha256.Sum256([]byte(conversation))
	return filepath.Join(k.Dir, "sessions", hex.EncodeToString(sum[:16])+".json")
}

// Get answers a conversation's session, and whether it began; none is "".
func (k *Kept) Get(conversation string) (string, bool, error) {
	b, err := os.ReadFile(k.file(conversation))
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	var v kept
	if err := json.Unmarshal(b, &v); err != nil {
		return "", false, err
	}
	return v.Session, v.Begun, nil
}

// Put keeps a conversation's session, in place of any it had.
func (k *Kept) Put(conversation, session string, begun bool) error {
	file := k.file(conversation)
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	b, _ := json.Marshal(kept{Session: session, Begun: begun})
	tmp := file + ".new"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, file)
}

// Has says whether a session is one the runner keeps for a conversation.
func (k *Kept) Has(session string) bool {
	files, err := filepath.Glob(filepath.Join(k.Dir, "sessions", "*.json"))
	if err != nil {
		return false
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		var v kept
		if err == nil && json.Unmarshal(b, &v) == nil && v.Session == session {
			return true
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
