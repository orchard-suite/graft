package hub

import (
	"context"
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
	if err := h.PutTemplate(ctx, tm, false, true); err != nil {
		t.Fatal(err)
	}
	put := fk.bodies["PUT /v1/ingest/entities/agent_template/brief-writer"]
	fields, _ := put["fields"].(map[string]any)
	if put["vet"] != true || fields["version"] != float64(4) || fields["owner"] != "lead@example.com" || fields["reach"] != "registry.npmjs.org" ||
		fields["tools"] != "send-mail: machine, every act waits for a person" || fields["tested"] != "not yet passed" {
		t.Fatalf("the entry: %v", put)
	}
	if _, ok := fk.bodies["PUT /v1/actions/graft_acme_agent_brief_writer"]; !ok {
		t.Fatalf("no action declared: %v", fk.calls)
	}
	if err := h.PutTemplate(ctx, tm, true, false); err != nil {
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
	r := Run{ID: "r1", Template: "brief-writer", Version: 2, State: "accepted", Person: "lead@example.com", Item: "https://vantage.example.com/i/CR-1",
		URL: "https://graft.example.com/#r1", Summary: "Wrote the brief.", LogURL: "https://graft.example.com/api/requests/r1/log",
		OutputURL: "https://vantage.example.com/f/brief.md", SandboxRun: "https://hub.example.com/actions/runs/sbx-1",
		Tasks: []Task{{Text: "A brief is in a file", Proven: true}, {Text: "The customer is\nlooked up"}},
		Spend: Spend{TotalUSD: 9.991, AgentRuns: 2},
		Meter: Meter{Calls: 3, UnknownCalls: 0, Input: 2000, Output: 300, CacheRead: 1000, CacheWrite: 400, RuntimeTokens: 4000,
			SandboxSeconds: &seconds, ModelUSD: &model, SandboxUSD: &sandbox}}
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
