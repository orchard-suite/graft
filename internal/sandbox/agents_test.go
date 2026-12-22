package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/orchard-suite/graft/internal/desk"
	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/shell"
	"github.com/orchard-suite/graft/internal/workspace"
)

// estate is a fake cluster that holds the estate's SandboxTemplates and
// keeps the Sandboxes made from them, and one real workspace that stands
// in for each sandbox's own: it starts with no token and takes Graft's.
type estate struct {
	mu        sync.Mutex
	templates map[string]map[string]any
	sandboxes map[string]map[string]any
	made      []map[string]any
	deleted   []string
	calls     []string
	// refuse is the status a new Sandbox is answered with, when set, and
	// status what a read of one answers, when set.
	refuse int
	status string
	// finished are the Sandboxes the cluster lists as ended.
	finished map[string]bool
	// stall makes every read of a Sandbox after the first hang until its
	// caller gives up, as a cluster that stops answering does.
	stall bool
	reads int
	// metrics is what the cluster's pod metrics answer; empty is a cluster
	// that serves none.
	metrics string
	ws      *workspace.Server
	work    string
}

func podTemplate(containers ...map[string]any) map[string]any {
	list := make([]any, 0, len(containers))
	for _, c := range containers {
		list = append(list, c)
	}
	return map[string]any{"spec": map[string]any{"podTemplate": map[string]any{
		"metadata": map[string]any{"labels": map[string]any{"app": "graft-sandbox"}},
		"spec":     map[string]any{"automountServiceAccountToken": false, "runtimeClassName": "runc", "containers": list},
	}}}
}

func newEstate(t *testing.T) (*AgentSandbox, *estate) {
	t.Helper()
	engine := map[string]any{"name": "engine", "image": "registry.example.com/graft:1"}
	ws := map[string]any{"name": "workspace", "image": "registry.example.com/graft:1"}
	e := &estate{sandboxes: map[string]map[string]any{}, finished: map[string]bool{}, work: t.TempDir(), templates: map[string]map[string]any{
		"graft":         podTemplate(engine, ws),
		"graft-work":    podTemplate(engine, ws),
		"graft-scratch": podTemplate(map[string]any{"name": "workspace", "image": "registry.example.com/graft:1"}),
	}}
	e.ws = &workspace.Server{Root: e.work, Claimable: true}
	const group, ext = "/apis/agents.x-k8s.io/v1beta1/namespaces/graft-sandboxes/sandboxes", "/apis/extensions.agents.x-k8s.io/v1beta1/namespaces/graft-sandboxes/sandboxtemplates/"
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.calls = append(e.calls, r.Method+" "+r.URL.Path)
		name := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, group), "/")
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, ext) && e.templates[strings.TrimPrefix(r.URL.Path, ext)] != nil:
			_ = json.NewEncoder(w).Encode(e.templates[strings.TrimPrefix(r.URL.Path, ext)])
		case r.Method == http.MethodPost && r.URL.Path == group && e.refuse != 0:
			http.Error(w, `{"message":"the cluster admits no such sandbox"}`, e.refuse)
		case r.Method == http.MethodPost && r.URL.Path == group:
			var sb map[string]any
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &sb)
			e.made = append(e.made, sb)
			e.sandboxes[sb["metadata"].(map[string]any)["name"].(string)] = sb
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write(raw)
		case r.Method == http.MethodGet && r.URL.Path == group:
			// Spares are listed apart from the sandboxes sessions hold, or
			// with them.
			sel := r.URL.Query().Get("labelSelector")
			mine, spare, held := programLabel+"=acme", programLabel+"=acme,"+spareLabel+"=true", programLabel+"=acme,"+spareLabel+"!=true"
			if sel != mine && sel != spare && sel != held {
				t.Errorf("listed with %q", sel)
			}
			items := []map[string]any{}
			for n, sb := range e.sandboxes {
				meta, _ := sb["metadata"].(map[string]any)
				labels, _ := meta["labels"].(map[string]any)
				if sel != mine && (labels[spareLabel] == "true") != (sel == spare) {
					continue
				}
				status := map[string]any{"podIPs": []string{"10.0.0.7"}, "conditions": []map[string]any{{"type": "Ready", "status": "True"}}}
				if e.finished[n] {
					status["conditions"] = []map[string]any{{"type": "Finished", "status": "True"}}
				}
				items = append(items, map[string]any{"metadata": map[string]any{"name": n, "creationTimestamp": "2026-01-02T03:04:05Z", "resourceVersion": "1", "labels": labels, "annotations": meta["annotations"]},
					"status": status})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
		case r.Method == http.MethodPatch && e.sandboxes[name] != nil:
			var p map[string]any
			_ = json.NewDecoder(r.Body).Decode(&p)
			if r.Header.Get("Content-Type") != "application/merge-patch+json" || at(p, "metadata", "resourceVersion") != "1" {
				http.Error(w, `{"message":"the object has been modified"}`, http.StatusConflict)
				return
			}
			meta := e.sandboxes[name]["metadata"].(map[string]any)
			labels, _ := at(p, "metadata", "labels").(map[string]any)
			for k, v := range labels {
				if v == nil {
					delete(meta["labels"].(map[string]any), k)
				}
			}
			notes, _ := at(p, "metadata", "annotations").(map[string]any)
			for k, v := range notes {
				meta["annotations"].(map[string]any)[k] = v
			}
			if until := at(p, "spec", "shutdownTime"); until != nil {
				e.sandboxes[name]["spec"].(map[string]any)["shutdownTime"] = until
			}
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodGet && e.sandboxes[name] != nil && e.status != "":
			if e.reads++; e.stall && e.reads > 1 {
				<-r.Context().Done()
				return
			}
			_, _ = w.Write([]byte(e.status))
		case r.Method == http.MethodGet && e.sandboxes[name] != nil:
			_, _ = w.Write([]byte(`{"status":{"podIPs":["10.0.0.7"],"conditions":[{"type":"Ready","status":"True"}]}}`))
		case r.Method == http.MethodDelete && e.sandboxes[name] != nil:
			delete(e.sandboxes, name)
			e.deleted = append(e.deleted, name)
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/apis/metrics.k8s.io/") && e.metrics != "":
			_, _ = w.Write([]byte(e.metrics))
		default:
			http.Error(w, `{"message":"not found"}`, http.StatusNotFound)
		}
	}))
	t.Cleanup(api.Close)
	pod := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		ws := e.ws
		e.mu.Unlock()
		ws.Handler().ServeHTTP(w, r)
	}))
	t.Cleanup(pod.Close)
	prog := &program.Program{Name: "acme", Agents: []*program.Template{{Name: "brief-writer", Version: 1, Sandbox: "graft-work", Image: "registry.example.com/briefs:3"}, {Name: "helper", Version: 1}}}
	a := &AgentSandbox{Cluster: Cluster{API: api.URL, Token: func() (string, error) { return "cluster-token", nil }, HTTP: api.Client(), Namespace: "graft-sandboxes"},
		Prog: prog, Template: "graft", Image: "registry.example.com/graft:19", Port: 8090, StartWait: 5 * time.Second, Lives: 24 * time.Hour, WorkDir: e.work,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), every: time.Millisecond, address: func(string, int) string { return pod.URL },
		now: func() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }}
	return a, e
}

// at reads a nested value of a decoded object.
func at(v any, path ...string) any {
	for _, k := range path {
		m, _ := v.(map[string]any)
		v = m[k]
	}
	return v
}

func TestGraftMakesASessionsSandboxItselfFromTheEstatesTemplate(t *testing.T) {
	a, e := newEstate(t)
	ctx := context.Background()
	box, err := a.Open(ctx, desk.BoxFor{Request: "r1", Stage: "build", For: "lead@example.com", Entity: "repository:acme-api", Secret: "the-sessions-own"})
	if err != nil {
		t.Fatal(err)
	}
	if len(e.made) != 1 {
		t.Fatalf("made %d sandboxes", len(e.made))
	}
	sb := e.made[0]
	id, _ := at(sb, "metadata", "name").(string)
	if !strings.HasPrefix(id, "graft-") || box.Run != id || !box.Timed || box.Address != "10.0.0.7" {
		t.Fatalf("box %+v of sandbox %q", box, id)
	}
	// The image is Graft's on the engine, and the estate's pod is otherwise
	// the estate's.
	engine, _ := container(at(sb, "spec", "podTemplate").(map[string]any), EngineContainer)
	ws, _ := container(at(sb, "spec", "podTemplate").(map[string]any), WorkspaceContainer)
	if engine["image"] != "registry.example.com/graft:19" || ws["image"] != "registry.example.com/graft:1" || at(sb, "spec", "podTemplate", "spec", "runtimeClassName") != "runc" {
		t.Fatalf("pod %v", at(sb, "spec", "podTemplate"))
	}
	// The cluster ends it at the end of its life, whatever becomes of Graft.
	if at(sb, "spec", "shutdownTime") != "2026-01-03T03:04:05Z" || at(sb, "spec", "shutdownPolicy") != "Delete" {
		t.Fatalf("spec %v", sb["spec"])
	}
	for _, labels := range []any{at(sb, "metadata", "labels"), at(sb, "spec", "podTemplate", "metadata", "labels")} {
		if at(labels, programLabel) != "acme" || at(labels, sandboxLabel) != id {
			t.Fatalf("labels %v", labels)
		}
	}
	if at(sb, "spec", "podTemplate", "metadata", "labels", "app") != "graft-sandbox" || at(sb, "metadata", "annotations", "graft/request") != "r1" {
		t.Fatalf("metadata %v", sb["metadata"])
	}
	// Nothing of the session is in the sandbox's manifest (GRF-2009).
	if raw, _ := json.Marshal(sb); strings.Contains(string(raw), "the-sessions-own") || regexp.MustCompile(`[0-9a-f]{64}`).Match(raw) {
		t.Fatalf("the manifest holds a secret: %s", raw)
	}
	if res, err := box.WS.Run(ctx, io.Discard, shell.Cmd{Dir: e.work, Args: []string{"sh", "-c", "echo hello"}}); err != nil || strings.TrimSpace(res.Output) != "hello" {
		t.Fatalf("run: %q %v", res.Output, err)
	}
	box.Close(ctx)
	if len(e.deleted) != 1 || e.deleted[0] != id {
		t.Fatalf("deleted %v", e.deleted)
	}
}

func TestAnAgentTemplatesSandboxStartsFromTheTemplateItNamesAndItsOwnImage(t *testing.T) {
	a, e := newEstate(t)
	box, err := a.Open(context.Background(), desk.BoxFor{Request: "r1", Stage: "work", Template: "brief-writer", Entity: "agent_template:brief-writer"})
	if err != nil {
		t.Fatal(err)
	}
	defer box.Close(context.Background())
	sb := e.made[0]
	engine, _ := container(at(sb, "spec", "podTemplate").(map[string]any), EngineContainer)
	if at(sb, "metadata", "annotations", "graft/template") != "graft-work" || engine["image"] != "registry.example.com/briefs:3" {
		t.Fatalf("sandbox %v", sb)
	}
	// Its engine runs this Graft's own binary, copied from Graft's image.
	if init, err := container(at(sb, "spec", "podTemplate").(map[string]any), ownGraftContainer); err != nil || init["image"] != a.Image {
		t.Fatalf("no copy of Graft's own binary from %s: %v %v", a.Image, init, err)
	}
	// It lives as long as its template's run may, and an hour.
	want := a.now().Add(a.Prog.Template("brief-writer").RunLives() + time.Hour).UTC().Format(time.RFC3339)
	if at(sb, "spec", "shutdownTime") != want {
		t.Fatalf("shuts down at %v, want %s", at(sb, "spec", "shutdownTime"), want)
	}
}

func TestASandboxTheEstateDoesNotGiveSaysWhichPieceIsMissing(t *testing.T) {
	ctx := context.Background()
	lacks := func(err error) bool {
		var u *desk.Unready
		return errors.As(err, &u) && u.Lacks == desk.LacksSandbox
	}
	// No SandboxTemplate of the name.
	a, e := newEstate(t)
	a.Template = "graft-missing"
	if _, err := a.Open(ctx, desk.BoxFor{Request: "r1", Stage: "build"}); !lacks(err) || !strings.Contains(err.Error(), "sandbox template graft-missing in graft-sandboxes") {
		t.Fatalf("no template: %v", err)
	}
	// The cluster does not let Graft make one, or admits none that asks
	// what this one does.
	for _, code := range []int{http.StatusForbidden, http.StatusUnprocessableEntity, http.StatusBadRequest} {
		a, e = newEstate(t)
		e.refuse = code
		if _, err := a.Open(ctx, desk.BoxFor{Request: "r1", Stage: "build"}); !lacks(err) {
			t.Fatalf("%d: %v", code, err)
		}
	}
	// A cluster that fails says nothing of the setup.
	a, e = newEstate(t)
	e.refuse = http.StatusInternalServerError
	if _, err := a.Open(ctx, desk.BoxFor{Request: "r1", Stage: "build"}); err == nil || lacks(err) {
		t.Fatalf("a failing cluster: %v", err)
	}
}

func TestASandboxTemplateThatHoldsACredentialIsRefused(t *testing.T) {
	a, e := newEstate(t)
	e.templates["graft"] = podTemplate(map[string]any{"name": "engine", "image": "registry.example.com/graft:1"},
		map[string]any{"name": "workspace", "image": "registry.example.com/graft:1", "env": []any{map[string]any{"name": "ANTHROPIC_API_KEY", "value": "a-key"}}})
	if _, err := a.Open(context.Background(), desk.BoxFor{Request: "r1", Stage: "build"}); err == nil || !strings.Contains(err.Error(), "GRF-2009") {
		t.Fatalf("open: %v", err)
	}
	if len(e.made) != 0 {
		t.Fatalf("made %v", e.made)
	}
}

func TestASandboxThatNeverGetsReadyIsDeletedAndSaysWhy(t *testing.T) {
	a, e := newEstate(t)
	e.status = `{"status":{"conditions":[{"type":"Ready","status":"False","reason":"DependenciesNotReady","message":"Pod is pending"}]}}`
	// The wait runs out in the middle of a read: what the cluster last said
	// is still why.
	e.stall = true
	a.StartWait = 500 * time.Millisecond
	_, err := a.Open(context.Background(), desk.BoxFor{Request: "r1", Stage: "build"})
	if err == nil || !strings.Contains(err.Error(), "DependenciesNotReady: Pod is pending") {
		t.Fatalf("open: %v", err)
	}
	if len(e.deleted) != 1 {
		t.Fatalf("deleted %v", e.deleted)
	}
	a, e = newEstate(t)
	e.status = `{"status":{"conditions":[{"type":"Finished","status":"True","reason":"PodFailed","message":"the pod failed"}]}}`
	if _, err := a.Open(context.Background(), desk.BoxFor{Request: "r1", Stage: "build"}); err == nil || !strings.Contains(err.Error(), "PodFailed") || len(e.deleted) != 1 {
		t.Fatalf("open: %v, deleted %v", err, e.deleted)
	}
}

func TestSandboxesNoSessionHoldsAreListedAndEnded(t *testing.T) {
	a, e := newEstate(t)
	ctx := context.Background()
	box, err := a.Open(ctx, desk.BoxFor{Request: "r1", Stage: "build"})
	if err != nil {
		t.Fatal(err)
	}
	standing, err := a.Standing(ctx)
	if err != nil || len(standing) != 1 || standing[0].ID != box.Run || standing[0].Asked.IsZero() {
		t.Fatalf("standing %+v %v", standing, err)
	}
	if err := a.EndStray(ctx, box.Run, "nothing held it"); err != nil || len(e.deleted) != 1 {
		t.Fatalf("end: %v, deleted %v", err, e.deleted)
	}
	// One already gone is ended.
	if err := a.EndStray(ctx, box.Run, "nothing held it"); err != nil {
		t.Fatalf("end again: %v", err)
	}
}

func TestWhatASandboxUsesIsReadFromTheClustersPodMetrics(t *testing.T) {
	a, e := newEstate(t)
	ctx := context.Background()
	// A cluster that serves no pod metrics answers nothing, and no error.
	if usage, err := a.Usage(ctx); err != nil || len(usage) != 0 {
		t.Fatalf("no metrics: %v %v", usage, err)
	}
	e.metrics = `{"items":[
	  {"metadata":{"labels":{"graft.sandbox.users.io/sandbox":"graft-1"}},"containers":[{"usage":{"cpu":"250m","memory":"512Mi"}},{"usage":{"cpu":"1500000000n","memory":"262144Ki"}}]},
	  {"metadata":{"labels":{"app":"another"}},"containers":[{"usage":{"cpu":"1","memory":"1Gi"}}]}]}`
	usage, err := a.Usage(ctx)
	if err != nil || len(usage) != 1 || usage["graft-1"].MemoryBytes != 768<<20 || usage["graft-1"].CPUMillicores != 1750 {
		t.Fatalf("usage %+v %v", usage, err)
	}
}

// spareCount is how many spares of an agent template stand, the estate's
// own for none.
func (e *estate) spareCount(agent string) (n int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, sb := range e.sandboxes {
		if at(sb, "metadata", "labels", spareLabel) == "true" && at(sb, "metadata", "annotations", agentMark) == agent {
			n++
		}
	}
	return n
}

// spareNames are the spares that stand.
func (e *estate) spareNames() map[string]bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := map[string]bool{}
	for n, sb := range e.sandboxes {
		if at(sb, "metadata", "labels", spareLabel) == "true" {
			out[n] = true
		}
	}
	return out
}

// fresh gives the next sandbox a workspace that has taken no token.
func (e *estate) fresh() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.ws = &workspace.Server{Root: e.work, Claimable: true}
}

// sandbox is one Sandbox as the cluster holds it now.
func (e *estate) sandbox(id string) map[string]any {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.sandboxes[id]
}

// conversation is the start of a conversation on an agent template, as the
// desk asks for it.
func conversation(t *testing.T, a *AgentSandbox, agent, id string) desk.BoxFor {
	t.Helper()
	f, ok := a.conversationOn(agent)
	if !ok {
		t.Fatalf("no conversation on %q", agent)
	}
	f.Request, f.Key, f.For, f.Secret = "conversation:"+id, "conversation-"+id, "ana@example.com", "its-own"
	f.Entity = map[bool]string{true: "", false: program.TemplateEntity(agent)}[agent == ""]
	return f
}

// settled waits until a take's spare is made in its place, and its pass
// is over.
func settled(t *testing.T, a *AgentSandbox, e *estate, agent string, want int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for e.spareCount(agent) != want {
		if time.Now().After(deadline) {
			t.Fatalf("the spare taken was not made again: %d of %q stand", e.spareCount(agent), agent)
		}
		time.Sleep(5 * time.Millisecond)
	}
	a.keeping.Lock()
	defer a.keeping.Unlock()
}

// lines is a log a test reads while Graft writes it.
type lines struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (l *lines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lines) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// A conversation on no template takes a spare of the estate's own that
// waits ready, with no pod start, and a spare holds nothing until then
// (GRF-1008).
func TestASpareWaitsReadyAndAConversationTakesItWithNoPodStart(t *testing.T) {
	a, e := newEstate(t)
	ctx := context.Background()
	a.Spares = 2
	// Nothing was ever started: nothing is kept.
	a.KeepSpares(ctx)
	if len(e.made) != 0 {
		t.Fatalf("spares of a template nobody uses: %d", len(e.made))
	}
	first, err := a.Open(ctx, conversation(t, a, "", "conv-a"))
	if err != nil {
		t.Fatal(err)
	}
	a.KeepSpares(ctx)
	if e.spareCount("") != 2 || len(e.made) != 3 {
		t.Fatalf("two spares of the estate's own: %d, %d made", e.spareCount(""), len(e.made))
	}
	spare := e.made[1]
	engine, _ := container(at(spare, "spec", "podTemplate").(map[string]any), EngineContainer)
	if at(spare, "metadata", "annotations", kindMark) == nil || at(spare, "metadata", "annotations", startedMark) != nil || at(spare, "metadata", "annotations", usedMark) != "2026-01-02T03:04:05Z" ||
		engine["image"] != a.Image || at(engine, "resources", "limits", "memory") != program.DefaultMemory {
		t.Fatalf("a spare as the conversation's own was made: %+v", spare)
	}
	if raw, _ := json.Marshal(spare); strings.Contains(string(raw), "its-own") || strings.Contains(string(raw), "ana@example.com") {
		t.Fatalf("a spare holds a person's or a session's: %s", raw)
	}
	if standing, err := a.Standing(ctx); err != nil || len(standing) != 1 || standing[0].ID != first.Run {
		t.Fatalf("a spare is no stray: %v %v", standing, err)
	}

	a.now = func() time.Time { return time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC) }
	was := e.spareNames()
	e.fresh()
	box, err := a.Open(ctx, conversation(t, a, "", "conv-b"))
	if err != nil {
		t.Fatal(err)
	}
	taken := e.sandbox(box.Run)
	if !was[box.Run] || at(taken, "metadata", "labels", spareLabel) != nil || at(taken, "metadata", "annotations", "graft/request") != "conversation:conv-b" ||
		at(taken, "metadata", "annotations", "graft/stage") != stageConversation || at(taken, "metadata", "annotations", startedMark) != "2026-01-03T00:00:00Z" || at(taken, "spec", "shutdownTime") != "2026-01-04T00:00:00Z" {
		t.Fatalf("the conversation took a spare and made it its own: %+v", taken)
	}
	settled(t, a, e, "", 2)

	// A conversation under another ceiling is another kind: it takes none,
	// and its agent's container is held to that ceiling, its request
	// brought down to it.
	e.fresh()
	e.mu.Lock()
	made := len(e.made)
	e.mu.Unlock()
	tight := conversation(t, a, "", "conv-c")
	tight.Ceiling = program.Ceiling{Memory: "512Mi", CPU: "500m"}
	e.mu.Lock()
	e.templates["graft"] = podTemplate(map[string]any{"name": "engine", "image": "registry.example.com/graft:1", "resources": map[string]any{"requests": map[string]any{"memory": "2Gi", "cpu": "250m"}}}, map[string]any{"name": "workspace", "image": "registry.example.com/graft:1"})
	e.mu.Unlock()
	box, err = a.Open(ctx, tight)
	if err != nil {
		t.Fatal(err)
	}
	engine, _ = container(at(e.sandbox(box.Run), "spec", "podTemplate").(map[string]any), EngineContainer)
	if len(e.made) != made+1 || at(engine, "resources", "limits", "memory") != "512Mi" || at(engine, "resources", "requests", "memory") != "512Mi" || at(engine, "resources", "requests", "cpu") != "250m" {
		t.Fatalf("a conversation under its own ceiling: %d made, engine %+v", len(e.made)-made, engine)
	}

	// A template's test starts its own.
	e.fresh()
	if _, err := a.Open(ctx, desk.BoxFor{Request: "r3", Stage: "test"}); err != nil || len(e.made) != made+2 {
		t.Fatalf("a test took a spare: %v, %d made", err, len(e.made)-made)
	}

	// The estate changed its SandboxTemplate above, and now Graft's image:
	// the spares made before are ended, and made again as a start makes
	// one now.
	a.Image = "registry.example.com/graft:20"
	before := e.spareNames()
	a.KeepSpares(ctx)
	after := e.spareNames()
	for n := range before {
		if after[n] {
			t.Fatalf("a spare of the old image stands: %s", n)
		}
	}
	if len(after) != 2 {
		t.Fatalf("spares made again: %d", len(after))
	}
}

// A conversation on an agent template takes a spare of that template: a
// hub that runs every conversation on the shared host on one template
// starts each with no pod start (GRF-1008).
func TestAConversationOnAnAgentTemplateTakesASpareOfThatTemplate(t *testing.T) {
	a, e := newEstate(t)
	ctx := context.Background()
	log := &lines{}
	a.Log = slog.New(slog.NewTextHandler(log, nil))
	a.Spares = 1
	if _, err := a.Open(ctx, conversation(t, a, "brief-writer", "conv-a")); err != nil {
		t.Fatal(err)
	}
	if at(e.made[0], "metadata", "annotations", agentMark) != "brief-writer" {
		t.Fatalf("a conversation's sandbox names its template: %+v", e.made[0]["metadata"])
	}
	a.KeepSpares(ctx)
	// Only the template in use keeps spares.
	if e.spareCount("brief-writer") != 1 || e.spareCount("") != 0 || e.spareCount("helper") != 0 {
		t.Fatalf("spares %d of brief-writer, %d of the estate's own, %d of helper", e.spareCount("brief-writer"), e.spareCount(""), e.spareCount("helper"))
	}
	spare := e.made[1]
	engine, _ := container(at(spare, "spec", "podTemplate").(map[string]any), EngineContainer)
	if at(spare, "metadata", "annotations", "graft/template") != "graft-work" || engine["image"] != "registry.example.com/briefs:3" {
		t.Fatalf("a spare of brief-writer is made from its SandboxTemplate and image: %+v", spare)
	}

	was := e.spareNames()
	e.fresh()
	box, err := a.Open(ctx, conversation(t, a, "brief-writer", "conv-b"))
	if err != nil {
		t.Fatal(err)
	}
	if !was[box.Run] {
		t.Fatalf("the conversation started its own: %s: %s", box.Run, log.String())
	}
	if !strings.Contains(log.String(), `msg="sandbox taken ready"`) || !strings.Contains(log.String(), "agent=brief-writer") {
		t.Fatalf("the take is not logged with its template: %s", log.String())
	}
	settled(t, a, e, "brief-writer", 1)

	// A conversation on another template takes none of brief-writer's.
	e.fresh()
	e.mu.Lock()
	made := len(e.made)
	e.mu.Unlock()
	if box, err := a.Open(ctx, conversation(t, a, "helper", "conv-c")); err != nil || was[box.Run] || len(e.made) != made+1 {
		t.Fatalf("helper took brief-writer's spare: %v", err)
	}

	// A new version of the template, a new image, and a new SandboxTemplate
	// each end its spares and make them again.
	for i, change := range []func(){
		func() { a.Prog.Template("brief-writer").Version = 2 },
		func() { a.Prog.Template("brief-writer").Image = "registry.example.com/briefs:4" },
		func() {
			e.mu.Lock()
			defer e.mu.Unlock()
			e.templates["graft-work"] = podTemplate(map[string]any{"name": "engine", "image": "registry.example.com/graft:2"}, map[string]any{"name": "workspace", "image": "registry.example.com/graft:2"})
		},
	} {
		before := map[string]bool{}
		for n := range e.spareNames() {
			if at(e.sandbox(n), "metadata", "annotations", agentMark) == "brief-writer" {
				before[n] = true
			}
		}
		change()
		a.KeepSpares(ctx)
		after := e.spareNames()
		for n := range before {
			if after[n] {
				t.Fatalf("change %d: an old spare stands: %s", i, n)
			}
		}
		if e.spareCount("brief-writer") != 1 {
			t.Fatalf("brief-writer's spare made again: %d", e.spareCount("brief-writer"))
		}
	}
	for n := range e.spareNames() {
		engine, _ := container(at(e.sandbox(n), "spec", "podTemplate").(map[string]any), EngineContainer)
		if at(e.sandbox(n), "metadata", "annotations", agentMark) == "brief-writer" && engine["image"] != "registry.example.com/briefs:4" {
			t.Fatalf("brief-writer's spare runs %v", engine["image"])
		}
	}
}

// Each template's spares grow with its own use, shrink as it falls, and end
// once nobody has started on it for spareUse, read from the cluster alone,
// so a Graft that leads after reads the same (GRF-1008).
func TestEachTemplatesSparesFollowItsOwnUse(t *testing.T) {
	a, e := newEstate(t)
	ctx := context.Background()
	a.Spares, a.SpareShare = 1, 50
	var held []*desk.Box
	for _, id := range []string{"conv-a", "conv-b", "conv-c"} {
		e.fresh()
		box, err := a.Open(ctx, conversation(t, a, "brief-writer", id))
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, box)
	}
	e.fresh()
	helper, err := a.Open(ctx, conversation(t, a, "helper", "conv-d"))
	if err != nil {
		t.Fatal(err)
	}
	a.KeepSpares(ctx)
	// Half of brief-writer's three, rounded up, is two; helper's one keeps
	// the floor; the estate's own is not used.
	if e.spareCount("brief-writer") != 2 || e.spareCount("helper") != 1 || e.spareCount("") != 0 {
		t.Fatalf("spares %d of brief-writer, %d of helper, %d of the estate's own", e.spareCount("brief-writer"), e.spareCount("helper"), e.spareCount(""))
	}
	// Use falls: the spares past the share end.
	held[0].Close(ctx)
	held[1].Close(ctx)
	a.KeepSpares(ctx)
	if e.spareCount("brief-writer") != 1 {
		t.Fatalf("one in use keeps the floor: %d", e.spareCount("brief-writer"))
	}
	// A spare the cluster ended is made again.
	for n := range e.spareNames() {
		e.mu.Lock()
		e.finished[n] = true
		e.mu.Unlock()
	}
	a.KeepSpares(ctx)
	if e.spareCount("brief-writer") != 1 || e.spareCount("helper") != 1 || len(e.deleted) < 3 {
		t.Fatalf("ended spares made again: %d, %d, ended %v", e.spareCount("brief-writer"), e.spareCount("helper"), e.deleted)
	}
	// Every conversation ends: the last start, kept on the spares, keeps
	// the floor for a day.
	held[2].Close(ctx)
	helper.Close(ctx)
	a.now = func() time.Time { return time.Date(2026, 1, 3, 2, 0, 0, 0, time.UTC) }
	a.KeepSpares(ctx)
	if e.spareCount("brief-writer") != 1 || e.spareCount("helper") != 1 {
		t.Fatalf("a template used within the day keeps its floor: %d, %d", e.spareCount("brief-writer"), e.spareCount("helper"))
	}
	a.now = func() time.Time { return time.Date(2026, 1, 3, 4, 0, 0, 0, time.UTC) }
	a.KeepSpares(ctx)
	if len(e.spareNames()) != 0 {
		t.Fatalf("templates nobody started on for a day keep spares: %v", e.spareNames())
	}
}
