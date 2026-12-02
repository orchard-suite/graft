package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// RunBudget is what the gate holds the agent run now working a request to
// (GRF-4001): its budget in US dollars, the most tokens it may spend on
// models with no price, and what the gate had counted of the request when
// the run began, by model. Spent says why the gate refused a call, once it
// did.
type RunBudget struct {
	USD      float64
	Tokens   int64
	Baseline map[string]Tokens
	Spent    string
}

// HoldBudget starts holding a request's run to b, from what the gate has
// counted of the request so far. A run before it is held no more.
func (s *Store) HoldBudget(ctx context.Context, request string, usd float64, tokens int64) error {
	usage, err := s.GateUsage(ctx, request)
	if err != nil {
		return err
	}
	base := map[string]Tokens{}
	for _, u := range usage {
		base[u.Model] = u.Tokens
	}
	raw, err := json.Marshal(base)
	if err != nil {
		return err
	}
	_, err = s.exec(ctx, `INSERT INTO run_budgets (request, usd, tokens, baseline, spent) VALUES ($1, $2, $3, $4, '')
ON CONFLICT (request) DO UPDATE SET usd = EXCLUDED.usd, tokens = EXCLUDED.tokens, baseline = EXCLUDED.baseline, spent = ''`, request, usd, tokens, string(raw))
	return err
}

// Budget is what a request's run is held to, or nil while none is.
func (s *Store) Budget(ctx context.Context, request string) (*RunBudget, error) {
	var b RunBudget
	var raw string
	err := s.queryRow(ctx, `SELECT usd, tokens, baseline, spent FROM run_budgets WHERE request = $1`, request).Scan(&b.USD, &b.Tokens, &raw, &b.Spent)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &b, json.Unmarshal([]byte(raw), &b.Baseline)
}

// SpendBudget says the gate refused the request's run a call, and why.
func (s *Store) SpendBudget(ctx context.Context, request, why string) error {
	_, err := s.exec(ctx, `UPDATE run_budgets SET spent = $2 WHERE request = $1`, request, why)
	return err
}

// ReleaseBudget stops holding a request's run, and answers why the gate
// refused it a call, or empty when it never did.
func (s *Store) ReleaseBudget(ctx context.Context, request string) (string, error) {
	var spent string
	err := s.queryRow(ctx, `DELETE FROM run_budgets WHERE request = $1 RETURNING spent`, request).Scan(&spent)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return spent, err
}
