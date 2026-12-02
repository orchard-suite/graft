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
