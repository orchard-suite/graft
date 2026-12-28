package desk

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/orchard-suite/graft/internal/forge/gitlab"
	"github.com/orchard-suite/graft/internal/seal"
	"github.com/orchard-suite/graft/internal/signin"
)

// The forge's API holds what git does not: secrets a maintainer may read,
// and acts past a push. The gate lends a list of it, as the person, and to
// a chat that only reads, the reads alone.
func TestTheForgesAPILendsAListAndNeverASecretASettingOrAnotherOwnersProject(t *testing.T) {
	forge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		paths := map[string]string{"/api/v4/projects/7": "acme/web", "/api/v4/projects/8": "elsewhere/repo"}
		if p := paths[r.URL.Path]; p != "" && strings.HasPrefix(r.Header.Get("Authorization"), "Bearer pass-") {
			_, _ = io.WriteString(w, `{"path_with_namespace":"`+p+`"}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer forge.Close()
	fx := newFixtureOf(t, strings.Replace(ownedProgram, "https://gitlab.example.com", forge.URL, 1))
	ctx := context.Background()
	key := filepath.Join(t.TempDir(), "seal")
	if err := os.WriteFile(key, []byte(strings.Repeat("ab", 32)), 0o600); err != nil {
		t.Fatal(err)
	}
	sealer, err := seal.FromFile(key)
	if err != nil {
		t.Fatal(err)
	}
	fx.d.forgeSignIn, fx.d.sealer, fx.d.forge = &signin.Fake{}, sealer, gitlab.New(forge.URL, nil)
	line := "- { id: forge, authority: forge, description: Git as you., serve: {}, levels: [{ name: read }, { name: use, changes: true }] }"
	hold(fx, &hosted{id: "c-builds", person: "ana@example.com", template: writerWith(t, "forge", "use", line), box: &Box{}})
	hold(fx, &hosted{id: "c-chat", person: "ana@example.com", template: writerWith(t, "forge", "read", line), box: &Box{}})
	call := func(c, method, at string) (*Lent, error) { return fx.d.ForgeAPI(ctx, hostedSession+c, method, at, "") }

	var refused *Refusal
	if _, err := call("c-chat", "GET", "projects/acme%2Fweb"); !errors.As(err, &refused) || !strings.Contains(refused.Why, ForgeConnectPath) {
		t.Fatalf("before the person signed in: %v", err)
	}
	if err := fx.d.keepGrant(ctx, "ana@example.com", forgeProvider, signin.Grant{Person: "ana-at-forge", Refresh: "ana-at-forge"}); err != nil {
		t.Fatal(err)
	}

	for at, want := range map[string]string{
		"projects/acme%2Fweb":                                   "projects/acme%2Fweb",
		"projects/forge%2Facme%2Fweb/pipelines/9/jobs":          "projects/acme%2Fweb/pipelines/9/jobs",
		"projects/7/jobs/3/trace":                               "projects/acme%2Fweb/jobs/3/trace",
		"projects/acme%2Flz-east/repository/files/a%2Fb.tf/raw": "projects/acme%2Flz-east/repository/files/a%2Fb.tf/raw",
		"groups/acme/projects":                                  "groups/acme/projects",
		"user":                                                  "user",
	} {
		lent, err := call("c-chat", "GET", at)
		if err != nil {
			t.Fatalf("a chat reads %s: %v", at, err)
		}
		if got := lent.Target.EscapedPath(); got != ForgeAPIPath+want || !strings.HasPrefix(lent.Header.Get("Authorization"), "Bearer pass-") {
			t.Fatalf("%s was lent %s with %q", at, got, lent.Header.Get("Authorization"))
		}
	}
	for _, at := range []string{
		"projects/acme%2Fweb/variables", "projects/acme%2Fweb/pipelines/9/variables", "projects/acme%2Fweb/access_tokens",
		"projects/acme%2Fweb/deploy_keys", "projects/acme%2Fweb/hooks", "projects/acme%2Fweb/runners", "projects/acme%2Fweb/triggers",
		"projects/acme%2Fweb/repository/../variables", "projects/acme%2Fweb/repository/%2e%2e/variables", "projects/acme%2Fweb/repository/files/%252e%252e%252fvariables",
		"projects/acme%2Fweb%2F..%2F..%2Felsewhere%2Frepo", "projects/8/pipelines", "projects/elsewhere%2Frepo", "projects/99",
		"groups/acme/variables", "groups/elsewhere/projects", "personal_access_tokens", "admin/ci/variables", "projects",
	} {
		if _, err := call("c-builds", "GET", at); !errors.As(err, &refused) {
			t.Errorf("GET %s: %v, want a refusal", at, err)
		}
	}

	acts := [][2]string{{"POST", "merge_requests"}, {"PUT", "merge_requests/3"}, {"POST", "pipelines/9/retry"}, {"POST", "jobs/3/cancel"}}
	for _, a := range acts {
		if _, err := call("c-builds", a[0], "projects/acme%2Fweb/"+a[1]); err != nil {
			t.Errorf("a builder's %v: %v", a, err)
		}
		if _, err := call("c-chat", a[0], "projects/acme%2Fweb/"+a[1]); !errors.As(err, &refused) || !strings.Contains(refused.Why, "work item") {
			t.Errorf("a chat's %v: %v", a, err)
		}
		if _, err := call("c-builds", a[0], "projects/acme%2Flz-east/"+a[1]); !errors.As(err, &refused) || !strings.Contains(refused.Why, "withholds") {
			t.Errorf("%v on a withheld repository: %v", a, err)
		}
	}
	for _, a := range [][2]string{{"POST", "pipeline"}, {"POST", "jobs/3/play"}, {"PUT", "merge_requests/3/merge"}, {"DELETE", "pipelines/9"}, {"PUT", ""}, {"POST", "repository/commits"}, {"POST", "releases"}} {
		if _, err := call("c-builds", a[0], strings.TrimSuffix("projects/acme%2Fweb/"+a[1], "/")); !errors.As(err, &refused) {
			t.Errorf("%v was lent: %v", a, err)
		}
	}
}

// A project the forge describes to its maintainer carries a token that
// registers a runner, which no sandbox may hold; and a sign-in given
// before the API was lent says how to mend itself.
func TestAnAnswerOfTheForgesAPICarriesNoRunnersTokenAndSaysHowToSignInAgain(t *testing.T) {
	fx := newFixture(t)
	answer := func(status int, describes bool, body string) string {
		resp := &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
		if err := fx.d.apiAnswer(resp, describes); err != nil {
			t.Fatal(err)
		}
		out, _ := io.ReadAll(resp.Body)
		return string(out)
	}
	if got := answer(200, true, `[{"id":12345678901234567890,"runners_token":"s3cret","forked_from_project":{"runners_token":"s3cret"}}]`); strings.Contains(got, "s3cret") || !strings.Contains(got, "12345678901234567890") {
		t.Fatalf("a project: %s", got)
	}
	if got := answer(403, false, `{"error":"insufficient_scope"}`); !strings.Contains(got, ForgeConnectPath) {
		t.Fatalf("a sign-in that lends no API: %s", got)
	}
}
