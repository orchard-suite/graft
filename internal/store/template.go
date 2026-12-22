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

// TemplateSpend is what a template's tests spent since t, in US dollars,
// as the runtime reported.
func (s *Store) TemplateSpend(ctx context.Context, name string, since time.Time) (float64, error) {
	var usd float64
	err := s.queryRow(ctx, `SELECT coalesce(sum((doc->>'costUsd')::float8), 0) FROM agent_runs
		WHERE at >= $1 AND request = $2`, since.UTC(), TemplateRequest(name)).Scan(&usd)
	return usd, err
}

// PutTemplateVersion keeps one version of a template as Graft declared
// it, by its version and the mark of what it reaches: what runs when the
// catalog serves that version while a newer one waits to be vetted
// (ORY-2005 point 5).
func (s *Store) PutTemplateVersion(ctx context.Context, name string, version int, mark string, doc []byte, at time.Time) error {
	_, err := s.exec(ctx, `INSERT INTO template_versions (name, version, mark, doc, declared_at) VALUES ($1,$2,$3,$4,$5) ON CONFLICT (name, version, mark) DO UPDATE SET doc = excluded.doc`,
		name, version, mark, jsonText(doc), at)
	return err
}

// TemplateVersion is the kept copy of one version of a template, at this
// mark, or nil when Graft never declared it.
func (s *Store) TemplateVersion(ctx context.Context, name string, version int, mark string) ([]byte, error) {
	return s.templateVersion(ctx, `SELECT doc FROM template_versions WHERE name=$1 AND version=$2 AND mark=$3`, name, version, mark)
}

// TemplateVersionBefore is the newest kept copy of a template declared
// before the version and mark named, or nil when none was.
func (s *Store) TemplateVersionBefore(ctx context.Context, name string, version int, mark string) ([]byte, error) {
	return s.templateVersion(ctx, `SELECT doc FROM template_versions WHERE name=$1 AND NOT (version=$2 AND mark=$3)
  AND declared_at <= COALESCE((SELECT declared_at FROM template_versions WHERE name=$1 AND version=$2 AND mark=$3), now())
  ORDER BY declared_at DESC LIMIT 1`, name, version, mark)
}

func (s *Store) templateVersion(ctx context.Context, query string, args ...any) ([]byte, error) {
	var raw []byte
	err := s.queryRow(ctx, query, args...).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return raw, err
}
