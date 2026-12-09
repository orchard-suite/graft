package hub

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/orchard-suite/platformkit/v3/orrery"
)

// A sandbox can be a run of a job action that the hub's job starter starts
// as an agent sandbox (ORY-4005): Graft asks the run as itself, for the
// person, reads the sandbox's address from the run's outputs, asks for it
// to be suspended and resumed, and ends the run. Graft then holds no right
// to make a pod or a sandbox, and the estate keeps one record of runs.

// SandboxAction is one job action a sandbox is a run of.
type SandboxAction struct {
	ID          string
	Title       string
	Description string
	// Blueprints are what its runs are on: a repository's, or an agent
	// template's.
	Blueprints []string
	// Starter is the job starter's source, Template one of its templates,
	// and Image the image the sandbox's engine starts from. Either may read
	// a locked field of the entity a run is on, as {{ entity.fields.x }}
	// (ORY-4005), so one action serves every agent template (GRF-6010).
	Starter  string
	Template string
	Image    string
	// Ceiling is the longest a run may live, suspended time included.
	Ceiling time.Duration
}

// DeclareSandbox puts a sandbox's job action on the hub. Who may ask it,
// Graft's machine token, is the access an admin sets there.
func (h *Hub) DeclareSandbox(ctx context.Context, a SandboxAction) error {
	action := orrery.Action{
		"title":       a.Title,
		"description": a.Description,
		"group":       "Graft",
		"form":        false,
		"inputs": orderedInputs{
			{"request", map[string]any{"type": "string", "title": "Request", "required": true}},
			{"stage", map[string]any{"type": "string", "title": "Stage", "required": true}},
		},
		"backend": map[string]any{"type": "job", "starter": a.Starter, "template": a.Template, "image": a.Image},
		"ceiling": fmt.Sprintf("%dm", int(a.Ceiling.Minutes())),
	}
	// An action on no blueprint is global: its runs are on no entry.
	if len(a.Blueprints) > 0 {
		action["blueprint"] = a.Blueprints
	}
	if err := h.source.PutAction(ctx, a.ID, action); err != nil {
		return fmt.Errorf("sandbox action %s: %w", a.ID, err)
	}
	return nil
}

// ErrMayNotAsk is a sandbox's action that does not let Graft's machine
// token ask it.
var ErrMayNotAsk = errors.New("the machine token of this Graft may not ask the sandbox's action")

// AskSandbox asks a run of a sandbox's action, as Graft, for a person: on
// an entity, or on none for a global action.
func (h *Hub) AskSandbox(ctx context.Context, action, entity, person string, inputs map[string]any) (string, error) {
	req := planAsk{RunRequest: orrery.RunRequest{Inputs: inputs}, RequestedFor: person}
	if entity != "" {
		ref, err := orrery.ParseRef(entity)
		if err != nil {
			return "", err
		}
		req.Entity = &ref
	}
	var run struct {
		ID string `json:"id"`
	}
	if err := h.machine.Call(ctx, http.MethodPost, "/v1/actions/"+url.PathEscape(action)+"/run", req, &run); err != nil {
		if status(err) == http.StatusForbidden {
			// The access is an admin's to set; Graft says which (ORY-4005).
			return "", fmt.Errorf("%w %s: give that action access that lets the token ask it, with no approval: %v", ErrMayNotAsk, action, err)
		}
		return "", err
	}
	if run.ID == "" {
		return "", fmt.Errorf("the hub named no run for %s", action)
	}
	return run.ID, nil
}

// SandboxRun is where a sandbox's run stands: its state, where its sandbox
// stands (starting, ready, suspending, suspended, resuming), its address
// while ready, and whether its starter can suspend it.
type SandboxRun struct {
	State    string
	Sandbox  string
	Address  string
	Suspends bool
	Summary  string
	// PeakMemoryBytes and PeakCPUMillicores are the most its sandbox used,
	// as its starter measured it (ORY-4005); zero where it measured none.
	PeakMemoryBytes, PeakCPUMillicores int64
}

// Awaits says the hub holds the run for someone's approval.
func (r SandboxRun) Awaits() bool { return r.State == "awaiting" }

// Over says the run ended, however it did.
func (r SandboxRun) Over() bool {
	switch r.State {
	case "succeeded", "failed", "cancelled", "declined", "expired":
		return true
	}
	return false
}

// SandboxRun reads a sandbox's run.
func (h *Hub) SandboxRun(ctx context.Context, id string) (SandboxRun, error) {
	var run struct {
		State    string         `json:"state"`
		Summary  string         `json:"summary"`
		Suspends bool           `json:"suspends"`
		Outputs  map[string]any `json:"outputs"`
	}
	if err := h.machine.Call(ctx, http.MethodGet, "/v1/action-runs/"+url.PathEscape(id), nil, &run); err != nil {
		return SandboxRun{}, err
	}
	out := SandboxRun{State: run.State, Summary: run.Summary, Suspends: run.Suspends}
	out.Sandbox, _ = run.Outputs["sandbox"].(string)
	out.Address, _ = run.Outputs["address"].(string)
	memory, _ := run.Outputs["peak_memory_bytes"].(float64)
	cpu, _ := run.Outputs["peak_cpu_millicores"].(float64)
	out.PeakMemoryBytes, out.PeakCPUMillicores = int64(memory), int64(cpu)
	return out, nil
}

// EndRun ends a sandbox's run as Graft says; its starter then deletes the
// sandbox and every snapshot of it.
func (h *Hub) EndRun(ctx context.Context, id string, failed bool, summary string) error {
	state := "succeeded"
	if failed {
		state = "failed"
	}
	return h.machine.Call(ctx, http.MethodPost, "/v1/action-runs/"+url.PathEscape(id)+"/end", map[string]any{"state": state, "summary": summary}, nil)
}

// SuspendRun asks that a run's sandbox be suspended; ResumeRun that the
// same one be brought back.
func (h *Hub) SuspendRun(ctx context.Context, id string) error {
	return h.machine.Call(ctx, http.MethodPost, "/v1/action-runs/"+url.PathEscape(id)+"/suspend", map[string]any{}, nil)
}

func (h *Hub) ResumeRun(ctx context.Context, id string) error {
	return h.machine.Call(ctx, http.MethodPost, "/v1/action-runs/"+url.PathEscape(id)+"/resume", map[string]any{}, nil)
}

// StandingRun is a run of a sandbox's action that has not ended, and when
// it was asked.
type StandingRun struct {
	ID    string
	Asked time.Time
}

// StandingRuns lists the runs of a sandbox's action that have not ended,
// so Graft can end those no session holds (GRF-1004).
func (h *Hub) StandingRuns(ctx context.Context, action string) ([]StandingRun, error) {
	var page struct {
		Runs []struct {
			ID        string    `json:"id"`
			CreatedAt time.Time `json:"createdAt"`
		} `json:"runs"`
	}
	q := url.Values{"action": {action}, "state": {"running"}, "limit": {"500"}}
	if err := h.machine.Call(ctx, http.MethodGet, "/v1/action-runs?"+q.Encode(), nil, &page); err != nil {
		return nil, err
	}
	out := make([]StandingRun, 0, len(page.Runs))
	for _, r := range page.Runs {
		out = append(out, StandingRun{ID: r.ID, Asked: r.CreatedAt})
	}
	return out, nil
}
