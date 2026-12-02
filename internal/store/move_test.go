package store_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	. "github.com/orchard-suite/graft/internal/store"
	"github.com/orchard-suite/graft/internal/store/storetest"
)

// The schema a SQLite Graft wrote, migration by migration, as it shipped:
// the shape of the file the mover reads.
var sqliteMigrations = []string{
	`CREATE TABLE IF NOT EXISTS jobs (
  id TEXT PRIMARY KEY,
  idea TEXT NOT NULL,
  state TEXT NOT NULL,
  step TEXT NOT NULL,
  error TEXT NOT NULL DEFAULT '',
  title TEXT NOT NULL DEFAULT '',
  slug TEXT NOT NULL DEFAULT '',
  description TEXT NOT NULL DEFAULT '',
  kind TEXT NOT NULL DEFAULT '',
  stack TEXT NOT NULL DEFAULT '',
  repo_url TEXT NOT NULL DEFAULT '',
  app_url TEXT NOT NULL DEFAULT '',
  version TEXT NOT NULL DEFAULT '',
  rounds INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS events (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  job_id TEXT NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
  at TEXT NOT NULL,
  step TEXT NOT NULL,
  message TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS events_job ON events(job_id, id);`,
	`ALTER TABLE jobs RENAME COLUMN idea TO brief;
ALTER TABLE jobs ADD COLUMN mode TEXT NOT NULL DEFAULT 'new';
ALTER TABLE jobs ADD COLUMN repo TEXT NOT NULL DEFAULT '';
ALTER TABLE jobs ADD COLUMN base TEXT NOT NULL DEFAULT '';
ALTER TABLE jobs ADD COLUMN commit_sha TEXT NOT NULL DEFAULT '';
ALTER TABLE jobs ADD COLUMN feedback TEXT NOT NULL DEFAULT '';`,
	`ALTER TABLE jobs ADD COLUMN protected TEXT NOT NULL DEFAULT '';
ALTER TABLE jobs ADD COLUMN pr_url TEXT NOT NULL DEFAULT '';
ALTER TABLE jobs ADD COLUMN summary TEXT NOT NULL DEFAULT '';
ALTER TABLE jobs ADD COLUMN review_head TEXT NOT NULL DEFAULT '';
ALTER TABLE jobs ADD COLUMN approved_head TEXT NOT NULL DEFAULT '';
ALTER TABLE jobs ADD COLUMN asked_at TEXT NOT NULL DEFAULT '';`,
	`ALTER TABLE jobs ADD COLUMN orrery_run TEXT NOT NULL DEFAULT '';`,
	`DROP TABLE IF EXISTS events;
DROP TABLE IF EXISTS jobs;
CREATE TABLE requests (
  id TEXT PRIMARY KEY,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  state TEXT NOT NULL,
  person TEXT NOT NULL,
  repo TEXT NOT NULL,
  app TEXT NOT NULL,
  doc TEXT NOT NULL
);
CREATE INDEX requests_person ON requests(person, created_at);
CREATE INDEX requests_repo ON requests(repo, created_at);
CREATE INDEX requests_state ON requests(state);
CREATE TABLE evidence (
  request TEXT NOT NULL REFERENCES requests(id) ON DELETE CASCADE,
  n INTEGER NOT NULL,
  kind TEXT NOT NULL,
  title TEXT NOT NULL,
  body TEXT NOT NULL,
  at TEXT NOT NULL,
  PRIMARY KEY (request, n)
);
CREATE TABLE request_events (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  request TEXT NOT NULL REFERENCES requests(id) ON DELETE CASCADE,
  at TEXT NOT NULL,
  stage TEXT NOT NULL,
  message TEXT NOT NULL
);
CREATE INDEX request_events_request ON request_events(request, id);
CREATE TABLE switches (
  repo TEXT PRIMARY KEY,
  stopped INTEGER NOT NULL,
  reason TEXT NOT NULL,
  by TEXT NOT NULL,
  at TEXT NOT NULL
);
CREATE TABLE releases (
  repo TEXT NOT NULL,
  request TEXT NOT NULL,
  commit_sha TEXT NOT NULL,
  at TEXT NOT NULL
);
CREATE INDEX releases_repo ON releases(repo, at);
CREATE TABLE tools (
  repo TEXT NOT NULL,
  action TEXT NOT NULL,
  PRIMARY KEY (repo, action)
);`,
	// A plan is a brief and a build plan: a plan kept before is its build
	// plan. A note a plan was sent back with is the first of its thread.
	`UPDATE requests SET doc = json_set(doc, '$.plan', json_object('brief', json_object(), 'build', json(json_extract(doc, '$.plan'))))
  WHERE json_type(doc, '$.plan') = 'object' AND json_type(doc, '$.plan.build') IS NULL;
UPDATE requests SET doc = json_remove(json_set(doc, '$.thread', json_array(json_object(
    'round', coalesce(json_extract(doc, '$.planRound'), 0), 'from', 'hub',
    'by', coalesce(json_extract(doc, '$.decidedBy'), ''), 'at', coalesce(json_extract(doc, '$.decidedAt'), ''),
    'text', json_extract(doc, '$.planNote')))), '$.planNote')
  WHERE coalesce(json_extract(doc, '$.planNote'), '') != '';
UPDATE requests SET doc = json_remove(doc, '$.planNote') WHERE json_type(doc, '$.planNote') IS NOT NULL;`,
	// Each run of a stage is one record, and one comment on the ticket.
	`CREATE TABLE IF NOT EXISTS runs (
  request TEXT NOT NULL,
  n INTEGER NOT NULL,
  doc TEXT NOT NULL,
  PRIMARY KEY (request, n)
);`,
	// Each prompt an agent runtime ran, with what the runtime said it spent.
	`CREATE TABLE IF NOT EXISTS agent_runs (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  request TEXT NOT NULL,
  at TEXT NOT NULL,
  doc TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS agent_runs_request ON agent_runs(request, id);`,
	// How far a sweep has read a feed, by name: the Vantage change feed's
	// position, for the items Graft keeps (GRF-5007).
	`CREATE TABLE IF NOT EXISTS marks (
  name TEXT PRIMARY KEY,
  position INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS requests_item ON requests(json_extract(doc, '$.ticket.item'));`,
}

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// oldGraft writes a data directory as the last SQLite Graft left it: the
// file at its last schema, a request's files, and its log.
func oldGraft(t *testing.T, version int) string {
	t.Helper()
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "graft.db")+"?_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, m := range sqliteMigrations[:version] {
		if _, err := db.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, version)); err != nil {
		t.Fatal(err)
	}
	if version < len(sqliteMigrations) {
		return dir
	}
	at := func(d time.Duration) string {
		return time.Date(2026, 11, 20, 9, 0, 0, 123456789, time.UTC).Add(d).Format(time.RFC3339Nano)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	doc := `{"lane":"user","text":"the orders page is blank\u0000","ticket":{"item":"WORK-7"},"handleHash":"h1","readProduction":true}`
	exec(`INSERT INTO requests VALUES ('0123456789abcdef', ?, ?, 'awaiting_plan', 'a@example.com', 'acme/api', 'acme-web', ?)`, at(0), at(time.Minute), doc)
	exec(`INSERT INTO requests VALUES ('fedcba9876543210', ?, ?, 'released', 'b@example.com', 'acme/web', 'graft', '{"lane":"developer","text":"add a line"}')`, at(time.Hour), at(2*time.Hour))
	exec(`INSERT INTO evidence VALUES ('0123456789abcdef', 1, 'tool', 'queue-depth', '7', ?)`, at(time.Second))
	exec(`INSERT INTO evidence VALUES ('0123456789abcdef', 2, 'code', 'main.go:10', 'the nil map', ?)`, at(2*time.Second))
	exec(`INSERT INTO request_events (request, at, stage, message) VALUES ('0123456789abcdef', ?, 'intake', 'received')`, at(0))
	exec(`INSERT INTO request_events (request, at, stage, message) VALUES ('fedcba9876543210', ?, 'land', 'landed')`, at(time.Hour))
	exec(`INSERT INTO switches VALUES ('acme/api', 1, 'incident:42', 'graft', ?)`, at(0))
	exec(`INSERT INTO releases VALUES ('acme/web', 'fedcba9876543210', 'abc123', ?)`, at(2*time.Hour))
	exec(`INSERT INTO tools VALUES ('acme/api', 'graft_acme_api_queue-depth_production')`)
	exec(`INSERT INTO runs VALUES ('0123456789abcdef', 1, '{"n":1,"kind":"investigating"}')`)
	exec(`INSERT INTO agent_runs (request, at, doc) VALUES ('0123456789abcdef', ?, '{"stage":"investigate","costUsd":0.42,"cost":"reported"}')`, at(time.Second))
	exec(`INSERT INTO marks VALUES ('vantage', 1234)`)
	files := filepath.Join(dir, "attachments", "0123456789abcdef")
	if err := os.MkdirAll(files, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(files, "00112233aabbccdd"), []byte("\x89PNG picture bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "logs", "0123456789abcdef.log"), []byte("==== intake ====\nswept\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func sums(t *testing.T, dir string) map[string][32]byte {
	t.Helper()
	out := map[string][32]byte{}
	_ = filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			b, _ := os.ReadFile(p)
			out[p] = sha256.Sum256(b)
		}
		return nil
	})
	return out
}

func TestTheMoverCopiesEveryRowChecksItAndLeavesTheFileAsItWas(t *testing.T) {
	ctx := context.Background()
	dir := oldGraft(t, len(sqliteMigrations))
	before := sums(t, dir)
	s := storetest.Open(t)
	moved, err := s.Move(ctx, dir, quiet)
	if err != nil {
		t.Fatal(err)
	}
	want := Moved{"requests": 2, "evidence": 2, "request_events": 2, "switches": 1, "releases": 1, "tools": 1, "runs": 1, "agent_runs": 1, "marks": 1, "files": 1, "request_logs": 1}
	if fmt.Sprint(moved) != fmt.Sprint(want) {
		t.Fatalf("moved %v, want %v", moved, want)
	}
	r, err := s.Get(ctx, "0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	if r.Text != "the orders page is blank" || r.State != StateAwaitingPlan || r.Ticket == nil || r.Ticket.Item != "WORK-7" || !r.ReadProduction || r.CreatedAt.Nanosecond() != 123456000 {
		t.Fatalf("request: %+v", r)
	}
	if by, err := s.ByHandle(ctx, "h1"); err != nil || by.ID != r.ID {
		t.Fatalf("by handle: %v", err)
	}
	if by, err := s.ByItem(ctx, "WORK-7"); err != nil || by.ID != r.ID {
		t.Fatalf("by item: %v", err)
	}
	if ev, _ := s.Evidence(ctx, r.ID); len(ev) != 2 || ev[1].Body != "the nil map" {
		t.Fatalf("evidence: %+v", ev)
	}
	if n, _ := s.AddEvidence(ctx, r.ID, "code", "x", "y"); n != 3 {
		t.Fatalf("next evidence = %d", n)
	}
	if sw, _ := s.Switch(ctx, "acme/api"); !sw.Stopped || sw.Reason != "incident:42" {
		t.Fatalf("switch: %+v", sw)
	}
	if spend, _ := s.Spend(ctx, r.ID); spend.TotalUSD != 0.42 {
		t.Fatalf("spend: %+v", spend)
	}
	if pos, _ := s.Mark(ctx, "vantage"); pos != 1234 {
		t.Fatalf("mark = %d", pos)
	}
	if data, err := s.File(ctx, r.ID, "00112233aabbccdd"); err != nil || string(data) != "\x89PNG picture bytes" {
		t.Fatalf("file: %q %v", data, err)
	}
	if log, _ := s.Log(ctx, r.ID); log != "==== intake ====\nswept\n" {
		t.Fatalf("log: %q", log)
	}
	if err := s.AddEvent(ctx, r.ID, "plan", "asked"); err != nil {
		t.Fatalf("a new event after the moved ones: %v", err)
	}
	if after := sums(t, dir); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Fatal("the data directory changed")
	}
	// Once moved, a start moves nothing again.
	if again, err := s.Move(ctx, dir, quiet); err != nil || again != nil {
		t.Fatalf("second move: %v %v", again, err)
	}
}

func TestTheMoverRefusesADatabaseThatAlreadyHoldsRequests(t *testing.T) {
	ctx := context.Background()
	dir := oldGraft(t, len(sqliteMigrations))
	s := storetest.Open(t)
	if err := s.Create(ctx, &Request{Person: "a@example.com", Repo: "acme/api", App: "graft"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Move(ctx, dir, quiet); err == nil || !strings.Contains(err.Error(), "never moved") {
		t.Fatalf("want a refusal, got %v", err)
	}
}

func TestTheMoverReadsOnlyTheLastSQLiteSchema(t *testing.T) {
	dir := oldGraft(t, 5)
	before := sums(t, dir)
	s := storetest.Open(t)
	if _, err := s.Move(context.Background(), dir, quiet); err == nil || !strings.Contains(err.Error(), "last release on SQLite") {
		t.Fatalf("want a refusal, got %v", err)
	}
	if after := sums(t, dir); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Fatal("the data directory changed")
	}
	if all, _ := s.List(context.Background(), Filter{}); len(all) != 0 {
		t.Fatalf("a refused move kept %d requests", len(all))
	}
}

func TestADataDirectoryWithNoFileMovesNothing(t *testing.T) {
	if moved, err := storetest.Open(t).Move(context.Background(), t.TempDir(), quiet); err != nil || moved != nil {
		t.Fatalf("%v %v", moved, err)
	}
}
