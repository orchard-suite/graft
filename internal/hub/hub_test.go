package hub

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/orchard-suite/graft/internal/program"
)

const file = `
program: acme
forge: { kind: gitlab, url: https://gitlab.example.com }
committer: { email: graft@example.com }
repositories:
- { path: acme/api }
admins:
- { path: teams, values: [platform] }
`

// fakeHub records every call and judges a grant by the teams it holds for
// each person.
type fakeHub struct {
	mu      sync.Mutex
	calls   []string
	bodies  map[string]map[string]any
	raw     map[string]string
	auth    map[string]string
	teams   map[string][]string
	answers map[string]string
	// codes are the statuses the hub answers with, by method and path.
	codes map[string]int
	// store, when set, keeps each entity's fields as the hub would, by
	// blueprint/key.
	store map[string]map[string]any
}

func setup(t *testing.T, teams map[string][]string) (*Hub, *fakeHub, *program.Program) {
	t.Helper()
	return setupFile(t, file, teams)
}

// setupFile is setup with a program file of the test's own.
func setupFile(t *testing.T, doc string, teams map[string][]string) (*Hub, *fakeHub, *program.Program) {
	t.Helper()
	prog, err := program.Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	fk := &fakeHub{bodies: map[string]map[string]any{}, raw: map[string]string{}, auth: map[string]string{}, teams: teams, codes: map[string]int{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fk.mu.Lock()
		defer fk.mu.Unlock()
		key := r.Method + " " + r.URL.Path
		fk.calls = append(fk.calls, key)
		fk.auth[key] = r.Header.Get("Authorization")
		if raw, _ := io.ReadAll(r.Body); len(raw) > 0 {
			var body map[string]any
			_ = json.Unmarshal(raw, &body)
			fk.bodies[key] = body
			fk.raw[key] = string(raw)
		}
		if fk.store != nil {
			fk.keep(r.Method, r.URL.Path, fk.raw[key])
		}
		if code, ok := fk.codes[key]; ok {
			w.WriteHeader(code)
			_, _ = w.Write([]byte(`{"error":"answered by the test"}`))
			return
		}
		if a, ok := fk.answers[key]; ok {
			_, _ = w.Write([]byte(a))
			return
		}
		if key == "POST /v1/access/lets-in" && fk.teams != nil {
			body := fk.bodies[key]
			in := false
			for _, g := range body["grants"].([]any) {
				for _, v := range g.(map[string]any)["values"].([]any) {
					for _, team := range fk.teams[body["address"].(string)] {
						in = in || team == v
					}
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]bool{"letsIn": in})
			return
		}
		if a, ok := fk.answers[key]; ok {
			_, _ = w.Write([]byte(a))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	h, err := New(prog, srv.URL, "machine", "source", "https://hub.example.com/", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return h, fk, prog
}

// keep stores what a write of entities sends, as the hub keeps it.
func (fk *fakeHub) keep(method, path, raw string) {
	type entity struct {
		Blueprint string         `json:"blueprint"`
		Key       string         `json:"key"`
		Fields    map[string]any `json:"fields"`
	}
	switch {
	case method == http.MethodPut && strings.HasPrefix(path, "/v1/ingest/entities/"):
		var e entity
		_ = json.Unmarshal([]byte(raw), &e)
		fk.store[strings.TrimPrefix(path, "/v1/ingest/entities/")] = e.Fields
	case method == http.MethodPut && strings.HasPrefix(path, "/v1/ingest/runs/") && strings.HasSuffix(path, "/entities"):
		var batch struct {
			Entities []entity `json:"entities"`
		}
		_ = json.Unmarshal([]byte(raw), &batch)
		for _, e := range batch.Entities {
			fk.store[e.Blueprint+"/"+e.Key] = e.Fields
		}
	}
}

func TestAliveSaysTheSourceIsUpWithTheSourceToken(t *testing.T) {
	h, fk, _ := setup(t, nil)
	if err := h.Alive(context.Background()); err != nil {
		t.Fatal(err)
	}
	if fk.auth["POST /v1/ingest/heartbeat"] != "Bearer source" {
		t.Errorf("the heartbeat goes as the source: %v %v", fk.calls, fk.auth)
	}
}

func TestToolCallIsLentToThePersonUnderTheActionItNames(t *testing.T) {
	h, fk, _ := setup(t, nil)
	_, err := h.CallTool(context.Background(), "graft_acme_acme_api_queue_depth_prod", map[string]any{"queue": "orders"},
		Lend{Person: "a@example.com", Action: "graft_acme_sandbox_agents", Entity: "repository:acme-api", Run: "run1"})
	if err != nil {
		t.Fatal(err)
	}
	body := fk.bodies["POST /v1/tools/graft_acme_acme_api_queue_depth_prod/call"]
	as, _ := body["as"].(map[string]any)
	if as["person"] != "a@example.com" || as["action"] != "graft_acme_sandbox_agents" || as["run"] != "run1" {
		t.Errorf("lend: %v", body)
	}
	if h.RunURL("run1") != "https://hub.example.com/actions/runs/run1" {
		t.Errorf("run url: %s", h.RunURL("run1"))
	}
}
