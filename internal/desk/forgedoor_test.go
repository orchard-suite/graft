package desk

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/orchard-suite/graft/internal/store"
)

func TestAWorkingRunFetchesItsProgramsRepositoriesAndNeverPushes(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	r := &store.Request{ID: store.NewID(), Person: "lead@example.com", Repo: "acme/api"}
	if err := fx.st.Create(ctx, r); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.d.ForgeRead(ctx, r.ID, "acme/api", "POST", "/git-upload-pack", ""); !errors.Is(err, ErrNoHandle) {
		t.Fatalf("a request no agent works: %v", err)
	}
	r.State = store.StateBuilding
	if err := fx.st.Save(ctx, r); err != nil {
		t.Fatal(err)
	}
	lent, err := fx.d.ForgeRead(ctx, r.ID, "acme/api", "GET", "/info/refs", "service=git-upload-pack")
	if err != nil || lent.Target.String() != fx.remote+"/info/refs?service=git-upload-pack" || !strings.HasPrefix(lent.Header.Get("Authorization"), "Basic ") {
		t.Fatalf("a fetch: %+v, %v", lent, err)
	}
	for name, c := range map[string][3]string{
		"a push's refs":                 {"GET", "/info/refs", "service=git-receive-pack"},
		"a push":                        {"POST", "/git-receive-pack", ""},
		"a repository it does not name": {"POST", "/git-upload-pack", "other"},
	} {
		repo := "acme/api"
		if c[2] == "other" {
			repo, c[2] = "acme/other", ""
		}
		_, err := fx.d.ForgeRead(ctx, r.ID, repo, c[0], c[1], c[2])
		var f *Refusal
		if !errors.As(err, &f) || (f.Status != http.StatusForbidden && f.Status != http.StatusNotFound) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestARunsGitIsToldToFetchTheForgeThroughTheGate(t *testing.T) {
	fx := newFixture(t)
	r := &store.Request{ID: "r1"}
	fx.d.secrets[r.ID] = "s3cret"
	env := fx.d.forgeEnv(r, map[string]string{"FILES_URL": "x"})
	door := "http://127.0.0.1:1/forge/"
	if env["FILES_URL"] != "x" || env["GIT_CONFIG_COUNT"] != "2" || env["GIT_CONFIG_KEY_0"] != "url."+door+".insteadOf" || env["GIT_CONFIG_VALUE_0"] != fx.d.forgeBase() ||
		env["GIT_CONFIG_KEY_1"] != "http."+door+".extraHeader" || env["GIT_CONFIG_VALUE_1"] != "Authorization: Bearer s3cret" {
		t.Fatalf("env %v", env)
	}
}
