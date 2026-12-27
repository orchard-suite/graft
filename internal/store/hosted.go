package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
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
	// Web is the web it may read, nil for none of the hub's: a job's
	// template says.
	Web *Web
	// Sprout says it holds Sprout's own tools, which the hub serves.
	Sprout bool
}

// Web is the web a conversation may read: on or off, and the sites
// allowed, where any are, and blocked, each with its subdomains.
type Web struct {
	On    bool     `json:"on"`
	Allow []string `json:"allow,omitempty"`
	Block []string `json:"block,omitempty"`
}

// Lets says whether the conversation may read a page on host, and why
// not where it may not.
func (w *Web) Lets(host string) (bool, string) {
	if w == nil {
		return true, ""
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	on := func(sites []string) bool {
		for _, s := range sites {
			s = strings.ToLower(s)
			if host == s || strings.HasSuffix(host, "."+s) {
				return true
			}
		}
		return false
	}
	switch {
	case !w.On:
		return false, "The organization keeps Sprout off the web."
	case on(w.Block):
		return false, "The organization blocks " + host + "."
	case len(w.Allow) > 0 && !on(w.Allow):
		return false, "The organization lets Sprout read only " + strings.Join(w.Allow, ", ") + "."
	}
	return true, ""
}

// HostConversation keeps a conversation's gate view, in place of any kept
// before.
func (s *Store) HostConversation(ctx context.Context, h Hosted) error {
	var job, template, web any
	if h.Web != nil {
		b, err := json.Marshal(h.Web)
		if err != nil {
			return err
		}
		web = string(b)
	}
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
	_, err := s.exec(ctx, `INSERT INTO hosted_conversations (id, session, person, template, job, web, sprout) VALUES ($1,$2,$3,$4,$5,$6,$7)
ON CONFLICT (id) DO UPDATE SET session = excluded.session, person = excluded.person, template = excluded.template, job = excluded.job, web = excluded.web, sprout = excluded.sprout`, h.ID, h.Session, h.Person, template, job, web, h.Sprout)
	return err
}

// HostedConversation is the gate view of a conversation whose session
// runs now; ErrNotFound for any other.
func (s *Store) HostedConversation(ctx context.Context, id string) (*Hosted, error) {
	h := Hosted{ID: id}
	var template, job, web []byte
	err := s.queryRow(ctx, `SELECT h.session, h.person, h.template, h.job, h.web, h.sprout FROM hosted_conversations h JOIN sessions s ON s.hash = h.session
WHERE h.id = $1 AND s.until > $2`, id, time.Now().UTC()).Scan(&h.Session, &h.Person, &template, &job, &web, &h.Sprout)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if template != nil {
		h.Template = template
	}
	if web != nil {
		h.Web = &Web{}
		if err := json.Unmarshal(web, h.Web); err != nil {
			return nil, err
		}
	}
	if job != nil {
		h.Job = &Job{}
		if err := json.Unmarshal(job, h.Job); err != nil {
			return nil, err
		}
	}
	return &h, nil
}

// EndHosted forgets a conversation's gate view, the addresses it held,
// what the gate counted for its request, and the hold on its spend, all at
// once and only while the session ending still holds it. False when a
// newer session of the conversation took it, as one does when its sandbox
// was lost: all of these are that session's now, and stay.
func (s *Store) EndHosted(ctx context.Context, id, session, request string) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `DELETE FROM hosted_conversations WHERE id = $1 AND session = $2`, text(id), text(session))
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false, err
	}
	for _, q := range []struct{ sql, arg string }{
		{`DELETE FROM hosted_addresses WHERE conversation = $1`, id},
		{`DELETE FROM gate_usage WHERE request = $1`, request},
		{`DELETE FROM run_budgets WHERE request = $1`, request},
	} {
		if _, err := tx.ExecContext(ctx, q.sql, text(q.arg)); err != nil {
			return false, err
		}
	}
	return true, tx.Commit()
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

// MarkTurn keeps what the gate has counted of the conversation's session
// so far, as where its next turn's spend is counted from.
func (s *Store) MarkTurn(ctx context.Context, id, request string) (map[string]Tokens, error) {
	usage, err := s.GateUsage(ctx, request)
	if err != nil {
		return nil, err
	}
	base := map[string]Tokens{}
	for _, u := range usage {
		base[u.Model] = u.Tokens
	}
	raw, err := json.Marshal(base)
	if err != nil {
		return nil, err
	}
	_, err = s.exec(ctx, `UPDATE hosted_conversations SET turn_base = $2 WHERE id = $1`, id, string(raw))
	return base, err
}

// TurnBase is what the gate had counted of the conversation when its turn
// began, or nil where no turn was marked.
func (s *Store) TurnBase(ctx context.Context, id string) (map[string]Tokens, error) {
	var raw []byte
	err := s.queryRow(ctx, `SELECT turn_base FROM hosted_conversations WHERE id = $1`, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && raw == nil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	base := map[string]Tokens{}
	return base, json.Unmarshal(raw, &base)
}
