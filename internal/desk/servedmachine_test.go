package desk

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/orchard-suite/platformkit/v3/orrery"

	"github.com/orchard-suite/graft/internal/annals"
	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/store"
)

// A workspace job's machine tool is served on the gate, and each call goes
// through the hub's tool door as the template's own agent for the run's
// install, lent to no person; anything but a workspace job's run is
// refused, and Annals hears each call's shape (GRF-2018).
func TestAWorkspaceJobsMachineToolIsCalledAsItsAgentThroughTheToolDoor(t *testing.T) {
	fx, _ := servedFixture(t)
	ctx := context.Background()
	tmpl := fx.d.prog.Agents[0]
	tmpl.Runs = program.RunsWorkspace
	tool := tmpl.Tool("files")
	tool.Authority, tool.Action, tool.Product, tool.Scopes, tool.Paths = program.AsMachine, "acme_spend", "", nil, nil
	tool.Inputs = map[string]string{"month": "The month, as 2026-12"}
	tool.Serve = &program.Serve{URL: "SPEND_URL", Token: "SPEND_TOKEN"}
	fx.hub.tool = func(action string) (*orrery.ToolAnswer, error) {
		if action != "acme_spend" {
			return nil, &orrery.APIError{Status: http.StatusNotFound}
		}
		return &orrery.ToolAnswer{Run: "t1", State: "succeeded", Text: "412.50"}, nil
	}
	log := &heard{}
	srv := httptest.NewServer(log)
	t.Cleanup(srv.Close)
	fx.d.annals = annals.New(srv.URL, "annals-token", "ion", slog.New(slog.NewTextHandler(io.Discard, nil)))

	// Its client finds it like any served tool, and holds only the session's secret.
	served := fx.d.servedOn(tmpl, "s3cret")
	if served.Env["SPEND_URL"] != ServedURL(fx.d.cfg.HandleURL, "files") || served.Env["SPEND_TOKEN"] != "s3cret" || served.MCP["files"].URL != fx.d.cfg.HandleURL+"/mcp/files" {
		t.Fatalf("the job was told %+v", served)
	}
	session := hostOn(fx, "j1", &store.Job{Install: "ins-1", Run: "run-1", Workspace: "shop", Mode: "workspace", By: "lead@example.com"})
	if _, err := fx.d.Lend(ctx, session, "files", "POST", "/", ""); !errors.Is(err, ErrMachineTool) {
		t.Fatalf("a machine tool was lent as a product's address: %v", err)
	}
	res, err := fx.d.CallServedMachine(ctx, session, "files", map[string]any{"month": "2031-07"})
	if err != nil || res.State != "succeeded" || res.Text != "412.50" {
		t.Fatalf("the call: %+v %v", res, err)
	}
	if len(fx.hub.lends) != 1 {
		t.Fatalf("lends %+v", fx.hub.lends)
	}
	lend := fx.hub.lends[0]
	if lend.Person != "" || lend.Agent != "brief-writer for install ins-1" || lend.Action != fx.d.prog.TemplateAction("brief-writer") || lend.Entity != "agent_template:brief-writer" {
		t.Fatalf("lent %+v", lend)
	}
	log.mu.Lock()
	events := strings.Join(log.events, "\n")
	log.mu.Unlock()
	if !strings.Contains(events, `"verb":"conversation.tool_called"`) || !strings.Contains(events, `"install":"ins-1"`) || strings.Contains(events, "2031-07") || strings.Contains(events, "412.50") {
		t.Fatalf("Annals heard %s", events)
	}

	// The hub's refusal is said in words the agent reads.
	fx.hub.tool = func(string) (*orrery.ToolAnswer, error) { return nil, &orrery.APIError{Status: http.StatusForbidden} }
	if res, err := fx.d.CallServedMachine(ctx, session, "files", nil); err != nil || res.State != "refused" || !strings.Contains(res.Text, fx.d.prog.TemplateAction("brief-writer")) {
		t.Fatalf("a refused call: %+v %v", res, err)
	}
	// A call outside a workspace job's run is refused before it reaches the hub.
	fx.hub.lends = nil
	for name, job := range map[string]*store.Job{"a person's own conversation": nil, "a run the hub named no run for": {Install: "ins-1", Workspace: "shop"}} {
		res, err := fx.d.CallServedMachine(ctx, hostOn(fx, "c-"+strings.ReplaceAll(name, " ", "-"), job), "files", nil)
		if err != nil || res.State != "refused" || !strings.Contains(res.Text, "workspace job's run") {
			t.Errorf("%s: %+v %v", name, res, err)
		}
	}
	tmpl.Runs = program.RunsPersonal
	if res, _ := fx.d.CallServedMachine(ctx, hostOn(fx, "p1", &store.Job{Install: "ins-2", Run: "run-2", Mode: "personal"}), "files", nil); res == nil || res.State != "refused" {
		t.Errorf("a personal job's call: %+v", res)
	}
	if len(fx.hub.lends) != 0 {
		t.Fatalf("a refused call reached the hub: %+v", fx.hub.lends)
	}
	if _, err := fx.d.CallServedMachine(ctx, session, "nope", nil); !errors.Is(err, ErrNotServed) {
		t.Fatalf("a tool the template does not serve: %v", err)
	}
}
