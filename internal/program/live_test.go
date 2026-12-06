package program

import (
	"strings"
	"testing"
)

// live is a template that runs live: tools the hub's own agent calls for
// a person who is there (ORC-0063).
const live = `
name: desk
version: 1
owner: lead@example.com
runs: live
identity: agent-desk
fits: [personal, team]
tools:
- { id: files, authority: person, product: https://graph.example.com, scopes: [Files.Read.All], paths: [/v1.0/me/drive/] }
- { id: send, authority: person, product: https://graph.example.com, scopes: [Mail.Send], paths: [/v1.0/me/sendMail], changes: true, sends_out: true }
- { id: lookup, authority: machine, action: acme_lookup }
risks: { strangers: true, private: true, acts: true }
waits_for: [send]
`

func TestALiveTemplateNamesToolsAndNothingAnAgentOfItsOwnWouldNeed(t *testing.T) {
	tmpl, err := ParseTemplate([]byte(live))
	if err != nil {
		t.Fatal(err)
	}
	if !tmpl.Live() || tmpl.Job() || tmpl.Fenced() || !tmpl.PersonTools() || tmpl.Image != "" || tmpl.Model != "" || len(tmpl.Tests) != 0 {
		t.Fatalf("parsed: %+v", tmpl)
	}
	if !tmpl.ActWaits(tmpl.Tool("send")) || tmpl.ActWaits(tmpl.Tool("files")) {
		t.Error("only the tool it holds waits")
	}
	for name, c := range map[string]struct{ add, want string }{
		"an image":         {"image: registry.example.com/agents/desk:1.0.0\n", "no discipline, image, model, or instructions"},
		"a model":          {"model: claude-sonnet-5-5\n", "no discipline, image, model, or instructions"},
		"instructions":     {"instructions: Help.\n", "no discipline, image, model, or instructions"},
		"a discipline":     {"discipline: work\n", "no discipline, image, model, or instructions"},
		"a budget":         {"budget: { run: 1, window: 5, per: 7d }\n", "no budget, runs_per_person, lives, or waits"},
		"a lifetime":       {"lives: 1h\n", "no budget, runs_per_person, lives, or waits"},
		"a sandbox reach":  {"reach: [registry.npmjs.org]\n", "no sandbox"},
		"who hands it":     {"handed_by: [{ path: teams, values: [relations] }]\n", "nobody hands it an item"},
		"kinds":            {"offered: { kinds: [cr] }\n", "nobody hands it an item"},
		"proof":            {"proof: [file]\n", "nobody hands it an item"},
		"tests":            {"tests: [{ task: Say hello., expect: [hello] }]\n", "no agent to test"},
		"a release group":  {"release: [{ path: teams, values: [relations] }]\n", "no agent to test"},
		"a job's settings": {"settings: [{ name: tone, choices: [plain] }]\n", "are a job's"},
		"a fence":          {"fence: own\n", "are a job's"},
	} {
		if _, err := ParseTemplate([]byte(live + c.add)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	noTools := live[:strings.Index(live, "tools:")] + "risks: { private: true }\n"
	if _, err := ParseTemplate([]byte(noTools)); err == nil || !strings.Contains(err.Error(), "at least one") {
		t.Errorf("no tools: %v", err)
	}
	hub := strings.Replace(live, "- { id: lookup, authority: machine, action: acme_lookup }", "- { id: items, authority: hub, paths: [/items] }", 1)
	if _, err := ParseTemplate([]byte(hub)); err == nil || !strings.Contains(err.Error(), "no tool here calls the hub") {
		t.Errorf("a hub tool: %v", err)
	}
	if _, err := ParseTemplate([]byte(strings.Replace(live, "fits: [personal, team]", "fits: [everywhere]", 1))); err == nil || !strings.Contains(err.Error(), "fits") {
		t.Errorf("a fit that is none: %v", err)
	}
}

func TestALiveTemplatesOwnThreeRisksAreCheckedWhenItLoads(t *testing.T) {
	if _, err := ParseTemplate([]byte(strings.Replace(live, "waits_for: [send]\n", "", 1))); err == nil || !strings.Contains(err.Error(), "name it in waits_for") {
		t.Fatalf("a live template with all three risks and a send nobody holds: %v", err)
	}
	if _, err := ParseTemplate([]byte(strings.Replace(live, "risks: { strangers: true, private: true, acts: true }", "risks: { private: true }", 1))); err == nil || !strings.Contains(err.Error(), "risks.acts") {
		t.Fatalf("a tool that sends, and no risks.acts: %v", err)
	}
	noIdentity := strings.Replace(live, "identity: agent-desk\n", "", 1)
	if _, err := ParseTemplate([]byte(noIdentity)); err == nil || !strings.Contains(err.Error(), "identity") {
		t.Fatalf("a tool as the person and no identity: %v", err)
	}
}
