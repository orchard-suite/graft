package store

import (
	"context"
	"database/sql"
	"time"
)

// Graft starts its own sandboxes and keeps the record of each here first
// (GRF-1007): a row from when a sandbox was asked for until the catalog
// has its run, so a catalog that does not answer delays the record and
// never a start.

// What the catalog has heard of a sandbox's record.
const (
	ToldNothing = ""
	ToldRunning = "running"
	ToldEnded   = "ended"
)

// SandboxRecord is one sandbox Graft opened, or tried to.
type SandboxRecord struct {
	ID int64
	// Sandbox is its id at the sandbox service; empty for one that never
	// started.
	Sandbox string
	// Action is the catalog action its run is of, on Entity, for Person.
	Action, Entity, Person string
	Request, Stage         string
	// Asked is when Graft asked for it, Ready when it was ready, and Ended
	// when it ended; Ready and Ended are zero until then.
	Asked, Ready, Ended time.Time
	// Failed says it ended badly, and Summary how it ended.
	Failed  bool
	Summary string
	// PeakMemoryBytes and PeakCPUMillicores are the most its pod used.
	PeakMemoryBytes, PeakCPUMillicores int64
	// Run is the catalog's run of it, once asked, and Told what the
	// catalog has heard.
	Run, Told string
}

const sandboxRecordColumns = `id, sandbox, action, entity, person, request, stage, asked, ready, ended, failed, summary, peak_memory_bytes, peak_cpu_millicores, run, told`

func scanSandboxRecords(rows *sql.Rows) ([]SandboxRecord, error) {
	defer rows.Close()
	var out []SandboxRecord
	for rows.Next() {
		var r SandboxRecord
		var ready, ended sql.NullTime
		if err := rows.Scan(&r.ID, &r.Sandbox, &r.Action, &r.Entity, &r.Person, &r.Request, &r.Stage, &r.Asked, &ready, &ended, &r.Failed, &r.Summary, &r.PeakMemoryBytes, &r.PeakCPUMillicores, &r.Run, &r.Told); err != nil {
			return nil, err
		}
		r.Ready, r.Ended = ready.Time, ended.Time
		out = append(out, r)
	}
	return out, rows.Err()
}

func nullTime(t time.Time) sql.NullTime { return sql.NullTime{Time: t.UTC(), Valid: !t.IsZero()} }

// AddSandboxRecord keeps a sandbox's record. A sandbox service may give a
// new sandbox the id of one before it: the older record ends as replaced.
func (s *Store) AddSandboxRecord(ctx context.Context, r SandboxRecord) error {
	if r.Sandbox != "" {
		if _, err := s.EndSandboxRecord(ctx, r.Sandbox, r.Asked, false, "another sandbox took its place"); err != nil {
			return err
		}
	}
	_, err := s.exec(ctx, `INSERT INTO sandbox_records (sandbox, action, entity, person, request, stage, asked, ready, ended, failed, summary)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		r.Sandbox, r.Action, r.Entity, r.Person, r.Request, r.Stage, r.Asked.UTC(), nullTime(r.Ready), nullTime(r.Ended), r.Failed, r.Summary)
	return err
}

// EndSandboxRecord ends the open record of a sandbox, and says whether one
// was open.
func (s *Store) EndSandboxRecord(ctx context.Context, sandbox string, at time.Time, failed bool, summary string) (bool, error) {
	res, err := s.exec(ctx, `UPDATE sandbox_records SET ended = $2, failed = $3, summary = $4 WHERE sandbox = $1 AND ended IS NULL`, sandbox, at.UTC(), failed, summary)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// RaiseSandboxPeaks raises the open record of a sandbox to what its pod
// uses now, where that is more than it holds.
func (s *Store) RaiseSandboxPeaks(ctx context.Context, sandbox string, memoryBytes, cpuMillicores int64) error {
	_, err := s.exec(ctx, `UPDATE sandbox_records SET peak_memory_bytes = GREATEST(peak_memory_bytes, $2), peak_cpu_millicores = GREATEST(peak_cpu_millicores, $3)
WHERE sandbox = $1 AND ended IS NULL AND (peak_memory_bytes < $2 OR peak_cpu_millicores < $3)`, sandbox, memoryBytes, cpuMillicores)
	return err
}

// UnsentSandboxRecords are the records the catalog has not heard the end
// of, oldest first, at most limit.
func (s *Store) UnsentSandboxRecords(ctx context.Context, limit int) ([]SandboxRecord, error) {
	rows, err := s.query(ctx, `SELECT `+sandboxRecordColumns+` FROM sandbox_records WHERE told <> 'ended' ORDER BY id LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	return scanSandboxRecords(rows)
}

// CountUnsentSandboxRecords is how many ended records still wait to be
// sent.
func (s *Store) CountUnsentSandboxRecords(ctx context.Context) (int64, error) {
	var n int64
	err := s.queryRow(ctx, `SELECT count(*) FROM sandbox_records WHERE told <> 'ended' AND ended IS NOT NULL`).Scan(&n)
	return n, err
}

// OpenSandboxRecords are the records of sandboxes that have not ended.
func (s *Store) OpenSandboxRecords(ctx context.Context) ([]SandboxRecord, error) {
	rows, err := s.query(ctx, `SELECT `+sandboxRecordColumns+` FROM sandbox_records WHERE ended IS NULL ORDER BY id`)
	if err != nil {
		return nil, err
	}
	return scanSandboxRecords(rows)
}

// SandboxRecordsOf are a request's records, oldest first.
func (s *Store) SandboxRecordsOf(ctx context.Context, request string) ([]SandboxRecord, error) {
	rows, err := s.query(ctx, `SELECT `+sandboxRecordColumns+` FROM sandbox_records WHERE request = $1 ORDER BY id`, request)
	if err != nil {
		return nil, err
	}
	return scanSandboxRecords(rows)
}

// SetSandboxRecordSent keeps what the catalog has heard of a record: its
// run there, and how far it was told.
func (s *Store) SetSandboxRecordSent(ctx context.Context, id int64, run, told string) error {
	_, err := s.exec(ctx, `UPDATE sandbox_records SET run = $2, told = $3 WHERE id = $1`, id, run, told)
	return err
}

// DropSandboxRecords drops the records of sandboxes that ended before
// before, sent or not, and answers how many.
func (s *Store) DropSandboxRecords(ctx context.Context, before time.Time) (int64, error) {
	res, err := s.exec(ctx, `DELETE FROM sandbox_records WHERE ended < $1`, before.UTC())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
