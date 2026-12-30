package desk

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/program/programtest"
	"github.com/orchard-suite/graft/internal/runtime/claude"
)

func TestARunsGitIsToldToFetchTheForgeThroughTheGate(t *testing.T) {
	fx := newFixture(t)
	env := fx.d.gitEnv(nil, "s3cret", map[string]string{"FILES_URL": "x"})
	door := "http://127.0.0.1:1/forge/"
	if env["FILES_URL"] != "x" || env["GIT_CONFIG_COUNT"] != "2" || env["GIT_CONFIG_KEY_0"] != "url."+door+".insteadOf" || env["GIT_CONFIG_VALUE_0"] != fx.d.forgeBase() ||
		env["GIT_CONFIG_KEY_1"] != "http."+door+".extraHeader" || env["GIT_CONFIG_VALUE_1"] != "Authorization: Bearer s3cret" {
		t.Fatalf("env %v", env)
	}
	// A script that names the forge's own host still calls the gate.
	if env["GITLAB_API_HOST"] != "127.0.0.1:1" || env["GITLAB_HOST"] != "127.0.0.1:1" {
		t.Fatalf("glab calls %q at %q", env["GITLAB_API_HOST"], env["GITLAB_HOST"])
	}
}

// twoRepositories is the test program with a second repository, which no
// template here changes.
var twoRepositories = strings.Replace(testProgram, "- path: acme/api\n", "- path: acme/api\n- path: acme/web\n", 1)

// A conversation on a template that names repositories is lent a fetch, a
// push, and a landing on those alone; one on a template that names none,
// a session no conversation holds, and a repository its template does not
// name are lent nothing (ORC-0077 point 7).
func TestAConversationOnAChangeTemplateFetchesPushesAndLandsWithAProofAndNoOtherDoes(t *testing.T) {
	fx := newFixtureOf(t, twoRepositories)
	ctx := context.Background()
	realReleaseDamnit(t, fx)
	key, allowed := landingKey(t)
	fx.d.cfg.SigningKeyFile = key
	change := programtest.Template(t, strings.NewReplacer("name: brief-writer", "name: fixer", "model:", "repositories: [acme/api]\nmodel:").Replace(briefWriter), writerShelf)
	work := programtest.Template(t, briefWriter, writerShelf)
	hold(fx, &hosted{id: "c-change", person: "ana@example.com", template: change, box: &Box{}})
	hold(fx, &hosted{id: "c-work", person: "ana@example.com", template: work, box: &Box{}})

	if _, err := fx.d.Forge(ctx, "r1", "acme/api", "POST", "/git-upload-pack", ""); !errors.Is(err, ErrNoHandle) {
		t.Fatalf("a session no conversation holds: %v", err)
	}
	if _, err := fx.d.Forge(ctx, hostedSession+"c-gone", "acme/api", "POST", "/git-upload-pack", ""); !errors.Is(err, ErrNoHandle) {
		t.Fatalf("a conversation nothing hosts: %v", err)
	}
	for _, c := range [][3]string{{"GET", "/info/refs", "service=git-receive-pack"}, {"POST", "/git-receive-pack", ""}, {"POST", "/git-upload-pack", ""}} {
		_, err := fx.d.Forge(ctx, hostedSession+"c-change", "acme/web", c[0], c[1], c[2])
		var other *Refusal
		if !errors.As(err, &other) || other.Status != http.StatusForbidden || !strings.Contains(other.Why, "changes acme/api alone") {
			t.Fatalf("a repository the template does not name, %s %s: %v", c[0], c[1], err)
		}
		lent, err := fx.d.Forge(ctx, hostedSession+"c-change", "acme/api", c[0], c[1], c[2])
		if err != nil || !strings.HasPrefix(lent.Header.Get("Authorization"), "Basic ") {
			t.Fatalf("a change conversation's %s %s: %v", c[0], c[1], err)
		}
		_, err = fx.d.Forge(ctx, hostedSession+"c-work", "acme/api", c[0], c[1], c[2])
		var f *Refusal
		if !errors.As(err, &f) || !strings.Contains(f.Why, "grants no forge") {
			t.Fatalf("a work conversation's %s %s: %v", c[0], c[1], err)
		}
	}

	// release-damnit land signs its proof through the engine's agent, which
	// asks the gate; the sandbox holds the key's public half alone.
	gate := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		flags, _ := strconv.ParseUint(r.URL.Query().Get("flags"), 10, 32)
		sig, err := fx.d.Sign(r.Context(), strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), data, uint32(flags))
		if err != nil {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		_, _ = w.Write(sig)
	}))
	defer gate.Close()
	pairs, signer := fx.d.lentSigning()
	sockDir, err := os.MkdirTemp("/tmp", "gs")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)
	land := func(session, line string) (string, error) {
		sock, stop, err := claude.ServeSigner(filepath.Join(sockDir, strings.TrimPrefix(session, hostedSession)), session, &claude.Signer{URL: gate.URL, Key: signer.Key})
		if err != nil {
			t.Fatal(err)
		}
		defer stop()
		clone := filepath.Join(t.TempDir(), "clone")
		run(t, "", "git", "clone", "-q", fx.remote, clone)
		for _, kv := range append(pairs, [2]string{"user.name", "Graft"}, [2]string{"user.email", "graft@example.com"}) {
			run(t, clone, "git", "config", kv[0], kv[1])
		}
		write(t, clone, "a.txt", "one\n"+line+"\n")
		run(t, clone, "git", "commit", "-q", "-am", "fix: say "+line)
		cmd := exec.Command("release-damnit", "land")
		cmd.Dir = clone
		cmd.Env = append(os.Environ(), "SSH_AUTH_SOCK="+sock)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := land(hostedSession+"c-work", "two"); err == nil {
		t.Fatalf("a conversation whose template grants no forge landed with the gate's signature:\n%s", out)
	}
	if out, err := land(hostedSession+"c-change", "three"); err != nil {
		t.Fatalf("a change conversation did not land: %v\n%s", err, out)
	}
	ci := filepath.Join(t.TempDir(), "ci")
	run(t, "", "git", "clone", "-q", fx.remote, ci)
	if out := run(t, ci, "release-damnit", "verify", "--allowed-signers", allowed); !strings.Contains(out, "passed") {
		t.Fatalf("verify: %s", out)
	}
	if _, err := fx.d.signProof(signFor{Data: []byte("SSHSIG\x00\x00\x00\x03git")}); err == nil {
		t.Fatal("the gate signed something other than a landing proof")
	}
}

var (
	realOnce sync.Once
	realBin  string
	realErr  error
)

// realReleaseDamnit puts on the PATH the release-damnit the image bundles,
// at the version the Dockerfile pins, and makes the fixture's repository
// one that releases with it, with a check that also writes where it ran
// to the returned file.
func realReleaseDamnit(t *testing.T, fx *fixture) (runs string) {
	t.Helper()
	realOnce.Do(func() {
		var data []byte
		if data, realErr = os.ReadFile("../../Dockerfile"); realErr != nil {
			return
		}
		m := regexp.MustCompile(`(?m)^ARG RELEASE_DAMNIT_VERSION=(\S+)$`).FindSubmatch(data)
		if m == nil {
			realErr = os.ErrNotExist
			return
		}
		var dir string
		if dir, realErr = os.MkdirTemp("", "graft-release-damnit-"); realErr != nil {
			return
		}
		cmd := exec.Command("go", "install", "github.com/dsswift/release-damnit/cmd/release-damnit@v"+string(m[1]))
		cmd.Env = append(os.Environ(), "GOBIN="+dir)
		if out, err := cmd.CombinedOutput(); err != nil {
			realErr = err
			t.Logf("%s", out)
			return
		}
		realBin = dir
	})
	if realErr != nil {
		t.Fatalf("install the Dockerfile's release-damnit: %v", realErr)
	}
	t.Setenv("PATH", realBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	runs = filepath.Join(t.TempDir(), "runs")
	run(t, fx.seed, "git", "pull", "-q", "origin", "main")
	write(t, fx.seed, "release-please-config.json", `{"check": "pwd >> `+runs+` && make check", "packages": {".": {"component": "app"}}}`)
	write(t, fx.seed, "release-please-manifest.json", `{".": "1.0.0"}`)
	run(t, fx.seed, "git", "add", "-A")
	run(t, fx.seed, "git", "commit", "-q", "-m", "chore: release with release-damnit")
	run(t, fx.seed, "git", "push", "-q", "origin", "HEAD:main")
	return runs
}

// landingKey makes an SSH key for the runner and returns its private key
// file and an allowed signers file that lists it.
func landingKey(t *testing.T) (key, allowed string) {
	t.Helper()
	dir := t.TempDir()
	key = filepath.Join(dir, "landing")
	run(t, "", "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "graft", "-f", key)
	fp := strings.Fields(run(t, "", "ssh-keygen", "-l", "-E", "sha256", "-f", key))[1]
	pub, err := os.ReadFile(key + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	allowed = filepath.Join(dir, "allowed_signers")
	write(t, dir, "allowed_signers", fp+` namespaces="release-damnit-landing" `+strings.TrimSpace(string(pub))+"\n")
	return key, allowed
}

// A person's conversation that wrote its commits under Graft's name would
// read at the forge as no one's work; a job has no person to write as.
func TestAPersonsConversationCommitsAsThem(t *testing.T) {
	fx := newFixture(t)
	for _, c := range []struct {
		name string
		job  bool
		want program.Committer
	}{
		{"Ana  Reyes\n", false, program.Committer{Name: "Ana Reyes", Email: "ana@example.com"}},
		{"Ana Reyes", true, fx.d.prog.Committer},
		{"", false, fx.d.prog.Committer},
	} {
		if got := fx.d.commitsAs("ana@example.com", c.name, c.job); got != c.want {
			t.Errorf("name %q, job %v: commits as %+v, want %+v", c.name, c.job, got, c.want)
		}
	}
}
