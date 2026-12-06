package store

import (
	"context"
	"encoding/json"
	"time"
)

// What Graft's admins read of the whole program on its page (GRF-2011):
// the requests of a window, what each spent, which overran a budget, the
// spend of each hour by line, the live sessions opened, and the template
// tests an admin asked to run again.

// LineOf is the line a request runs on: its template's, else its
// repository's change line. A template's own test runs keep their agent
// runs under TemplateRequest, which is the template's line too.
func LineOf(r *Request) string {
	if r.Template != nil && r.Template.Name != "" {
		return TemplateRequest(r.Template.Name)
	}
	return RepoLine(r.Repo)
}

// RepoLine is a repository's change line.
func RepoLine(repo string) string { return "repo:" + repo }

// Window is every request made at or after since, and every older one that
// has not ended, newest first.
func (s *Store) Window(ctx context.Context, since time.Time) ([]*Request, error) {
	rows, err := s.query(ctx, `SELECT `+cols+` FROM requests WHERE created_at >= $1 OR NOT (state = ANY($2)) ORDER BY created_at DESC`, since.UTC(), EndStates)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Request
	for rows.Next() {
		r, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// RequestSpend is what one request's agent runs spent, as the runtime
// reported: the dollars, how many prompts, and how many reported nothing.
type RequestSpend struct {
	USD     float64
	Prompts int
	Unknown int
}

// RequestSpends is the spend of each of the requests named; one with no
// agent run is not in it.
func (s *Store) RequestSpends(ctx context.Context, ids []string) (map[string]RequestSpend, error) {
	rows, err := s.query(ctx, `SELECT request, coalesce(sum((doc->>'costUsd')::float8), 0), count(*), count(*) FILTER (WHERE doc->>'cost' = $2)
		FROM agent_runs WHERE request = ANY($1) GROUP BY request`, ids, CostUnknown)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]RequestSpend{}
	for rows.Next() {
		var id string
		var sp RequestSpend
		if err := rows.Scan(&id, &sp.USD, &sp.Prompts, &sp.Unknown); err != nil {
			return nil, err
		}
		out[id] = sp
	}
	return out, rows.Err()
}

// Overruns names the requests named one of whose agent runs spent more
// than its run's budget for one prompt: the gate refuses the call after
// the budget is spent, so a single call can still pass it (GRF-4001).
func (s *Store) Overruns(ctx context.Context, ids []string) (map[string]bool, error) {
	rows, err := s.query(ctx, `SELECT DISTINCT a.request FROM agent_runs a
		JOIN runs u ON u.request = a.request AND u.n = (a.doc->>'run')::int
		WHERE a.request = ANY($1) AND (u.doc->>'budget')::float8 > 0
		AND (a.doc->>'costUsd')::float8 > (u.doc->>'budget')::float8`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// HourSpend is what one line's agents spent on one model in one hour.
type HourSpend struct {
	Hour    time.Time `json:"hour"`
	Line    string    `json:"line"`
	Model   string    `json:"model"`
	USD     float64   `json:"usd"`
	Prompts int       `json:"prompts"`
}

// SpendHours is what every line's agents spent each hour since, by model,
// oldest first: its requests' agent runs and its template's tests.
func (s *Store) SpendHours(ctx context.Context, since time.Time) ([]HourSpend, error) {
	rows, err := s.query(ctx, `SELECT date_trunc('hour', a.at) AS h,
		CASE WHEN a.request LIKE 'template:%' THEN a.request
			WHEN r.doc->'template'->>'name' IS NOT NULL THEN 'template:' || (r.doc->'template'->>'name')
			ELSE 'repo:' || coalesce(r.repo, '') END AS line,
		coalesce(a.doc->>'model', '') AS model,
		coalesce(sum((a.doc->>'costUsd')::float8), 0), count(*)
		FROM agent_runs a LEFT JOIN requests r ON r.id = a.request
		WHERE a.at >= $1 GROUP BY 1, 2, 3 ORDER BY 1, 2, 3`, since.UTC())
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
