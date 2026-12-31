package desk

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/signin"
)

// A cloud is told to the Azure command line as a cloud whose Resource
// Manager is its tool's address on the gate, over TLS with the gate's own
// certificate; its managed identity is the gate's, which answers a
// stand-in that carries only the session's secret, and the gate lends a
// call under it the person's own pass, held to the tool's level.
func TestACloudIsReachedByTheAzureCommandLineUnderAStandInAndLentThePersonsPass(t *testing.T) {
	fx, p := servedFixture(t)
	ctx := context.Background()
	tmpl := fx.d.prog.Agents[0]
	tmpl.Tool("files").Serve, tmpl.Tool("files").Product = &program.Serve{Azure: "acme"}, "https://management.example.com"
	fx.d.prog.Shelf = append(fx.d.prog.Shelf, program.ShelfTool{ID: "cloud", Product: "https://management.example.com", Serve: &program.Serve{Azure: "acme"}})
	if got := fx.d.servedOn(tmpl, "s3cret"); got.Azure != nil {
		t.Fatalf("a cloud was told before the handle answers TLS: %+v", got.Azure)
	}
	h, err := fx.d.HandleTLS(ctx)
	if err != nil {
		t.Fatal(err)
	}
	served := fx.d.servedOn(tmpl, "s3cret")
	az := served.Azure
	if az == nil || len(az.Clouds) != 1 || az.Clouds[0].Name != "acme" || az.Clouds[0].ResourceManager != ServedURL(HandleTLSURL(fx.d.cfg.HandleURL), "files") ||
		az.Clouds[0].Endpoints["resource_manager"] != "https://management.example.com/" || az.Gate != strings.TrimRight(fx.d.cfg.HandleURL, "/") || !slices.Equal(az.Hosts, []string{"management.example.com"}) ||
		!strings.HasPrefix(az.Clouds[0].ResourceManager, "https://") || az.Identity != strings.TrimRight(fx.d.cfg.HandleURL, "/")+"/identity" || !strings.HasPrefix(az.CA, h.PEM) || len(az.CA) <= len(h.PEM) {
		t.Fatalf("the Azure command line was told %+v", az)
	}
	if _, ok := served.MCP["files"]; ok {
		t.Fatal("a cloud was told to Claude Code as an MCP server")
	}

	// The host's calls end their TLS under its own certificate, which the
	// sandbox trusts for that host alone; no other host has one.
	host := fx.d.HostTLS("Management.example.com")
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM([]byte(az.CA))
	if host == nil || fx.d.HostTLS("graph.example.com") != nil {
		t.Fatal("the gate answers as the hosts the shelf does not serve, or not as the one it does")
	}
	if _, err := host.Leaf.Verify(x509.VerifyOptions{DNSName: "management.example.com", Roots: pool}); err != nil {
		t.Fatalf("a sandbox that trusts the host: %v", err)
	}
	if _, err := host.Leaf.Verify(x509.VerifyOptions{DNSName: "graph.example.com", Roots: pool}); err == nil {
		t.Fatal("the host's certificate stands for another")
	}

	session := hostOn(fx, "c1", nil)
	if id, err := fx.d.CloudTool(ctx, session, "management.example.com", ""); err != nil || id != "files" {
		t.Fatalf("the host's tool is %q %v", id, err)
	}
	var none CloudRefusal
	if _, err := fx.d.CloudTool(ctx, session, "graph.example.com", ""); !errors.As(err, &none) || none.Status != http.StatusForbidden {
		t.Fatalf("a host no tool serves: %v", err)
	}
	// A product no tool serves gets no stand-in, which would carry the
	// session's secret past the gate.
	if _, err := fx.d.Identity(ctx, "secret-of-c1", "https://vault.example.com", ""); !errors.As(err, new(*Refusal)) {
		t.Fatalf("a stand-in for a product no tool serves: %v", err)
	}
	token, err := fx.d.Identity(ctx, "secret-of-c1", "https://management.core.windows.net/", "")
	if err != nil || token.TokenType != "Bearer" || token.Resource != "https://management.core.windows.net/" {
		t.Fatalf("the identity answered %+v %v", token, err)
	}
	if SecretOfStandIn(token.AccessToken) != "secret-of-c1" || strings.Count(token.AccessToken, ".") != 2 {
		t.Fatalf("the stand-in %q carries no session", token.AccessToken)
	}
	if SecretOfStandIn("eyJhbGciOiJSUzI1NiJ9.eyJ0aWQiOiJ4In0.sig") != "eyJhbGciOiJSUzI1NiJ9.eyJ0aWQiOiJ4In0.sig" {
		t.Fatal("a token the gate did not make was read as a stand-in")
	}
	if _, err := fx.d.Identity(ctx, "not-a-session", "https://management.core.windows.net/", ""); !errors.Is(err, ErrNoHandle) {
		t.Fatalf("a secret no session holds: %v", err)
	}
	tmpl.Tool("files").Product = p.url
	hostOn(fx, "c1", nil)
	lent, err := fx.d.Lend(ctx, session, "files", "GET", "/v1.0/me/drive/root", "api-version=2022-12-01")
	if err != nil || lent.Target.String() != p.url+"/v1.0/me/drive/root?api-version=2022-12-01" || lent.Header.Get("Authorization") == "" ||
		lent.Header.Get("Authorization") == "Bearer "+token.AccessToken {
		t.Fatalf("lent %+v %v", lent, err)
	}

	// A refusal reaches the command line in the cloud's own error shape,
	// and is still the gate's refusal.
	tmpl.Tool("files").Changes = false
	_, err = fx.d.Lend(ctx, session, "files", "PUT", "/subscriptions/s1/resourcegroups/probe", "")
	var cloud CloudRefusal
	var said *Refusal
	if !errors.As(err, &cloud) || !errors.As(err, &said) || said.Status != http.StatusForbidden || !strings.Contains(said.Why, "reads only") {
		t.Fatalf("a change on a cloud that reads only: %v", err)
	}

	// A session whose template serves no cloud has no identity.
	tmpl.Tool("files").Serve = &program.Serve{URL: "FILES_URL"}
	hostOn(fx, "c2", nil)
	var refused *Refusal
	if _, err := fx.d.Identity(ctx, "secret-of-c2", "https://management.core.windows.net/", ""); !errors.As(err, &refused) || refused.Status != http.StatusNotFound {
		t.Fatalf("a session with no cloud: %v", err)
	}
}

// The handle's certificate is made once, for the handle's host, kept
// sealed, and read back the same by every copy; it is its own authority,
// so a sandbox that trusts it trusts nothing it might sign.
func TestTheHandlesCertificateIsMadeOnceForItsHostAndKeptSealed(t *testing.T) {
	fx, _ := servedFixture(t)
	ctx := context.Background()
	first, err := fx.d.HandleTLS(ctx)
	if err != nil {
		t.Fatal(err)
	}
	again, err := fx.d.HandleTLS(ctx)
	if err != nil || again.PEM != first.PEM {
		t.Fatalf("read again: %v", err)
	}
	host, _ := handleHost(fx.d.cfg.HandleURL)
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM([]byte(first.PEM))
	if _, err := first.Certificate.Leaf.Verify(x509.VerifyOptions{DNSName: host, Roots: pool}); err != nil {
		t.Fatalf("a sandbox that trusts it: %v", err)
	}
	if !first.Certificate.Leaf.MaxPathLenZero {
		t.Fatal("the handle's certificate may sign another authority")
	}
	kept, err := fx.d.store.GateKey(ctx, handleTLSKey)
	if err != nil || kept == nil || strings.Contains(kept.Data, "PRIVATE KEY") {
		t.Fatalf("kept %+v %v", kept, err)
	}
	fx.d.cfg.HandleURL = "http://graft-handle.example.com:8082"
	moved, err := fx.d.HandleTLS(ctx)
	if err != nil || moved.PEM == first.PEM || moved.Certificate.Leaf.VerifyHostname("graft-handle.example.com") != nil {
		t.Fatalf("a handle on a new host: %v", err)
	}
	fx.d.sealer = nil
	if _, err := fx.d.HandleTLS(ctx); !errors.Is(err, ErrNoSeal) {
		t.Fatalf("with no seal: %v", err)
	}
}

// Everything a sandbox is handed for its served tools (its variables, its
// MCP servers, its kubeconfig, its Azure configuration, and its
// instructions) holds the session's secret at most: never the person's
// pass, nor the grant it renews from, even while the gate holds both.
func TestNothingASandboxIsHandedHoldsThePersonsPass(t *testing.T) {
	fx, _ := servedFixture(t)
	ctx := context.Background()
	if _, err := fx.d.HandleTLS(ctx); err != nil {
		t.Fatal(err)
	}
	tmpl := fx.d.prog.Agents[0]
	tmpl.Tools = append(tmpl.Tools,
		program.TemplateTool{ID: "cluster", Authority: program.AsPerson, Product: tmpl.Tool("files").Product, Paths: []string{"/"}, Serve: &program.Serve{Kubeconfig: "prod"}},
		program.TemplateTool{ID: "cloud", Authority: program.AsPerson, Product: tmpl.Tool("files").Product, Paths: []string{"/"}, Serve: &program.Serve{Azure: "acme"}})
	session := hostOn(fx, "c1", nil)
	for _, id := range []string{"files", "cluster", "cloud"} {
		at := map[string]string{"files": "/v1.0/me/drive/root"}[id]
		if at == "" {
			at = "/api"
		}
		if _, err := fx.d.Lend(ctx, session, id, "GET", at, ""); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
	}
	fx.d.mu.Lock()
	var held []string
	for _, p := range fx.d.passes {
		held = append(held, p.Token)
	}
	fx.d.mu.Unlock()
	grant, err := fx.d.store.Grant(ctx, "lead@example.com", "")
	if err != nil || grant == nil || len(held) == 0 {
		t.Fatalf("the gate holds %d passes and grant %v: %v", len(held), grant, err)
	}
	start := fx.d.runnerStart("c1", "lead@example.com", "", "secret-of-c1", tmpl, "", "", "", "", nil, false)
	if start.Azure == nil || start.Kubeconfig == "" || !strings.Contains(start.Instructions, "az login --identity") {
		t.Fatalf("the sandbox was not handed its cloud and cluster: %+v", start)
	}
	raw, err := json.Marshal(start)
	if err != nil {
		t.Fatal(err)
	}
	// The fake provider names its renewing grants refresh-1, refresh-2, and on.
	for _, secret := range append(held, grant.Data, grant.Wrap, "refresh-1", "refresh-2", "refresh-3") {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("the sandbox was handed %q", secret)
		}
	}
}

// A tool in another tenant is reached by the same az at the same hosts:
// the gate knows which tenant a call means by the stand-in it made for
// that sign-in, and lends the person's pass there through the template's
// identity there, from the person's one grant.
func TestACloudInAnotherTenantIsReachedBesideTheHomeOneUnderThePersonsOneGrant(t *testing.T) {
	fx, p := servedFixture(t)
	ctx := context.Background()
	fx.d.cfg.SignInTenant = "home-id"
	fx.d.prog.Tenants = map[string]program.Tenant{"old": {ID: "old-id", Identities: map[string]string{"brief-writer": "agent-old"}}}
	tmpl := fx.d.prog.Agents[0]
	home := tmpl.Tool("files")
	home.Serve, home.Product = &program.Serve{Azure: "acme"}, "https://management.example.com"
	away := *home
	away.ID, away.Tenant, away.Changes = "files-old", "old", false
	tmpl.Tools = append(tmpl.Tools, away)
	fx.d.prog.Shelf = append(fx.d.prog.Shelf, program.ShelfTool{ID: "cloud", Product: "https://management.example.com", Serve: &program.Serve{Azure: "acme"}})
	if _, err := fx.d.HandleTLS(ctx); err != nil {
		t.Fatal(err)
	}
	az := fx.d.servedOn(tmpl, "s3cret").Azure
	if az == nil || len(az.Clouds) != 1 || len(az.Hosts) != 1 || !slices.Equal(az.Tenants, []string{"old"}) || !strings.HasSuffix(az.Clouds[0].ResourceManager, "/files") {
		t.Fatalf("the Azure command line was told %+v", az)
	}
	if told := azureInstructions(*az); !strings.Contains(told, "az login --identity --client-id old") {
		t.Fatalf("the agent is not told how to sign in there: %s", told)
	}
	session := hostOn(fx, "c1", nil)
	for client, tool := range map[string]string{"": "files", "old": "files-old"} {
		token, err := fx.d.Identity(ctx, "secret-of-c1", "https://management.core.windows.net/", client)
		if err != nil || SecretOfStandIn(token.AccessToken) != "secret-of-c1" {
			t.Fatalf("signing in to %q: %+v %v", client, token, err)
		}
		if id, err := fx.d.CloudTool(ctx, session, "management.example.com", TenantOfStandIn(token.AccessToken)); err != nil || id != tool {
			t.Fatalf("a call signed in to %q goes to %q, want %s: %v", client, id, tool, err)
		}
	}
	var refused *Refusal
	if _, err := fx.d.Identity(ctx, "secret-of-c1", "https://management.core.windows.net/", "nope"); !errors.As(err, &refused) || !strings.Contains(refused.Why, "--client-id old") {
		t.Fatalf("a tenant no tool reaches: %v", err)
	}

	// The pass there is the identity's there, and the grant stays as home renewed it.
	tmpl.Tool("files").Product, tmpl.Tool("files-old").Product = p.url, p.url
	hostOn(fx, "c1", nil)
	before, _ := fx.d.store.Grant(ctx, "lead@example.com", estateProvider)
	if _, err := fx.d.Lend(ctx, session, "files-old", "GET", "/v1.0/me/drive/root", ""); err != nil {
		t.Fatal(err)
	}
	fake := fx.d.signin.(*signin.Fake)
	if last := fake.Passes[len(fake.Passes)-1]; !strings.HasPrefix(last, "agent-old|lead@example.com|") || !strings.HasSuffix(last, "|old-id") {
		t.Fatalf("the pass there was %s", last)
	}
	if _, err := fx.d.Lend(ctx, session, "files-old", "PUT", "/v1.0/me/drive/root", ""); !errors.As(err, &refused) || !strings.Contains(refused.Why, "reads only") {
		t.Fatalf("a change there: %v", err)
	}

	// A tenant that lets the person in no longer says so by name, and
	// their grant is not dropped.
	fake.Withheld = map[string]bool{"agent-old": true}
	clear(fx.d.passes)
	if _, err := fx.d.Lend(ctx, session, "files-old", "GET", "/v1.0/me/drive/root", ""); !errors.As(err, &refused) || !strings.Contains(refused.Why, "Tenant old has not let brief-writer's agent identity there act for lead@example.com") {
		t.Fatalf("a person the tenant did not let in: %v", err)
	}
	if after, _ := fx.d.store.Grant(ctx, "lead@example.com", estateProvider); after == nil || string(after.Data) != string(before.Data) {
		t.Fatal("the other tenant changed the person's grant")
	}
	if _, err := fx.d.Lend(ctx, session, "files", "GET", "/v1.0/me/drive/root", ""); err != nil {
		t.Fatalf("their own tenant after: %v", err)
	}
}
