package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/orchard-suite/graft/internal/attach"
)

// ErrNoFile is a file the store does not hold.
var ErrNoFile = attach.ErrNotFound

// PutFile keeps one file of a request, by its id.
func (s *Store) PutFile(ctx context.Context, request, id string, data []byte) error {
	_, err := s.exec(ctx, `INSERT INTO files (request, id, data) VALUES ($1,$2,$3) ON CONFLICT (request, id) DO UPDATE SET data = excluded.data`, request, id, data)
	return err
}

// File reads one file of a request.
func (s *Store) File(ctx context.Context, request, id string) ([]byte, error) {
	var data []byte
	err := s.queryRow(ctx, `SELECT data FROM files WHERE request=$1 AND id=$2`, request, id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoFile
	}
	return data, err
}

// FileIDs are the ids of the files the store keeps for a request.
func (s *Store) FileIDs(ctx context.Context, request string) ([]string, error) {
	rows, err := s.query(ctx, `SELECT id FROM files WHERE request=$1 ORDER BY id`, request)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// RemoveFile deletes one file of a request; one that is not there is no
// error.
func (s *Store) RemoveFile(ctx context.Context, request, id string) error {
	_, err := s.exec(ctx, `DELETE FROM files WHERE request=$1 AND id=$2`, request, id)
	return err
}

// DropFiles deletes every file of a request.
func (s *Store) DropFiles(ctx context.Context, request string) error {
	_, err := s.exec(ctx, `DELETE FROM files WHERE request=$1`, request)
	return err
}

// Log is a request's log as it stands: what its stages wrote, in order.
func (s *Store) Log(ctx context.Context, request string) (string, error) {
	rows, err := s.query(ctx, `SELECT text FROM request_logs WHERE request=$1 ORDER BY id`, request)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return "", err
		}
		b.WriteString(t)
	}
	return b.String(), rows.Err()
}

// logFlush is how much a log keeps before it writes, and how long.
const (
	logFlushBytes = 8 << 10
	logFlushEvery = 2 * time.Second
	logKeepBytes  = 4 << 20
)

// LogWriter appends to a request's log. It writes what it was given in
// pieces, at most a few seconds behind, and the rest when it is closed, so
// any copy's page reads a log a worker on another copy is writing.
func (s *Store) LogWriter(ctx context.Context, request string) io.WriteCloser {
	return &logWriter{s: s, ctx: context.WithoutCancel(ctx), request: request, flushed: time.Now()}
}

type logWriter struct {
	mu      sync.Mutex
	s       *Store
	ctx     context.Context
	request string
	buf     []byte
	flushed time.Time
}

func (w *logWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	if len(w.buf) >= logFlushBytes || time.Since(w.flushed) >= logFlushEvery {
		// A log is never worth failing a stage over: what could not be
		// written is tried again at the next write, up to a limit.
		if err := w.flush(len(w.buf) >= logFlushBytes); err != nil && len(w.buf) > logKeepBytes {
			w.buf = append(w.buf[:0], w.buf[len(w.buf)-logKeepBytes:]...)
		}
	}
	return len(p), nil
}

func (w *logWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.flush(true)
}

// flush writes what is kept up to its last whole line, or all of it.
func (w *logWriter) flush(all bool) error {
	w.flushed = time.Now()
	n := len(w.buf)
	if !all {
		n = bytes.LastIndexByte(w.buf, '\n') + 1
	}
	if n == 0 {
		return nil
	}
	if _, err := w.s.exec(w.ctx, `INSERT INTO request_logs (request, text) VALUES ($1,$2)`, w.request, strings.ToValidUTF8(string(w.buf[:n]), "")); err != nil {
		return err
	}
	w.buf = append(w.buf[:0], w.buf[n:]...)
	return nil
}
