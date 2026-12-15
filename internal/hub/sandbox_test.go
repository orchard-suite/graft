package hub

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestASandboxsRecordIsARunTheCallerCarriesWhichGraftAsksForThePerson(t *testing.T) {
	h, fk, _ := setup(t, nil)
	fk.answers = map[string]string{"POST /v1/actions/graft_acme_sandbox/run": `{"id":"run7","state":"queued"}`}
	ctx := context.Background()
	if err := h.DeclareSandbox(ctx, SandboxAction{ID: "graft_acme_sandbox", Title: "t", Blueprints: []string{"repository"}, Ceiling: 26 * time.Hour}); err != nil {
		t.Fatal(err)
	}
	put := fk.bodies["PUT /v1/actions/graft_acme_sandbox"]
	backend, _ := put["backend"].(map[string]any)
	// Nothing starts the run but Graft's own report, and the hub waits for
	// its end as long as the sandbox may live.
	if backend["type"] != "caller" || backend["timeout"] != "1620m" || put["ceiling"] != "1620m" || len(backend) != 2 {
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
	if fk.auth["POST /v1/actions/graft_acme_sandbox/run"] != "Bearer machine" {
		t.Errorf("asked as %q", fk.auth["POST /v1/actions/graft_acme_sandbox/run"])
	}
}

func TestEverySandboxActionIsDeclaredForTheSandboxesThisGraftStarts(t *testing.T) {
	h, fk, prog := setup(t, nil)
	ctx := context.Background()
	if err := h.DeclareSandboxes(ctx, Sandboxes{Lives: 24 * time.Hour}); err != nil {
		t.Fatal(err)
	}
	own, agents := "PUT /v1/actions/"+prog.SandboxAction(), "PUT /v1/actions/"+prog.AgentSandboxAction()
	scratch, warm := "PUT /v1/actions/"+prog.ScratchSandboxAction(), "PUT /v1/actions/"+prog.WarmSandboxAction()
	if fk.bodies[own] == nil || fk.bodies[agents] == nil || fk.bodies[scratch] != nil || fk.bodies[warm] != nil {
		t.Fatalf("declared %v", fk.calls)
	}
	if bps, _ := fk.bodies[agents]["blueprint"].([]any); len(bps) != 1 || bps[0] != "agent_template" {
		t.Errorf("an agent template's sandbox is on %v", fk.bodies[agents]["blueprint"])
	}
	if err := h.DeclareSandboxes(ctx, Sandboxes{Lives: 24 * time.Hour, Scratch: true, Warm: true}); err != nil {
		t.Fatal(err)
	}
	// A seat's computer is on no entry.
	if fk.bodies[scratch] == nil || fk.bodies[scratch]["blueprint"] != nil || fk.bodies[warm] == nil {
		t.Fatalf("declared %v", fk.calls)
	}
}

func TestASandboxActionGraftMayNotAskSaysWhichAccessIsMissing(t *testing.T) {
	h, fk, _ := setup(t, nil)
	fk.codes["POST /v1/actions/graft_acme_sandbox_agents/run"] = http.StatusForbidden
	_, err := h.AskSandbox(context.Background(), "graft_acme_sandbox_agents", "agent_template:triage", "lead@example.com", map[string]any{"request": "test-triage-1", "stage": "test"})
	if !errors.Is(err, ErrMayNotAsk) || !strings.Contains(err.Error(), "graft_acme_sandbox_agents") {
		t.Fatalf("got %v", err)
	}
}

func TestARecordTheHubHoldsForAnApprovalIsWithdrawnAndNamedAsMissingAccess(t *testing.T) {
	h, fk, _ := setup(t, nil)
	fk.answers = map[string]string{"POST /v1/actions/graft_acme_sandbox/run": `{"id":"run9","state":"awaiting"}`}
	_, err := h.AskSandbox(context.Background(), "graft_acme_sandbox", "repository:acme-api", "lead@example.com", map[string]any{"request": "r1", "stage": "build"})
	if !errors.Is(err, ErrMayNotAsk) {
		t.Fatalf("got %v", err)
	}
	if !slices.ContainsFunc(fk.calls, func(c string) bool { return strings.Contains(c, "run9") }) {
		t.Errorf("the held run was not withdrawn: %v", fk.calls)
	}
}
