package web

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/orchard-suite/graft/internal/desk"
	"github.com/orchard-suite/graft/internal/program"
)

// servedSite is a handle port whose served tool leads to product.
func servedSite(t *testing.T, product http.HandlerFunc) (*httptest.Server, *[]*http.Request) {
	t.Helper()
	var got []*http.Request
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Clone(r.Context()))
		product(w, r)
	}))
	t.Cleanup(up.Close)
	prog, err := program.Parse([]byte(file))
	if err != nil {
		t.Fatal(err)
	}
	fd := &fakeDesk{product: up.URL}
	gate := httptest.NewServer(New(nil, fd, prog, discard, "test", "https://graft.example.com").Handle())
	t.Cleanup(gate.Close)
	return gate, &got
}

func TestAPlainClientReachesAServedToolWithItsAuthorityAndNoneOfItsOwn(t *testing.T) {
	gate, got := servedSite(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Set-Cookie", "session=the-persons")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	req, _ := http.NewRequest("POST", gate.URL+"/serve/files/v1/mcp?x=1", strings.NewReader(`{"jsonrpc":"2.0"}`))
	req.Header.Set("Authorization", "Bearer live-secret")
	req.Header.Set("Cookie", "a=b")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Set-Cookie") != "" {
		t.Fatalf("answer %d, cookie %q", resp.StatusCode, resp.Header.Get("Set-Cookie"))
	}
	if len(*got) != 1 {
		t.Fatalf("calls that reached the product: %d", len(*got))
	}
	r := (*got)[0]
	if r.URL.Path != "/v1/mcp" || r.URL.RawQuery != "x=1" || r.Header.Get("Authorization") != "Bearer the-persons-pass" || r.Header.Get("Cookie") != "" {
		t.Fatalf("the product got %s %s?%s, authorization %q, cookie %q", r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization"), r.Header.Get("Cookie"))
	}
}

func TestAServedCallOutsideItsSessionOrGrantNeverLeaves(t *testing.T) {
	gate, got := servedSite(t, func(w http.ResponseWriter, r *http.Request) {})
	for name, c := range map[string]struct {
		path, secret string
		want         int
	}{
		"no secret from an unbound address":  {"/serve/files/v1/mcp", "", http.StatusUnauthorized},
		"a secret no session holds":          {"/serve/files/v1/mcp", "nope", http.StatusUnauthorized},
		"a tool the template does not serve": {"/serve/tidy/v1/mcp", "live-secret", http.StatusNotFound},
		"a path outside the tool's paths":    {"/serve/files/admin", "live-secret", http.StatusForbidden},
	} {
		req, _ := http.NewRequest("GET", gate.URL+c.path, nil)
		if c.secret != "" {
			req.Header.Set("Authorization", "Bearer "+c.secret)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != c.want {
			t.Errorf("%s: %d, want %d", name, resp.StatusCode, c.want)
		}
	}
	if len(*got) != 0 {
		t.Fatalf("calls that reached the product: %d", len(*got))
	}
}

func TestAServedAnswerStreamsBackAsItIsWritten(t *testing.T) {
	next := make(chan struct{})
	gate, _ := servedSite(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: one\n\n"))
		w.(http.Flusher).Flush()
		<-next
		_, _ = w.Write([]byte("data: two\n\n"))
	})
	req, _ := http.NewRequest("GET", gate.URL+"/serve/files/v1/events", nil)
	req.Header.Set("Authorization", "Bearer live-secret")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	lines := bufio.NewReader(resp.Body)
	// The first event arrives while the product still holds the second.
	if first, err := lines.ReadString('\n'); err != nil || first != "data: one\n" {
		t.Fatalf("first event %q, %v", first, err)
	}
	close(next)
	_, _ = lines.ReadString('\n')
	if second, err := lines.ReadString('\n'); err != nil || second != "data: two\n" {
		t.Fatalf("second event %q, %v", second, err)
	}
}

func TestTheForgeDoorLendsTheForgesAuthorityToAProgramRepository(t *testing.T) {
	gate, got := servedSite(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("refs")) })
	for path, want := range map[string]int{
		"/forge/acme/api.git/info/refs?service=git-upload-pack": http.StatusOK,
		"/forge/acme/api/info/refs?service=git-upload-pack":     http.StatusOK,
		"/forge/acme/other.git/info/refs":                       http.StatusForbidden,
		"/forge/acme/other/info/refs":                           http.StatusForbidden,
		"/forge/acme/api":                                       http.StatusNotFound,
	} {
		req, _ := http.NewRequest("GET", gate.URL+path, nil)
		req.Header.Set("Authorization", "Bearer live-secret")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%s: %d, want %d", path, resp.StatusCode, want)
		}
	}
	if len(*got) != 2 {
		t.Fatalf("the forge got %d calls", len(*got))
	}
	for _, r := range *got {
		if r.Header.Get("Authorization") != "Basic Zm9yZ2U=" || r.URL.Path != "/acme/api.git/info/refs" {
			t.Fatalf("the forge got %s with %q", r.URL.Path, r.Header.Get("Authorization"))
		}
	}
}

// glab calls the forge's API at the gate with the session's secret where
// its token goes: the forge gets the person's sign-in, and never the
// secret or a header that renames the call.
func TestTheForgesCommandLineReachesItsAPIAndItsSecretStaysAtTheGate(t *testing.T) {
	gate, got := servedSite(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("[]")) })
	req, _ := http.NewRequest("GET", gate.URL+"/api/v4/projects/forge%2Facme%2Fapi/pipelines?page=1", nil)
	req.Header.Set("Private-Token", "live-secret")
	req.Header.Set("X-Http-Method-Override", "DELETE")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(*got) != 1 {
		t.Fatalf("%d, the forge got %d calls", resp.StatusCode, len(*got))
	}
	r := (*got)[0]
	if r.URL.EscapedPath() != "/api/v4/projects/forge%2Facme%2Fapi/pipelines" || r.URL.RawQuery != "page=1" || r.Header.Get("Authorization") != "Bearer the-persons-pass" || r.Header.Get("Private-Token") != "" || r.Header.Get("X-Http-Method-Override") != "" {
		t.Fatalf("the forge got %s with %v", r.URL, r.Header)
	}
	req.Header.Set("Private-Token", "nope")
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("a secret no session holds: %v %v", resp, err)
	}
}

func TestGitClonesAndPushesThroughTheGateAndARefusedPushSaysWhy(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git")
	}
	root := t.TempDir()
	bare := filepath.Join(root, "acme", "api.git")
	seed := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q", "--bare", "-b", "main", bare},
		{"-C", seed, "init", "-q", "-b", "main"},
		{"-C", seed, "-c", "user.name=a", "-c", "user.email=a@example.com", "commit", "-q", "--allow-empty", "-m", "seed"},
		{"-C", seed, "push", "-q", bare, "main"},
		{"-C", bare, "config", "http.receivepack", "true"},
	} {
		if out, err := exec.Command(git, args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	// The same repository where a tool serves it: under the tool's own
	// address, at a path with a space in it.
	served := filepath.Join(root, "v1", "Shop Front", "_git", "api")
	if out, err := exec.Command(git, "clone", "-q", "--bare", bare, served).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if out, err := exec.Command(git, "-C", served, "config", "http.receivepack", "true").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	backend := &cgi.Handler{Path: git, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}}
	gate, got := servedSite(t, backend.ServeHTTP)
	clone := filepath.Join(t.TempDir(), "api")
	cmd := exec.Command(git, "-c", "http.extraHeader=Authorization: Bearer live-secret", "clone", "-q", gate.URL+"/forge/acme/api", clone)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("clone through the gate: %v\n%s", err, out)
	}
	if out, err := exec.Command(git, "-C", clone, "log", "--format=%s").Output(); err != nil || strings.TrimSpace(string(out)) != "seed" {
		t.Fatalf("the clone holds %q, %v", out, err)
	}
	commit := func() ([]byte, error) {
		return exec.Command(git, "-C", clone, "-c", "user.name=a", "-c", "user.email=a@example.com",
			"commit", "-q", "--allow-empty", "-m", "change", "--amend").CombinedOutput()
	}
	if out, err := commit(); err != nil {
		t.Fatalf("commit: %v\n%s", err, out)
	}
	if out, err := exec.Command(git, "-C", clone, "-c", "http.extraHeader=Authorization: Bearer live-secret", "push", "-q", "-f", "origin", "main").CombinedOutput(); err != nil {
		t.Fatalf("push through the gate: %v\n%s", err, out)
	}
	if out, err := exec.Command(git, "-C", bare, "log", "--format=%s", "main").Output(); err != nil || strings.TrimSpace(string(out)) != "change" {
		t.Fatalf("the forge holds %q after the push, %v", out, err)
	}
	for _, r := range *got {
		if r.Header.Get("Authorization") != "Basic Zm9yZ2U=" {
			t.Fatalf("the forge got %s %s with %q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
	}
	at := gate.URL + "/serve/files/"
	tool := []string{"-c", "url." + at + "v1/.insteadOf=https://repos.example.com/v1/", "-c", "http." + at + ".extraHeader=Authorization: Bearer live-secret"}
	theirs := filepath.Join(t.TempDir(), "theirs")
	*got = nil
	for _, args := range [][]string{
		{"clone", "-q", "https://repos.example.com/v1/Shop%20Front/_git/api", theirs},
		{"-C", theirs, "-c", "user.name=a", "-c", "user.email=a@example.com", "commit", "-q", "--allow-empty", "-m", "served"},
		{"-C", theirs, "push", "-q", "origin", "main"},
	} {
		if out, err := exec.Command(git, append(slices.Clone(tool), args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v at a tool's address: %v\n%s", args, err, out)
		}
	}
	if out, err := exec.Command(git, "-C", served, "log", "-1", "--format=%s", "main").Output(); err != nil || strings.TrimSpace(string(out)) != "served" {
		t.Fatalf("the tool's forge holds %q after the push, %v", out, err)
	}
	for _, r := range *got {
		if r.Header.Get("Authorization") != "Bearer the-persons-pass" {
			t.Fatalf("the tool's forge got %s %s with %q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
	}
	out, err := exec.Command(git, append(slices.Clone(tool), "clone", "-q", at+"other/api", t.TempDir())...).CombinedOutput()
	if err == nil || !strings.Contains(string(out), "files reaches only /v1/") {
		t.Fatalf("a fetch the gate refuses at a tool's address: %v\n%s", err, out)
	}
	out, err = exec.Command(git, "-C", clone, "-c", "http.extraHeader=Authorization: Bearer seat-secret", "push", "-q", "origin", "main").CombinedOutput()
	if err == nil || !strings.Contains(string(out), "this template grants no forge") {
		t.Fatalf("a push the gate refuses: %v\n%s", err, out)
	}
}

// A cloud's command line is refused in Resource Manager's error shape,
// the only one it shows a person.
func TestACloudRefusalIsAnsweredInResourceManagersShape(t *testing.T) {
	s := &Server{log: discard}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/serve/azure/subscriptions/s1/resourcegroups/probe", nil)
	if s.lent(rec, req, desk.CloudRefusal{Refusal: &desk.Refusal{Status: http.StatusForbidden, Why: "azure reads only: PUT changes something"}}) {
		t.Fatal("a refused call was lent")
	}
	var body struct {
		Error struct{ Code, Message string } `json:"error"`
	}
	if rec.Code != http.StatusForbidden || json.Unmarshal(rec.Body.Bytes(), &body) != nil ||
		body.Error.Code != "GateRefused" || body.Error.Message != "azure reads only: PUT changes something" {
		t.Fatalf("answered %d %s", rec.Code, rec.Body.String())
	}
}
