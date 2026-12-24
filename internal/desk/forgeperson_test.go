package desk

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/orchard-suite/graft/internal/seal"
	"github.com/orchard-suite/graft/internal/signin"
)

// ownedProgram names the estate's owner at the forge, and withholds one
// repository under it and every one whose name starts lz-.
var ownedProgram = strings.Replace(twoRepositories, "url: https://gitlab.example.com }", "url: https://gitlab.example.com, owners: [acme], withheld: [acme/vault, \"acme/lz-*\"] }", 1)

// A conversation whose template holds a forge tool fetches and pushes
// every repository under the program's owners as its person, once they
// signed in at the forge on Graft's page: never before, never as anyone
// who did not ask, never one the program withholds, and never one under
// an owner it does not name.
func TestAConversationWithAForgeToolReachesTheProgramsRepositoriesAsItsPerson(t *testing.T) {
	fx := newFixtureOf(t, ownedProgram)
	ctx := context.Background()
	key := filepath.Join(t.TempDir(), "seal")
	if err := os.WriteFile(key, []byte(strings.Repeat("ab", 32)), 0o600); err != nil {
		t.Fatal(err)
	}
	sealer, err := seal.FromFile(key)
	if err != nil {
		t.Fatal(err)
	}
	forge := &signin.Fake{}
	fx.d.forgeSignIn, fx.d.sealer = forge, sealer
	mine := writerWith(t, "forge", "use", "- { id: forge, authority: forge, description: Git as you., serve: {}, levels: [{ name: use, changes: true }] }")
	hold(fx, &hosted{id: "c-mine", person: "ana@example.com", template: mine, box: &Box{}})
	push := func(repo string) (*Lent, error) {
		return fx.d.Forge(ctx, hostedSession+"c-mine", repo, "POST", "/git-receive-pack", "")
	}
	connect := func() string {
		u, err := fx.d.ForgeConnect(ctx, "ana@example.com")
		if err != nil {
			t.Fatal(err)
		}
		parsed, _ := url.Parse(u)
		if parsed.Query().Get("redirect_uri") != fx.d.cfg.PublicURL+"/api/forge/callback" {
			t.Fatalf("the forge sends the person back elsewhere: %s", u)
		}
		return parsed.Query().Get("state")
	}

	var refused *Refusal
	if _, err := push("acme/web"); !errors.As(err, &refused) || refused.Status != http.StatusForbidden || !strings.Contains(refused.Why, "/api/forge/connect") {
		t.Fatalf("before the person signed in at the forge: %v", err)
	}
	if err := fx.d.ForgeConnected(ctx, "bo@example.com", connect(), "code:bo-at-forge"); !errors.Is(err, ErrConsentRefused) {
		t.Fatalf("somebody else came back with the person's sign-in: %v", err)
	}
	if _, err := fx.d.Consented(ctx, connect(), "code:ana@example.com"); !errors.Is(err, ErrConsentRefused) {
		t.Fatalf("the estate's sign-in took the forge's: %v", err)
	}
	if err := fx.d.ForgeConnected(ctx, "Ana@example.com", connect(), "code:ana-at-forge"); err != nil {
		t.Fatal(err)
	}
	if g, _ := fx.st.Grant(ctx, "ana@example.com", estateProvider); g != nil {
		t.Fatal("the forge's grant was kept as the estate's")
	}

	for _, repo := range []string{"acme/web", "acme/api", "acme/billing", "ACME/Platform/Ledger", "acme/lz", "acme/platform/lz-east"} {
		lent, err := push(repo)
		if err != nil {
			t.Fatalf("%s: %v", repo, err)
		}
		raw, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(lent.Header.Get("Authorization"), "Basic "))
		if !strings.HasPrefix(string(raw), "oauth2:pass-") {
			t.Fatalf("%s was lent %q, not the person's pass", repo, raw)
		}
	}
	if _, err := push("elsewhere/repo"); !errors.As(err, &refused) || refused.Status != http.StatusNotFound {
		t.Fatalf("a repository under no owner the program names: %v", err)
	}
	for _, repo := range []string{"acme/vault", "acme/vault/keys", "acme/lz-east", "ACME/LZ-West/state"} {
		if _, err := push(repo); !errors.As(err, &refused) || refused.Status != http.StatusForbidden || !strings.Contains(refused.Why, "withholds") {
			t.Fatalf("%s, which the program withholds: %v", repo, err)
		}
	}

	// The person takes it back at the forge: their grant is forgotten, and
	// the next push asks them to sign in again.
	forge.Revoke("ana-at-forge")
	fx.d.forgePasses = map[string]signin.Pass{}
	if _, err := push("acme/web"); !errors.As(err, &refused) || !strings.Contains(refused.Why, "/api/forge/connect") {
		t.Fatalf("after the person took it back: %v", err)
	}
	if g, _ := fx.st.Grant(ctx, "ana@example.com", forgeProvider); g != nil {
		t.Fatal("a grant taken back was kept")
	}
}
