package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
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
	e := &estate{sandboxes: map[string]map[string]any{}, work: t.TempDir(), templates: map[string]map[string]any{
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
			// Spares are listed apart from the sandboxes sessions hold.
			sel := r.URL.Query().Get("labelSelector")
			if sel != programLabel+"=acme,"+spareLabel+"=true" && sel != programLabel+"=acme,"+spareLabel+"!=true" {
				t.Errorf("listed with %q", sel)
			}
			items := []map[string]any{}
			for n, sb := range e.sandboxes {
				meta, _ := sb["metadata"].(map[string]any)
				labels, _ := meta["labels"].(map[string]any)
				if (labels[spareLabel] == "true") != strings.HasSuffix(sel, spareLabel+"=true") {
					continue
				}
				items = append(items, map[string]any{"metadata": map[string]any{"name": n, "creationTimestamp": "2026-01-02T03:04:05Z", "resourceVersion": "1", "annotations": meta["annotations"]},
					"status": map[string]any{"podIPs": []string{"10.0.0.7"}, "conditions": []map[string]any{{"type": "Ready", "status": "True"}}}})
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
			for k, v := range at(p, "metadata", "labels").(map[string]any) {
				if v == nil {
					delete(meta["labels"].(map[string]any), k)
				}
			}
			for k, v := range at(p, "metadata", "annotations").(map[string]any) {
				meta["annotations"].(map[string]any)[k] = v
			}
			e.sandboxes[name]["spec"].(map[string]any)["shutdownTime"] = at(p, "spec", "shutdownTime")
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
	prog := &program.Program{Name: "acme", Agents: []*program.Template{{Name: "brief-writer", Discipline: "work", Image: "registry.example.com/briefs:3"}}}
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
	if !strings.HasPrefix(id, "graft-") || box.Run != id || box.Held["run"] != id || box.Held["token"] == "" || !box.Timed || box.Address != "10.0.0.7" {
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
	if raw, _ := json.Marshal(sb); strings.Contains(string(raw), "the-sessions-own") || strings.Contains(string(raw), box.Held["token"]) {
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

func TestAnAgentTemplatesSandboxStartsFromItsDisciplinesTemplateAndItsOwnImage(t *testing.T) {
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

func TestASeatsComputerStartsFromTheScratchTemplateOnNoEntry(t *testing.T) {
	a, e := newEstate(t)
	ctx := context.Background()
	if _, err := a.Open(ctx, desk.BoxFor{Scratch: true}); !errors.Is(err, desk.ErrNoScratch) {
		t.Fatalf("with no scratch template: %v", err)
	}
	if _, err := a.Open(ctx, desk.BoxFor{Warm: true}); !errors.Is(err, desk.ErrNoWarm) {
		t.Fatalf("with no warm template: %v", err)
	}
	a.Scratch, a.ScratchImage = "graft-scratch", "registry.example.com/graft-runtime:19"
	for name, f := range map[string]desk.BoxFor{
		"secret": {Scratch: true, Secret: "the-seats-own"},
		"entry":  {Scratch: true, Entity: "repository:acme-api"},
		"reach":  {Scratch: true, Reach: []string{"example.com"}},
	} {
		if _, err := a.Open(ctx, f); err == nil {
			t.Errorf("%s: a scratch box took it", name)
		}
	}
	box, err := a.Open(ctx, desk.BoxFor{Request: "seat:seat-turn-1", Stage: "scratch", For: "user@example.com", Scratch: true})
	if err != nil {
		t.Fatal(err)
	}
	defer box.Close(ctx)
	// A scratch template has no engine: the image is its workspace's.
	ws, _ := container(at(e.made[0], "spec", "podTemplate").(map[string]any), WorkspaceContainer)
	if len(e.made) != 1 || at(e.made[0], "metadata", "annotations", "graft/template") != "graft-scratch" || ws["image"] != "registry.example.com/graft-runtime:19" {
		t.Fatalf("made %v", e.made)
	}
}

func TestSandboxesNoSessionHoldsAreListedEndedAndRejoined(t *testing.T) {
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
	// The next Graft finds it by what the first held, with the token its
	// workspace already took.
	again, err := a.Rejoin(ctx, desk.BoxFor{Request: "r1", Stage: "build"}, box.Held)
	if err != nil || again.Run != box.Run {
		t.Fatalf("rejoin: %+v %v", again, err)
	}
	if res, err := again.WS.Run(ctx, io.Discard, shell.Cmd{Dir: e.work, Args: []string{"sh", "-c", "echo again"}}); err != nil || strings.TrimSpace(res.Output) != "again" {
		t.Fatalf("run: %q %v", res.Output, err)
	}
	if err := a.EndStray(ctx, box.Run, "nothing held it"); err != nil || len(e.deleted) != 1 {
		t.Fatalf("end: %v, deleted %v", err, e.deleted)
	}
	// One already gone is ended, and one gone is not rejoined.
	if err := a.EndStray(ctx, box.Run, "nothing held it"); err != nil {
		t.Fatalf("end again: %v", err)
	}
	if _, err := a.Rejoin(ctx, desk.BoxFor{}, box.Held); err == nil {
		t.Fatal("rejoined a sandbox that is gone")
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

// A start of the estate's own template takes a spare that waits ready, with
// no pod start, and a spare holds nothing until then (GRF-1008).
func TestASpareWaitsReadyAndAConversationTakesItWithNoPodStart(t *testing.T) {
	a, e := newEstate(t)
	ctx := context.Background()
	a.Spares = 2
	a.KeepSpares(ctx)
	spares := func() (n int) {
		e.mu.Lock()
		defer e.mu.Unlock()
		for _, sb := range e.sandboxes {
			if at(sb, "metadata", "labels", spareLabel) == "true" {
				n++
			}
		}
		return n
	}
	if spares() != 2 || len(e.made) != 2 || at(e.made[0], "metadata", "annotations", imageMark) != a.spareMark() || at(e.made[0], "spec", "podTemplate", "spec", "containers") == nil {
		t.Fatalf("two spares of the estate's own image: %d, %+v", spares(), e.made)
	}
	if standing, err := a.Standing(ctx); err != nil || len(standing) != 0 {
		t.Fatalf("a spare is no stray: %v %v", standing, err)
	}

	a.now = func() time.Time { return time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC) }
	spareNames := []any{at(e.made[0], "metadata", "name"), at(e.made[1], "metadata", "name")}
	box, err := a.Open(ctx, desk.BoxFor{Request: "conversation:conv-a", Stage: "conversation", For: "ana@example.com", Secret: "its-own", Ceiling: a.Prog.Ceiling(nil)})
	if err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	taken := e.sandboxes[box.Run]
	e.mu.Unlock()
	if taken == nil || (box.Run != spareNames[0] && box.Run != spareNames[1]) || at(taken, "metadata", "labels", spareLabel) != nil || at(taken, "metadata", "annotations", "graft/request") != "conversation:conv-a" || at(taken, "spec", "shutdownTime") != "2026-01-04T00:00:00Z" {
		t.Fatalf("the conversation took a spare and made it its own: %+v", taken)
	}
	deadline := time.Now().Add(5 * time.Second)
	for spares() != 2 {
		if time.Now().After(deadline) {
			t.Fatalf("the spare taken was not made again: %d stand", spares())
		}
		time.Sleep(5 * time.Millisecond)
	}

	// A conversation under another ceiling takes none, and its agent's
	// container is held to that ceiling, its request brought down to it.
	e.mu.Lock()
	e.ws = &workspace.Server{Root: e.work, Claimable: true}
	e.templates["graft"] = podTemplate(map[string]any{"name": "engine", "image": "registry.example.com/graft:1", "resources": map[string]any{"requests": map[string]any{"memory": "2Gi", "cpu": "250m"}}}, map[string]any{"name": "workspace", "image": "registry.example.com/graft:1"})
	made0 := len(e.made)
	e.mu.Unlock()
	tight, err := a.Open(ctx, desk.BoxFor{Request: "conversation:conv-b", Stage: "conversation", For: "ana@example.com", Secret: "its-own", Ceiling: program.Ceiling{Memory: "512Mi", CPU: "500m"}})
	if err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	sb := e.sandboxes[tight.Run]
	e.mu.Unlock()
	engine, _ := container(at(sb, "spec", "podTemplate").(map[string]any), EngineContainer)
	if len(e.made) != made0+1 || at(engine, "resources", "limits", "memory") != "512Mi" || at(engine, "resources", "limits", "cpu") != "500m" || at(engine, "resources", "requests", "memory") != "512Mi" || at(engine, "resources", "requests", "cpu") != "250m" {
		t.Fatalf("a conversation under its own ceiling: %d made, engine %+v", len(e.made)-made0, engine)
	}
	if spareEngine, _ := container(at(taken, "spec", "podTemplate").(map[string]any), EngineContainer); at(spareEngine, "resources", "limits", "memory") != program.DefaultMemory {
		t.Fatalf("a spare is held to the ceiling of a conversation on no template: %+v", spareEngine)
	}

	// An agent template's start runs its own image, so it takes none. Its
	// pod's workspace is a new one.
	e.mu.Lock()
	e.ws = &workspace.Server{Root: e.work, Claimable: true}
	made := len(e.made)
	e.mu.Unlock()
	if _, err := a.Open(ctx, desk.BoxFor{Request: "r2", Stage: "work", Template: "brief-writer"}); err != nil {
		t.Fatal(err)
	}
	if spares() != 2 || len(e.made) != made+1 {
		t.Fatalf("an agent template's start took a spare: %d spares, %d made", spares(), len(e.made)-made)
	}

	// A new Graft image ends the spares made with the old one.
	a.Image = "registry.example.com/graft:20"
	a.KeepSpares(ctx)
	if spares() != 2 || len(e.deleted) != 2 {
		t.Fatalf("the old image's spares were not made again: %d spares, %v ended", spares(), e.deleted)
	}
}
