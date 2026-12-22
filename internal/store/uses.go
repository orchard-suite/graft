package store

import (
	"context"
	"time"
)

// Used keeps that a conversation started on agent at at, unless one
// already started later.
func (s *Store) Used(ctx context.Context, agent string, at time.Time) error {
	_, err := s.exec(ctx, `INSERT INTO spare_uses (agent, last) VALUES ($1,$2) ON CONFLICT (agent) DO UPDATE SET last = GREATEST(spare_uses.last, excluded.last)`, agent, at.UTC())
	return err
}

// LastUses is when a conversation last started on each agent template.
func (s *Store) LastUses(ctx context.Context) (map[string]time.Time, error) {
	rows, err := s.query(ctx, `SELECT agent, last FROM spare_uses`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var agent string
		var last time.Time
		if err := rows.Scan(&agent, &last); err != nil {
			return nil, err
		}
		out[agent] = last
	}
	return out, rows.Err()
}
