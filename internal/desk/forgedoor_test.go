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
	"strconv"
	"strings"
	"testing"

	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/runtime/claude"
	"github.com/orchard-suite/graft/internal/store"
)

func TestAWorkingRunFetchesItsProgramsRepositoriesAndNeverPushes(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	r := &store.Request{ID: store.NewID(), Person: "lead@example.com", Repo: "acme/api"}
	if err := fx.st.Create(ctx, r); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.d.Forge(ctx, r.ID, "acme/api", "POST", "/git-upload-pack", ""); !errors.Is(err, ErrNoHandle) {
		t.Fatalf("a request no agent works: %v", err)
	}
	r.State = store.StateBuilding
	if err := fx.st.Save(ctx, r); err != nil {
		t.Fatal(err)
	}
	lent, err := fx.d.Forge(ctx, r.ID, "acme/api", "GET", "/info/refs", "service=git-upload-pack")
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
		_, err := fx.d.Forge(ctx, r.ID, repo, c[0], c[1], c[2])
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
	env := fx.d.forgeEnv(fx.d.secret(r), map[string]string{"FILES_URL": "x"})
	door := "http://127.0.0.1:1/forge/"
	if env["FILES_URL"] != "x" || env["GIT_CONFIG_COUNT"] != "2" || env["GIT_CONFIG_KEY_0"] != "url."+door+".insteadOf" || env["GIT_CONFIG_VALUE_0"] != fx.d.forgeBase() ||
		env["GIT_CONFIG_KEY_1"] != "http."+door+".extraHeader" || env["GIT_CONFIG_VALUE_1"] != "Authorization: Bearer s3cret" {
		t.Fatalf("env %v", env)
	}
}

func TestAConversationOnAChangeTemplateFetchesPushesAndSignsItsProofAndNoOtherDoes(t *testing.T) {
	keygen, err := exec.LookPath("ssh-keygen")
	if err != nil {
		t.Skip("no ssh-keygen")
	}
	fx := newFixture(t)
	ctx := context.Background()
	keyDir := t.TempDir()
	key := filepath.Join(keyDir, "landing")
	if out, err := exec.Command(keygen, "-q", "-t", "ed25519", "-N", "", "-C", "graft", "-f", key).CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen: %v\n%s", err, out)
	}
	fx.d.cfg.SigningKeyFile = key
	change, err := program.ParseTemplate([]byte(strings.NewReplacer("name: brief-writer", "name: fixer", "discipline: work", "discipline: change").Replace(briefWriter)))
	if err != nil {
		t.Fatal(err)
	}
	work, err := program.ParseTemplate([]byte(briefWriter))
	if err != nil {
		t.Fatal(err)
	}
	fx.d.hosted["c-change"] = &hosted{id: "c-change", person: "ana@example.com", template: change, box: &Box{}}
	fx.d.hosted["c-work"] = &hosted{id: "c-work", person: "ana@example.com", template: work, box: &Box{}}

	for _, c := range [][3]string{{"GET", "/info/refs", "service=git-receive-pack"}, {"POST", "/git-receive-pack", ""}, {"POST", "/git-upload-pack", ""}} {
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

	// ssh-keygen signs through the engine's agent, which asks the gate.
	gate := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		flags, _ := strconv.ParseUint(r.URL.Query().Get("flags"), 10, 32)
		sig, err := fx.d.Sign(r.Context(), r.Header.Get("Authorization")[len("Bearer "):], data, uint32(flags))
		if err != nil {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		_, _ = w.Write(sig)
	}))
	defer gate.Close()
	_, signer := fx.d.lentSigning()
	sockDir, err := os.MkdirTemp("/tmp", "gs")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)
	pub := filepath.Join(keyDir, "lent.pub")
	if err := os.WriteFile(pub, []byte(signer.Key+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sign := func(session, namespace string) (string, error) {
		sock, stop, err := claude.ServeSigner(filepath.Join(sockDir, session), session, &claude.Signer{URL: gate.URL, Key: signer.Key})
		if err != nil {
			t.Fatal(err)
		}
		defer stop()
		cmd := exec.Command(keygen, "-Y", "sign", "-f", pub, "-n", namespace)
		cmd.Env = append(os.Environ(), "SSH_AUTH_SOCK="+sock)
		cmd.Stdin = strings.NewReader("release-damnit landing proof v1\n")
		out, err := cmd.Output()
		return string(out), err
	}
	sig, err := sign(hostedSession+"c-change", proofNamespace)
	if err != nil {
		t.Fatalf("a change conversation's proof was not signed: %v", err)
	}
	signers := filepath.Join(keyDir, "allowed")
	sigFile := filepath.Join(keyDir, "proof.sig")
	_ = os.WriteFile(signers, []byte("graft namespaces=\""+proofNamespace+"\" "+signer.Key+"\n"), 0o600)
	_ = os.WriteFile(sigFile, []byte(sig), 0o600)
	verify := exec.Command(keygen, "-Y", "verify", "-f", signers, "-I", "graft", "-n", proofNamespace, "-s", sigFile)
	verify.Stdin = strings.NewReader("release-damnit landing proof v1\n")
	if out, err := verify.CombinedOutput(); err != nil {
		t.Fatalf("the lent signature does not verify: %v\n%s", err, out)
	}
	if _, err := sign(hostedSession+"c-change", "git"); err == nil {
		t.Fatal("the gate signed something other than a landing proof")
	}
	if _, err := sign(hostedSession+"c-work", proofNamespace); err == nil {
		t.Fatal("the gate signed for a conversation whose template grants no forge")
	}
}
