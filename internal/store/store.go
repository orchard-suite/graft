// Package store keeps Graft's data in Postgres (ORC-3002): the sessions
// and grants of the people its agents act for, what the gate counted, the
// live sessions, the sandbox records, the template tests, and how far each
// sweep has read. Every copy of Graft opens
// the same database, so any copy answers a port, and only the copy that
// holds the lead runs background work (Lead).
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

type Store struct {
	db *sql.DB
}

var ErrNotFound = errors.New("not found")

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

// Ping says whether the database answers.
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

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
	// Graft hosts, and that is all (ORC-0077 point 7): the desk's requests
	// and everything kept beside them go.
	`DROP TABLE IF EXISTS requests, evidence, request_events, switches, releases, tools, runs, files, request_logs, request_commits, warm_builds, moves, sandbox_events, run_events;`,
	// Each conversation a stopping Graft left going in its sandbox, for the
	// next Graft to pick up where it stands (GRF-1005).
	`CREATE TABLE kept_conversations (
  id TEXT PRIMARY KEY,
  kept JSONB NOT NULL,
  kept_at TIMESTAMPTZ NOT NULL
);`,
	// A person's grant at each sign-in provider: the estate's, named '',
	// and the forge's, which lends git the person's own sign-in there. A
	// consent asked names which one it asked.
	`ALTER TABLE person_grants ADD COLUMN provider TEXT NOT NULL DEFAULT '';
ALTER TABLE person_grants DROP CONSTRAINT person_grants_pkey;
ALTER TABLE person_grants ADD PRIMARY KEY (person, provider);
ALTER TABLE consents ADD COLUMN provider TEXT NOT NULL DEFAULT '';`,
	// Each version of a template as Graft declared it, by its version and
	// the mark of what it reaches, so a version the catalog still serves
	// runs while a new one waits to be vetted (ORY-2005 point 5).
	`CREATE TABLE template_versions (
  name TEXT NOT NULL,
  version INTEGER NOT NULL,
  mark TEXT NOT NULL,
  doc JSONB NOT NULL,
  declared_at TIMESTAMPTZ NOT NULL,
  PRIMARY KEY (name, version, mark)
);`,
	// When a conversation last started on each agent template, '' for
	// none, so the spares of its sandbox's shape outlive a restart and
	// every spare that ends (GRF-1008).
	`CREATE TABLE spare_uses (
  agent TEXT PRIMARY KEY,
  last TIMESTAMPTZ NOT NULL
);`,
	// What the gate lends each conversation open on the shared host, and
	// the web addresses it holds, so every copy answers its gate.
	`CREATE TABLE hosted_conversations (
  id TEXT PRIMARY KEY,
  session TEXT NOT NULL,
  person TEXT NOT NULL,
  template JSONB,
  job JSONB
);
CREATE TABLE hosted_addresses (
  conversation TEXT NOT NULL,
  address TEXT NOT NULL,
  n BIGSERIAL,
  PRIMARY KEY (conversation, address)
);`, // The gate's own keys, sealed, one for each name, so every copy
	// answers with the same one: the handle port's TLS key and its
	// certificate.
	`CREATE TABLE gate_keys (
  name TEXT PRIMARY KEY,
  sealed JSONB NOT NULL,
  at TIMESTAMPTZ NOT NULL
);`,
	// The web a person's conversation may read, as the hub gave it: the
	// gate fetches only while it is on, and only a site its lists let
	// through.
	`ALTER TABLE hosted_conversations ADD COLUMN web JSONB;`,
	// What the gate had counted of a conversation when its turn began, by
	// model, so its end is priced from what the gate counted since, never
	// from the agent's own running total, which carries a resumed
	// session's earlier turns.
	`ALTER TABLE hosted_conversations ADD COLUMN turn_base JSONB;`,
	// Whether a conversation holds Sprout's own tools, so every copy's
	// gate hands their calls to the hub.
	`ALTER TABLE hosted_conversations ADD COLUMN sprout BOOLEAN NOT NULL DEFAULT FALSE;`,
	// The turn a budget was sent with, the bigger one it may move to, and
	// whether it was told it nears it, so the next Graft holds a turn the
	// last one left going as the last one did.
	`ALTER TABLE run_budgets ADD COLUMN turn TEXT NOT NULL DEFAULT '', ADD COLUMN more_usd DOUBLE PRECISION NOT NULL DEFAULT 0, ADD COLUMN told BOOLEAN NOT NULL DEFAULT FALSE;`,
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
