package entra

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/orchard-suite/graft/internal/azure"
	"github.com/orchard-suite/graft/internal/signin"
)

// tenant is a stand-in for the provider's token endpoint: it answers the
// agent on-behalf-of flow's three steps, and checks each one's form.
type tenant struct {
	mu      sync.Mutex
	forms   []url.Values
	revoked bool
	// away counts the calls to another tenant, which keeps out who shut
	// says.
	away int
	shut bool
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
	away := r.URL.Path == "/tenant-2/oauth2/v2.0/token"
	if away {
		te.mu.Lock()
		te.away++
		te.mu.Unlock()
	}
	if !away && r.URL.Path != "/tenant-1/oauth2/v2.0/token" {
		fail("invalid_request")
		return
	}
	// The pod's managed identity trades the pod's token for its own.
	if f.Get("client_id") == "mi-1" {
		if f.Get("grant_type") != "client_credentials" || f.Get("client_assertion") != "pod-token" || f.Get("scope") != exchangeScope {
			fail("invalid_client")
			return
		}
		fmt.Fprint(w, `{"access_token":"mi-token","expires_in":3600}`)
		return
	}
	// The blueprint and the client trust only the pod's own token: one got
	// through a federated credential is no app's assertion.
	if f.Get("client_assertion") == "mi-token" {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error":"invalid_client","error_codes":[700231]}`)
		return
	}
	as := func(app string) bool {
		return f.Get("client_id") == app && f.Get("client_assertion") == "pod-token" && f.Get("client_assertion_type") == jwtBearer
	}
	blueprint, client := as("blueprint-1"), as("client-1")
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
		if away && te.shut {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":"invalid_grant","suberror":"consent_required","error_codes":[65001]}`)
			return
		}
		if revoked || !strings.HasPrefix(f.Get("refresh_token"), "refresh-") {
			fail("invalid_grant")
			return
		}
		fmt.Fprint(w, `{"access_token":"user-2","refresh_token":"refresh-2","expires_in":3600}`)
	case "client_credentials":
		if !blueprint || f.Get("fmi_path") != map[bool]string{false: "agent-writer", true: "agent-away"}[away] || f.Get("scope") != exchangeScope {
			fail("unauthorized_client")
			return
		}
		fmt.Fprint(w, `{"access_token":"t1","expires_in":3600}`)
	case "urn:ietf:params:oauth:grant-type:jwt-bearer":
		if f.Get("client_id") != map[bool]string{false: "agent-writer", true: "agent-away"}[away] || f.Get("client_assertion") != "t1" || f.Get("assertion") != "user-2" || f.Get("requested_token_use") != "on_behalf_of" {
			fail("invalid_grant")
			return
		}
		switch f.Get("scope") {
		case "https://graph.example.com/Files.Read.All":
		case "https://graph.example.com/Sites.Read.All":
			// Conditional access asks the person to sign in again.
			fail("interaction_required")
			return
		default:
			// A scope no admin granted the agent, as Entra says it (AADSTS65001).
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":"invalid_grant","suberror":"consent_required","error_codes":[65001]}`)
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
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte("pod-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w := &azure.Workload{TenantID: "tenant-1", ClientID: "mi-1", TokenFile: file, Authority: srv.URL + "/"}
	return FromWorkload(w, "tenant-1", srv.URL, "blueprint-1", "client-1", "api://blueprint-1/access_as_user"), te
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
		!strings.Contains(q.Query().Get("scope"), "offline_access") || q.Query().Get("redirect_uri") != c.Redirect || q.Query().Has("prompt") {
		t.Fatalf("consent url %s", u)
	}
	// The hub's silent pass asks Entra to show nothing (GRF-5013).
	silent := c
	silent.Silent = true
	if u, _ := p.ConsentURL(silent); !strings.Contains(u, "prompt=none") {
		t.Fatalf("silent consent url %s", u)
	}
	g, err := p.Redeem(ctx, c, "the-code")
	if err != nil || g.Refresh != "refresh-1" || g.Person != "lead@example.com" {
		t.Fatalf("grant %+v %v", g, err)
	}
	pass, renewed, err := p.Pass(ctx, g, signin.Agent{ID: "agent-writer"}, "https://graph.example.com", []string{"Files.Read.All"})
	if err != nil || pass.Token != "pass-for-lead" || renewed.Refresh != "refresh-2" || pass.Until.IsZero() {
		t.Fatalf("pass %+v %+v %v", pass, renewed, err)
	}
	// The exchange token for the agent is kept.
	if _, _, err := p.Pass(ctx, renewed, signin.Agent{ID: "agent-writer"}, "https://graph.example.com", []string{"Files.Read.All"}); err != nil {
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

func TestAGrantTakenBackOrAChallengeAsksForConsentAgain(t *testing.T) {
	p, te := provider(t)
	ctx := context.Background()
	g := signin.Grant{Refresh: "refresh-1", Person: "lead@example.com"}
	if _, _, err := p.Pass(ctx, g, signin.Agent{ID: "agent-writer"}, "https://graph.example.com", []string{"Sites.Read.All"}); !errors.Is(err, signin.ErrConsent) {
		t.Fatalf("a challenge the person meets: %v", err)
	}
	te.revoked = true
	if _, _, err := p.Pass(ctx, g, signin.Agent{ID: "agent-writer"}, "https://graph.example.com", []string{"Files.Read.All"}); !errors.Is(err, signin.ErrConsent) {
		t.Fatalf("a grant taken back: %v", err)
	}
}

func TestAScopeNoAdminGrantedTheAgentKeepsThePersonsGrant(t *testing.T) {
	p, _ := provider(t)
	g := signin.Grant{Refresh: "refresh-1", Person: "lead@example.com"}
	_, _, err := p.Pass(context.Background(), g, signin.Agent{ID: "agent-writer"}, "https://graph.example.com", []string{"Mail.Send"})
	if !errors.Is(err, signin.ErrNotGranted) || errors.Is(err, signin.ErrConsent) {
		t.Fatalf("a scope the agent was not granted: %v", err)
	}
	if !strings.Contains(err.Error(), "agent-writer for Mail.Send") {
		t.Fatalf("the refusal names neither the agent nor its scopes: %v", err)
	}
}

// A pass in another tenant is made there, all three steps, from the grant
// the person gave at home, which stays as it was. A person that tenant
// keeps out is not granted there: they are never sent to consent again,
// which would drop the grant their home tools stand on.
func TestAPassInAnotherTenantIsMadeThereAndLeavesTheHomeGrantAlone(t *testing.T) {
	p, te := provider(t)
	ctx := context.Background()
	g := signin.Grant{Refresh: "refresh-1", Person: "lead@example.com"}
	there := signin.Agent{ID: "agent-away", Tenant: "tenant-2"}
	pass, after, err := p.Pass(ctx, g, there, "https://graph.example.com", []string{"Files.Read.All"})
	if err != nil || pass.Token != "pass-for-lead" || after != g || te.away != 3 || len(te.forms) != 3 {
		t.Fatalf("%+v %+v %v, %d of %d calls there", pass, after, err, te.away, len(te.forms))
	}
	for _, scope := range []string{"Sites.Read.All", "Mail.Send"} {
		if _, after, err := p.Pass(ctx, g, there, "https://graph.example.com", []string{scope}); !errors.Is(err, signin.ErrNotGranted) || errors.Is(err, signin.ErrConsent) || after != g {
			t.Fatalf("%s: %v", scope, err)
		}
	}
	te.shut = true
	if _, after, err := p.Pass(ctx, g, there, "https://graph.example.com", []string{"Files.Read.All"}); !errors.Is(err, signin.ErrNotGranted) || errors.Is(err, signin.ErrConsent) || after != g {
		t.Fatalf("a person kept out: %v", err)
	}
}
