package desk

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/orchard-suite/graft/internal/program"
)

// git in the sandbox is pointed at a tool's address on the gate for each
// address the tool names, and is lent the person's own pass there: the
// fetch at any level, and the push only at one that changes.
func TestGitReachesAToolsRepositoriesAsThePersonAndPushesOnlyAtALevelThatChanges(t *testing.T) {
	fx, p := servedFixture(t)
	ctx := context.Background()
	tmpl := fx.d.prog.Agents[0]
	tool := tmpl.Tool("files")
	tool.Paths, tool.Changes = []string{"/acme/"}, false
	tool.Serve = &program.Serve{Git: []string{"https://repos.example.com/acme/", "https://acme@repos.example.com/acme/"}}
	start := func() (map[string]string, string) {
		s := fx.d.runnerStart("c1", "lead@example.com", "Ana Reyes", "s3cret", tmpl, "", "", "", "", nil, false)
		git := map[string]string{}
		for k, name := range s.Env {
			if i, ok := strings.CutPrefix(k, "GIT_CONFIG_KEY_"); ok {
				git[name] += s.Env["GIT_CONFIG_VALUE_"+i] + "\n"
			}
		}
		return git, s.Instructions
	}
	at := ServedURL(fx.d.cfg.HandleURL, "files") + "/"
	git, told := start()
	if got := git["url."+at+"acme/.insteadOf"]; !strings.Contains(got, "https://repos.example.com/acme/\n") || !strings.Contains(got, "https://acme@repos.example.com/acme/\n") {
		t.Fatalf("git reads the tool's addresses as %q", git)
	}
	if git["http."+at+".extraHeader"] != "Authorization: Bearer s3cret\n" || !strings.Contains(told, "the gate refuses a push") {
		t.Fatalf("git calls the gate with %q, told %q", git, told)
	}

	const repo = "/acme/Shop Front/_git/api"
	session := hostOn(fx, "c1", nil)
	for _, c := range []struct{ method, at, query string }{
		{"GET", repo + "/info/refs", "service=git-upload-pack"},
		{"POST", repo + "/git-upload-pack", ""},
	} {
		lent, err := fx.d.Lend(ctx, session, "files", c.method, c.at, c.query)
		if err != nil || !strings.HasPrefix(lent.Target.String(), p.url+"/acme/Shop%20Front/_git/api/") || !strings.HasPrefix(lent.Header.Get("Authorization"), "Bearer ") {
			t.Fatalf("a fetch, %s %s: %+v %v", c.method, c.at, lent, err)
		}
	}
	push := []struct{ method, at, query string }{
		{"GET", repo + "/info/refs", "service=git-receive-pack"},
		{"POST", repo + "/git-receive-pack", ""},
	}
	var refused *Refusal
	for _, c := range push {
		if _, err := fx.d.Lend(ctx, session, "files", c.method, c.at, c.query); !errors.As(err, &refused) || !strings.Contains(refused.Why, "work item") {
			t.Fatalf("a push at a level that reads, %s: %v", c.at, err)
		}
	}
	if _, err := fx.d.Lend(ctx, session, "files", "GET", "/other/_git/api/info/refs", "service=git-upload-pack"); !errors.As(err, &refused) {
		t.Fatalf("a repository outside the tool's paths: %v", err)
	}

	tool.Changes = true
	session = hostOn(fx, "c2", nil)
	for _, c := range push {
		if _, err := fx.d.Lend(ctx, session, "files", c.method, c.at, c.query); err != nil {
			t.Fatalf("a push at a level that changes, %s: %v", c.at, err)
		}
	}
	if git, told := start(); git["user.email"] != "lead@example.com\n" || git["user.name"] != "Ana Reyes\n" || !strings.Contains(told, "commit and push as your person") {
		t.Fatalf("it commits as %q, told %q", git, told)
	}
}
