package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// KeepCommits keeps the agent's commits a request has not landed yet, as
// the git bundle the runner fetched them from, in place of any kept before.
func (s *Store) KeepCommits(ctx context.Context, request string, bundle []byte) error {
	_, err := s.exec(ctx, `INSERT INTO request_commits (request, bundle, kept_at) VALUES ($1,$2,$3)
ON CONFLICT (request) DO UPDATE SET bundle = excluded.bundle, kept_at = excluded.kept_at`, request, bundle, time.Now().UTC())
	return err
}

// Commits is the bundle of the request's commits not landed yet, or nil.
func (s *Store) Commits(ctx context.Context, request string) ([]byte, error) {
	var b []byte
	err := s.queryRow(ctx, `SELECT bundle FROM request_commits WHERE request=$1`, request).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return b, err
}

// DropCommits forgets the request's commits: they landed, or the work
// starts again from main.
func (s *Store) DropCommits(ctx context.Context, request string) error {
	_, err := s.exec(ctx, `DELETE FROM request_commits WHERE request=$1`, request)
	return err
}

// ExpireCommits forgets the commits of requests made before t.
func (s *Store) ExpireCommits(ctx context.Context, t time.Time) (int64, error) {
	res, err := s.exec(ctx, `DELETE FROM request_commits WHERE request IN (SELECT id FROM requests WHERE created_at < $1)`, t.UTC())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
