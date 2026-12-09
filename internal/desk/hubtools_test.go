package desk

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/store"
	"github.com/orchard-suite/graft/internal/vantage"
)

// triage is a workspace job that works the requests filed in its
// workspace as its own agent in the hub (GRF-5012).
const triage = `
name: triage
version: 1
owner: lead@example.com
discipline: work
runs: workspace
image: registry.example.com/agents/triage:1.0.0
model: claude-sonnet-5-5
instructions: Triage each new request.
budget: { run: 2, window: 1000, per: 1d }
runs_per_person: 1
lives: 1h
waits: 1d
tools:
- { id: hub, authority: hub, paths: [/items], changes: true, undo: true, description: Reads and works the workspace's items. }
risks: { strangers: true, acts: true }
tests:
- { task: Say hello., expect: [hello] }
`

// hubStub is the Vantage hub as a job's agent reaches it: it narrows the
// agent's token to the install a call names, unless wide, and refuses a
// move to ready.
type hubStub struct {
	mu    sync.Mutex
	wide  bool
	calls []string
	// files are the files the hub was sent: each one's type, name, and bytes.
	files []string
}

// pngBytes stand for a picture: bytes that are not text.
var pngBytes = []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0xff}

func (h *hubStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	h.calls = append(h.calls, r.Method+" "+r.URL.RequestURI()+" "+r.Header.Get("Authorization")+" "+r.Header.Get(vantage.InstallHeader)+" "+r.Header.Get(vantage.RunHeader)+" "+r.Header.Get(vantage.RunKindHeader)+" "+string(body))
	if r.Header.Get("Authorization") != "Bearer triage-token" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch {
	case r.URL.Path == "/api/v1/workspaces":
		ws := []map[string]string{{"slug": "intake"}}
		if h.wide || r.Header.Get(vantage.InstallHeader) != "ins_3" {
			ws = append(ws, map[string]string{"slug": "finance"})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"workspaces": ws})
	case r.URL.Path == "/api/v1/items/REQ-1/files/f1":
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBytes)
	case r.URL.Path == "/api/v1/items/REQ-1/files" && r.Method == http.MethodPost:
		h.files = append(h.files, r.Header.Get("Content-Type")+" "+r.URL.Query().Get("name")+" "+string(body))
		_, _ = io.WriteString(w, `{"id":"f2"}`)
	case r.URL.Path == "/api/v1/items/REQ-1/move" && strings.Contains(string(body), "ready"):
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"error":"only a person accepts work into ready"}`)
	default:
		_, _ = io.WriteString(w, `{"ok":true}`)
	}
}

func (h *hubStub) seen() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.calls...)
}

// triageFixture is the job fixture with the triage job in place, tested,
// installed in intake to act, and its agent's door at the stub hub.
func triageFixture(t *testing.T, guidance string) (*fixture, *hubStub) {
	t.Helper()
	fx, _ := jobFixture(t)
	tmpl, err := program.ParseTemplate([]byte(triage))
	if err != nil {
		t.Fatal(err)
	}
	fx.d.prog.Agents = []*program.Template{tmpl}
	_ = fx.st.PutTemplateTest(context.Background(), store.TemplateTest{Name: "triage", Version: 1, Passed: true})
	fx.vantage.PutInstall(vantage.Install{ID: "ins_3", Template: "triage", Workspace: "intake", Mode: vantage.ModeWorkspace, On: true, By: "owner@example.com",
		Acts: vantage.ActsDo, Guidance: guidance}, nil)
	h := &hubStub{}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	fx.d.doors = map[string]vantage.Door{"triage": vantage.NewAgent(srv.URL, "triage-token")}
	return fx, h
}

func firedTriage(run string) Fired {
	return Fired{Event: "e-" + run, Install: "ins_3", Template: "triage", Workspace: "intake", Mode: vantage.ModeWorkspace, Run: run, Trigger: `{"on":"item","events":["created"],"kinds":["REQ"]}`}
}

func TestAWorkspaceJobWorksTheHubAsItsAgentInItsInstallsWorkspaceAndARefusedActIsNeverSentAgain(t *testing.T) {
	fx, h := triageFixture(t, "Label each request by its team. Ask the filer when it is unclear.")
	ctx := context.Background()
	var read, note, ready, again, outside *ToolResult
	fx.rt.work = func(dir, prompt string) error {
		for _, want := range []string{"Triage each new request.", "Workspace: intake", "`acts: do`", "Label each request by its team.", "you work in the workspace intake; the hub decides what else you may read", "do not send it again", "A refused call the job got done without is not left."} {
			if !strings.Contains(prompt, want) {
				t.Errorf("the brief lacks %q", want)
			}
		}
		read = fx.agentCalls(dir, "hub", map[string]any{"path": "/items", "query": "kinds=REQ&state=new"})
		note = fx.agentCalls(dir, "hub", map[string]any{"method": "POST", "path": "/items/REQ-1/notes", "body": `{"text":"Which team owns this?"}`})
		ready = fx.agentCalls(dir, "hub", map[string]any{"method": "POST", "path": "/items/REQ-1/move", "body": `{"to":"ready"}`})
		again = fx.agentCalls(dir, "hub", map[string]any{"method": "POST", "path": "/items/REQ-1/move", "body": `{"to":"ready"}`})
		outside = fx.agentCalls(dir, "hub", map[string]any{"path": "/installs"})
		writeEvidence(t, dir, workOut{Finished: true, Summary: "Triaged.", Left: []string{"the hub refused moving REQ-1 to ready"}})
		return nil
	}
	r, _, err := fx.d.Fire(ctx, firedTriage("job-ins_3-01"))
	if err != nil || r.Job.Acts != vantage.ActsDo || r.Person != "owner@example.com" {
		t.Fatalf("fired: %+v %v", r, err)
	}
	fx.d.Run(ctx, r.ID)
	if read == nil || read.State != "succeeded" || note.State != "succeeded" {
		t.Fatalf("the read and the note: %+v %+v", read, note)
	}
	if ready.State != "refused" || !strings.Contains(ready.Text, "only a person accepts work into ready") {
		t.Errorf("the refused move: %+v", ready)
	}
	if again.State != "refused" || !strings.Contains(again.Text, "refused this exact act earlier") {
		t.Errorf("the move asked again: %+v", again)
	}
	for _, refused := range []*ToolResult{ready, again} {
		if !strings.Contains(refused.Text, "When part of the job could not be done without it") || !strings.Contains(refused.Text, "A refused call the job got done without is not left.") {
			t.Errorf("a refused act says when it is left: %s", refused.Text)
		}
	}
	if outside.State != "refused" || !strings.Contains(outside.Text, "reaches only /items") {
		t.Errorf("a path the tool does not reach: %+v", outside)
	}
	calls := h.seen()
	moves := 0
	for _, c := range calls {
		if !strings.Contains(c, "Bearer triage-token ins_3") {
			t.Errorf("a call without the agent's token and its install: %s", c)
		}
		if strings.Contains(c, "/installs") {
			t.Errorf("a call outside the tool's paths reached the hub: %s", c)
		}
		if strings.Contains(c, "/api/v1/items") && !strings.Contains(c, "ins_3 job-ins_3-01 routine:ins_3 ") {
			t.Errorf("a run's call that does not name its run and install: %s", c)
		}
		if strings.HasPrefix(c, "POST /api/v1/items/REQ-1/move") {
			moves++
		}
	}
	if moves != 1 || !strings.HasPrefix(calls[0], "GET /api/v1/workspaces ") || !strings.HasPrefix(calls[1], "GET /api/v1/items?kinds=REQ&state=new ") {
		t.Errorf("the hub heard %d moves, and %v", moves, calls)
	}
	got, _ := fx.st.Get(ctx, r.ID)
	if got.State != store.StateFailed || !strings.Contains(got.Error, "refused moving REQ-1") {
		t.Errorf("a run that left a refused act ends failed with it: %s %q", got.State, got.Error)
	}
	// The run's catalog entry lists each refusal and why, so whoever reads
	// it needs no log.
	entry := fx.hub.runEntries[len(fx.hub.runEntries)-1]
	if len(entry.Refused) != 3 || !strings.HasPrefix(entry.Refused[0], "hub: 403 Forbidden: ") || !strings.Contains(entry.Refused[0], "only a person accepts work into ready") ||
		!strings.Contains(entry.Refused[1], "refused this exact act earlier") || !strings.Contains(entry.Refused[2], "reaches only /items") {
		t.Errorf("the run's entry lists as refused: %q", entry.Refused)
	}
}

func TestAJobRunsNothingWhereTheHubDoesNotConfineItsAgentToTheInstallsWorkspace(t *testing.T) {
	fx, h := triageFixture(t, "")
	h.wide = true
	ctx := context.Background()
	ran := false
	fx.rt.work = func(dir, prompt string) error {
		ran = true
		return nil
	}
	r, _, err := fx.d.Fire(ctx, firedTriage("job-ins_3-02"))
	if err != nil {
		t.Fatal(err)
	}
	fx.d.Run(ctx, r.ID)
	got, _ := fx.st.Get(ctx, r.ID)
	if ran || got.State != store.StateFailed || !strings.Contains(got.Error, "does not confine") || !strings.Contains(got.Error, "intake, finance") {
		t.Fatalf("ran %v, ended %s: %s", ran, got.State, got.Error)
	}
}

func TestAJobSuggestsUnlessItsInstallLetsItActAndGuidanceLosesItsSecrets(t *testing.T) {
	fx, _ := triageFixture(t, "Ask on the item. Token: ghp_"+strings.Repeat("a", 36))
	fx.vantage.PutInstall(vantage.Install{ID: "ins_3", Template: "triage", Workspace: "intake", Mode: vantage.ModeWorkspace, On: true, By: "owner@example.com",
		Guidance: "Ask on the item. Token: ghp_" + strings.Repeat("a", 36)}, nil)
	r, _, err := fx.d.Fire(context.Background(), firedTriage("job-ins_3-03"))
	if err != nil {
		t.Fatal(err)
	}
	if r.Job.Acts != vantage.ActsSuggest || strings.Contains(r.Job.Guidance, "ghp_") || !strings.Contains(r.Job.Guidance, "Ask on the item.") {
		t.Fatalf("the job: %+v", r.Job)
	}
	brief := jobBrief(r, fx.d.prog.Agents[0])
	if !strings.Contains(brief, "`acts: suggest`") || !strings.Contains(brief, "Change no item's labels") {
		t.Errorf("the brief: %s", brief)
	}
}

func TestAJobsHubToolCarriesAFileEachWayAndTheAgentNeverReadsItsBytes(t *testing.T) {
	fx, h := triageFixture(t, "")
	ctx := context.Background()
	page := "<!doctype html><title>Prices</title><p>Prices answer from a cache.</p>"
	file := func(data string) map[string]any {
		return map[string]any{"name": "page.html", "type": "text/html", "data": base64.StdEncoding.EncodeToString([]byte(data))}
	}
	var saved, sent, both, secret, shaped *ToolResult
	fx.rt.work = func(dir, prompt string) error {
		saved = fx.agentCalls(dir, "hub", map[string]any{"path": "/items/REQ-1/files/f1", "save": true})
		sent = fx.agentCalls(dir, "hub", map[string]any{"method": "POST", "path": "/items/REQ-1/files", "query": "name=page.html", "file": file(page)})
		both = fx.agentCalls(dir, "hub", map[string]any{"method": "POST", "path": "/items/REQ-1/files", "query": "name=page.html", "file": file(page), "body": `{"a":1}`})
		secret = fx.agentCalls(dir, "hub", map[string]any{"method": "POST", "path": "/items/REQ-1/files", "query": "name=key.html", "file": file("token: ghp_" + strings.Repeat("a", 36))})
		shaped = fx.agentCalls(dir, "hub", map[string]any{"method": "POST", "path": "/items/REQ-1/files", "query": "name=page.html", "file": "/tmp/page.html"})
		writeEvidence(t, dir, workOut{Finished: true, Summary: "Made the page."})
		return nil
	}
	r, _, err := fx.d.Fire(ctx, firedTriage("job-ins_3-04"))
	if err != nil {
		t.Fatal(err)
	}
	fx.d.Run(ctx, r.ID)
	if saved == nil || saved.State != "succeeded" || saved.File == nil || saved.File.Type != "image/png" || saved.File.Data != base64.StdEncoding.EncodeToString(pngBytes) {
		t.Fatalf("the saved answer: %+v", saved)
	}
	if !strings.Contains(saved.Text, "10 bytes of image/png") || strings.Contains(saved.Text, "PNG") {
		t.Errorf("the agent reads the answer's size and type, never its bytes: %q", saved.Text)
	}
	if sent.State != "succeeded" || sent.File != nil || !strings.Contains(sent.Text, `{"id":"f2"}`) {
		t.Errorf("the sent file: %+v", sent)
	}
	if both.State != "refused" || !strings.Contains(both.Text, "never both") {
		t.Errorf("a body and a file: %+v", both)
	}
	if secret.State != "refused" || !strings.Contains(secret.Text, "looked like it held a secret") {
		t.Errorf("a file with a secret: %+v", secret)
	}
	if shaped.State != "refused" || !strings.Contains(shaped.Text, "graft tool call <id> file=<path>") {
		t.Errorf("a file that is only a path: %+v", shaped)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.files) != 1 || h.files[0] != "text/html page.html "+page {
		t.Errorf("the hub was sent %v", h.files)
	}
	// What the run keeps of the saved answer is its line, never the file.
	kept, _ := fx.st.Evidence(ctx, r.ID)
	if len(kept) == 0 {
		t.Error("the run kept no evidence of its calls")
	}
	for _, e := range kept {
		if strings.Contains(e.Body, base64.StdEncoding.EncodeToString(pngBytes)) || strings.Contains(e.Body, "PNG") {
			t.Errorf("the run kept the file's bytes as evidence: %q", e.Body)
		}
	}
}
