package entra

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/orchard-suite/graft/internal/signin"
)

// tenant is a stand-in for the provider's token endpoint: it answers the
// agent on-behalf-of flow's three steps, and checks each one's form.
type tenant struct {
	mu      sync.Mutex
	forms   []url.Values
	revoked bool
}

func (te *tenant) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	te.mu.Lock()
	te.forms = append(te.forms, r.PostForm)
	revoked := te.revoked
	te.mu.Unlock()
	f := r.PostForm
	fail := func(code string) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprintf(w, `{"error":%q}`, code)
	}
	if r.URL.Path != "/tenant-1/oauth2/v2.0/token" {
		fail("invalid_request")
		return
	}
	as := func(app, cred string) bool {
		return f.Get("client_id") == app && f.Get("client_assertion") == cred && f.Get("client_assertion_type") == jwtBearer
	}
	// The blueprint trusts the managed identity. The client, an ordinary
	// app, trusts only the pod's own token: a token got through a
	// federated credential is no assertion for it (AADSTS700231).
	blueprint, client := as("blueprint-1", "mi-token"), as("client-1", "pod-token")
	switch f.Get("grant_type") {
	case "authorization_code", "refresh_token":
		// Entra signs a person in to an ordinary app, never to a blueprint
		// or an agent identity (AADSTS82018).
		if !client {
			fail("invalid_request")
			return
		}
	}
	switch f.Get("grant_type") {
	case "authorization_code":
		if f.Get("code") != "the-code" {
			fail("invalid_grant")
			return
		}
		claims := base64.RawURLEncoding.EncodeToString([]byte(`{"preferred_username":"Lead@Example.com"}`))
		fmt.Fprintf(w, `{"access_token":"user-1","refresh_token":"refresh-1","id_token":"h.%s.s","expires_in":3600}`, claims)
	case "refresh_token":
		if revoked || !strings.HasPrefix(f.Get("refresh_token"), "refresh-") {
			fail("invalid_grant")
			return
		}
		fmt.Fprint(w, `{"access_token":"user-2","refresh_token":"refresh-2","expires_in":3600}`)
	case "client_credentials":
		if !blueprint || f.Get("fmi_path") != "agent-writer" || f.Get("scope") != exchangeScope {
			fail("unauthorized_client")
			return
		}
		fmt.Fprint(w, `{"access_token":"t1","expires_in":3600}`)
	case "urn:ietf:params:oauth:grant-type:jwt-bearer":
		if f.Get("client_id") != "agent-writer" || f.Get("client_assertion") != "t1" || f.Get("assertion") != "user-2" || f.Get("requested_token_use") != "on_behalf_of" {
			fail("invalid_grant")
			return
		}
		if f.Get("scope") != "https://graph.example.com/Files.Read.All" {
			fail("consent_required")
			return
		}
		fmt.Fprint(w, `{"access_token":"pass-for-lead","expires_in":"600"}`)
	default:
		fail("unsupported_grant_type")
	}
}

func provider(t *testing.T) (*Provider, *tenant) {
	t.Helper()
	te := &tenant{}
	srv := httptest.NewServer(te)
	t.Cleanup(srv.Close)
	p := &Provider{Tenant: "tenant-1", Authority: srv.URL + "/", Blueprint: "blueprint-1", Client: "client-1", Scope: "api://blueprint-1/access_as_user",
		Credential:       func(context.Context) (string, error) { return "mi-token", nil },
		ClientCredential: func(context.Context) (string, error) { return "pod-token", nil }}
	return p, te
}

func TestAPersonSignsInToTheClientAndEachPassIsTheAgentOnBehalfOfThem(t *testing.T) {
	p, te := provider(t)
	ctx := context.Background()
	c := signin.Consent{Template: "writer", Agent: "agent-writer", Person: "lead@example.com", State: "s1", Redirect: "https://graft.example.com/api/consent/callback"}
	u, err := p.ConsentURL(c)
	if err != nil {
		t.Fatal(err)
	}
	q, _ := url.Parse(u)
	if q.Path != "/tenant-1/oauth2/v2.0/authorize" || q.Query().Get("client_id") != "client-1" || q.Query().Get("state") != "s1" ||
		!strings.Contains(q.Query().Get("scope"), "offline_access") || q.Query().Get("redirect_uri") != c.Redirect {
		t.Fatalf("consent url %s", u)
	}
	g, err := p.Redeem(ctx, c, "the-code")
	if err != nil || g.Refresh != "refresh-1" || g.Person != "lead@example.com" {
		t.Fatalf("grant %+v %v", g, err)
	}
	pass, renewed, err := p.Pass(ctx, g, "agent-writer", "https://graph.example.com", []string{"Files.Read.All"})
	if err != nil || pass.Token != "pass-for-lead" || renewed.Refresh != "refresh-2" || pass.Until.IsZero() {
		t.Fatalf("pass %+v %+v %v", pass, renewed, err)
	}
	// The exchange token for the agent is kept.
	if _, _, err := p.Pass(ctx, renewed, "agent-writer", "https://graph.example.com", []string{"Files.Read.All"}); err != nil {
		t.Fatal(err)
	}
	exchanges := 0
	for _, f := range te.forms {
		if f.Get("grant_type") == "client_credentials" {
			exchanges++
		}
	}
	if exchanges != 1 {
		t.Errorf("%d exchange tokens asked", exchanges)
	}
}

func TestAGrantTakenBackOrAScopeNotConsentedAsksForConsentAgain(t *testing.T) {
	p, te := provider(t)
	ctx := context.Background()
	g := signin.Grant{Refresh: "refresh-1", Person: "lead@example.com"}
	if _, _, err := p.Pass(ctx, g, "agent-writer", "https://graph.example.com", []string{"Mail.Send"}); !errors.Is(err, signin.ErrConsent) {
		t.Fatalf("a scope not consented: %v", err)
	}
	te.revoked = true
	if _, _, err := p.Pass(ctx, g, "agent-writer", "https://graph.example.com", []string{"Files.Read.All"}); !errors.Is(err, signin.ErrConsent) {
		t.Fatalf("a grant taken back: %v", err)
	}
}
