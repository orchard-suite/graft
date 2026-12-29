package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// A live session serves a person who is there, in the hub's own agent
// (ORC-0063). The hub opens it and holds its secret; the gate knows it by
// the secret's hash and by the hub's own id for it. Every copy of Graft
// reads the same sessions.

// LiveGrant is one template a live session holds, and what gives it to
// the person: an install in a workspace, or the organization's switch.
type LiveGrant struct {
	Template string `json:"template"`
	Version  int    `json:"version"`
	// Mark is what that version reaches, so the copy the session opened on
	// serves it while Graft runs a newer one (ORC-2008).
	Mark string `json:"mark,omitempty"`
	// Install is the install that covers the person, and Workspace its
	// workspace; both are empty for a template the organization switched
	// on for everyone.
	Install   string `json:"install,omitempty"`
	Workspace string `json:"workspace,omitempty"`
}

// LivePack is a shelf tool a person's packs name that a live session
// holds, at the level they name it (GRF-2017).
type LivePack struct {
	Tool  string `json:"tool"`
	Level string `json:"level"`
}

// LiveSession is one live session.
type LiveSession struct {
	// ID is the hub's own id for the session.
	ID     string `json:"-"`
	Person string `json:"-"`
	// Scheduled says it serves one turn its person scheduled, while they
	// are away (ORC-0066): nobody is there to send an act that waits.
	Scheduled bool        `json:"scheduled,omitempty"`
	Grants    []LiveGrant `json:"grants"`
	// Packs are the shelf tools the person's packs name that the session
	// holds, read as it opens (GRF-2017).
	Packs []LivePack `json:"packs,omitempty"`
	// Apps are the apps the hub's admins hold the person back in, read as
	// it opens: every tool of the session is held within them.
	Apps map[string]string `json:"apps,omitempty"`
	// AllRisks says the whole set, the hub's own tools included, reads text
	// from strangers, reaches private data, and can act: every tool that
	// sends out waits (ORC-0068).
	AllRisks bool      `json:"all_risks,omitempty"`
	Opened   time.Time `json:"-"`
	Until    time.Time `json:"-"`
}

// Holds says the session holds the template.
func (l *LiveSession) Holds(template string) bool {
	for _, g := range l.Grants {
		if g.Template == template {
			return true
		}
	}
	return false
}

// OpenLive keeps a live session under its secret's hash until it ends. A
// session opened again takes the new secret, and the one before stops
// working.
func (s *Store) OpenLive(ctx context.Context, l LiveSession, hash string) error {
	doc, err := json.Marshal(l)
	if err != nil {
		return err
	}
	_, err = s.exec(ctx, `INSERT INTO live_sessions (id, hash, person, doc, opened, until) VALUES ($1,$2,$3,$4,$5,$6)
		ON CONFLICT (id) DO UPDATE SET hash = excluded.hash, person = excluded.person, doc = excluded.doc, opened = excluded.opened, until = excluded.until`,
		l.ID, hash, strings.ToLower(l.Person), string(doc), l.Opened.UTC(), l.Until.UTC())
	return err
}

func (s *Store) liveWhere(ctx context.Context, where string, arg string) (*LiveSession, error) {
	var l LiveSession
	var doc []byte
	err := s.queryRow(ctx, `SELECT id, person, doc, opened, until FROM live_sessions WHERE `+where+` AND until > $2`, arg, time.Now().UTC()).Scan(&l.ID, &l.Person, &doc, &l.Opened, &l.Until)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &l, json.Unmarshal(doc, &l)
}

// LiveByHash is the live session whose secret hashes to hash, while it is
// open.
func (s *Store) LiveByHash(ctx context.Context, hash string) (*LiveSession, error) {
	return s.liveWhere(ctx, `hash=$1`, hash)
}

// Live is the live session the hub names id, while it is open.
func (s *Store) Live(ctx context.Context, id string) (*LiveSession, error) {
	return s.liveWhere(ctx, `id=$1`, id)
}

// EndLive ends a live session, and every session past its end. It says
// whether the session was open.
func (s *Store) EndLive(ctx context.Context, id string) (bool, error) {
	now := time.Now().UTC()
	res, err := s.exec(ctx, `DELETE FROM live_sessions WHERE id=$1 AND until > $2`, id, now)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	_, err = s.exec(ctx, `DELETE FROM live_sessions WHERE until <= $1`, now)
	return n > 0, err
}

// LiveAct is one act a live session's tool was asked for that waits for
// the person's Send (ORC-0068). It keeps the call's shape, never its
// inputs: the hub holds what the person reads on the card.
type LiveAct struct {
	ID, Person, Template, Tool, Shape string
	Held                              time.Time
	Allowed                           bool
}

// liveActKept is how long an act nobody sent or cancelled is kept.
const liveActKept = 30 * 24 * time.Hour

// TakeLiveAct lets a person's act through once: it says whether the person
// allowed exactly this call, and forgets that they did.
func (s *Store) TakeLiveAct(ctx context.Context, person, template, tool, shape string) (bool, error) {
	var id string
	err := s.queryRow(ctx, `DELETE FROM live_acts WHERE person=$1 AND template=$2 AND tool=$3 AND shape=$4 AND allowed IS NOT NULL RETURNING id`,
		strings.ToLower(person), template, tool, shape).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// HoldLiveAct keeps an act that waits, once for one call's shape, and
// answers the act as it is kept. Acts long unanswered are forgotten.
func (s *Store) HoldLiveAct(ctx context.Context, a LiveAct) (LiveAct, error) {
	now := time.Now().UTC()
	if _, err := s.exec(ctx, `DELETE FROM live_acts WHERE held < $1`, now.Add(-liveActKept)); err != nil {
		return LiveAct{}, err
	}
	if _, err := s.exec(ctx, `INSERT INTO live_acts (id, person, template, tool, shape, held) VALUES ($1,$2,$3,$4,$5,$6)
		ON CONFLICT (person, template, tool, shape) DO NOTHING`, newID(), strings.ToLower(a.Person), a.Template, a.Tool, a.Shape, now); err != nil {
		return LiveAct{}, err
	}
	return s.liveAct(ctx, `person=$1 AND template=$2 AND tool=$3 AND shape=$4`, strings.ToLower(a.Person), a.Template, a.Tool, a.Shape)
}

// GetLiveAct is the act that waits under id.
func (s *Store) GetLiveAct(ctx context.Context, id string) (LiveAct, error) {
	return s.liveAct(ctx, `id=$1`, id)
}

func (s *Store) liveAct(ctx context.Context, where string, args ...any) (LiveAct, error) {
	var a LiveAct
	var allowed sql.NullTime
	err := s.queryRow(ctx, `SELECT id, person, template, tool, shape, held, allowed FROM live_acts WHERE `+where, args...).Scan(&a.ID, &a.Person, &a.Template, &a.Tool, &a.Shape, &a.Held, &allowed)
	if errors.Is(err, sql.ErrNoRows) {
		return LiveAct{}, ErrNotFound
	}
	a.Allowed = allowed.Valid
	return a, err
}

// AllowLiveAct marks an act the person sent: the next call of exactly its
// shape goes through, once.
func (s *Store) AllowLiveAct(ctx context.Context, id string) error {
	_, err := s.exec(ctx, `UPDATE live_acts SET allowed = $2 WHERE id = $1`, id, time.Now().UTC())
	return err
}

// DropLiveAct forgets an act the person cancelled.
func (s *Store) DropLiveAct(ctx context.Context, id string) error {
	_, err := s.exec(ctx, `DELETE FROM live_acts WHERE id = $1`, id)
	return err
}
