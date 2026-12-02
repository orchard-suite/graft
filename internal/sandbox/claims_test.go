package sandbox

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/orchard-suite/graft/internal/desk"
	"github.com/orchard-suite/graft/internal/shell"
	"github.com/orchard-suite/graft/internal/workspace"
)

const sandboxTemplate = `{"spec":{"podTemplate":{"spec":{"automountServiceAccountToken":false,"runtimeClassName":"kata-vm-isolation-v2","containers":[
{"name":"engine","image":"%s","command":["ion","serve"],"env":[{"name":"ANTHROPIC_BASE_URL","value":"http://graft-handle:8082/model"}]},
{"name":"workspace","image":"example.com/graft:1","command":["graft","workspace"],"env":[{"name":"GRAFT_WORKSPACE_CLAIMABLE","value":"true"}]}]}}}}`

// agentCluster is a fake API server that serves warm pools and their
// templates, and binds each claim to a warm sandbox whose workspace is a
// real one that takes a claim.
type agentCluster struct {
	mu       sync.Mutex
	patches  []string
	warm     *workspace.Server
	claims   map[string]map[string]any
	created  []map[string]any
	released []string
	image    map[string]string
	work     string
}

func newAgentCluster(t *testing.T) (*Claims, *agentCluster) {
	t.Helper()
	c := &agentCluster{claims: map[string]map[string]any{}, work: t.TempDir(),
		image: map[string]string{"graft": "example.com/graft:1", "graft-writer": "registry.example.com/agents/writer:2", "graft-leaky": "x"}}
	c.warm = &workspace.Server{Root: c.work, Claimable: true}
	warm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		ws := c.warm
		c.mu.Unlock()
		ws.Handler().ServeHTTP(w, r)
	}))
	t.Cleanup(warm.Close)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		defer c.mu.Unlock()
		base := "/apis/extensions.agents.x-k8s.io/v1beta1/namespaces/sandboxes/"
		path := strings.TrimPrefix(r.URL.Path, base)
		if r.Method == http.MethodPatch {
			raw, _ := io.ReadAll(r.Body)
			c.patches = append(c.patches, r.URL.Path+" "+r.Header.Get("Content-Type")+" "+string(raw))
			return
		}
		switch {
		case strings.HasPrefix(path, "sandboxwarmpools/"):
			pool := strings.TrimPrefix(path, "sandboxwarmpools/")
			if _, ok := c.image[pool]; !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = io.WriteString(w, `{"spec":{"replicas":2,"sandboxTemplateRef":{"name":"`+pool+`-template"}}}`)
		case strings.HasPrefix(path, "sandboxtemplates/"):
			pool := strings.TrimSuffix(strings.TrimPrefix(path, "sandboxtemplates/"), "-template")
			tmpl := strings.ReplaceAll(sandboxTemplate, "%s", c.image[pool])
			if pool == "graft-leaky" {
				tmpl = strings.Replace(tmpl, `"automountServiceAccountToken":false,`, `"volumes":[{"name":"k","secret":{"secretName":"k"}}],"automountServiceAccountToken":false,`, 1)
			}
			_, _ = io.WriteString(w, tmpl)
		case path == "sandboxclaims" && r.Method == http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			name := body["metadata"].(map[string]any)["name"].(string)
			c.created = append(c.created, body)
			c.claims[name] = body
			w.WriteHeader(http.StatusCreated)
		case strings.HasPrefix(path, "sandboxclaims/") && r.Method == http.MethodGet:
			if _, ok := c.claims[strings.TrimPrefix(path, "sandboxclaims/")]; !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = io.WriteString(w, `{"status":{"sandbox":{"name":"warm-1","podIPs":["10.0.0.42"]},"conditions":[{"type":"Ready","status":"True"}]}}`)
		case strings.HasPrefix(path, "sandboxclaims/") && r.Method == http.MethodDelete:
			name := strings.TrimPrefix(path, "sandboxclaims/")
			if _, ok := c.claims[name]; !ok {
				http.NotFound(w, r)
				return
			}
			delete(c.claims, name)
			c.released = append(c.released, name)
		default:
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusTeapot)
		}
	}))
	t.Cleanup(api.Close)
	k := &Claims{Cluster: Cluster{API: api.URL, Token: func() (string, error) { return "cluster-token", nil }, HTTP: api.Client(), Namespace: "sandboxes"},
		Pool: "graft", Port: 8090, StartWait: 10 * time.Second, WorkDir: c.work, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		address: func(string, int) string { return warm.URL }}
	return k, c
}

func TestEachSessionClaimsAWarmSandboxAndLetsItGoAtTheEnd(t *testing.T) {
	k, c := newAgentCluster(t)
	ctx := context.Background()
	box, err := k.Open(ctx, desk.BoxFor{Request: "abc", Stage: "work", Key: "graft-abc-work", Home: filepath.Join(c.work, "requests", "abc"),
		Template: "writer", Image: "registry.example.com/agents/writer:2", Reach: []string{"registry.npmjs.org"}})
	if err != nil {
		t.Fatal(err)
	}
	if box.Address != "10.0.0.42" {
		t.Errorf("address %q", box.Address)
	}
	spec := c.created[0]["spec"].(map[string]any)
	if spec["warmPoolRef"].(map[string]any)["name"] != "graft-writer" || spec["lifecycle"].(map[string]any)["shutdownPolicy"] != "Delete" {
		t.Errorf("claim spec %v", spec)
	}
	if spec["additionalPodMetadata"].(map[string]any)["annotations"].(map[string]any)["graft.reach"] != "registry.npmjs.org" {
		t.Errorf("reach %v", spec)
	}
	// The workspace took Graft's token: Graft reaches it, nobody else does.
	if res, err := box.WS.Run(ctx, io.Discard, shell.Cmd{Dir: c.work, Args: []string{"sh", "-c", "echo claimed"}}); err != nil || strings.TrimSpace(res.Output) != "claimed" {
		t.Fatalf("run: %q %v", res.Output, err)
	}
	stranger := workspace.NewClient(k.address("", 0))
	if _, err := stranger.Run(ctx, io.Discard, shell.Cmd{Dir: c.work, Args: []string{"true"}}); err == nil {
		t.Error("the sandbox ran a command for a caller without its token")
	}
	if err := stranger.Claim(ctx, strings.Repeat("s", 40)); err == nil {
		t.Error("a claimed workspace took a second claim")
	}
	box.Close(ctx)
	if len(c.released) != 1 || c.released[0] != "graft-abc-work" || len(c.claims) != 0 {
		t.Errorf("after the session: released %v, held %v", c.released, c.claims)
	}
}

func TestAPoolWhoseTemplateHoldsASecretOrAnotherImageIsRefused(t *testing.T) {
	k, c := newAgentCluster(t)
	ctx := context.Background()
	for name, f := range map[string]desk.BoxFor{
		"a template that mounts a secret":         {Request: "a", Stage: "work", Template: "leaky"},
		"an engine from another image":            {Request: "b", Stage: "work", Template: "writer", Image: "registry.example.com/agents/other:1"},
		"a template with no pool of its own here": {Request: "c", Stage: "work", Template: "nobody"},
	} {
		if _, err := k.Open(ctx, f); err == nil {
			t.Errorf("%s: opened", name)
		}
	}
	if len(c.created) != 0 {
		t.Fatalf("claims made: %d", len(c.created))
	}
	// Graft's own sessions come from the pool of its own name.
	if got := k.PoolFor(desk.BoxFor{}); got != "graft" {
		t.Errorf("own pool %s", got)
	}
}

func TestASuspendedSandboxResumesTheSameOneAndDropsWithItsRun(t *testing.T) {
	k, c := newAgentCluster(t)
	ctx := context.Background()
	f := desk.BoxFor{Request: "abc", Stage: "work", Key: "graft-abc-work", Template: "writer", Image: "registry.example.com/agents/writer:2"}
	box, err := k.Open(ctx, f)
	if err != nil {
		t.Fatal(err)
	}
	if box.Held["claim"] != "graft-abc-work" || box.Held["sandbox"] != "warm-1" || box.Held["token"] == "" {
		t.Fatalf("held %v", box.Held)
	}
	until := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	if err := k.Suspend(ctx, box.Held, until); err != nil {
		t.Fatal(err)
	}
	if len(c.patches) != 2 || !strings.Contains(c.patches[0], "sandboxclaims/graft-abc-work application/merge-patch+json") || !strings.Contains(c.patches[0], "2026-12-05T13:00:00Z") ||
		!strings.Contains(c.patches[1], "/apis/agents.x-k8s.io/v1beta1/namespaces/sandboxes/sandboxes/warm-1") || !strings.Contains(c.patches[1], `"operatingMode":"Suspended"`) {
		t.Fatalf("patches %q", c.patches)
	}
	// Resumed with its memory, the workspace keeps the token it took.
	again, err := k.Resume(ctx, f, box.Held)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(c.patches[2], `"operatingMode":"Running"`) {
		t.Fatalf("patches %q", c.patches)
	}
	if _, err := again.WS.Run(ctx, io.Discard, shell.Cmd{Dir: c.work, Args: []string{"true"}}); err != nil {
		t.Fatal(err)
	}
	// Started again with no memory, the workspace takes the same token anew.
	c.mu.Lock()
	c.warm = &workspace.Server{Root: c.work, Claimable: true}
	c.mu.Unlock()
	if third, err := k.Resume(ctx, f, box.Held); err != nil {
		t.Fatal(err)
	} else if _, err := third.WS.Run(ctx, io.Discard, shell.Cmd{Dir: c.work, Args: []string{"true"}}); err != nil {
		t.Fatal(err)
	}
	if err := k.Drop(ctx, box.Held); err != nil {
		t.Fatal(err)
	}
	if len(c.claims) != 0 {
		t.Fatalf("a dropped sandbox's claim is still held: %v", c.claims)
	}
	if _, err := k.Resume(ctx, f, box.Held); err == nil {
		t.Fatal("resumed a dropped sandbox")
	}
}
