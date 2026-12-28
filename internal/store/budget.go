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
	// Turn is the turn the budget was sent with, empty for none, and Told
	// says it was told it nears it.
	Turn string
	Told bool
}

// Hold is what a run is held to: its budget, its tokens on models with no
// price, and for a turn sent with limits of its own, the turn and the
// bigger budget it may move to, 0 for none.
type Hold struct {
	USD    float64
	Tokens int64
	Turn   string
	More   float64
}

// HoldBudget starts holding a request's run to h, from what the gate has
// counted of the request so far. A run before it is held no more.
func (s *Store) HoldBudget(ctx context.Context, request string, h Hold) error {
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
	_, err = s.exec(ctx, `INSERT INTO run_budgets (request, usd, tokens, baseline, spent, turn, more_usd, told) VALUES ($1, $2, $3, $4, '', $5, $6, FALSE)
ON CONFLICT (request) DO UPDATE SET usd = EXCLUDED.usd, tokens = EXCLUDED.tokens, baseline = EXCLUDED.baseline, spent = '', turn = EXCLUDED.turn, more_usd = EXCLUDED.more_usd, told = FALSE`,
		request, h.USD, h.Tokens, string(raw), h.Turn, h.More)
	return err
}

// GrowBudget moves the hold on the request's turn to the bigger budget it
// was sent with, once, counted from where the turn began. A turn that has
// none, or is not the one held, stays as it is.
func (s *Store) GrowBudget(ctx context.Context, request, turn string) error {
	_, err := s.exec(ctx, `UPDATE run_budgets SET usd = more_usd, more_usd = 0, told = FALSE WHERE request = $1 AND turn = $2 AND more_usd > usd`, request, turn)
	return err
}

// ToldBudget says the request's turn was told it nears its budget.
func (s *Store) ToldBudget(ctx context.Context, request, turn string) error {
	_, err := s.exec(ctx, `UPDATE run_budgets SET told = TRUE WHERE request = $1 AND turn = $2`, request, turn)
	return err
}

// Budget is what a request's run is held to, or nil while none is.
func (s *Store) Budget(ctx context.Context, request string) (*RunBudget, error) {
	var b RunBudget
	var raw string
	err := s.queryRow(ctx, `SELECT usd, tokens, baseline, spent, turn, told FROM run_budgets WHERE request = $1`, request).Scan(&b.USD, &b.Tokens, &raw, &b.Spent, &b.Turn, &b.Told)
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
