// Package store keeps Graft's data in Postgres (ORC-3002): each request,
// its numbered evidence, its events, its runs, its files and its log, and
// the few things Graft remembers per repository. Every copy of Graft opens
// the same database, so any copy answers a port, and only the copy that
// holds the lead runs background work (Lead).
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
)

type Store struct {
	db *sql.DB
}

var ErrNotFound = errors.New("not found")

// ErrConflict is a conditional save of a request no longer in the state it
// was read in.
var ErrConflict = errors.New("the request moved on")

// Options say where the database is and how Graft signs in to it.
type Options struct {
	// URL is a Postgres connection URL.
	URL string
	// Password, when set, gives the password for each new connection: a
	// workload identity's token, which outlives no connection's start.
	Password func(context.Context) (string, error)
}

// Open connects to the database and brings its schema up to date. Copies
// that start together migrate one at a time.
func Open(ctx context.Context, o Options) (*Store, error) {
	cfg, err := pgx.ParseConfig(o.URL)
	if err != nil {
		return nil, fmt.Errorf("database url: %w", err)
	}
	var opts []stdlib.OptionOpenDB
	if o.Password != nil {
		opts = append(opts, stdlib.OptionBeforeConnect(func(ctx context.Context, c *pgx.ConnConfig) error {
			p, err := o.Password(ctx)
			if err != nil {
				return fmt.Errorf("database password: %w", err)
			}
			c.Password = p
			return nil
		}))
	}
	db := stdlib.OpenDB(*cfg, opts...)
	db.SetMaxOpenConns(40)
	db.SetMaxIdleConns(8)
	db.SetConnMaxLifetime(30 * time.Minute)
	s := &Store{db: db}
	if err := s.migrate(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("schema: %w", err)
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

// migrations run in order, once each; schema_migrations counts how many
// have run. A shipped migration is never edited; add the next one.
var migrations = []string{
	`CREATE TABLE requests (
  id TEXT PRIMARY KEY,
  created_at TIMESTAMPTZ NOT NULL,
  updated_at TIMESTAMPTZ NOT NULL,
  state TEXT NOT NULL,
  person TEXT NOT NULL,
  repo TEXT NOT NULL,
  app TEXT NOT NULL,
  doc JSONB NOT NULL
);
CREATE INDEX requests_person ON requests (lower(person), created_at);
CREATE INDEX requests_repo ON requests (repo, created_at);
CREATE INDEX requests_state ON requests (state);
CREATE INDEX requests_handle ON requests ((doc->>'handleHash'));
CREATE INDEX requests_item ON requests ((doc->'ticket'->>'item'));
CREATE TABLE evidence (
  request TEXT NOT NULL REFERENCES requests(id) ON DELETE CASCADE,
  n INTEGER NOT NULL,
  kind TEXT NOT NULL,
  title TEXT NOT NULL,
  body TEXT NOT NULL,
  at TIMESTAMPTZ NOT NULL,
  PRIMARY KEY (request, n)
);
CREATE TABLE request_events (
  id BIGSERIAL PRIMARY KEY,
  request TEXT NOT NULL REFERENCES requests(id) ON DELETE CASCADE,
  at TIMESTAMPTZ NOT NULL,
  stage TEXT NOT NULL,
  message TEXT NOT NULL
);
CREATE INDEX request_events_request ON request_events (request, id);
CREATE TABLE switches (
  repo TEXT PRIMARY KEY,
  stopped BOOLEAN NOT NULL,
  reason TEXT NOT NULL,
  by TEXT NOT NULL,
  at TIMESTAMPTZ NOT NULL
);
CREATE TABLE releases (
  repo TEXT NOT NULL,
  request TEXT NOT NULL,
  commit_sha TEXT NOT NULL,
  at TIMESTAMPTZ NOT NULL
);
CREATE INDEX releases_repo ON releases (repo, at);
CREATE TABLE tools (
  repo TEXT NOT NULL,
  action TEXT NOT NULL,
  PRIMARY KEY (repo, action)
);
CREATE TABLE runs (
  request TEXT NOT NULL,
  n INTEGER NOT NULL,
  doc JSONB NOT NULL,
  PRIMARY KEY (request, n)
);
CREATE TABLE agent_runs (
  id BIGSERIAL PRIMARY KEY,
  request TEXT NOT NULL,
  at TIMESTAMPTZ NOT NULL,
  doc JSONB NOT NULL
);
CREATE INDEX agent_runs_request ON agent_runs (request, id);
CREATE TABLE marks (
  name TEXT PRIMARY KEY,
  position BIGINT NOT NULL
);
CREATE TABLE files (
  request TEXT NOT NULL,
  id TEXT NOT NULL,
  data BYTEA NOT NULL,
  PRIMARY KEY (request, id)
);
CREATE TABLE request_logs (
  id BIGSERIAL PRIMARY KEY,
  request TEXT NOT NULL,
  text TEXT NOT NULL
);
CREATE INDEX request_logs_request ON request_logs (request, id);
CREATE TABLE moves (
  source TEXT PRIMARY KEY,
  at TIMESTAMPTZ NOT NULL,
  counts JSONB NOT NULL
);`,
	// Each agent template version's test tasks, as they last ran
	// (GRF-5009), and a request's template, to count its runs by.
	`CREATE TABLE template_tests (
  name TEXT NOT NULL,
  version INTEGER NOT NULL,
  doc JSONB NOT NULL,
  PRIMARY KEY (name, version)
);
CREATE INDEX requests_template ON requests ((doc->'template'->>'name'));`,
	// A person's sealed grant for each template, and the consents asked
	// and not yet answered (GRF-2009).
	`CREATE TABLE grants (
  person TEXT NOT NULL,
  template TEXT NOT NULL,
  sealed JSONB NOT NULL,
  at TIMESTAMPTZ NOT NULL,
  PRIMARY KEY (person, template)
);
CREATE TABLE consents (
  state TEXT PRIMARY KEY,
  person TEXT NOT NULL,
  template TEXT NOT NULL,
  at TIMESTAMPTZ NOT NULL
);
CREATE TABLE sessions (
  hash TEXT PRIMARY KEY,
  owner TEXT NOT NULL,
  until TIMESTAMPTZ NOT NULL
);`,
	// The address of a sandbox a session runs in, where the sandbox was
	// warm before the session was named, so its engine holds no secret.
	`ALTER TABLE sessions ADD COLUMN address TEXT NOT NULL DEFAULT '';
CREATE INDEX sessions_address ON sessions (address) WHERE address <> '';`,
	// What the gate counted of each request's model calls, by model, and
	// each start, suspend, resume, and end of its sandbox (GRF-6007).
	`CREATE TABLE gate_usage (
  request TEXT NOT NULL,
  model TEXT NOT NULL,
  calls BIGINT NOT NULL,
  unknown BIGINT NOT NULL,
  input BIGINT NOT NULL,
  output BIGINT NOT NULL,
  cache_read BIGINT NOT NULL,
  cache_write BIGINT NOT NULL,
  PRIMARY KEY (request, model)
);
CREATE TABLE sandbox_events (
  id BIGSERIAL PRIMARY KEY,
  request TEXT NOT NULL,
  at TIMESTAMPTZ NOT NULL,
  event TEXT NOT NULL,
  run TEXT NOT NULL
);
CREATE INDEX sandbox_events_request ON sandbox_events (request, at);`,
	// The budget the gate holds the agent run now working each request to,
	// with what the gate had counted when it began (GRF-4001).
	`CREATE TABLE run_budgets (
  request TEXT PRIMARY KEY,
  usd DOUBLE PRECISION NOT NULL,
  tokens BIGINT NOT NULL,
  baseline JSONB NOT NULL,
  spent TEXT NOT NULL DEFAULT ''
);`,
	// One grant for each person, whatever template asked for it: the
	// provider's grant is to Graft's own sign-in, and the authority to use
	// it for a template is an install's or the person's own handoff
	// (GRF-5010). A consent asked keeps where to send the person back. A
	// run an install fired is one request, however often its event comes.
	// A window's spend reads agent runs by when they ran.
	`CREATE TABLE person_grants (
  person TEXT PRIMARY KEY,
  sealed JSONB NOT NULL,
  at TIMESTAMPTZ NOT NULL
);
INSERT INTO person_grants (person, sealed, at)
  SELECT DISTINCT ON (person) person, sealed, at FROM grants ORDER BY person, at DESC;
DROP TABLE grants;
ALTER TABLE consents ADD COLUMN back TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX requests_job_run ON requests ((doc->'job'->>'run')) WHERE doc ? 'job';
CREATE INDEX agent_runs_at ON agent_runs (at);`,
	// A live session the hub opened for a person (ORC-0063), known by the
	// hub's own id for it and by the hash of its secret, with the set of
	// templates it holds. An act of it that waits for the person's Send is
	// the person's, so it outlasts the session that held it (ORC-0068).
	`CREATE TABLE live_sessions (
  id TEXT PRIMARY KEY,
  hash TEXT NOT NULL UNIQUE,
  person TEXT NOT NULL,
  doc JSONB NOT NULL,
  opened TIMESTAMPTZ NOT NULL,
  until TIMESTAMPTZ NOT NULL
);
CREATE TABLE live_acts (
  id TEXT PRIMARY KEY,
  person TEXT NOT NULL,
  template TEXT NOT NULL,
  tool TEXT NOT NULL,
  shape TEXT NOT NULL,
  held TIMESTAMPTZ NOT NULL,
  allowed TIMESTAMPTZ,
  UNIQUE (person, template, tool, shape)
);`,
	// An admin's ask to run a template version's tests again, which the
	// lead takes on its next tick (GRF-2011).
	`CREATE TABLE template_test_asks (
  name TEXT NOT NULL,
  version INTEGER NOT NULL,
  by TEXT NOT NULL,
  at TIMESTAMPTZ NOT NULL,
  error TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (name, version)
);`,
	// Every event of each agent run, whole and swept of secrets, by the
	// request, the run's session, and the order they came (GRF-6011). A
	// fenced run's events keep their shape only, for its person alone.
	`CREATE TABLE run_events (
  id BIGSERIAL PRIMARY KEY,
  request TEXT NOT NULL,
  session TEXT NOT NULL,
  at TIMESTAMPTZ NOT NULL,
  fenced BOOLEAN NOT NULL,
  event TEXT NOT NULL
);
CREATE INDEX run_events_request ON run_events (request, id);`,
	// Each repository's warm builds of main (GRF-1006): the commit and the
	// toolchain it was built with, and its archive on the warm volume.
	`CREATE TABLE warm_builds (
  repo TEXT NOT NULL,
  sha TEXT NOT NULL,
  toolchain TEXT NOT NULL,
  archive TEXT NOT NULL,
  bytes BIGINT NOT NULL,
  seconds DOUBLE PRECISION NOT NULL,
  made_at TIMESTAMPTZ NOT NULL,
  PRIMARY KEY (repo, sha, toolchain)
);`,
	// Each sandbox Graft opened, kept here until the catalog has its run
	// (GRF-1007).
	`CREATE TABLE sandbox_records (
  id BIGSERIAL PRIMARY KEY,
  sandbox TEXT NOT NULL,
  action TEXT NOT NULL,
  entity TEXT NOT NULL,
  person TEXT NOT NULL,
  request TEXT NOT NULL,
  stage TEXT NOT NULL,
  asked TIMESTAMPTZ NOT NULL,
  ready TIMESTAMPTZ,
  ended TIMESTAMPTZ,
  failed BOOLEAN NOT NULL DEFAULT false,
  summary TEXT NOT NULL DEFAULT '',
  peak_memory_bytes BIGINT NOT NULL DEFAULT 0,
  peak_cpu_millicores BIGINT NOT NULL DEFAULT 0,
  run TEXT NOT NULL DEFAULT '',
  told TEXT NOT NULL DEFAULT ''
);
CREATE INDEX sandbox_records_open ON sandbox_records (sandbox) WHERE ended IS NULL;
CREATE INDEX sandbox_records_unsent ON sandbox_records (id) WHERE told <> 'ended';
CREATE INDEX sandbox_records_request ON sandbox_records (request);`,
	// The agent's commits a request has not landed yet, as a git bundle, so
	// a Graft that starts again with an empty runner's clone still has them.
	`CREATE TABLE request_commits (
  request TEXT PRIMARY KEY,
  bundle BYTEA NOT NULL,
  kept_at TIMESTAMPTZ NOT NULL
);`,
}

// migrateLock is the advisory lock the copies of Graft migrate under.
const migrateLock = 0x67726166740001

func (s *Store) migrate(ctx context.Context) error {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, migrateLock); err != nil {
		return err
	}
	defer conn.ExecContext(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock($1)`, migrateLock)
	if _, err := conn.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (version INTEGER NOT NULL)`); err != nil {
		return err
	}
	var version int
	if err := conn.QueryRowContext(ctx, `SELECT coalesce(max(version), 0) FROM schema_migrations`).Scan(&version); err != nil {
		return err
	}
	for i := version; i < len(migrations); i++ {
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, migrations[i]); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %d: %w", i+1, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version) VALUES ($1)`, i+1); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// NewID is a new request's id. A request made with one already keeps it.
func NewID() string { return newID() }

func newID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// stamp is now as Postgres keeps it, to the microsecond, so a request held
// in memory carries the times a read of it gives.
func stamp() time.Time { return time.Now().UTC().Truncate(time.Microsecond) }

// Postgres keeps no NUL character in a text, nor a \u0000 in JSONB. None
// of Graft's texts means anything by one, so the store drops it.
func text(s string) string { return strings.ReplaceAll(s, "\x00", "") }

// texts drops NUL from every string argument of a statement.
func texts(args []any) []any {
	for i, a := range args {
		if s, ok := a.(string); ok {
			args[i] = text(s)
		}
	}
	return args
}

// jsonText drops every \u0000 escape from a JSON document. Only a string
// holds a backslash, so an escaped backslash is skipped whole.
func jsonText(raw []byte) string {
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); i++ {
		if raw[i] == '\\' && i+1 < len(raw) {
			if raw[i+1] == 'u' && i+5 < len(raw) && string(raw[i+2:i+6]) == "0000" {
				i += 5
				continue
			}
			b.WriteByte(raw[i])
			b.WriteByte(raw[i+1])
			i++
			continue
		}
		b.WriteByte(raw[i])
	}
	return b.String()
}

func (s *Store) exec(ctx context.Context, q string, args ...any) (sql.Result, error) {
	return s.db.ExecContext(ctx, q, texts(args)...)
}

func (s *Store) query(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	return s.db.QueryContext(ctx, q, texts(args)...)
}

func (s *Store) queryRow(ctx context.Context, q string, args ...any) *sql.Row {
	return s.db.QueryRowContext(ctx, q, texts(args)...)
}

// unique says err is a duplicate key.
func unique(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505"
}

func (r *Request) doc() (string, error) {
	b, err := json.Marshal(stored{Doc: r.Doc, Feedback: r.Feedback, HandleHash: r.HandleHash, AnnalsKey: r.AnnalsKey, Seq: r.Seq})
	return jsonText(b), err
}

// Create keeps a new request, in the received state. A request with no id
// gets a new one.
func (s *Store) Create(ctx context.Context, r *Request) error {
	return s.create(ctx, r, StateReceived)
}

// create keeps a new request in the state it starts in, in one write, so
// no reader finds it in any other.
func (s *Store) create(ctx context.Context, r *Request, state string) error {
	if r.ID == "" {
		r.ID = newID()
	}
	r.State = state
	r.CreatedAt = stamp()
	r.UpdatedAt = r.CreatedAt
	doc, err := r.doc()
	if err != nil {
		return err
	}
	_, err = s.exec(ctx, `INSERT INTO requests (id, created_at, updated_at, state, person, repo, app, doc) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
		r.ID, r.CreatedAt, r.UpdatedAt, r.State, r.Person, r.Repo, r.App, doc)
	return err
}

func (s *Store) Save(ctx context.Context, r *Request) error { return s.save(ctx, r, "") }

// SaveIf saves the request only while the stored one is still in state
// from, and answers ErrConflict otherwise: of a worker and a person moving
// the same request at once, the first one wins.
func (s *Store) SaveIf(ctx context.Context, r *Request, from string) error {
	return s.save(ctx, r, from)
}

func (s *Store) save(ctx context.Context, r *Request, from string) error {
	doc, err := r.doc()
	if err != nil {
		return err
	}
	r.UpdatedAt = stamp()
	query, args := `UPDATE requests SET state=$1, updated_at=$2, doc=$3 WHERE id=$4`, []any{r.State, r.UpdatedAt, doc, r.ID}
	if from != "" {
		query += ` AND state=$5`
		args = append(args, from)
	}
	res, err := s.exec(ctx, query, args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		if from != "" {
			if _, err := s.Get(ctx, r.ID); err == nil {
				return ErrConflict
			}
		}
		return ErrNotFound
	}
	return nil
}

const cols = `id, created_at, updated_at, state, person, repo, app, doc`

type scanner interface {
	Scan(dest ...any) error
}

func scan(row scanner) (*Request, error) {
	var r Request
	var doc []byte
	if err := row.Scan(&r.ID, &r.CreatedAt, &r.UpdatedAt, &r.State, &r.Person, &r.Repo, &r.App, &doc); err != nil {
		return nil, err
	}
	var st stored
	if err := json.Unmarshal(doc, &st); err != nil {
		return nil, fmt.Errorf("request %s: %w", r.ID, err)
	}
	r.Doc = st.Doc
	r.Feedback, r.HandleHash, r.AnnalsKey, r.Seq = st.Feedback, st.HandleHash, st.AnnalsKey, st.Seq
	r.CreatedAt, r.UpdatedAt = r.CreatedAt.UTC(), r.UpdatedAt.UTC()
	return &r, nil
}

func (s *Store) Get(ctx context.Context, id string) (*Request, error) {
	r, err := scan(s.queryRow(ctx, `SELECT `+cols+` FROM requests WHERE id=$1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return r, err
}

// Filter picks requests. Empty fields pick everything.
type Filter struct {
	Person string
	Repos  []string
	States []string
	// Changes keeps only requests that change a repository.
	Changes bool
	// Since keeps requests made at or after it.
	Since time.Time
	Limit int
}

// List returns the requests a filter picks, newest first. With both a
// person and repositories, it returns that person's and those repositories'.
func (s *Store) List(ctx context.Context, f Filter) ([]*Request, error) {
	var where []string
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	var who []string
	if f.Person != "" {
		who = append(who, `lower(person) = lower(`+arg(f.Person)+`)`)
	}
	if len(f.Repos) > 0 {
		who = append(who, `repo = ANY(`+arg(f.Repos)+`)`)
	}
	if len(who) > 0 {
		where = append(where, `(`+strings.Join(who, ` OR `)+`)`)
	}
	if len(f.States) > 0 {
		where = append(where, `state = ANY(`+arg(f.States)+`)`)
	}
	if f.Changes {
		where = append(where, `repo <> ''`)
	}
	if !f.Since.IsZero() {
		where = append(where, `created_at >= `+arg(f.Since.UTC()))
	}
	q := `SELECT ` + cols + ` FROM requests`
	if len(where) > 0 {
		q += ` WHERE ` + strings.Join(where, ` AND `)
	}
	q += ` ORDER BY created_at DESC`
	if f.Limit > 0 {
		q += fmt.Sprintf(` LIMIT %d`, f.Limit)
	}
	rows, err := s.query(ctx, q, args...)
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

// CountSince counts the requests a person made at or after t.
func (s *Store) CountSince(ctx context.Context, person string, t time.Time) (int, error) {
	var n int
	err := s.queryRow(ctx, `SELECT count(*) FROM requests WHERE lower(person) = lower($1) AND created_at >= $2`, person, t.UTC()).Scan(&n)
	return n, err
}

// ByHandle returns the request whose handle secret hashes to hash.
func (s *Store) ByHandle(ctx context.Context, hash string) (*Request, error) {
	if hash == "" {
		return nil, ErrNotFound
	}
	r, err := scan(s.queryRow(ctx, `SELECT `+cols+` FROM requests WHERE doc->>'handleHash' = $1`, hash))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return r, err
}

// KeepSeen records how far Graft has read a request's ticket. It changes
// that one field alone and leaves the request's updated time, so reading
// a ticket never makes a request look newer than it is.
func (s *Store) KeepSeen(ctx context.Context, id string, seen int64) error {
	_, err := s.exec(ctx, `UPDATE requests SET doc = jsonb_set(doc, '{seen}', to_jsonb($2::bigint)) WHERE id = $1`, id, seen)
	return err
}

// MarkReadProduction records that a tool read production for the request.
// It changes that one field alone, so a worker holding its own copy of the
// request loses nothing.
func (s *Store) MarkReadProduction(ctx context.Context, id string) error {
	_, err := s.exec(ctx, `UPDATE requests SET doc = jsonb_set(doc, '{readProduction}', 'true') WHERE id = $1`, id)
	return err
}

// present is SQL for a document field that holds something other than null.
func present(field string) string {
	return `coalesce(jsonb_typeof(doc->'` + field + `'), 'null') <> 'null'`
}

// ExpireContext drops the captured context of every request made before t,
// and says how many it dropped.
func (s *Store) ExpireContext(ctx context.Context, t time.Time) (int64, error) {
	res, err := s.exec(ctx, `UPDATE requests SET doc = doc - 'context' WHERE created_at < $1 AND `+present("context"), t.UTC())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// Attached lists the requests made before t that still name files.
func (s *Store) Attached(ctx context.Context, t time.Time) ([]string, error) {
	rows, err := s.query(ctx, `SELECT id FROM requests WHERE created_at < $1 AND (`+present("attachments")+` OR `+present("incoming")+`)`, t.UTC())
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

// ForgetAttachments takes the files off a request, once they are gone. It
// changes that one field alone.
func (s *Store) ForgetAttachments(ctx context.Context, id string) error {
	_, err := s.exec(ctx, `UPDATE requests SET doc = doc - 'attachments' - 'incoming' WHERE id = $1`, id)
	return err
}

// AddEvidence keeps one thing an investigation read and returns its number.
// Two copies numbering at once each take the next free number.
func (s *Store) AddEvidence(ctx context.Context, request, kind, title, body string) (int, error) {
	var n int
	var err error
	for range 10 {
		err = s.queryRow(ctx, `INSERT INTO evidence (request, n, kind, title, body, at)
		VALUES ($1, (SELECT coalesce(max(n), 0) + 1 FROM evidence WHERE request = $1), $2, $3, $4, $5) RETURNING n`,
			request, kind, title, body, time.Now().UTC()).Scan(&n)
		if !unique(err) {
			break
		}
	}
	return n, err
}

func (s *Store) Evidence(ctx context.Context, request string) ([]Evidence, error) {
	rows, err := s.query(ctx, `SELECT n, kind, title, body, at FROM evidence WHERE request=$1 ORDER BY n`, request)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Evidence
	for rows.Next() {
		var e Evidence
		if err := rows.Scan(&e.N, &e.Kind, &e.Title, &e.Body, &e.At); err != nil {
			return nil, err
		}
		e.At = e.At.UTC()
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) AddEvent(ctx context.Context, request, stage, message string) error {
	_, err := s.exec(ctx, `INSERT INTO request_events (request, at, stage, message) VALUES ($1,$2,$3,$4)`, request, time.Now().UTC(), stage, message)
	return err
}

func (s *Store) Events(ctx context.Context, request string) ([]Event, error) {
	rows, err := s.query(ctx, `SELECT at, stage, message FROM request_events WHERE request=$1 ORDER BY id`, request)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.At, &e.Stage, &e.Message); err != nil {
			return nil, err
		}
		e.At = e.At.UTC()
		out = append(out, e)
	}
	return out, rows.Err()
}

// Switch is the repository's stop switch; a repository never stopped is on.
func (s *Store) Switch(ctx context.Context, repo string) (Switch, error) {
	sw := Switch{Repo: repo}
	err := s.queryRow(ctx, `SELECT stopped, reason, by, at FROM switches WHERE repo=$1`, repo).Scan(&sw.Stopped, &sw.Reason, &sw.By, &sw.At)
	if errors.Is(err, sql.ErrNoRows) {
		return sw, nil
	}
	sw.At = sw.At.UTC()
	return sw, err
}

// SetSwitch stops or starts a repository.
func (s *Store) SetSwitch(ctx context.Context, sw Switch) error {
	_, err := s.exec(ctx, `INSERT INTO switches (repo, stopped, reason, by, at) VALUES ($1,$2,$3,$4,$5)
		ON CONFLICT (repo) DO UPDATE SET stopped=excluded.stopped, reason=excluded.reason, by=excluded.by, at=excluded.at`,
		sw.Repo, sw.Stopped, sw.Reason, sw.By, time.Now().UTC())
	return err
}

// Mark is how far the sweep called name has read its feed; 0 when it
// never has.
func (s *Store) Mark(ctx context.Context, name string) (int64, error) {
	var pos int64
	err := s.queryRow(ctx, `SELECT position FROM marks WHERE name=$1`, name).Scan(&pos)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return pos, err
}

// SetMark keeps how far the sweep called name has read its feed.
func (s *Store) SetMark(ctx context.Context, name string, position int64) error {
	_, err := s.exec(ctx, `INSERT INTO marks (name, position) VALUES ($1,$2) ON CONFLICT (name) DO UPDATE SET position=excluded.position`, name, position)
	return err
}

// ByItem returns the request whose ticket is the Vantage item key.
// ErrDuplicate is a request that is already kept: a job run whose fire
// was heard before.
var ErrDuplicate = errors.New("already kept")

// CreateJob keeps a new request for a run an install fired, already
// working: a job's run is never a received message, which a worker screens
// as a person's. It answers ErrDuplicate when its run is kept already.
func (s *Store) CreateJob(ctx context.Context, r *Request) error {
	err := s.create(ctx, r, StateWorking)
	if unique(err) {
		return ErrDuplicate
	}
	return err
}

// ByJobRun is the request of the run an install fired under run, the
// hub's run id.
func (s *Store) ByJobRun(ctx context.Context, run string) (*Request, error) {
	r, err := scan(s.queryRow(ctx, `SELECT `+cols+` FROM requests WHERE doc ? 'job' AND doc->'job'->>'run' = $1`, run))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return r, err
}

// QueuedJobRuns are the runs install fired for person that still wait their
// turn, oldest first, leaving out the request except.
func (s *Store) QueuedJobRuns(ctx context.Context, install, person, except string) ([]*Request, error) {
	rows, err := s.query(ctx, `SELECT `+cols+` FROM requests WHERE doc ? 'job' AND doc->'job'->>'install' = $1
		AND lower(coalesce(doc->'job'->>'person', '')) = lower($2) AND state = $3 AND id <> $4 ORDER BY created_at, id`, install, person, StateQueued, except)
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

// Ready is a request a worker may take now: its id, and whether an
// install fired it.
type Ready struct {
	ID  string
	Job bool
}

// ReadyNow lists the requests in a work state that no timer holds off at
// now, oldest first, without reading their documents.
func (s *Store) ReadyNow(ctx context.Context, now time.Time) ([]Ready, error) {
	rows, err := s.query(ctx, `SELECT id, doc ? 'job' FROM requests WHERE state = ANY($1)
		AND (doc->>'notBefore' IS NULL OR (doc->>'notBefore')::timestamptz <= $2) ORDER BY created_at`, WorkStates, now.UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Ready
	for rows.Next() {
		var r Ready
		if err := rows.Scan(&r.ID, &r.Job); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) ByItem(ctx context.Context, key string) (*Request, error) {
	r, err := scan(s.queryRow(ctx, `SELECT `+cols+` FROM requests WHERE doc->'ticket'->>'item' = $1 ORDER BY created_at DESC LIMIT 1`, key))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return r, err
}

// AddRelease records that a request's change shipped to a repository.
func (s *Store) AddRelease(ctx context.Context, repo, request, sha string) error {
	_, err := s.exec(ctx, `INSERT INTO releases (repo, request, commit_sha, at) VALUES ($1,$2,$3,$4)`, repo, request, sha, time.Now().UTC())
	return err
}

// LastRelease is when Graft last shipped to a repository, and for which
// request; the zero time when it never has.
func (s *Store) LastRelease(ctx context.Context, repo string) (time.Time, string, error) {
	var at time.Time
	var request string
	err := s.queryRow(ctx, `SELECT at, request FROM releases WHERE repo=$1 ORDER BY at DESC LIMIT 1`, repo).Scan(&at, &request)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, "", nil
	}
	return at.UTC(), request, err
}

// DeclaredTools are the hub actions Graft declared for a repository.
func (s *Store) DeclaredTools(ctx context.Context, repo string) ([]string, error) {
	rows, err := s.query(ctx, `SELECT action FROM tools WHERE repo=$1 ORDER BY action`, repo)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// SetDeclaredTools replaces the hub actions kept for a repository.
func (s *Store) SetDeclaredTools(ctx context.Context, repo string, actions []string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM tools WHERE repo=$1`, text(repo)); err != nil {
		return err
	}
	for _, a := range actions {
		if _, err := tx.ExecContext(ctx, `INSERT INTO tools (repo, action) VALUES ($1,$2)`, text(repo), text(a)); err != nil {
			return err
		}
	}
	return tx.Commit()
}
