package hub

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/orchard-suite/platformkit/v3/orrery"

	"github.com/orchard-suite/graft/internal/program"
)

// Graft starts its own sandboxes, and the hub gets the record of each
// (GRF-1007): a sandbox is a run of an action whose backend is the caller,
// which Graft asks as itself, for the person, once the sandbox stands, and
// reports into until it ends. Nothing here is in the path to start one.

// SandboxAction is one action a sandbox's record is a run of.
type SandboxAction struct {
	ID          string
	Title       string
	Description string
	// Blueprints are what its runs are on: a repository's, or an agent
	// template's. None is an action on no entry.
	Blueprints []string
	// Ceiling is the longest a sandbox of it may live.
	Ceiling time.Duration
}

// DeclareSandbox puts a sandbox's action on the hub. Who may ask it,
// Graft's machine token, is the access an admin sets there.
func (h *Hub) DeclareSandbox(ctx context.Context, a SandboxAction) error {
	// The hub hears of a sandbox when it is ready and when it ends, so a
	// run may go unheard for as long as its sandbox lives.
	lives := fmt.Sprintf("%dm", int((a.Ceiling + time.Hour).Minutes()))
	action := orrery.Action{
		"title":       a.Title,
		"description": a.Description,
		"group":       "Graft",
		"form":        false,
		"inputs": orderedInputs{
			{"request", map[string]any{"type": "string", "title": "Request", "required": true}},
			{"stage", map[string]any{"type": "string", "title": "Stage", "required": true}},
		},
		"backend": map[string]any{"type": "caller", "timeout": lives},
		"ceiling": lives,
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

// Sandboxes are the sandboxes a Graft's sessions may open, for the actions
// their records are runs of.
type Sandboxes struct {
	// Lives is the longest one of Graft's own sessions' sandboxes lives.
	Lives time.Duration
	// Scratch says a Sprout seat's computer is one (GRF-1004), and Warm a
	// repository's warm build (GRF-1006).
	Scratch, Warm bool
}

// DeclareSandboxes puts each sandbox action on the hub: one for Graft's own
// sessions on its repositories, one for every agent template's on the
// template's entry (GRF-6010), and one each for a seat's computer and a
// warm build where this Graft starts them.
func (h *Hub) DeclareSandboxes(ctx context.Context, s Sandboxes) error {
	var bps []string
	seen := map[string]bool{}
	for _, r := range h.prog.Repositories {
		bp, _, _ := strings.Cut(r.Entity, ":")
		if bp != "" && !seen[bp] {
			seen[bp] = true
			bps = append(bps, bp)
		}
	}
	name := h.prog.Name
	actions := []SandboxAction{}
	if len(bps) > 0 {
		actions = append(actions, SandboxAction{ID: h.prog.SandboxAction(), Title: fmt.Sprintf("Graft %s: an agent's sandbox", name),
			Description: "One sandbox for one of Graft's agent sessions on a repository. Graft starts and ends it itself, and writes its run here. It holds no credential.",
			Blueprints:  bps, Ceiling: s.Lives})
		if s.Warm {
			actions = append(actions, SandboxAction{ID: h.prog.WarmSandboxAction(), Title: fmt.Sprintf("Graft %s: a repository's warm build", name),
				Description: "One sandbox that builds a repository's main and keeps what it leaves, so every run on the repository starts warm. Graft starts and ends it itself, and writes its run here. It runs no agent and holds no credential.",
				Blueprints:  bps, Ceiling: s.Lives})
		}
	}
	ceiling := s.Lives
	for _, t := range h.prog.Agents {
		ceiling = max(ceiling, t.RunLives()+time.Hour)
	}
	actions = append(actions, SandboxAction{ID: h.prog.AgentSandboxAction(), Title: fmt.Sprintf("Graft %s: an agent template's sandbox", name),
		Description: "One sandbox for one run of an agent template, on the template's entry. Graft starts and ends it itself, and writes its run here. It holds no credential.",
		Blueprints:  []string{program.TemplateBlueprint}, Ceiling: ceiling})
	if s.Scratch {
		actions = append(actions, SandboxAction{ID: h.prog.ScratchSandboxAction(), Title: fmt.Sprintf("Graft %s: a Sprout seat's computer", name),
			Description: "One scratch sandbox for one Sprout seat, on no entry. Graft starts it on the seat's first computer call, ends it with the seat, and writes its run here. It has no network and holds no credential.",
			Ceiling:     s.Lives})
	}
	for _, a := range actions {
		if err := h.DeclareSandbox(ctx, a); err != nil {
			return err
		}
	}
	return nil
}

// ErrMayNotAsk is a sandbox's action that does not let Graft's machine
// token ask it with no approval.
var ErrMayNotAsk = errors.New("the machine token of this Graft may not ask the sandbox's action with no approval")

// AskSandbox asks a run of a sandbox's action, as Graft, for a person: on
// an entity, or on none for a global action. A run the hub holds for an
// approval is withdrawn: nobody approves a record.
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
		ID    string `json:"id"`
		State string `json:"state"`
	}
	if err := h.machine.Call(ctx, http.MethodPost, "/v1/actions/"+url.PathEscape(action)+"/run", req, &run); err != nil {
		if status(err) == http.StatusForbidden {
			// The access is an admin's to set; Graft says which (GRF-6010).
			return "", fmt.Errorf("%w: %s: %v", ErrMayNotAsk, action, err)
		}
		return "", err
	}
	if run.ID == "" {
		return "", fmt.Errorf("the hub named no run for %s", action)
	}
	if run.State == "awaiting" {
		if err := h.machine.WithdrawRun(ctx, run.ID, "Graft writes a sandbox's record only with no approval"); err != nil {
			h.log.Warn("a sandbox's record held for an approval was not withdrawn", "run", run.ID, "error", err)
		}
		return "", fmt.Errorf("%w: %s: the hub holds its run for an approval", ErrMayNotAsk, action)
	}
	return run.ID, nil
}

// RunClosed says a report was refused because the hub holds its run open
// no more: it ended, or the hub no longer has it.
func RunClosed(err error) bool {
	code := status(err)
	return code == http.StatusConflict || code == http.StatusNotFound
}
