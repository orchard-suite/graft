package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// A session is one sandbox's agent session, known by the hash of its
// secret, which the sandbox presents to the gate for each model call and
// each tool call (GRF-2009). Every copy of Graft reads the same sessions.

// OpenSession keeps a session's secret's hash, for owner, until it ends.
func (s *Store) OpenSession(ctx context.Context, hash, owner string, until time.Time) error {
	_, err := s.exec(ctx, `INSERT INTO sessions (hash, owner, until) VALUES ($1,$2,$3) ON CONFLICT (hash) DO UPDATE SET owner = excluded.owner, until = excluded.until`, hash, owner, until.UTC())
	return err
}

// Session is the owner of the session whose secret hashes to hash, while
// it runs.
func (s *Store) Session(ctx context.Context, hash string) (string, error) {
	var owner string
	err := s.queryRow(ctx, `SELECT owner FROM sessions WHERE hash=$1 AND until > $2`, hash, time.Now().UTC()).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return owner, err
}

// BindSession names the address of the sandbox a session runs in: a call
// from that address is the session's, while it runs.
func (s *Store) BindSession(ctx context.Context, hash, address string) error {
	_, err := s.exec(ctx, `UPDATE sessions SET address = $2 WHERE hash = $1`, hash, address)
	return err
}

// SessionAt is the owner of the session that runs at address now.
func (s *Store) SessionAt(ctx context.Context, address string) (string, error) {
	if address == "" {
		return "", ErrNotFound
	}
	var owner string
	err := s.queryRow(ctx, `SELECT owner FROM sessions WHERE address=$1 AND until > $2 ORDER BY until DESC LIMIT 1`, address, time.Now().UTC()).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return owner, err
}

// CloseSession ends a session, and every session long past its end.
func (s *Store) CloseSession(ctx context.Context, hash string) error {
	if _, err := s.exec(ctx, `DELETE FROM sessions WHERE hash=$1 OR until < $2`, hash, time.Now().UTC().Add(-time.Hour)); err != nil {
		return err
	}
	// A conversation's gate view goes with its session.
	if _, err := s.exec(ctx, `DELETE FROM hosted_addresses a WHERE NOT EXISTS (
  SELECT 1 FROM hosted_conversations h JOIN sessions s ON s.hash = h.session WHERE h.id = a.conversation)`); err != nil {
		return err
	}
	_, err := s.exec(ctx, `DELETE FROM hosted_conversations h WHERE NOT EXISTS (SELECT 1 FROM sessions s WHERE s.hash = h.session)`)
	return err
}
