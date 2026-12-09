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
)

const itemTemplate = `
name: writer
version: 1
owner: lead@example.com
discipline: work
image: registry.example.com/agents/writer:1.0.0
model: claude-sonnet-5-5
instructions: Write it.
budget: { run: 1, window: 10, per: 1d }
runs_per_person: 1
lives: 1h
waits: 1d
handed_by: [{ values: [lead@example.com] }]
offered: { kinds: [cr] }
tests:
- { task: Say hello., expect: [hello] }
`

func job(name, tools string) string {
	return strings.NewReplacer("name: writer", "name: "+name, "handed_by: [{ values: [lead@example.com] }]\noffered: { kinds: [cr] }\n", "runs: workspace\n"+tools).Replace(itemTemplate)
}

func TestEachTemplateThatWorksTheHubLoadsItsAgentsTokenAndAJobsTokenOpensAsItsDoor(t *testing.T) {
	// The hub answers each token as an agent; the item template's token is
	// pinned to one workspace.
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
	for _, src := range []string{itemTemplate, job("triage", "tools:\n- { id: hub, authority: hub, paths: [/items], description: Reads items. }\n"), job("tidy", "")} {
		tm, err := program.ParseTemplate([]byte(src))
		if err != nil {
			t.Fatal(err)
		}
		ts = append(ts, tm)
	}
	dir := t.TempDir()
	for _, name := range []string{"writer", "triage"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name+"-token\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.Config{VantageURL: hub.URL, AgentTokenDir: dir, Program: &program.Program{Agents: ts}}
	agents, doors := templateAgents(context.Background(), cfg)
	if agents["writer"] == nil || agents["writer"].Agent() != "agt_writer-token" || len(agents) != 1 {
		t.Errorf("the item template's agent: %v", agents)
	}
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
	// why; the others still sign in.
	_ = os.Remove(filepath.Join(dir, "triage"))
	agents, doors = templateAgents(context.Background(), cfg)
	if len(doors) != 0 || agents["writer"] == nil {
		t.Errorf("after the token went: agents %v, doors %v", agents, doors)
	}
	if cfg.Program.Template("triage") != nil || cfg.Program.Template("writer") == nil || cfg.Program.Template("tidy") == nil {
		t.Errorf("templates run: %+v", cfg.Program.Agents)
	}
	if b := cfg.Program.Broken; len(b) != 1 || b[0].Name != "triage" || !strings.Contains(b[0].Why, "its agent's token") {
		t.Errorf("set aside: %+v", b)
	}
}
