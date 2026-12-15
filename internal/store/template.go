package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// TemplateTest is how one version of an agent template's test tasks last
// ran (GRF-5009): whether every task's answer held what it must, and what
// each came to. A try that could not start keeps why in Unstarted, so every
// copy reads it (GRF-6010); such a try is no result, and the next pass
// tries again.
type TemplateTest struct {
	Name      string     `json:"name"`
	Version   int        `json:"version"`
	Passed    bool       `json:"passed"`
	At        time.Time  `json:"at"`
	Tasks     []TaskTest `json:"tasks"`
	Unstarted string     `json:"unstarted,omitempty"`
	// Unlent are the template's tools its tests had none of: a test acts
	// for nobody, so it lends no tool.
	Unlent []string `json:"unlent,omitempty"`
}

// Ran says the tests ran, however they went.
func (t *TemplateTest) Ran() bool { return t != nil && t.Unstarted == "" }

// Why is each reason the tests failed, as the floor and the catalog entry
// say them: each failed task with what it lacked and how its answer began,
// then the tools the tests had none of. A run that passed has none.
func (t *TemplateTest) Why() []string {
	if !t.Ran() || t.Passed {
		return nil
	}
	var why []string
	for i, task := range t.Tasks {
		var line string
		switch {
		case task.Error != "":
			line = fmt.Sprintf("Task %d: %s", i+1, task.Error)
		case !task.Passed:
			line = fmt.Sprintf("Task %d lacked %s", i+1, strings.Join(task.Missing, ", "))
		default:
			continue
		}
		if task.Answer != "" {
			line += fmt.Sprintf("; it answered: %q", task.Answer)
		}
		why = append(why, line)
	}
	if len(why) > 0 && len(t.Unlent) > 0 {
		why = append(why, "A test lends no tool, so it had none of "+strings.Join(t.Unlent, ", ")+": its tasks must ask what the agent would do, never what a tool answers")
	}
	return why
}

// TaskTest is one test task's run: whether its answer held every word it
// must, which it lacked, how its answer began, and why it failed when it
// could not run.
type TaskTest struct {
	Passed  bool     `json:"passed"`
	Missing []string `json:"missing,omitempty"`
	Error   string   `json:"error,omitempty"`
	// Answer is how a failed task's answer began, on one line, so whoever
	// reads the failure sees why.
	Answer string `json:"answer,omitempty"`
}

// TemplateTest is the last run of a template version's tests, or nil.
func (s *Store) TemplateTest(ctx context.Context, name string, version int) (*TemplateTest, error) {
	var raw []byte
	err := s.queryRow(ctx, `SELECT doc FROM template_tests WHERE name=$1 AND version=$2`, name, version).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var t TemplateTest
	return &t, json.Unmarshal(raw, &t)
}

// PutTemplateTest keeps a run of a template version's tests.
func (s *Store) PutTemplateTest(ctx context.Context, t TemplateTest) error {
	raw, err := json.Marshal(t)
	if err != nil {
		return err
	}
	_, err = s.exec(ctx, `INSERT INTO template_tests (name, version, doc) VALUES ($1,$2,$3) ON CONFLICT (name, version) DO UPDATE SET doc = excluded.doc`,
		t.Name, t.Version, jsonText(raw))
	return err
}

// TemplateRequest is the request key a template's test runs keep their
// agent runs under: no request is one.
func TemplateRequest(name string) string { return "template:" + name }

// TemplateSpend is what every run of a template spent since t, in US
// dollars, as the runtime reported: its requests' agent runs and its
// tests'.
func (s *Store) TemplateSpend(ctx context.Context, name string, since time.Time) (float64, error) {
	var usd float64
	err := s.queryRow(ctx, `SELECT coalesce(sum((a.doc->>'costUsd')::float8), 0) FROM agent_runs a
		LEFT JOIN requests r ON r.id = a.request
		WHERE a.at >= $2 AND (r.doc->'template'->>'name' = $1 OR a.request = $3)`, name, since.UTC(), TemplateRequest(name)).Scan(&usd)
	return usd, err
}

// InstallSpend is what every run an install fired spent since t, in US
// dollars, as the runtime reported.
func (s *Store) InstallSpend(ctx context.Context, install string, since time.Time) (float64, error) {
	var usd float64
	err := s.queryRow(ctx, `SELECT coalesce(sum((a.doc->>'costUsd')::float8), 0) FROM agent_runs a
		JOIN requests r ON r.id = a.request
		WHERE a.at >= $2 AND r.doc->'job'->>'install' = $1`, install, since.UTC()).Scan(&usd)
	return usd, err
}

// RunsAhead counts a person's requests under a template that stand before
// id under the template's cap: each at work, and each queued for its turn
// before id was. A run that waits holds no sandbox, so it holds no place
// under the cap; a queued run takes its place in line, oldest first.
func (s *Store) RunsAhead(ctx context.Context, template, person, id string) (int, error) {
	var n int
	err := s.queryRow(ctx, `SELECT count(*) FROM requests WHERE doc->'template'->>'name' = $1 AND lower(person) = lower($2) AND id <> $3
		AND (state = ANY($4) OR (state = $5 AND (created_at, id) < (SELECT created_at, id FROM requests WHERE id = $3)))`,
		template, person, id, WorkStates, StateQueued).Scan(&n)
	return n, err
}

// SetConsent keeps whether a work run waits for its person's consent, and
// changes nothing else of the request.
func (s *Store) SetConsent(ctx context.Context, id string, waits bool) error {
	_, err := s.exec(ctx, `UPDATE requests SET doc = jsonb_set(doc, '{work,consent}', to_jsonb($2::boolean)) WHERE id = $1 AND doc ? 'work'`, id, waits)
	return err
}

// SetActs keeps a work run's acts, and changes nothing else of the
// request, so a worker holding its own copy loses nothing.
func (s *Store) SetActs(ctx context.Context, id string, acts []Act) error {
	raw, err := json.Marshal(acts)
	if err != nil {
		return err
	}
	_, err = s.exec(ctx, `UPDATE requests SET doc = jsonb_set(doc, '{work,acts}', $2::jsonb) WHERE id = $1 AND doc ? 'work'`, id, jsonText(raw))
	return err
}

// KeptSandboxes names the sandbox runs that requests keep: suspended by a
// waiting run (GRF-1002), or running a build that goes on without Graft
// while its request still builds (GRF-1005), so nothing ends one as a
// stray (GRF-1004).
func (s *Store) KeptSandboxes(ctx context.Context) (map[string]bool, error) {
	rows, err := s.query(ctx, `SELECT doc->'work'->'suspended'->'held'->>'run' FROM requests WHERE doc->'work'->'suspended'->'held' ? 'run'
UNION SELECT doc->'letGo'->'box'->>'run' FROM requests WHERE doc->'letGo'->'box' ? 'run' AND state = $1`, StateBuilding)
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

// KeepRead moves how far Graft has read the run that goes on under key,
// on its own, while the worker that holds the request saves the rest. It
// only moves forward, so a save of the request read earlier sets it back
// at most to a byte Graft read: the next Graft may read a little twice,
// never skip any.
func (s *Store) KeepRead(ctx context.Context, request, key string, read int64) error {
	_, err := s.exec(ctx, `UPDATE requests SET doc = jsonb_set(doc, '{letGo,read}', to_jsonb(GREATEST((doc->'letGo'->>'read')::bigint, $3::bigint)))
WHERE id = $1 AND doc->'letGo'->>'key' = $2`, request, key, read)
	return err
}
