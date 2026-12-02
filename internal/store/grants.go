package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/orchard-suite/graft/internal/seal"
)

// Grant is the renewing grant a person's consent gave one template, kept
// sealed (GRF-2009). It is never kept as itself.
func (s *Store) Grant(ctx context.Context, person, template string) (*seal.Sealed, error) {
	var raw []byte
	err := s.queryRow(ctx, `SELECT sealed FROM grants WHERE person=$1 AND template=$2`, strings.ToLower(person), template).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var sealed seal.Sealed
	return &sealed, json.Unmarshal(raw, &sealed)
}

// PutGrant keeps a person's sealed grant for a template, in place of the one before.
func (s *Store) PutGrant(ctx context.Context, person, template string, sealed seal.Sealed) error {
	raw, err := json.Marshal(sealed)
	if err != nil {
		return err
	}
	_, err = s.exec(ctx, `INSERT INTO grants (person, template, sealed, at) VALUES ($1,$2,$3,$4)
		ON CONFLICT (person, template) DO UPDATE SET sealed = excluded.sealed, at = excluded.at`, strings.ToLower(person), template, string(raw), time.Now().UTC())
	return err
}

// DropGrant forgets a person's grant for a template, once it no longer stands.
func (s *Store) DropGrant(ctx context.Context, person, template string) error {
	_, err := s.exec(ctx, `DELETE FROM grants WHERE person=$1 AND template=$2`, strings.ToLower(person), template)
	return err
}

// AskConsent keeps a consent asked, by the state the provider sends back.
func (s *Store) AskConsent(ctx context.Context, state, person, template string) error {
	_, err := s.exec(ctx, `INSERT INTO consents (state, person, template, at) VALUES ($1,$2,$3,$4)`, state, strings.ToLower(person), template, time.Now().UTC())
	return err
}

// TakeConsent reads a consent asked no longer than within ago, and forgets
// it: a state is answered once.
func (s *Store) TakeConsent(ctx context.Context, state string, within time.Duration) (person, template string, err error) {
	var at time.Time
	err = s.queryRow(ctx, `DELETE FROM consents WHERE state=$1 RETURNING person, template, at`, state).Scan(&person, &template, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", ErrNotFound
	}
	if err != nil {
		return "", "", err
	}
	cutoff := time.Now().UTC().Add(-within)
	_, _ = s.exec(ctx, `DELETE FROM consents WHERE at < $1`, cutoff)
	if at.Before(cutoff) {
		return "", "", ErrNotFound
	}
	return person, template, nil
}
