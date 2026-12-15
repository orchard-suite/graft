package hub

import (
	"context"
	"errors"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/orchard-suite/graft/internal/program"
)

const tmpl = `
name: brief-writer
version: 4
owner: lead@example.com
discipline: work
image: registry.example.com/agents/brief-writer:1
model: claude-sonnet-5-5
instructions: Write briefs.
budget: { run: 2, window: 10, per: 7d }
runs_per_person: 1
lives: 1h
waits: 1d
reach: [registry.npmjs.org]
tools:
- { id: send-mail, authority: machine, action: acme_send, changes: true, sends_out: true }
risks: { acts: true }
waits_for: [send-mail]
handed_by: [{ values: [lead@example.com] }]
offered: { kinds: [CR] }
tests: [{ task: Say hi., expect: [hi] }]
`

func TestATemplateIsWrittenToBeVettedWithItsActionAndARunPointsAtIt(t *testing.T) {
	h, fk, _ := setup(t, nil)
	tm, err := program.ParseTemplate([]byte(tmpl))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := h.PutTemplate(ctx, tm, Entry{Tested: "not yet run"}, true); err != nil {
		t.Fatal(err)
	}
	put := fk.bodies["PUT /v1/ingest/entities/agent_template/brief-writer"]
	fields, _ := put["fields"].(map[string]any)
	if put["vet"] != true || fields["version"] != float64(4) || fields["owner"] != "lead@example.com" || fields["reach"] != "registry.npmjs.org" ||
		fields["tools"] != "send-mail: machine, every act waits for a person" || fields["tested"] != "not yet run" || fields["runs"] != "item" || fields["hosted"] != false {
		t.Fatalf("the entry: %v", put)
	}
	if _, ok := fk.bodies["PUT /v1/actions/graft_acme_agent_brief_writer"]; !ok {
		t.Fatalf("no action declared: %v", fk.calls)
	}
	if err := h.PutTemplate(ctx, tm, Entry{Tested: "passed"}, false); err != nil {
		t.Fatal(err)
	}
	if put := fk.bodies["PUT /v1/ingest/entities/agent_template/brief-writer"]; put["vet"] != nil {
		t.Fatal("a version already vetted was marked to vet again")
	}
	if err := h.PutRun(ctx, Run{ID: "r1", Template: "brief-writer", Version: 4, State: "working", Person: "lead@example.com", RequestedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	run := fk.bodies["PUT /v1/ingest/entities/agent_run/acme-r1"]
	if rel, _ := run["relations"].(map[string]any); rel["template"] != "agent_template:brief-writer" {
		t.Fatalf("the run: %v", run)
	}
}

func TestALiveTemplatesEntrySaysWhoseToolsItNames(t *testing.T) {
	h, fk, _ := setup(t, nil)
	tm, err := program.ParseTemplate([]byte(`
name: mail
version: 1
owner: lead@example.com
runs: live
covers: personal
tools:
- { id: lookup, authority: machine, action: acme_lookup }
`))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.PutTemplate(context.Background(), tm, Entry{Tested: "none"}, true); err != nil {
		t.Fatal(err)
	}
	fields, _ := fk.bodies["PUT /v1/ingest/entities/agent_template/mail"]["fields"].(map[string]any)
	if fields["runs"] != "live" || fields["covers"] != "personal" || fields["tools"] != "lookup: machine" {
		t.Fatalf("the entry: %v", fields)
	}
	// A template with an agent of its own says nothing here.
	other, _ := program.ParseTemplate([]byte(tmpl))
	if err := h.PutTemplate(context.Background(), other, Entry{Tested: "passed"}, false); err != nil {
		t.Fatal(err)
	}
	if fields, _ := fk.bodies["PUT /v1/ingest/entities/agent_template/brief-writer"]["fields"].(map[string]any); fields["covers"] != "" {
		t.Fatalf("an item template's entry covers %v", fields["covers"])
	}
}

func TestSeesAsksWhetherThePersonSeesTheEntity(t *testing.T) {
	h, fk, _ := setup(t, nil)
	fk.answers = map[string]string{"POST /v1/access/lets-in": `{"letsIn":false}`}
	sees, err := h.Sees(context.Background(), "lead@example.com", "agent_template:brief-writer")
	if err != nil || sees {
		t.Fatalf("%v %v", sees, err)
	}
	body := fk.bodies["POST /v1/access/lets-in"]
	if body["entity"] != "agent_template:brief-writer" || body["address"] != "lead@example.com" || body["grants"] != nil {
		t.Fatalf("asked %v", body)
	}
}

// hubTypes are the field types the catalog hub takes.
var hubTypes = map[string]bool{"string": true, "number": true, "boolean": true, "datetime": true, "enum": true, "url": true, "markdown": true,
	"object": true, "array": true, "email": true, "user": true}

func TestTheTemplateAndRunBlueprintsAreOfferedInTheHubsOwnShape(t *testing.T) {
	h, fk, _ := setup(t, nil)
	if err := h.PutRun(context.Background(), Run{ID: "r1", Template: "brief-writer", Person: "lead@example.com"}); err != nil {
		t.Fatal(err)
	}
	offered, _ := fk.bodies["PUT /v1/ingest/blueprints"]["blueprints"].([]any)
	if len(offered) != 2 {
		t.Fatalf("offered %v", offered)
	}
	ids := map[string]bool{}
	for _, b := range offered {
		bp := b.(map[string]any)
		id, _ := bp["id"].(string)
		fields, _ := bp["fields"].(map[string]any)
		if id == "" || len(fields) == 0 || bp["identifier"] != nil || bp["schema"] != nil {
			t.Fatalf("a blueprint not in the hub's shape, which reads its id and fields: %v", bp)
		}
		ids[id] = true
		for name, f := range fields {
			if typ, _ := f.(map[string]any)["type"].(string); !hubTypes[typ] {
				t.Errorf("%s.%s has type %q, which the hub does not take", id, name, typ)
			}
		}
	}
	if !ids["agent_template"] || !ids["agent_run"] {
		t.Fatalf("offered %v", ids)
	}
}

func TestARunsRecordCarriesItsCostsTokensTasksAndLinks(t *testing.T) {
	h, fk, _ := setup(t, nil)
	seconds, model, sandbox := 1234.4, 10.804, 0.2049
	posted := time.Date(2030, 1, 2, 10, 0, 0, 0, time.UTC)
	r := Run{ID: "r1", Template: "brief-writer", Version: 2, State: "accepted", Person: "lead@example.com", Item: "https://vantage.example.com/i/CR-1", RequestedAt: posted,
		URL: "https://graft.example.com/#r1", Summary: "Wrote the brief.", LogURL: "https://graft.example.com/api/requests/r1/log",
		OutputURL: "https://vantage.example.com/f/brief.md", SandboxRun: "https://hub.example.com/actions/runs/sbx-1",
		Tasks: []Task{{Text: "A brief is in a file", Proven: true}, {Text: "The customer is\nlooked up"}},
		Spend: Spend{TotalUSD: 9.991, AgentRuns: 2},
		Meter: Meter{Calls: 3, UnknownCalls: 0, Input: 2000, Output: 300, CacheRead: 1000, CacheWrite: 400, RuntimeTokens: 4000,
			SandboxSeconds: &seconds, ModelUSD: &model, SandboxUSD: &sandbox,
			StartedAt: posted.Add(42 * time.Second), PeakMemoryBytes: 805306368, PeakCPUMillicores: 1754}}
	if err := h.PutRun(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	fields := fk.bodies["PUT /v1/ingest/entities/agent_run/acme-r1"]["fields"].(map[string]any)
	want := map[string]any{
		"sandbox_seconds": float64(1234), "cost_sandbox_usd": 0.2, "cost_model_usd": 10.8, "cost_usd": 11.0, "cost_runtime_usd": 9.99,
		"tokens_input": float64(2000), "tokens_output": float64(300), "tokens_cache_read": float64(1000), "tokens_cache_write": float64(400),
		"model_calls": float64(3), "model_calls_unknown": float64(0), "tokens_unseen": true, "agent_runs": float64(2),
		"tasks":   "- proven: A brief is in a file\n- not proven: The customer is looked up\n",
		"summary": "Wrote the brief.", "log_url": r.LogURL, "output_url": r.OutputURL, "sandbox_run": r.SandboxRun,
		"requested_at": "2030-01-02T10:00:00Z", "started_at": "2030-01-02T10:00:42Z", "queued_seconds": float64(42),
		"peak_memory_mib": float64(768), "peak_cpu_cores": 1.75,
	}
	for k, v := range want {
		if fields[k] != v {
			t.Errorf("%s = %#v, want %#v", k, fields[k], v)
		}
	}
	// Every field the record writes is one the blueprint offers.
	var runFields map[string]any
	for _, b := range fk.bodies["PUT /v1/ingest/blueprints"]["blueprints"].([]any) {
		if bp := b.(map[string]any); bp["id"] == RunBlueprint {
			runFields = bp["fields"].(map[string]any)
		}
	}
	for k := range fields {
		if _, ok := runFields[k]; !ok {
			t.Errorf("the record writes %s, which the blueprint does not offer", k)
		}
	}

	// An unknown cost is left out, never written as zero, and so is their sum.
	r.Meter.ModelUSD = nil
	r.Meter.RuntimeTokens = 100
	if err := h.PutRun(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	fields = fk.bodies["PUT /v1/ingest/entities/agent_run/acme-r1"]["fields"].(map[string]any)
	for _, k := range []string{"cost_model_usd", "cost_usd"} {
		if _, has := fields[k]; has {
			t.Errorf("%s written while unknown: %v", k, fields[k])
		}
	}
	if fields["cost_sandbox_usd"] != 0.2 || fields["tokens_unseen"] != false {
		t.Errorf("the rest: %v", fields)
	}
}

// linked is a program file that names the catalog blueprints of its
// templates' models and images.
const linked = file + `
models: { blueprint: llm_model }
images: { blueprint: container_image }
`

const (
	modelPath = "GET /v1/entities/llm_model/claude-sonnet-5-5"
	imagePath = "GET /v1/entities/container_image/registry.example.com/agents/brief-writer:1"
)

func TestATemplatesModelAndImageAreRelationsOfferedToTheProgramsBlueprintsAndWritten(t *testing.T) {
	h, fk, _ := setupFile(t, linked, nil)
	fk.answers = map[string]string{modelPath: `{"blueprint":"llm_model","key":"claude-sonnet-5-5","fields":{"input_usd_per_million_tokens":3,"output_usd_per_million_tokens":15,"cache_read_usd_per_million_tokens":0.3,"cache_write_usd_per_million_tokens":3.75}}`,
		imagePath: `{"blueprint":"container_image","key":"registry.example.com/agents/brief-writer:1"}`}
	// The template pins a digest after its tag; the catalog keys the tag.
	tm, err := program.ParseTemplate([]byte(strings.Replace(tmpl, "brief-writer:1\n", "brief-writer:1@sha256:0f1e2d\n", 1)))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.PutTemplate(context.Background(), tm, Entry{Tested: "passed"}, true); err != nil {
		t.Fatal(err)
	}
	var offered map[string]any
	for _, b := range fk.bodies["PUT /v1/ingest/blueprints"]["blueprints"].([]any) {
		if bp := b.(map[string]any); bp["id"] == program.TemplateBlueprint {
			offered = bp
		}
	}
	rels, _ := offered["relations"].(map[string]any)
	model, _ := rels["model"].(map[string]any)
	image, _ := rels["image"].(map[string]any)
	if model["target"] != "llm_model" || image["target"] != "container_image" {
		t.Fatalf("offered relations %v", rels)
	}
	fields := offered["fields"].(map[string]any)
	if _, ok := fields["model"]; ok {
		t.Error("the model is offered as text beside its relation")
	}
	if _, ok := fields["image"]; ok {
		t.Error("the image is offered as text beside its relation")
	}
	put := fk.bodies["PUT /v1/ingest/entities/agent_template/brief-writer"]
	wrote, _ := put["relations"].(map[string]any)
	if wrote["model"] != "llm_model:claude-sonnet-5-5" || wrote["image"] != "container_image:registry.example.com/agents/brief-writer:1" {
		t.Fatalf("the entry's relations %v", wrote)
	}
	if f := put["fields"].(map[string]any); f["model"] != nil || f["image"] != nil || f["tested"] != "passed" {
		t.Fatalf("the entry's fields %v", f)
	}
}

func TestATemplateWhoseModelOrImageHasNoEntryStillRunsAndItsTestSaysSo(t *testing.T) {
	h, fk, _ := setupFile(t, linked, nil)
	fk.codes[modelPath], fk.codes[imagePath] = http.StatusNotFound, http.StatusNotFound
	tm, err := program.ParseTemplate([]byte(tmpl))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.PutTemplate(context.Background(), tm, Entry{Tested: "passed"}, false); err != nil {
		t.Fatalf("a template whose links have no entry was not written: %v", err)
	}
	put := fk.bodies["PUT /v1/ingest/entities/agent_template/brief-writer"]
	tested, _ := put["fields"].(map[string]any)["tested"].(string)
	if !strings.HasPrefix(tested, "passed") || !strings.Contains(tested, "model claude-sonnet-5-5 has no entry in the catalog, so its runs' model cost is unknown") ||
		!strings.Contains(tested, "image registry.example.com/agents/brief-writer:1 has no entry in the catalog") {
		t.Fatalf("tested %q", tested)
	}
	// The relations are written all the same: the catalog links them when the entries arrive.
	if rels, _ := put["relations"].(map[string]any); rels["model"] != "llm_model:claude-sonnet-5-5" {
		t.Fatalf("relations %v", rels)
	}
}

func TestAProgramThatNamesNoBlueprintsSaysTheModelAndImageAsText(t *testing.T) {
	h, fk, _ := setup(t, nil)
	tm, err := program.ParseTemplate([]byte(tmpl))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.PutTemplate(context.Background(), tm, Entry{Tested: "passed"}, false); err != nil {
		t.Fatal(err)
	}
	put := fk.bodies["PUT /v1/ingest/entities/agent_template/brief-writer"]
	f := put["fields"].(map[string]any)
	if f["model"] != "claude-sonnet-5-5" || f["image"] != "registry.example.com/agents/brief-writer:1" || put["relations"] != nil || f["tested"] != "passed" {
		t.Fatalf("the entry %v", put)
	}
	for _, c := range fk.calls {
		if strings.HasPrefix(c, "GET /v1/entities/") {
			t.Fatalf("read the catalog for a link the program does not name: %s", c)
		}
	}
}

func TestAModelsPriceIsReadFromItsCatalogEntryAndKeptAWhile(t *testing.T) {
	h, fk, _ := setupFile(t, linked, nil)
	fk.answers = map[string]string{modelPath: `{"blueprint":"llm_model","key":"claude-sonnet-5-5","fields":{"input_usd_per_million_tokens":3,"output_usd_per_million_tokens":15,"cache_read_usd_per_million_tokens":0.3,"cache_write_usd_per_million_tokens":3.75}}`,
		"GET /v1/entities/llm_model/model-half": `{"blueprint":"llm_model","key":"model-half","fields":{"input_usd_per_million_tokens":3}}`}
	ctx := context.Background()
	for range 3 {
		p, err := h.ModelPrice(ctx, "claude-sonnet-5-5")
		if err != nil {
			t.Fatal(err)
		}
		got := p.Cost(Tokens{Input: 1_000_000, Output: 200_000, CacheRead: 2_000_000, CacheWrite: 100_000})
		if want := 3 + 3 + 0.6 + 0.375; math.Abs(got-want) > 1e-9 {
			t.Fatalf("cost %v, want %v", got, want)
		}
	}
	if n := countCalls(fk, modelPath); n != 1 {
		t.Fatalf("the entry was read %d times; want once, then kept", n)
	}
	// An entry that lacks a kind's price prices nothing: no kind is free.
	if _, err := h.ModelPrice(ctx, "model-half"); !errors.Is(err, ErrNoPrice) {
		t.Fatalf("an entry missing prices: %v", err)
	}
	// No entry is unknown, and so is a program that names no blueprint.
	fk.codes["GET /v1/entities/llm_model/model-gone"] = http.StatusNotFound
	if _, err := h.ModelPrice(ctx, "model-gone"); !errors.Is(err, ErrNoEntry) {
		t.Fatalf("a model with no entry: %v", err)
	}
	bare, _, _ := setup(t, nil)
	if _, err := bare.ModelPrice(ctx, "claude-sonnet-5-5"); !errors.Is(err, ErrNoEntry) {
		t.Fatalf("no models blueprint: %v", err)
	}
}

func TestAFailedReadOfAModelsEntryIsAnErrorAndIsNotKept(t *testing.T) {
	h, fk, _ := setupFile(t, linked, nil)
	fk.codes[modelPath] = http.StatusForbidden
	ctx := context.Background()
	for range 2 {
		if _, err := h.ModelPrice(ctx, "claude-sonnet-5-5"); err == nil || errors.Is(err, ErrNoEntry) {
			t.Fatalf("a failed read answered %v; want the read's error", err)
		}
	}
	if n := countCalls(fk, modelPath); n != 2 {
		t.Fatalf("a failed read was kept: read %d times", n)
	}
	delete(fk.codes, modelPath)
	fk.answers = map[string]string{modelPath: `{"blueprint":"llm_model","key":"claude-sonnet-5-5","fields":{"input_usd_per_million_tokens":3,"output_usd_per_million_tokens":15,"cache_read_usd_per_million_tokens":0.3,"cache_write_usd_per_million_tokens":3.75}}`}
	if _, err := h.ModelPrice(ctx, "claude-sonnet-5-5"); err != nil {
		t.Fatalf("the read after a failure: %v", err)
	}
}

func countCalls(fk *fakeHub, key string) int {
	fk.mu.Lock()
	defer fk.mu.Unlock()
	n := 0
	for _, c := range fk.calls {
		if c == key {
			n++
		}
	}
	return n
}

func TestAJobsRunNamesItsWorkspaceInstallPersonAndModel(t *testing.T) {
	h, fk, _ := setup(t, nil)
	run := Run{ID: "r2", Template: "goals", Version: 1, State: "done", Person: "user@example.com", Workspace: "sales", Install: "ins_1",
		JobPerson: "user@example.com", RunID: "job-ins_1-01", Trigger: "journal saved", Model: "claude-haiku-5-5"}
	if err := h.PutRun(context.Background(), run); err != nil {
		t.Fatal(err)
	}
	put := fk.bodies["PUT /v1/ingest/entities/agent_run/acme-r2"]
	fields := put["fields"].(map[string]any)
	for k, v := range map[string]string{"workspace": "sales", "install": "ins_1", "person": "user@example.com", "run_id": "job-ins_1-01", "trigger": "journal saved", "model": "claude-haiku-5-5", "requested_by": "user@example.com"} {
		if fields[k] != v {
			t.Errorf("%s: %v, want %s", k, fields[k], v)
		}
	}
	if put["title"] != "goals for user@example.com" {
		t.Errorf("title %v", put["title"])
	}
	run.ID, run.JobPerson, run.Person = "r3", "", "owner@example.com"
	if err := h.PutRun(context.Background(), run); err != nil {
		t.Fatal(err)
	}
	if put := fk.bodies["PUT /v1/ingest/entities/agent_run/acme-r3"]; put["title"] != "goals in sales" || put["fields"].(map[string]any)["person"] != nil {
		t.Errorf("a workspace job's run: %v", put)
	}
}

func TestAJobsEntrySaysWhereItFitsItsSettingsAndItsFence(t *testing.T) {
	h, fk, _ := setup(t, nil)
	src := strings.NewReplacer("handed_by: [{ values: [lead@example.com] }]\n", "", "offered: { kinds: [CR] }\n", "runs: personal\nfits: [personal]\nsettings: [{ name: times, choices: [morning 07:00, end of day 17:00] }]\nwork: each\nfence: own\n").Replace(tmpl)
	tm, err := program.ParseTemplate([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.PutTemplate(context.Background(), tm, Entry{Tested: "passed"}, false); err != nil {
		t.Fatal(err)
	}
	f, _ := fk.bodies["PUT /v1/ingest/entities/agent_template/brief-writer"]["fields"].(map[string]any)
	if f["fits"] != "personal" || f["settings"] != "times: morning 07:00, end of day 17:00" || f["work"] != "each" || f["fence"] != "own" {
		t.Fatalf("the job's entry says %v", f)
	}
}

func TestATemplateSetAsideSaysWhyOnItsEntryAndANewOneIsVetted(t *testing.T) {
	h, fk, _ := setup(t, nil)
	ctx := context.Background()
	b := program.Broken{Name: "brief-writer", File: "agents/brief-writer.yaml", Why: "its agent's token: no such file"}
	if err := h.SetAside(ctx, b); err != nil {
		t.Fatal(err)
	}
	patch := fk.bodies["PATCH /v1/ingest/entities/agent_template/brief-writer"]
	if fields, _ := patch["fields"].(map[string]any); fields["problem"] != b.Why || fields["tested"] != "not run: set aside" || len(fields) != 2 {
		t.Fatalf("the entry it had keeps all but why: %v", patch)
	}
	if _, put := fk.bodies["PUT /v1/ingest/entities/agent_template/brief-writer"]; put {
		t.Fatal("an entry that existed was written over")
	}
	// A template with no entry yet gets one that says only why, to be vetted.
	fk.codes["PATCH /v1/ingest/entities/agent_template/fresh"] = http.StatusNotFound
	if err := h.SetAside(ctx, program.Broken{Name: "fresh", Why: "tool snake_case: an id is lowercase letters, digits, and -"}); err != nil {
		t.Fatal(err)
	}
	put := fk.bodies["PUT /v1/ingest/entities/agent_template/fresh"]
	if fields, _ := put["fields"].(map[string]any); put["vet"] != true || put["title"] != "fresh" || !strings.Contains(fields["problem"].(string), "snake_case") {
		t.Fatalf("the new entry: %v", put)
	}
}

func TestARunsEntryListsTheCallsThatWereRefusedAndWhy(t *testing.T) {
	h, fk, _ := setup(t, nil)
	r := Run{ID: "r1", Template: "brief-writer", Person: "lead@example.com",
		Refused: []string{"hub: POST /v1/items/PEW-1/notes is not among the calls this tool names", "send-mail: this request does not hold the tier this tool needs"}}
	if err := h.PutRun(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	fields, _ := fk.bodies["PUT /v1/ingest/entities/agent_run/acme-r1"]["fields"].(map[string]any)
	want := "- hub: POST /v1/items/PEW-1/notes is not among the calls this tool names\n- send-mail: this request does not hold the tier this tool needs\n"
	if fields["refused"] != want {
		t.Fatalf("refused: %q", fields["refused"])
	}
	if err := h.PutRun(context.Background(), Run{ID: "r2", Template: "brief-writer", Person: "lead@example.com"}); err != nil {
		t.Fatal(err)
	}
	if fields, _ := fk.bodies["PUT /v1/ingest/entities/agent_run/acme-r2"]["fields"].(map[string]any); fields["refused"] != nil {
		t.Fatalf("a run with nothing refused lists %v", fields["refused"])
	}
}

// The one sandbox action of every template reads the starter's template
// and the image from the template's entry, in fields only Graft's source
// writes, and the entry lists the setup it needs (GRF-6010).
func TestATemplatesEntryNamesItsSandboxInLockedFieldsAndItsSetup(t *testing.T) {
	h, fk, _ := setup(t, nil)
	tm, err := program.ParseTemplate([]byte(tmpl))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.PutTemplate(context.Background(), tm, Entry{Tested: "not yet run", Setup: "- **missing**: the action", Sandbox: "graft-change"}, true); err != nil {
		t.Fatal(err)
	}
	fields, _ := fk.bodies["PUT /v1/ingest/entities/agent_template/brief-writer"]["fields"].(map[string]any)
	if fields[SandboxField] != "graft-change" || fields[SandboxImageField] != "registry.example.com/agents/brief-writer:1" || fields["setup"] != "- **missing**: the action" {
		t.Fatalf("the entry: %v", fields)
	}
	bps, _ := fk.bodies["PUT /v1/ingest/blueprints"]["blueprints"].([]any)
	bp, _ := bps[0].(map[string]any)
	bpFields, _ := bp["fields"].(map[string]any)
	for _, name := range []string{SandboxField, SandboxImageField} {
		if f, _ := bpFields[name].(map[string]any); f["overridable"] != false || f["type"] != "string" {
			t.Errorf("%s is not a locked string: %v", name, f)
		}
	}
	// Without the starter, the entry names no sandbox.
	if err := h.PutTemplate(context.Background(), tm, Entry{Tested: "passed"}, false); err != nil {
		t.Fatal(err)
	}
	fields, _ = fk.bodies["PUT /v1/ingest/entities/agent_template/brief-writer"]["fields"].(map[string]any)
	if _, ok := fields[SandboxField]; ok {
		t.Fatalf("an entry with no starter names a sandbox: %v", fields)
	}
}
