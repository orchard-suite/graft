package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/orchard-suite/graft/internal/seal"
)

// GateKey is the gate's own key kept under name, sealed, or nil where none
// is kept. It is never kept as itself.
func (s *Store) GateKey(ctx context.Context, name string) (*seal.Sealed, error) {
	var raw []byte
	err := s.queryRow(ctx, `SELECT sealed FROM gate_keys WHERE name=$1`, name).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var sealed seal.Sealed
	return &sealed, json.Unmarshal(raw, &sealed)
}

// AddGateKey keeps a sealed key under name unless one is kept already,
// and answers the one kept: two copies that start at once keep one key.
func (s *Store) AddGateKey(ctx context.Context, name string, sealed seal.Sealed) (seal.Sealed, error) {
	raw, err := json.Marshal(sealed)
	if err != nil {
		return seal.Sealed{}, err
	}
	if _, err := s.exec(ctx, `INSERT INTO gate_keys (name, sealed, at) VALUES ($1,$2,$3) ON CONFLICT (name) DO NOTHING`, name, string(raw), time.Now().UTC()); err != nil {
		return seal.Sealed{}, err
	}
	kept, err := s.GateKey(ctx, name)
	if err != nil {
		return seal.Sealed{}, err
	}
	if kept == nil {
		return seal.Sealed{}, errors.New("the gate's key was kept and then not found")
	}
	return *kept, nil
}

// PutGateKey keeps a sealed key under name, in place of the one before.
func (s *Store) PutGateKey(ctx context.Context, name string, sealed seal.Sealed) error {
	raw, err := json.Marshal(sealed)
	if err != nil {
		return err
	}
	_, err = s.exec(ctx, `INSERT INTO gate_keys (name, sealed, at) VALUES ($1,$2,$3)
		ON CONFLICT (name) DO UPDATE SET sealed = excluded.sealed, at = excluded.at`, name, string(raw), time.Now().UTC())
	return err
}
