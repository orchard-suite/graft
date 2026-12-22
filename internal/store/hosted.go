package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// A conversation open on the shared host runs on the copy that leads, but
// its sandbox's calls reach the gate on any copy. Each one's gate view is
// kept here while its session runs: who it runs for, the template as its
// session holds it, and the install's run it is.

// Hosted is what the gate lends one conversation.
type Hosted struct {
	ID string
	// Session is its secret's hash: the view stands while it runs.
	Session string
	Person  string
	// Template is the agent template as its session holds it, as JSON;
	// nil for none.
	Template json.RawMessage
	// Job is the install's run it is; nil for a person's own.
	Job *Job
}

// HostConversation keeps a conversation's gate view, in place of any kept
// before.
func (s *Store) HostConversation(ctx context.Context, h Hosted) error {
	var job, template any
	if h.Job != nil {
		b, err := json.Marshal(h.Job)
		if err != nil {
			return err
		}
		job = string(b)
	}
	if h.Template != nil {
		template = jsonText(h.Template)
	}
	_, err := s.exec(ctx, `INSERT INTO hosted_conversations (id, session, person, template, job) VALUES ($1,$2,$3,$4,$5)
ON CONFLICT (id) DO UPDATE SET session = excluded.session, person = excluded.person, template = excluded.template, job = excluded.job`, h.ID, h.Session, h.Person, template, job)
	return err
}

// HostedConversation is the gate view of a conversation whose session
// runs now; ErrNotFound for any other.
func (s *Store) HostedConversation(ctx context.Context, id string) (*Hosted, error) {
	h := Hosted{ID: id}
	var template, job []byte
	err := s.queryRow(ctx, `SELECT h.session, h.person, h.template, h.job FROM hosted_conversations h JOIN sessions s ON s.hash = h.session
WHERE h.id = $1 AND s.until > $2`, id, time.Now().UTC()).Scan(&h.Session, &h.Person, &template, &job)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if template != nil {
		h.Template = template
	}
	if job != nil {
		h.Job = &Job{}
		if err := json.Unmarshal(job, h.Job); err != nil {
			return nil, err
		}
	}
	return &h, nil
}

// EndHosted forgets a conversation's gate view and the addresses it held.
func (s *Store) EndHosted(ctx context.Context, id string) error {
	if _, err := s.exec(ctx, `DELETE FROM hosted_addresses WHERE conversation = $1`, id); err != nil {
		return err
	}
	_, err := s.exec(ctx, `DELETE FROM hosted_conversations WHERE id = $1`, id)
	return err
}

// HoldAddresses keeps web addresses a conversation holds, newest last, and
// forgets its oldest past most.
func (s *Store) HoldAddresses(ctx context.Context, conversation string, keys []string, most int) error {
	if len(keys) == 0 {
		return nil
	}
	clean := make([]string, len(keys))
	for i, k := range keys {
		clean[i] = text(k)
	}
	if _, err := s.exec(ctx, `INSERT INTO hosted_addresses (conversation, address) SELECT $1, unnest($2::text[]) ON CONFLICT DO NOTHING`, conversation, clean); err != nil {
		return err
	}
	_, err := s.exec(ctx, `DELETE FROM hosted_addresses WHERE conversation = $1 AND n <= (
  SELECT n FROM hosted_addresses WHERE conversation = $1 ORDER BY n DESC OFFSET $2 LIMIT 1)`, conversation, most)
	return err
}

// HoldsAddress says a conversation holds a web address.
func (s *Store) HoldsAddress(ctx context.Context, conversation, key string) (bool, error) {
	var held bool
	err := s.queryRow(ctx, `SELECT EXISTS (SELECT 1 FROM hosted_addresses WHERE conversation = $1 AND address = $2)`, conversation, key).Scan(&held)
	return held, err
}
