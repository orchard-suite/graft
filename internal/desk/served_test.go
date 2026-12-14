package desk

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/orchard-suite/graft/internal/program"
)

// servedFixture is the gate fixture whose files tool is served, with the
// person's consent kept.
func servedFixture(t *testing.T) (*fixture, *product) {
	t.Helper()
	fx, _, p := gateFixture(t)
	tool := fx.d.prog.Agents[0].Tool("files")
	tool.Serve = &program.Serve{URL: "FILES_URL", Token: "FILES_TOKEN"}
	ctx := context.Background()
	u, _ := fx.d.ConsentURL(ctx, Ask{Person: "lead@example.com", Template: "brief-writer"})
	q, _ := url.Parse(u)
	if _, err := fx.d.Consented(ctx, q.Query().Get("state"), "code:lead@example.com"); err != nil {
		t.Fatal(err)
	}
	return fx, p
}

func TestARunIsToldWhereItsServedToolIsAndTheGateLendsItThePersonsPass(t *testing.T) {
	fx, p := servedFixture(t)
	ctx := context.Background()
	var lent *Lent
	var refused, other error
	var id string
	fx.rt.work = func(dir, prompt string) error {
		lent, _ = fx.d.Lend(ctx, id, "files", "GET", "/v1.0/me/drive/root", "top=2")
		_, refused = fx.d.Lend(ctx, id, "files", "GET", "/v1.0/me/mail", "")
		_, other = fx.d.Lend(ctx, id, "lookup", "GET", "/", "")
		writeEvidence(t, dir, workOut{Lines: []workLine{{Line: 1, Kind: "yes"}}, Left: []string{"more"}})
		return nil
	}
	_, r := fx.hand("lead@example.com")
	id = r.ID
	fx.work(r)
	env := fx.rt.env
	if env["FILES_URL"] != ServedURL(fx.d.cfg.HandleURL, "files") || env["FILES_TOKEN"] == "" {
		t.Fatalf("the run was told %v", env)
	}
	if lent == nil || lent.Target.String() != p.url+"/v1.0/me/drive/root?top=2" || !strings.HasPrefix(lent.Header.Get("Authorization"), "Bearer ") {
		t.Fatalf("lent %+v", lent)
	}
	var f *Refusal
	if !errors.As(refused, &f) || f.Status != http.StatusForbidden {
		t.Fatalf("a path outside the tool's paths: %v", refused)
	}
	if !errors.Is(other, ErrNotServed) {
		t.Fatalf("a tool the template does not serve: %v", other)
	}
}

func TestOnlyAWorkspaceJobsRunIsLentItsAgentAtTheHub(t *testing.T) {
	fx, _ := servedFixture(t)
	tool := fx.d.prog.Agents[0].Tool("files")
	tool.Authority, tool.Product, tool.Scopes, tool.Paths = program.AsHub, "", nil, []string{"/items"}
	ctx := context.Background()
	var refused error
	var id string
	fx.rt.work = func(dir, prompt string) error {
		_, refused = fx.d.Lend(ctx, id, "files", "GET", "/api/v1/items", "")
		writeEvidence(t, dir, workOut{Lines: []workLine{{Line: 1, Kind: "yes"}}, Left: []string{"more"}})
		return nil
	}
	_, r := fx.hand("lead@example.com")
	id = r.ID
	fx.work(r)
	var f *Refusal
	if !errors.As(refused, &f) || !strings.Contains(f.Why, "workspace job") {
		t.Fatalf("an item run lent the template's agent: %v", refused)
	}
}
