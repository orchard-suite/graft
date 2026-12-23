package store

import (
	"context"
	"encoding/json"
	"time"
)

// A release never stops a conversation (GRF-1005). A stopping Graft keeps
// here, for each conversation it leaves going, what the next Graft needs
// to pick it up: the sandbox, the session, and what the conversation runs
// as. It ends neither.

// KeptConversation is one conversation a stopping Graft left going.
type KeptConversation struct {
	ID string `json:"id"`
	// Person is who it runs for, Template the agent template it runs on
	// (empty for none), and Model the model its runs use.
	Person   string `json:"person"`
	Template string `json:"template,omitempty"`
	Model    string `json:"model,omitempty"`
	// Job is the install's run it is; nil for a person's own.
	Job *Job `json:"job,omitempty"`
	// Box finds its sandbox again, and Session is its secret's hash.
	Box     map[string]string `json:"box"`
	Session string            `json:"session"`
	// N is the last event it sent up, and Turn the turn under way.
	N    int       `json:"n"`
	Turn string    `json:"turn,omitempty"`
	At   time.Time `json:"at"`
	// Sprout says the hub's chat holds Sprout's own tools for it, and Web
	// is the web it may read.
	Sprout bool `json:"sprout,omitempty"`
	Web    *Web `json:"web,omitempty"`
}

// KeepConversation keeps a conversation left going, in place of any kept
// before.
func (s *Store) KeepConversation(ctx context.Context, k KeptConversation) error {
	b, err := json.Marshal(k)
	if err != nil {
		return err
	}
	_, err = s.exec(ctx, `INSERT INTO kept_conversations (id, kept, kept_at) VALUES ($1,$2,$3) ON CONFLICT (id) DO UPDATE SET kept = excluded.kept, kept_at = excluded.kept_at`, k.ID, string(b), k.At.UTC())
	return err
}

// KeptConversations are the conversations left going, oldest first.
func (s *Store) KeptConversations(ctx context.Context) ([]KeptConversation, error) {
	rows, err := s.query(ctx, `SELECT kept FROM kept_conversations ORDER BY kept_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []KeptConversation
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var k KeptConversation
		if err := json.Unmarshal([]byte(raw), &k); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// DropKeptConversation forgets a conversation left going: the next Graft
// picked it up, or it could not.
func (s *Store) DropKeptConversation(ctx context.Context, id string) error {
	_, err := s.exec(ctx, `DELETE FROM kept_conversations WHERE id = $1`, id)
	return err
}
