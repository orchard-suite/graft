package program

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const writer = `
name: brief-writer
version: 3
owner: lead@example.com
discipline: work
identity: agent-writer
image: registry.example.com/agents/brief-writer:1.4.0
model: claude-sonnet-5-5
instructions: Write briefs.
budget: { run: 4, window: 200, per: 7d }
runs_per_person: 2
lives: 2h
waits: 3d
reach: [registry.npmjs.org]
tools:
- { id: files, authority: person, product: https://graph.example.com, scopes: [Files.Read.All], paths: [/v1.0/me/drive/] }
- { id: lookup, authority: machine, action: acme_lookup }
- { id: tidy, authority: machine, action: acme_tidy, changes: true, undo: true }
- { id: send-mail, authority: machine, action: acme_send, changes: true, sends_out: true }
risks: { strangers: true, private: true, acts: true }
waits_for: [send-mail]
handed_by: [{ path: teams, values: [relations] }]
offered: { kinds: [cr] }
tests:
- { task: Say hello., expect: [hello] }
`

func TestATemplateIsParsedStrictly(t *testing.T) {
	tm, err := ParseTemplate([]byte(writer))
	if err != nil {
		t.Fatal(err)
	}
	if tm.Key() != "brief-writer@3" || tm.Offered.Kinds[0] != "CR" || !tm.Offers("CR") || len(tm.Proof) != 4 || tm.RunWaits().Hours() != 72 || tm.Runs != RunsItem || tm.Job() {
		t.Fatalf("template %+v", tm)
	}
	for name, change := range map[string][2]string{
		"a key it does not know":             {"runs_per_person: 2", "runs_per_person: 2\nrun_per_person: 2"},
		"a discipline it does not know":      {"discipline: work", "discipline: chat"},
		"no version":                         {"version: 3", "version: 0"},
		"a window below one run":             {"window: 200", "window: 1"},
		"a person's tool with no scopes":     {"scopes: [Files.Read.All], ", ""},
		"a person's tool with no paths":      {", paths: [/v1.0/me/drive/]", ""},
		"a person's tool and no identity":    {"identity: agent-writer\n", ""},
		"a product that is no address":       {"product: https://graph.example.com", "product: files"},
		"a machine tool with no action":      {"action: acme_lookup }", "}"},
		"an authority it does not know":      {"authority: person", "authority: anyone"},
		"undo on a tool that changes nought": {"action: acme_lookup }", "action: acme_lookup, undo: true }"},
		"acts it does not declare":           {"risks: { strangers: true, private: true, acts: true }", "risks: { strangers: true }"},
		"a held tool it does not have":       {"risks:", "waits_for: [nope]\nrisks:"},
		"no test task":                       {"- { task: Say hello., expect: [hello] }", ""},
		"a reach that is no host":            {"[registry.npmjs.org]", "[https://registry.npmjs.org/]"},
		"a sandbox that is no template name": {"reach:", "sandbox: Graft Work\nreach:"},
		"proof it does not know":             {"risks:", "proof: [vibes]\nrisks:"},
		"the workspaces that offer it":       {"offered: { kinds: [cr] }", "offered: { kinds: [cr], workspaces: [customers] }"},
		"a way to run it does not know":      {"discipline: work", "discipline: work\nruns: nightly"},
	} {
		if _, err := ParseTemplate([]byte(strings.Replace(writer, change[0], change[1], 1))); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
}

func TestOnlyAToolTheTemplateHoldsWaitsAndEveryOtherActGoesAhead(t *testing.T) {
	tm, err := ParseTemplate([]byte(strings.Replace(writer, "waits_for: [send-mail]", "waits_for: [send-mail, lookup]", 1)))
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{"files": false, "lookup": true, "tidy": false, "send-mail": true} {
		if got := tm.ActWaits(tm.Tool(id)); got != want {
			t.Errorf("%s waits %v, want %v", id, got, want)
		}
	}
	free, err := ParseTemplate([]byte(strings.Replace(strings.Replace(writer, "waits_for: [send-mail]\n", "", 1), "strangers: true, ", "", 1)))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"files", "lookup", "tidy", "send-mail"} {
		if free.ActWaits(free.Tool(id)) {
			t.Errorf("%s waits, though its template holds nothing", id)
		}
	}
}

func TestATemplateThatReadsStrangersAndPrivateDataMayNotSendOutUnlessItHoldsTheSend(t *testing.T) {
	if _, err := ParseTemplate([]byte(strings.Replace(writer, "waits_for: [send-mail]\n", "", 1))); err == nil || !strings.Contains(err.Error(), "send-mail") {
		t.Fatalf("parsed: %v", err)
	}
	drafts := strings.Replace(strings.Replace(writer, "waits_for: [send-mail]\n", "", 1), "changes: true, sends_out: true", "changes: true, undo: true", 1)
	if _, err := ParseTemplate([]byte(drafts)); err != nil {
		t.Fatalf("a tool that keeps its writes in the estate was refused: %v", err)
	}
}

func TestTheProgramReadsItsTemplatesFromTheFolderItNames(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agents", "writer.yaml"), []byte(writer), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agents", "README.md"), []byte("not a template"), 0o644); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "program.yaml")
	if err := os.WriteFile(file, []byte(sample+"templates: agents\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := Load(file)
	if err != nil {
		t.Fatal(err)
	}
	if p.Template("brief-writer") == nil || p.TemplateAction("brief-writer") != "graft_acme_agent_brief_writer" || TemplateEntity("brief-writer") != "agent_template:brief-writer" {
		t.Fatalf("templates %+v", p.Agents)
	}
	if err := os.WriteFile(filepath.Join(dir, "agents", "again.yml"), []byte(writer), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err = Load(file)
	if err != nil {
		t.Fatalf("two of one name stop the program: %v", err)
	}
	if p.Template("brief-writer") == nil || len(p.Broken) != 1 || !strings.Contains(p.Broken[0].Why, "is in both") {
		t.Fatalf("two of one name: the second is not set aside: %+v", p.Broken)
	}
}

func TestATemplateFileThatDoesNotParseStopsOnlyItself(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"writer.yaml": writer,
		"snake.yaml":  strings.Replace(writer, "name: brief-writer", "name: snake-agent", 1) + "bogus_key: 1\n",
		"garbled.yml": "name: [\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, "agents", name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(dir, "program.yaml")
	if err := os.WriteFile(file, []byte(sample+"templates: agents\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := Load(file)
	if err != nil {
		t.Fatalf("one bad file stopped the program: %v", err)
	}
	if len(p.Agents) != 1 || p.Template("brief-writer") == nil {
		t.Fatalf("the good template does not run: %+v", p.Agents)
	}
	got := map[string]string{}
	for _, b := range p.Broken {
		got[b.Name] = b.Why
	}
	if len(got) != 2 || got["snake-agent"] == "" || got["garbled"] == "" {
		t.Fatalf("set aside, by name: %v", got)
	}
}

func TestAChangeTemplateIsOfferedOnlyOnKindsTheProgramMaps(t *testing.T) {
	tm, err := ParseTemplate([]byte(strings.Replace(writer, "discipline: work", "discipline: change", 1)))
	if err != nil {
		t.Fatal(err)
	}
	p, _ := Parse([]byte(sample))
	if err := p.UseTemplates([]*Template{tm}); err != nil || len(p.Agents) != 0 || len(p.Broken) != 1 || !strings.Contains(p.Broken[0].Why, "do not map") {
		t.Fatalf("a change template on a kind no repository is mapped to is not set aside: %v %+v", err, p.Broken)
	}
	p, _ = Parse([]byte(sample + "items:\n- { kind: CR, repository: acme/api, lanes: { doing: developer } }\n"))
	if err := p.UseTemplates([]*Template{tm}); err != nil {
		t.Fatal(err)
	}
}

func TestATemplateWhoseModelIsNotAClaudeModelRefusesToLoad(t *testing.T) {
	for _, model := range []string{"gpt-5", "gemini-3-pro", "sonnet"} {
		_, err := ParseTemplate([]byte(strings.Replace(writer, "model: claude-sonnet-5-5", "model: "+model, 1)))
		if err == nil || !strings.Contains(err.Error(), "is not a Claude model") || !strings.Contains(err.Error(), "Claude Code") {
			t.Errorf("%s: %v", model, err)
		}
	}
	if _, err := ParseTemplate([]byte(writer)); err != nil {
		t.Fatal(err)
	}
}

// job is the writer as a personal job: an install fires it, so it names no
// kinds and nobody who hands it work (GRF-5010).
var job = strings.NewReplacer("discipline: work", "discipline: work\nruns: personal", "handed_by: [{ path: teams, values: [relations] }]\n", "", "offered: { kinds: [cr] }\n", "").Replace(writer)

func TestATemplateSaysHowItRunsAndAJobNamesNoItemsOrWorkspaces(t *testing.T) {
	tm, err := ParseTemplate([]byte(job))
	if err != nil {
		t.Fatal(err)
	}
	if tm.Runs != RunsPersonal || !tm.Job() || len(tm.Offered.Kinds) != 0 {
		t.Fatalf("a personal job: %+v", tm)
	}
	for name, src := range map[string]string{
		"a job handed items":                  strings.Replace(job, "tests:", "offered: { kinds: [cr] }\ntests:", 1),
		"a job with who may hand it work":     strings.Replace(job, "tests:", "handed_by: [{ values: [lead@example.com] }]\ntests:", 1),
		"a job that changes a repository":     strings.Replace(job, "discipline: work", "discipline: change", 1),
		"a workspace job that acts as people": strings.Replace(job, "runs: personal", "runs: workspace", 1),
	} {
		if _, err := ParseTemplate([]byte(src)); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
	ws := strings.NewReplacer("runs: personal", "runs: workspace", "- { id: files, authority: person, product: https://graph.example.com, scopes: [Files.Read.All], paths: [/v1.0/me/drive/] }\n", "").Replace(job)
	if tm, err := ParseTemplate([]byte(ws)); err != nil || tm.Runs != RunsWorkspace {
		t.Fatalf("a workspace job: %v", err)
	}
}

func TestOnlyAWorkspaceJobCallsTheHubAsItsOwnAgentWithinThePathsItNames(t *testing.T) {
	ws := strings.NewReplacer("runs: personal", "runs: workspace", "- { id: files, authority: person, product: https://graph.example.com, scopes: [Files.Read.All], paths: [/v1.0/me/drive/] }\n",
		"- { id: hub, authority: hub, paths: [/items, /kinds/], changes: true, undo: true }\n").Replace(job)
	tm, err := ParseTemplate([]byte(ws))
	if err != nil || !tm.HubTools() || tm.Tool("hub").Authority != AsHub {
		t.Fatalf("a workspace job with a hub tool: %v", err)
	}
	for name, src := range map[string]string{
		"a personal job":          strings.Replace(ws, "runs: workspace", "runs: personal", 1),
		"a template run on items": strings.Replace(strings.Replace(ws, "runs: workspace", "runs: item", 1), "tests:", "handed_by: [{ values: [lead@example.com] }]\noffered: { kinds: [cr] }\ntests:", 1),
		"no paths":                strings.Replace(ws, "paths: [/items, /kinds/]", "paths: []", 1),
		"a path with the api":     strings.Replace(ws, "paths: [/items, /kinds/]", "paths: [/api/v1/items]", 1),
		"a product":               strings.Replace(ws, "authority: hub,", "authority: hub, product: https://vantage.example.com,", 1),
		"an action":               strings.Replace(ws, "authority: hub,", "authority: hub, action: acme_x,", 1),
	} {
		if _, err := ParseTemplate([]byte(src)); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
}

func TestAJobSaysWhereItFitsWhatEachPersonPicksAndItsFence(t *testing.T) {
	said := strings.Replace(job, "tests:", "fits: [personal, 'program:SHOP']\nsettings:\n- { name: times, choices: [morning 07:00, end of day 17:00] }\n- { name: tone, choices: [short, full] }\nwork: each\nfence: own\ntests:", 1)
	tm, err := ParseTemplate([]byte(said))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(tm.Fits, "; ") != "personal; program:SHOP" || tm.SettingsLine() != "times: morning 07:00, end of day 17:00; tone: short, full" || tm.Work != WorkEach || tm.Fence != FenceOwn {
		t.Fatalf("the job says %+v", tm)
	}
	for name, src := range map[string]string{
		"a kind of space nobody has":     strings.Replace(said, "fits: [personal,", "fits: [everywhere,", 1),
		"a setting with no choices":      strings.Replace(said, "choices: [short, full]", "choices: []", 1),
		"a setting named twice":          strings.Replace(said, "name: tone", "name: times", 1),
		"a choice the hub would split":   strings.Replace(said, "choices: [short, full]", "choices: ['short; full']", 1),
		"work nobody counts":             strings.Replace(said, "work: each", "work: often", 1),
		"a fence nobody holds":           strings.Replace(said, "fence: own", "fence: team", 1),
		"a fenced workspace job":         strings.NewReplacer("runs: personal", "runs: workspace", "- { id: files, authority: person, product: https://graph.example.com, scopes: [Files.Read.All], paths: [/v1.0/me/drive/] }\n", "").Replace(said),
		"a template run on items fenced": strings.Replace(writer, "tests:", "fence: own\ntests:", 1),
	} {
		if _, err := ParseTemplate([]byte(src)); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
}

// A template's sandbox starts from its discipline's starter template,
// unless it names its own (GRF-6010).
func TestATemplatesSandboxIsItsDisciplinesUnlessItNamesOne(t *testing.T) {
	tm, err := ParseTemplate([]byte(writer))
	if err != nil {
		t.Fatal(err)
	}
	if got := tm.SandboxTemplate("graft"); got != "graft-work" {
		t.Fatalf("default sandbox %q", got)
	}
	tm, err = ParseTemplate([]byte(strings.Replace(writer, "reach:", "sandbox: graft-mail\nreach:", 1)))
	if err != nil {
		t.Fatal(err)
	}
	if got := tm.SandboxTemplate("graft"); got != "graft-mail" {
		t.Fatalf("named sandbox %q", got)
	}
}

func TestAServedToolNamesItsVariablesAndNeverWaits(t *testing.T) {
	served := strings.Replace(writer, "paths: [/v1.0/me/drive/] }", "paths: [/v1.0/me/drive/], serve: { url: DRIVE_URL, token: DRIVE_TOKEN } }", 1)
	tm, err := ParseTemplate([]byte(served))
	if err != nil {
		t.Fatal(err)
	}
	if got := tm.Served(); len(got) != 1 || got[0].ID != "files" || got[0].Serve.URL != "DRIVE_URL" {
		t.Fatalf("served %+v", got)
	}
	if !strings.Contains(tm.Reaches(), `"Served":true`) {
		t.Errorf("serving a tool is reach: %s", tm.Reaches())
	}
	plain, _ := ParseTemplate([]byte(writer))
	if strings.Contains(plain.Reaches(), "Served") {
		t.Errorf("a template that serves nothing keeps the reach it had: %s", plain.Reaches())
	}
	for name, change := range map[string][2]string{
		"a machine tool":            {"action: acme_lookup }", "action: acme_lookup, serve: { url: LOOKUP_URL } }"},
		"no url":                    {"url: DRIVE_URL, ", ""},
		"a lower-case name":         {"url: DRIVE_URL", "url: drive_url"},
		"a credential's name":       {"url: DRIVE_URL", "url: ANTHROPIC_BASE_URL"},
		"what the engine runs by":   {"token: DRIVE_TOKEN", "token: HOME"},
		"one name twice":            {"token: DRIVE_TOKEN", "token: DRIVE_URL"},
		"a tool whose act waits":    {"waits_for: [send-mail]", "waits_for: [send-mail, files]"},
		"a tool only the hub reads": {"serve: {", "hub_only: true, serve: {"},
	} {
		if _, err := ParseTemplate([]byte(strings.Replace(served, change[0], change[1], 1))); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
}
