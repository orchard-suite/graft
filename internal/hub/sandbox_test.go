package hub

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestASandboxIsARunOfAJobActionGraftAsksReadsAndEnds(t *testing.T) {
	h, fk, _ := setup(t, nil)
	fk.answers = map[string]string{
		"POST /v1/actions/graft_acme_sandbox/run": `{"id":"run7","state":"queued"}`,
		"GET /v1/action-runs/run7":                `{"id":"run7","state":"running","suspends":true,"outputs":{"sandbox":"ready","address":"orrery-run7-1.agents.svc:8090"}}`,
	}
	ctx := context.Background()
	if err := h.DeclareSandbox(ctx, SandboxAction{ID: "graft_acme_sandbox", Title: "t", Blueprints: []string{"repository"}, Starter: "job-starter", Template: "graft", Image: "registry.example.com/graft:10", Ceiling: 27 * time.Hour}); err != nil {
		t.Fatal(err)
	}
	put := fk.bodies["PUT /v1/actions/graft_acme_sandbox"]
	backend, _ := put["backend"].(map[string]any)
	if backend["type"] != "job" || backend["starter"] != "job-starter" || backend["template"] != "graft" || backend["image"] != "registry.example.com/graft:10" || put["ceiling"] != "1620m" {
		t.Fatalf("action %v", put)
	}
	id, err := h.AskSandbox(ctx, "graft_acme_sandbox", "repository:acme-api", "lead@example.com", map[string]any{"request": "r1", "stage": "build"})
	if err != nil || id != "run7" {
		t.Fatalf("%s %v", id, err)
	}
	ask := fk.bodies["POST /v1/actions/graft_acme_sandbox/run"]
	if ask["requestedFor"] != "lead@example.com" || ask["inputs"].(map[string]any)["stage"] != "build" {
		t.Fatalf("ask %v", ask)
	}
	run, err := h.SandboxRun(ctx, "run7")
	if err != nil || run.Sandbox != "ready" || run.Address != "orrery-run7-1.agents.svc:8090" || !run.Suspends || run.Over() {
		t.Fatalf("run %+v %v", run, err)
	}
	for _, call := range []func() error{
		func() error { return h.SuspendRun(ctx, "run7") },
		func() error { return h.ResumeRun(ctx, "run7") },
		func() error { return h.EndRun(ctx, "run7", true, "the sandbox stopped answering") },
	} {
		if err := call(); err != nil {
			t.Fatal(err)
		}
	}
	if end := fk.bodies["POST /v1/action-runs/run7/end"]; end["state"] != "failed" || end["summary"] != "the sandbox stopped answering" {
		t.Fatalf("end %v", end)
	}
	for _, path := range []string{"POST /v1/action-runs/run7/suspend", "POST /v1/action-runs/run7/resume"} {
		if fk.auth[path] != "Bearer machine" {
			t.Errorf("%s as %q", path, fk.auth[path])
		}
	}
}

func TestASandboxActionGraftMayNotAskSaysWhichAccessIsMissing(t *testing.T) {
	h, fk, _ := setup(t, nil)
	fk.codes["POST /v1/actions/graft_acme_sandbox_triage/run"] = http.StatusForbidden
	_, err := h.AskSandbox(context.Background(), "graft_acme_sandbox_triage", "agent_template:triage", "lead@example.com", map[string]any{"request": "test-triage-1", "stage": "test"})
	if !errors.Is(err, ErrMayNotAsk) || !strings.Contains(err.Error(), "may not ask the sandbox's action graft_acme_sandbox_triage: give that action access") {
		t.Fatalf("got %v", err)
	}
}
