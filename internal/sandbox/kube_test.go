package sandbox

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/orchard-suite/graft/internal/desk"
	"github.com/orchard-suite/graft/internal/runtime"
	"github.com/orchard-suite/graft/internal/shell"
	"github.com/orchard-suite/graft/internal/workspace"
)

const podFile = `
apiVersion: v1
kind: Pod
metadata:
  generateName: ignored-
  labels: { app: graft-sandbox }
spec:
  automountServiceAccountToken: false
  containers:
  - name: engine
    image: example.com/graft:1
    command: [ion, serve]
  - name: workspace
    image: example.com/graft:1
    command: [graft, workspace]
    env:
    - { name: GRAFT_WORK_DIR, value: /work }
    - { name: GRAFT_WORKSPACE_TOKEN, value: a-token-the-estate-must-not-set }
`

// cluster is a fake API server that keeps pods, and a real workspace that
// stands in for the pod's own, taking whatever token the pod was given.
type cluster struct {
	mu      sync.Mutex
	pods    map[string]map[string]any
	deleted []string
	created []map[string]any
	token   string
	work    string
	// status is what a read of a pod answers, when set.
	status string
}

func newCluster(t *testing.T) (*Kubernetes, *cluster) {
	t.Helper()
	c := &cluster{pods: map[string]map[string]any{}, work: t.TempDir()}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer cluster-token" {
			t.Errorf("%s %s came without the cluster token", r.Method, r.URL.Path)
		}
		const base = "/api/v1/namespaces/sandboxes/pods"
		name := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, base), "/")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == base:
			var pod map[string]any
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &pod)
			c.created = append(c.created, pod)
			c.pods[pod["metadata"].(map[string]any)["name"].(string)] = pod
			ws, _ := container(pod, WorkspaceContainer)
			for _, e := range ws["env"].([]any) {
				if m := e.(map[string]any); m["name"] == TokenEnv {
					c.token = m["value"].(string)
				}
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write(raw)
		case r.Method == http.MethodGet && r.URL.Path == base:
			// A list answers the pods that carry the label it selects.
			var items []map[string]any
			for n, pod := range c.pods {
				labels, _ := pod["metadata"].(map[string]any)["labels"].(map[string]any)
				if _, ok := labels[r.URL.Query().Get("labelSelector")]; ok {
					items = append(items, map[string]any{"metadata": map[string]any{"name": n, "creationTimestamp": "2026-01-02T03:04:05Z"}})
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
		case r.Method == http.MethodGet && c.pods[name] != nil && c.status != "":
			_, _ = w.Write([]byte(c.status))
		case r.Method == http.MethodGet && c.pods[name] != nil:
			_, _ = w.Write([]byte(`{"status":{"phase":"Running","podIP":"10.0.0.7","conditions":[{"type":"Ready","status":"True"}]}}`))
		case r.Method == http.MethodDelete && c.pods[name] != nil:
			delete(c.pods, name)
			c.deleted = append(c.deleted, name)
			_, _ = w.Write([]byte(`{}`))
		default:
			http.Error(w, `{"message":"not found"}`, http.StatusNotFound)
		}
	}))
	t.Cleanup(api.Close)
	pod := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		token := c.token
		c.mu.Unlock()
		(&workspace.Server{Root: c.work, Token: token}).Handler().ServeHTTP(w, r)
	}))
	t.Cleanup(pod.Close)
	manifest, err := ParsePod([]byte(podFile))
	if err != nil {
		t.Fatal(err)
	}
	k := &Kubernetes{Cluster: Cluster{API: api.URL, Token: func() (string, error) { return "cluster-token", nil }, HTTP: api.Client(), Namespace: "sandboxes"}, Pod: manifest,
		Port: 8090, StartWait: 10 * time.Second, WorkDir: c.work, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		address: func(string, int) string { return pod.URL }}
	return k, c
}

func TestEachSessionGetsItsOwnPodAndLosesItAtTheEnd(t *testing.T) {
	k, c := newCluster(t)
	ctx := context.Background()
	box, err := k.Open(ctx, desk.BoxFor{Request: "abc", Stage: "investigate", Key: "graft-abc-investigate", Home: filepath.Join(c.work, "requests", "abc")})
	if err != nil {
		t.Fatal(err)
	}
	pod := c.created[0]
	meta := pod["metadata"].(map[string]any)
	if meta["name"] != "graft-abc-investigate" || meta["namespace"] != "sandboxes" || meta["generateName"] != nil {
		t.Errorf("metadata: %v", meta)
	}
	labels := meta["labels"].(map[string]any)
	if labels["graft.request"] != "abc" || labels["graft.stage"] != "investigate" || labels["app"] != "graft-sandbox" {
		t.Errorf("labels: %v", labels)
	}
	if pod["spec"].(map[string]any)["restartPolicy"] != "Never" {
		t.Error("a sandbox pod must never restart")
	}
	if c.token == "" || c.token == "a-token-the-estate-must-not-set" || len(c.token) < 32 {
		t.Errorf("the workspace's token is not Graft's own: %q", c.token)
	}
	// The box reaches the pod's workspace with that token.
	res, err := box.WS.Run(ctx, io.Discard, shell.Cmd{Dir: c.work, Args: []string{"sh", "-c", "echo in the sandbox"}})
	if err != nil || strings.TrimSpace(res.Output) != "in the sandbox" {
		t.Fatalf("run: %q %v", res.Output, err)
	}
	stranger := workspace.NewClient(k.address("", 0))
	if _, err := stranger.Run(ctx, io.Discard, shell.Cmd{Dir: c.work, Args: []string{"true"}}); err == nil {
		t.Error("the sandbox ran a command for a caller without its token")
	}
	box.Close(ctx)
	if len(c.deleted) != 1 || c.deleted[0] != "graft-abc-investigate" || len(c.pods) != 0 {
		t.Errorf("after the session: deleted %v, left %v", c.deleted, c.pods)
	}
}

func TestAPodWhoseContainerEndedFailsAtOnce(t *testing.T) {
	k, c := newCluster(t)
	c.status = `{"status":{"phase":"Running","podIP":"10.0.0.7","containerStatuses":[{"name":"workspace","state":{"running":{}}},{"name":"engine","state":{"terminated":{"exitCode":1,"reason":"Error"}}}]}}`
	start := time.Now()
	_, err := k.Open(context.Background(), desk.BoxFor{Request: "abc", Stage: "screen", Key: "graft-abc-screen", Home: c.work})
	if err == nil || !strings.Contains(err.Error(), "container engine ended with code 1") {
		t.Fatalf("err = %v", err)
	}
	if time.Since(start) > 5*time.Second || len(c.deleted) != 1 {
		t.Errorf("took %s, deleted %v", time.Since(start), c.deleted)
	}
}

func TestAPodLeftBehindIsReplaced(t *testing.T) {
	k, c := newCluster(t)
	ctx := context.Background()
	f := desk.BoxFor{Request: "abc", Stage: "build", Key: "graft-abc-build", Home: c.work}
	if _, err := k.Open(ctx, f); err != nil {
		t.Fatal(err)
	}
	first := c.token
	if _, err := k.Open(ctx, f); err != nil {
		t.Fatal(err)
	}
	if len(c.created) != 2 || len(c.deleted) != 1 || c.token == first {
		t.Errorf("created %d, deleted %v, same token %v", len(c.created), c.deleted, c.token == first)
	}
}

func TestTheAgentRunsInsideThePod(t *testing.T) {
	k, c := newCluster(t)
	ctx := context.Background()
	// A stand-in for graft beside the engine: it writes its arguments and
	// the request it was fed, and ends as the engine does, with the run's
	// report.
	bin := filepath.Join(t.TempDir(), "graft")
	script := "#!/bin/sh\necho \"args: $*\"\necho \"request: $(cat)\"\n" +
		"echo 'Run: {\"results\":1,\"model\":\"claude-sonnet-5-5\",\"costUsd\":0.42,\"turns\":3,\"durationMs\":4200,\"inputTokens\":100,\"outputTokens\":20,\"cacheReadTokens\":5000,\"cacheCreationTokens\":300,\"end\":\"done\",\"answer\":\"built\"}'\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(bin)+string(os.PathListSeparator)+os.Getenv("PATH"))
	box, err := k.Open(ctx, desk.BoxFor{Request: "abc", Stage: "build", Key: "graft-abc-build", Home: c.work})
	if err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	use, err := box.RT.Run(ctx, runtime.Session{Dir: c.work, Key: "graft-abc-build", Model: "claude-sonnet-5-5", Timeout: time.Minute, Budget: 2, Token: "s3cret", Prompt: "build the plan\nwith two lines"}, &log)
	if err != nil {
		t.Fatal(err)
	}
	if use.From != runtime.FromRun || use.CostUSD != 0.42 || use.Turns != 3 || use.CacheReadTokens != 5000 || use.Duration != 4200*time.Millisecond {
		t.Errorf("the run's report did not cross the workspace: %+v", use)
	}
	out := log.String()
	for _, want := range []string{"args: engine run", `"key":"graft-abc-build"`, `"model":"claude-sonnet-5-5"`, `"token":"s3cret"`, `"prompt":"build the plan`} {
		if !strings.Contains(out, want) {
			t.Errorf("what crossed %q lacks %q", out, want)
		}
	}
	if strings.Contains(out, "budget") {
		t.Errorf("the engine was told a budget the gate holds: %q", out)
	}
	left, _ := filepath.Glob(filepath.Join(c.work, ".engine-*"))
	if len(left) != 0 {
		t.Errorf("request files left behind: %v", left)
	}
}

func TestParsePodNeedsAWorkspace(t *testing.T) {
	if _, err := ParsePod([]byte("kind: Pod\nspec: {containers: [{name: engine}]}")); err == nil {
		t.Error("a pod with no workspace container parsed")
	}
	if _, err := ParsePod([]byte("kind: Deployment\nspec: {}")); err == nil {
		t.Error("a Deployment parsed as a Pod")
	}
}

func TestATemplatesAgentRunsInTheImageItNames(t *testing.T) {
	k, c := newCluster(t)
	ctx := context.Background()
	box, err := k.Open(ctx, desk.BoxFor{Request: "abc", Stage: "work", Key: "graft-abc-work", Home: filepath.Join(c.work, "requests", "abc"), Image: "registry.example.com/agents/writer:2"})
	if err != nil {
		t.Fatal(err)
	}
	defer box.Close(ctx)
	images := map[string]string{}
	for _, raw := range c.created[0]["spec"].(map[string]any)["containers"].([]any) {
		ct := raw.(map[string]any)
		images[ct["name"].(string)] = ct["image"].(string)
	}
	if images["engine"] != "registry.example.com/agents/writer:2" || images["workspace"] != "example.com/graft:1" {
		t.Fatalf("images %v", images)
	}
}

func TestNoSecretIsMountedInASandbox(t *testing.T) {
	for name, change := range map[string][2]string{
		"a service account token":       {"automountServiceAccountToken: false", "automountServiceAccountToken: true"},
		"the model's key from a secret": {"command: [ion, serve]", "command: [ion, serve]\n    env:\n    - { name: MODEL, valueFrom: { secretKeyRef: { name: model, key: key } } }"},
		"the model's key written in":    {"command: [ion, serve]", "command: [ion, serve]\n    env:\n    - { name: ANTHROPIC_API_KEY, value: sk-ant }"},
		"a secret's whole environment":  {"command: [ion, serve]", "command: [ion, serve]\n    envFrom:\n    - { secretRef: { name: cloud } }"},
		"a secret volume":               {"  containers:", "  volumes:\n  - { name: keys, secret: { secretName: keys } }\n  containers:"},
		"a secrets store volume":        {"  containers:", "  volumes:\n  - { name: keys, csi: { driver: secrets-store.csi.k8s.io } }\n  containers:"},
		"a projected token":             {"  containers:", "  volumes:\n  - { name: t, projected: { sources: [{ serviceAccountToken: { path: token } }] } }\n  containers:"},
		"a cloud key file":              {"command: [ion, serve]", "command: [ion, serve]\n    env:\n    - { name: GOOGLE_APPLICATION_CREDENTIALS, value: /keys/k.json }"},
	} {
		if _, err := ParsePod([]byte(strings.Replace(podFile, change[0], change[1], 1))); err == nil || !strings.Contains(err.Error(), "GRF-2009") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := ParsePod([]byte(podFile)); err != nil {
		t.Fatal(err)
	}
}

func TestTheEngineReachesTheModelThroughTheGateWithItsSessionsSecret(t *testing.T) {
	k, c := newCluster(t)
	k.HandleURL = "http://graft-handle.graft:8082/"
	ctx := context.Background()
	box, err := k.Open(ctx, desk.BoxFor{Request: "abc", Stage: "work", Key: "graft-abc-work", Home: filepath.Join(c.work, "requests", "abc"), Secret: "session-secret", Reach: []string{"registry.npmjs.org"}})
	if err != nil {
		t.Fatal(err)
	}
	defer box.Close(ctx)
	pod := c.created[0]
	var env []any
	for _, raw := range pod["spec"].(map[string]any)["containers"].([]any) {
		if ct := raw.(map[string]any); ct["name"] == "engine" {
			env, _ = ct["env"].([]any)
		}
	}
	got := map[string]string{}
	for _, e := range env {
		m := e.(map[string]any)
		got[m["name"].(string)] = m["value"].(string)
	}
	if got["ANTHROPIC_BASE_URL"] != "http://graft-handle.graft:8082/model" || got["ANTHROPIC_AUTH_TOKEN"] != "session-secret" {
		t.Fatalf("the engine's environment: %v", got)
	}
	if a := pod["metadata"].(map[string]any)["annotations"].(map[string]any); a["graft.reach"] != "registry.npmjs.org" {
		t.Fatalf("annotations %v", a)
	}
}

func TestThePodsGraftMadeStandUntilAStrayOneIsDeleted(t *testing.T) {
	k, c := newCluster(t)
	ctx := context.Background()
	box, err := k.Open(ctx, desk.BoxFor{Request: "abc", Stage: "investigate", Key: "graft-abc-investigate", Home: filepath.Join(c.work, "requests", "abc")})
	if err != nil {
		t.Fatal(err)
	}
	if box.Run != "graft-abc-investigate" {
		t.Fatalf("box run %q, want the pod's name", box.Run)
	}
	c.mu.Lock()
	c.pods["not-graft"] = map[string]any{"metadata": map[string]any{"name": "not-graft", "labels": map[string]any{"app": "other"}}}
	c.mu.Unlock()
	got, err := k.Standing(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != "graft-abc-investigate" || got[0].Asked.IsZero() {
		t.Fatalf("standing %v, want Graft's one pod", got)
	}
	if err := k.EndStray(ctx, "graft-abc-investigate", "nobody held it"); err != nil {
		t.Fatal(err)
	}
	if got, _ := k.Standing(ctx); len(got) != 0 {
		t.Fatalf("standing after the end %v", got)
	}
}
