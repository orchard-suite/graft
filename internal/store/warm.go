package store

import (
	"context"
	"time"
)

// WarmBuild is one warm build of a repository's main (GRF-1006): the
// commit it built, the toolchain it built with, and where its archive sits
// on the warm volume.
type WarmBuild struct {
	Repo      string
	Commit    string
	Toolchain string
	Archive   string
	Bytes     int64
	Seconds   float64
	MadeAt    time.Time
}

// KeepWarm records a warm build whose archive is in place.
func (s *Store) KeepWarm(ctx context.Context, w WarmBuild) error {
	_, err := s.exec(ctx, `INSERT INTO warm_builds (repo, sha, toolchain, archive, bytes, seconds, made_at)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT (repo, sha, toolchain) DO UPDATE SET archive=EXCLUDED.archive, bytes=EXCLUDED.bytes, seconds=EXCLUDED.seconds, made_at=EXCLUDED.made_at`,
		w.Repo, w.Commit, w.Toolchain, w.Archive, w.Bytes, w.Seconds, w.MadeAt)
	return err
}

// WarmBuilds are the repository's warm builds, newest first; with a
// toolchain, only those built with it.
func (s *Store) WarmBuilds(ctx context.Context, repo, toolchain string) ([]WarmBuild, error) {
	rows, err := s.query(ctx, `SELECT repo, sha, toolchain, archive, bytes, seconds, made_at FROM warm_builds
WHERE repo=$1 AND ($2 = '' OR toolchain=$2) ORDER BY made_at DESC`, repo, toolchain)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WarmBuild
	for rows.Next() {
		var w WarmBuild
		if err := rows.Scan(&w.Repo, &w.Commit, &w.Toolchain, &w.Archive, &w.Bytes, &w.Seconds, &w.MadeAt); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// DropWarm forgets a warm build whose archive is gone.
func (s *Store) DropWarm(ctx context.Context, w WarmBuild) error {
	_, err := s.exec(ctx, `DELETE FROM warm_builds WHERE repo=$1 AND sha=$2 AND toolchain=$3`, w.Repo, w.Commit, w.Toolchain)
	return err
}
