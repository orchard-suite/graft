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

// Grant is the renewing grant a person's pass through the sign-in provider
// gave Graft, kept sealed (GRF-2009, GRF-5010). It is never kept as itself.
// What a template may use it for is the install's or the person's
// handoff, never the grant's.
func (s *Store) Grant(ctx context.Context, person string) (*seal.Sealed, error) {
	var raw []byte
	err := s.queryRow(ctx, `SELECT sealed FROM person_grants WHERE person=$1`, strings.ToLower(person)).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var sealed seal.Sealed
	return &sealed, json.Unmarshal(raw, &sealed)
}

// PutGrant keeps a person's sealed grant, in place of the one before.
func (s *Store) PutGrant(ctx context.Context, person string, sealed seal.Sealed) error {
	raw, err := json.Marshal(sealed)
	if err != nil {
		return err
	}
	_, err = s.exec(ctx, `INSERT INTO person_grants (person, sealed, at) VALUES ($1,$2,$3)
		ON CONFLICT (person) DO UPDATE SET sealed = excluded.sealed, at = excluded.at`, strings.ToLower(person), string(raw), time.Now().UTC())
	return err
}

// DropGrant forgets a person's grant, once it no longer stands.
func (s *Store) DropGrant(ctx context.Context, person string) error {
	_, err := s.exec(ctx, `DELETE FROM person_grants WHERE person=$1`, strings.ToLower(person))
	return err
}

// Consent is a pass through the sign-in provider asked of a person: the
// template it was asked for, and where to send them back after; empty
// back answers on Graft's own page.
type Consent struct {
	Person, Template, Back string
}

// AskConsent keeps a consent asked, by the state the provider sends back.
func (s *Store) AskConsent(ctx context.Context, state string, c Consent) error {
	_, err := s.exec(ctx, `INSERT INTO consents (state, person, template, back, at) VALUES ($1,$2,$3,$4,$5)`, state, strings.ToLower(c.Person), c.Template, c.Back, time.Now().UTC())
	return err
}

// TakeConsent reads a consent asked no longer than within ago, and forgets
// it: a state is answered once.
func (s *Store) TakeConsent(ctx context.Context, state string, within time.Duration) (Consent, error) {
	var c Consent
	var at time.Time
	err := s.queryRow(ctx, `DELETE FROM consents WHERE state=$1 RETURNING person, template, back, at`, state).Scan(&c.Person, &c.Template, &c.Back, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return Consent{}, ErrNotFound
	}
	if err != nil {
		return Consent{}, err
	}
	cutoff := time.Now().UTC().Add(-within)
	_, _ = s.exec(ctx, `DELETE FROM consents WHERE at < $1`, cutoff)
	if at.Before(cutoff) {
		return Consent{}, ErrNotFound
	}
	return c, nil
}
