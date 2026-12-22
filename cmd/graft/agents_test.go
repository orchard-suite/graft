package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/orchard-suite/graft/internal/config"
	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/program/programtest"
)

const itemTemplate = `
name: writer
version: 1
owner: lead@example.com
image: registry.example.com/agents/writer:1.0.0
model: claude-sonnet-5-5
instructions: Write it.
budget: { run: 1, window: 10, per: 1d }
lives: 1h
tests:
- { task: Say hello., expect: [hello] }
`

func job(name, tools string) string {
	return strings.NewReplacer("name: writer", "name: "+name, "lives: 1h\n", "lives: 1h\nruns: workspace\n"+tools).Replace(itemTemplate)
}

func TestAJobWithAHubToolOpensItsAgentsTokenAsItsDoorAndOneWithNoTokenIsSetAside(t *testing.T) {
	// The hub answers each token as an agent, pinned to one workspace.
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/me":
			_, _ = io.WriteString(w, `{"agent":{"id":"agt_`+strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")+`"}}`)
		case "/api/v1/workspaces":
			_, _ = io.WriteString(w, `{"workspaces":[{"slug":"intake"}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer hub.Close()
	var ts []*program.Template
	for _, src := range []string{itemTemplate, job("triage", "tools: { hub: read }\n"), job("tidy", "")} {
		ts = append(ts, programtest.Template(t, src, "- { id: hub, authority: hub, description: Reads items., serve: { url: HUB_URL, token: HUB_TOKEN }, levels: [{ name: read, paths: [/items] }] }"))
	}
	dir := t.TempDir()
	for _, name := range []string{"triage"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name+"-token\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.Config{VantageURL: hub.URL, AgentTokenDir: dir, Program: &program.Program{Agents: ts}}
	doors := templateDoors(context.Background(), cfg)
	if doors["triage"] == nil || len(doors) != 1 {
		t.Fatalf("the hub job's door: %v", doors)
	}
	if got, err := doors["triage"].Reaches(context.Background(), "ins_1"); err != nil || len(got) != 1 || got[0] != "intake" {
		t.Errorf("the door reaches %v %v", got, err)
	}
	if len(cfg.Program.Broken) != 0 {
		t.Errorf("set aside with every token kept: %+v", cfg.Program.Broken)
	}
	// A job with a hub tool and no token kept for it is set aside, with
	// why; the others still run.
	_ = os.Remove(filepath.Join(dir, "triage"))
	if doors = templateDoors(context.Background(), cfg); len(doors) != 0 {
		t.Errorf("after the token went: doors %v", doors)
	}
	if cfg.Program.Template("triage") != nil || cfg.Program.Template("writer") == nil || cfg.Program.Template("tidy") == nil {
		t.Errorf("templates run: %+v", cfg.Program.Agents)
	}
	if b := cfg.Program.Broken; len(b) != 1 || b[0].Name != "triage" || !strings.Contains(b[0].Why, "its agent's token") {
		t.Errorf("set aside: %+v", b)
	}
}
