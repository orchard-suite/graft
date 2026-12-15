package store

import (
	"context"
	"encoding/json"
	"time"
)

// What Graft's admins read of the whole program on its page (GRF-2011):
// the spend of each hour by template, the live sessions opened, and the
// template tests an admin asked to run again.

// HourSpend is what one line's agents spent on one model in one hour.
type HourSpend struct {
	Hour    time.Time `json:"hour"`
	Line    string    `json:"line"`
	Model   string    `json:"model"`
	USD     float64   `json:"usd"`
	Prompts int       `json:"prompts"`
}

// SpendHours is what every line's agents spent each hour since, by model,
// oldest first: its template's tests.
func (s *Store) SpendHours(ctx context.Context, since time.Time) ([]HourSpend, error) {
	rows, err := s.query(ctx, `SELECT date_trunc('hour', at) AS h, request AS line,
		coalesce(doc->>'model', '') AS model,
		coalesce(sum((doc->>'costUsd')::float8), 0), count(*)
		FROM agent_runs WHERE at >= $1 GROUP BY 1, 2, 3 ORDER BY 1, 2, 3`, since.UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HourSpend
	for rows.Next() {
		var h HourSpend
		if err := rows.Scan(&h.Hour, &h.Line, &h.Model, &h.USD, &h.Prompts); err != nil {
			return nil, err
		}
		h.Hour = h.Hour.UTC()
		out = append(out, h)
	}
	return out, rows.Err()
}

// LiveCount is the live sessions the hub opened since a time, and how many
// held each template.
type LiveCount struct {
	Opened     int
	ByTemplate map[string]int
}

// LiveOpened counts the live sessions opened at or after since.
func (s *Store) LiveOpened(ctx context.Context, since time.Time) (LiveCount, error) {
	out := LiveCount{ByTemplate: map[string]int{}}
	rows, err := s.query(ctx, `SELECT doc FROM live_sessions WHERE opened >= $1`, since.UTC())
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return out, err
		}
		var ls LiveSession
		if err := json.Unmarshal(raw, &ls); err != nil {
			return out, err
		}
		out.Opened++
		for _, g := range ls.Grants {
			out.ByTemplate[g.Template]++
		}
	}
	return out, rows.Err()
}

// TestAsk is an admin's ask to run a template version's tests again. Error
// says why the tests could not run, for an ask the lead took and could not
// finish: it is not taken again until someone asks again.
type TestAsk struct {
	Name    string    `json:"name"`
	Version int       `json:"version"`
	By      string    `json:"-"`
	At      time.Time `json:"at"`
	Error   string    `json:"error,omitempty"`
}

// AskTemplateTest keeps an ask to run a template version's tests again. An
// ask that waits stands; one that could not run is asked afresh.
func (s *Store) AskTemplateTest(ctx context.Context, a TestAsk) error {
	_, err := s.exec(ctx, `INSERT INTO template_test_asks (name, version, by, at) VALUES ($1,$2,$3,$4)
		ON CONFLICT (name, version) DO UPDATE SET by = excluded.by, at = excluded.at, error = '' WHERE template_test_asks.error <> ''`,
		a.Name, a.Version, a.By, a.At.UTC())
	return err
}

// FailTemplateTestAsk keeps why an ask's tests could not run.
func (s *Store) FailTemplateTestAsk(ctx context.Context, name string, version int, why string) error {
	_, err := s.exec(ctx, `UPDATE template_test_asks SET error = $3 WHERE name=$1 AND version=$2`, name, version, why)
	return err
}

// TemplateTestAsks are every ask, oldest first: those that wait, and
// those that could not run.
func (s *Store) TemplateTestAsks(ctx context.Context) ([]TestAsk, error) {
	rows, err := s.query(ctx, `SELECT name, version, by, at, error FROM template_test_asks ORDER BY at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TestAsk
	for rows.Next() {
		var a TestAsk
		if err := rows.Scan(&a.Name, &a.Version, &a.By, &a.At, &a.Error); err != nil {
			return nil, err
		}
		a.At = a.At.UTC()
		out = append(out, a)
	}
	return out, rows.Err()
}

// DropTemplateTestAsk ends an ask, once its tests ran or its version is
// gone.
func (s *Store) DropTemplateTestAsk(ctx context.Context, name string, version int) error {
	_, err := s.exec(ctx, `DELETE FROM template_test_asks WHERE name=$1 AND version=$2`, name, version)
	return err
}
