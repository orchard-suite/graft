package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// The SQLite file a Graft before ORC-3002 kept, beside its files and its
// logs in the same data directory.
const (
	sqliteName   = "graft.db"
	sqliteSource = "sqlite"
	// sqliteVersion is the last schema a SQLite Graft wrote. The mover
	// reads only that one; an older file is brought up to it by running
	// the last SQLite release once.
	sqliteVersion = 9
)

// Moved counts what one move copied, by table.
type Moved map[string]int

// Move copies the SQLite file an older Graft kept in dataDir, with the
// files and logs beside it, into this database, once (ORC-3002). It runs
// in one transaction, reads every row back and compares it with the
// file's before it commits, and never writes the file, its files, or its
// logs: going back is the release before. A database that already holds
// requests the file never moved into is refused, so no request is lost
// between the two. It answers nil when there is nothing to move.
func (s *Store) Move(ctx context.Context, dataDir string, log *slog.Logger) (Moved, error) {
	path := filepath.Join(dataDir, sqliteName)
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, migrateLock); err != nil {
		return nil, err
	}
	defer conn.ExecContext(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock($1)`, migrateLock)
	var done bool
	if err := conn.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM moves WHERE source = $1)`, sqliteSource).Scan(&done); err != nil {
		return nil, err
	}
	if done {
		return nil, nil
	}
	var held bool
	if err := conn.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM requests) OR EXISTS (SELECT 1 FROM marks)`).Scan(&held); err != nil {
		return nil, err
	}
	if held {
		return nil, fmt.Errorf("%s was never moved into this database, and the database already holds requests: run the last release on SQLite, or move the file into an empty database", path)
	}
	before, err := fileSum(path)
	if err != nil {
		return nil, err
	}
	src, err := openCopy(path)
	if err != nil {
		return nil, err
	}
	defer src.close()

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	moved := Moved{}
	for _, t := range moveTables {
		n, err := copyTable(ctx, src.db, tx, t)
		if err != nil {
			return nil, fmt.Errorf("move %s: %w", t.name, err)
		}
		moved[t.name] = n
	}
	if moved["files"], err = copyFiles(ctx, tx, filepath.Join(dataDir, "attachments")); err != nil {
		return nil, fmt.Errorf("move files: %w", err)
	}
	if moved["request_logs"], err = copyLogs(ctx, tx, filepath.Join(dataDir, "logs")); err != nil {
		return nil, fmt.Errorf("move logs: %w", err)
	}
	for _, t := range moveTables {
		if err := checkTable(ctx, src.db, tx, t); err != nil {
			return nil, fmt.Errorf("check %s: %w", t.name, err)
		}
	}
	if err := checkFiles(ctx, tx, filepath.Join(dataDir, "attachments")); err != nil {
		return nil, fmt.Errorf("check files: %w", err)
	}
	if err := checkLogs(ctx, tx, filepath.Join(dataDir, "logs")); err != nil {
		return nil, fmt.Errorf("check logs: %w", err)
	}
	for _, seq := range []string{"request_events", "agent_runs"} {
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(`SELECT setval(pg_get_serial_sequence('%s', 'id'), coalesce((SELECT max(id) FROM %s), 0) + 1, false)`, seq, seq)); err != nil {
			return nil, err
		}
	}
	counts, _ := json.Marshal(moved)
	if _, err := tx.ExecContext(ctx, `INSERT INTO moves (source, at, counts) VALUES ($1, $2, $3)`, sqliteSource, time.Now().UTC(), string(counts)); err != nil {
		return nil, err
	}
	after, err := fileSum(path)
	if err != nil {
		return nil, err
	}
	if after != before {
		return nil, fmt.Errorf("%s changed while it was moved", path)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	log.Info("moved the SQLite file into the database; the file is left as it was", "file", path, "counts", moved)
	return moved, nil
}

func fileSum(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// sqliteCopy is the SQLite file opened from a copy of its own, so that
// reading it, and SQLite replaying its write-ahead log, never touches the
// file Graft kept.
type sqliteCopy struct {
	db  *sql.DB
	dir string
}

func (c *sqliteCopy) close() {
	c.db.Close()
	os.RemoveAll(c.dir)
}

func openCopy(path string) (*sqliteCopy, error) {
	dir, err := os.MkdirTemp("", "graft-move-")
	if err != nil {
		return nil, err
	}
	for _, suffix := range []string{"", "-wal"} {
		if err := copyFile(path+suffix, filepath.Join(dir, sqliteName+suffix)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			os.RemoveAll(dir)
			return nil, err
		}
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, sqliteName))
	if err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	db.SetMaxOpenConns(1)
	c := &sqliteCopy{db: db, dir: dir}
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		c.close()
		return nil, err
	}
	if version != sqliteVersion {
		c.close()
		return nil, fmt.Errorf("%s is at schema %d, and the mover reads %d: run the last release on SQLite once first", path, version, sqliteVersion)
	}
	return c, nil
}

func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(to)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// A column's kind says how its SQLite value becomes Postgres's.
type colKind int

const (
	colText colKind = iota
	colInt
	colBool
	colTime
	colDoc
)

type moveColumn struct {
	name string
	kind colKind
}

type moveTable struct {
	name string
	key  string
	cols []moveColumn
}

var moveTables = []moveTable{
	{"requests", "id", []moveColumn{{"id", colText}, {"created_at", colTime}, {"updated_at", colTime}, {"state", colText}, {"person", colText}, {"repo", colText}, {"app", colText}, {"doc", colDoc}}},
	{"evidence", "request, n", []moveColumn{{"request", colText}, {"n", colInt}, {"kind", colText}, {"title", colText}, {"body", colText}, {"at", colTime}}},
	{"request_events", "id", []moveColumn{{"id", colInt}, {"request", colText}, {"at", colTime}, {"stage", colText}, {"message", colText}}},
	{"switches", "repo", []moveColumn{{"repo", colText}, {"stopped", colBool}, {"reason", colText}, {"by", colText}, {"at", colTime}}},
	{"releases", "repo, request, commit_sha, at", []moveColumn{{"repo", colText}, {"request", colText}, {"commit_sha", colText}, {"at", colTime}}},
	{"tools", "repo, action", []moveColumn{{"repo", colText}, {"action", colText}}},
	{"runs", "request, n", []moveColumn{{"request", colText}, {"n", colInt}, {"doc", colDoc}}},
	{"agent_runs", "id", []moveColumn{{"id", colInt}, {"request", colText}, {"at", colTime}, {"doc", colDoc}}},
	{"marks", "name", []moveColumn{{"name", colText}, {"position", colInt}}},
}

func (t moveTable) names() string {
	var n []string
	for _, c := range t.cols {
		n = append(n, c.name)
	}
	return strings.Join(n, ", ")
}

// value is a SQLite value as Postgres keeps it.
func (c moveColumn) value(v any) (any, error) {
	switch c.kind {
	case colInt:
		return v, nil
	case colBool:
		n, _ := v.(int64)
		return n != 0, nil
	case colTime:
		s := fmt.Sprint(v)
		t, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			return nil, fmt.Errorf("%s: %q is not a time", c.name, s)
		}
		return t.UTC(), nil
	case colDoc:
		raw := asString(v)
		if !json.Valid([]byte(raw)) {
			return nil, fmt.Errorf("%s does not hold JSON", c.name)
		}
		return jsonText([]byte(raw)), nil
	}
	return text(asString(v)), nil
}

func asString(v any) string {
	switch x := v.(type) {
	case []byte:
		return string(x)
	case string:
		return x
	}
	return fmt.Sprint(v)
}

func sqliteRows(ctx context.Context, src *sql.DB, t moveTable) ([][]any, error) {
	rows, err := src.QueryContext(ctx, `SELECT `+t.names()+` FROM `+t.name+` ORDER BY `+t.key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out [][]any
	for rows.Next() {
		vals := make([]any, len(t.cols))
		ptrs := make([]any, len(t.cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		for i, c := range t.cols {
			v, err := c.value(vals[i])
			if err != nil {
				return nil, err
			}
			vals[i] = v
		}
		out = append(out, vals)
	}
	return out, rows.Err()
}

func copyTable(ctx context.Context, src *sql.DB, tx *sql.Tx, t moveTable) (int, error) {
	rows, err := sqliteRows(ctx, src, t)
	if err != nil {
		return 0, err
	}
	marks := make([]string, len(t.cols))
	for i := range marks {
		marks[i] = fmt.Sprintf("$%d", i+1)
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO `+t.name+` (`+t.names()+`) VALUES (`+strings.Join(marks, ", ")+`)`)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()
	for _, r := range rows {
		if _, err := stmt.ExecContext(ctx, r...); err != nil {
			return 0, err
		}
	}
	return len(rows), nil
}

// checkTable reads every row back from Postgres and compares it with the
// file's: the same rows, in the same order, each value the same.
func checkTable(ctx context.Context, src *sql.DB, tx *sql.Tx, t moveTable) error {
	want, err := sqliteRows(ctx, src, t)
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+t.names()+` FROM `+t.name+` ORDER BY `+t.key)
	if err != nil {
		return err
	}
	defer rows.Close()
	i := 0
	for rows.Next() {
		got := make([]any, len(t.cols))
		ptrs := make([]any, len(t.cols))
		for j := range got {
			ptrs[j] = &got[j]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return err
		}
		if i >= len(want) {
			return fmt.Errorf("the database holds more rows than the file")
		}
		for j, c := range t.cols {
			if !sameValue(c.kind, want[i][j], got[j]) {
				return fmt.Errorf("row %d, %s: not the same as the file's", i+1, c.name)
			}
		}
		i++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if i != len(want) {
		return fmt.Errorf("%d of the file's %d rows arrived", i, len(want))
	}
	return nil
}

func sameValue(kind colKind, want, got any) bool {
	switch kind {
	case colTime:
		w, _ := want.(time.Time)
		g, _ := got.(time.Time)
		// Postgres keeps microseconds.
		return w.Truncate(time.Microsecond).Equal(g.Truncate(time.Microsecond)) || w.Round(time.Microsecond).Equal(g)
	case colDoc:
		var w, g any
		if json.Unmarshal([]byte(asString(want)), &w) != nil || json.Unmarshal([]byte(asString(got)), &g) != nil {
			return false
		}
		return reflect.DeepEqual(w, g)
	case colInt:
		return fmt.Sprint(want) == fmt.Sprint(got)
	case colBool:
		return want == got
	}
	return asString(want) == asString(got)
}

// eachFile walks the files an older Graft kept on disk, one folder a
// request, one file an id.
func eachFile(root string, fn func(request, id, path string) error) (int, error) {
	n := 0
	dirs, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		files, err := os.ReadDir(filepath.Join(root, d.Name()))
		if err != nil {
			return n, err
		}
		for _, f := range files {
			if f.IsDir() {
				continue
			}
			if err := fn(d.Name(), f.Name(), filepath.Join(root, d.Name(), f.Name())); err != nil {
				return n, err
			}
			n++
		}
	}
	return n, nil
}

func copyFiles(ctx context.Context, tx *sql.Tx, root string) (int, error) {
	return eachFile(root, func(request, id, path string) error {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO files (request, id, data) VALUES ($1, $2, $3)`, request, id, data)
		return err
	})
}

func checkFiles(ctx context.Context, tx *sql.Tx, root string) error {
	want, err := eachFile(root, func(request, id, path string) error {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var got []byte
		if err := tx.QueryRowContext(ctx, `SELECT data FROM files WHERE request = $1 AND id = $2`, request, id).Scan(&got); err != nil {
			return fmt.Errorf("%s/%s: %w", request, id, err)
		}
		if sha256.Sum256(data) != sha256.Sum256(got) {
			return fmt.Errorf("%s/%s: not the same as the file on disk", request, id)
		}
		return nil
	})
	if err != nil {
		return err
	}
	var got int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM files`).Scan(&got); err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("%d of %d files arrived", got, want)
	}
	return nil
}

func eachLog(root string, fn func(request, path string) error) (int, error) {
	logs, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	n := 0
	for _, l := range logs {
		request, ok := strings.CutSuffix(l.Name(), ".log")
		if l.IsDir() || !ok {
			continue
		}
		if err := fn(request, filepath.Join(root, l.Name())); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

func logText(path string) (string, error) {
	raw, err := os.ReadFile(path)
	return text(strings.ToValidUTF8(string(raw), "")), err
}

func copyLogs(ctx context.Context, tx *sql.Tx, root string) (int, error) {
	return eachLog(root, func(request, path string) error {
		t, err := logText(path)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO request_logs (request, text) VALUES ($1, $2)`, request, t)
		return err
	})
}

func checkLogs(ctx context.Context, tx *sql.Tx, root string) error {
	want, err := eachLog(root, func(request, path string) error {
		t, err := logText(path)
		if err != nil {
			return err
		}
		var got string
		if err := tx.QueryRowContext(ctx, `SELECT coalesce(string_agg(text, '' ORDER BY id), '') FROM request_logs WHERE request = $1`, request).Scan(&got); err != nil {
			return err
		}
		if got != t {
			return fmt.Errorf("%s: not the same as the log on disk", request)
		}
		return nil
	})
	if err != nil {
		return err
	}
	var got int
	if err := tx.QueryRowContext(ctx, `SELECT count(DISTINCT request) FROM request_logs`).Scan(&got); err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("%d of %d logs arrived", got, want)
	}
	return nil
}
