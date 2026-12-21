package program

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const writer = `
name: brief-writer
version: 3
owner: lead@example.com
identity: agent-writer
image: registry.example.com/agents/brief-writer:1.4.0
model: claude-sonnet-5-5
instructions: Write briefs.
budget: { run: 4, window: 200, per: 7d }
lives: 2h
reach: [registry.npmjs.org]
tools:
` + personTools + `risks: { private: true, acts: true }
tests:
- { task: Say hello., expect: [hello] }
`

// personTools are the writer's tools: each acts as the person, served on
// the gate, as every tool of a template with an agent is.
const personTools = `- { id: files, authority: person, product: https://graph.example.com, scopes: [Files.Read.All], paths: [/v1.0/me/drive/], serve: { url: DRIVE_URL, token: DRIVE_TOKEN } }
- { id: tidy, authority: person, product: https://graph.example.com, scopes: [Files.ReadWrite], paths: [/v1.0/me/drive/items], changes: true, undo: true, serve: { url: TIDY_URL } }
- { id: send-mail, authority: person, product: https://graph.example.com, scopes: [Mail.Send], paths: [/v1.0/me/sendMail], changes: true, sends_out: true, serve: { url: MAIL_URL } }
`

func TestATemplateIsParsedStrictly(t *testing.T) {
	tm, err := ParseTemplate([]byte(writer))
	if err != nil {
		t.Fatal(err)
	}
	if tm.Key() != "brief-writer@3" || tm.RunLives().Hours() != 2 || tm.Runs != "" || tm.Job() || tm.Live() {
		t.Fatalf("template %+v", tm)
	}
	for name, change := range map[string][2]string{
		"a key it does not know":             {"lives: 2h", "lives: 2h\nlive: 2h"},
		"a repository that is no path":       {"reach:", "repositories: [api]\nreach:"},
		"no version":                         {"version: 3", "version: 0"},
		"a window below one run":             {"window: 200", "window: 1"},
		"a person's tool with no scopes":     {"scopes: [Files.Read.All], ", ""},
		"a person's tool with no paths":      {", paths: [/v1.0/me/drive/]", ""},
		"a person's tool and no identity":    {"identity: agent-writer\n", ""},
		"a product that is no address":       {"product: https://graph.example.com", "product: files"},
		"a machine tool":                     {"tools:\n", "tools:\n- { id: lookup, authority: machine, action: acme_lookup }\n"},
		"a tool it does not serve":           {", serve: { url: TIDY_URL }", ""},
		"an authority it does not know":      {"authority: person", "authority: anyone"},
		"undo on a tool that changes nought": {"paths: [/v1.0/me/drive/], serve", "paths: [/v1.0/me/drive/], undo: true, serve"},
		"acts it does not declare":           {"risks: { private: true, acts: true }", "risks: { private: true }"},
		"a held tool it does not have":       {"risks:", "waits_for: [nope]\nrisks:"},
		"no test task":                       {"- { task: Say hello., expect: [hello] }", ""},
		"a reach that is no host":            {"[registry.npmjs.org]", "[https://registry.npmjs.org/]"},
		"a sandbox that is no template name": {"reach:", "sandbox: Graft Work\nreach:"},
		"a way to run it does not know":      {"reach:", "runs: nightly\nreach:"},
	} {
		if _, err := ParseTemplate([]byte(strings.Replace(writer, change[0], change[1], 1))); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
}

func TestAnAgentThatReadsStrangersAndPrivateDataMayNotSendOut(t *testing.T) {
	strangers := strings.Replace(writer, "risks: { private: true", "risks: { strangers: true, private: true", 1)
	if _, err := ParseTemplate([]byte(strangers)); err == nil || !strings.Contains(err.Error(), "send-mail") {
		t.Fatalf("parsed: %v", err)
	}
	drafts := strings.Replace(strangers, "changes: true, sends_out: true", "changes: true, undo: true", 1)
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

func TestATemplateChangesOnlyRepositoriesTheProgramLists(t *testing.T) {
	tm, err := ParseTemplate([]byte(strings.Replace(writer, "reach:", "repositories: [acme/billing]\nreach:", 1)))
	if err != nil {
		t.Fatal(err)
	}
	p, _ := Parse([]byte(sample))
	if err := p.UseTemplates([]*Template{tm}); err != nil || len(p.Agents) != 0 || len(p.Broken) != 1 || !strings.Contains(p.Broken[0].Why, "acme/billing") {
		t.Fatalf("a template that changes a repository the program does not list is not set aside: %v %+v", err, p.Broken)
	}
	tm.Repositories = []string{"acme/api"}
	p, _ = Parse([]byte(sample))
	if err := p.UseTemplates([]*Template{tm}); err != nil || len(p.Agents) != 1 {
		t.Fatalf("a template that changes a listed repository: %v %+v", err, p.Broken)
	}
}

func TestATemplateThatNamesAKindOfRunIsRefusedWithWhy(t *testing.T) {
	for name, c := range map[string]struct{ from, to, says string }{
		"a discipline":         {"reach:", "discipline: change\nreach:", "discipline is gone"},
		"the kinds it takes":   {"reach:", "offered: { kinds: [cr] }\nreach:", "offered is gone"},
		"who hands it work":    {"reach:", "handed_by: [{ values: [lead@example.com] }]\nreach:", "handed_by is gone"},
		"what proves its work": {"reach:", "proof: [file]\nreach:", "proof is gone"},
		"a run on an item":     {"reach:", "runs: item\nreach:", "runs item is gone"},
		"a cap on a person":    {"reach:", "runs_per_person: 2\nreach:", "runs_per_person is gone"},
		"a wait for a person":  {"reach:", "waits: 3d\nreach:", "waits is gone"},
	} {
		_, err := ParseTemplate([]byte(strings.Replace(writer, c.from, c.to, 1)))
		if err == nil || !strings.Contains(err.Error(), c.says) || !strings.Contains(err.Error(), "ORC-0077") {
			t.Errorf("%s: %v", name, err)
		}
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
var job = strings.Replace(writer, "identity: agent-writer", "identity: agent-writer\nruns: personal", 1)

func TestATemplateSaysHowItRunsAndAJobNamesNoItemsOrWorkspaces(t *testing.T) {
	tm, err := ParseTemplate([]byte(job))
	if err != nil {
		t.Fatal(err)
	}
	if tm.Runs != RunsPersonal || !tm.Job() {
		t.Fatalf("a personal job: %+v", tm)
	}
	for name, src := range map[string]string{
		"a job that changes a repository":     strings.Replace(job, "tests:", "repositories: [acme/api]\ntests:", 1),
		"a workspace job that acts as people": strings.Replace(job, "runs: personal", "runs: workspace", 1),
	} {
		if _, err := ParseTemplate([]byte(src)); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
	ws := strings.NewReplacer("runs: personal", "runs: workspace", personTools, "").Replace(job)
	if tm, err := ParseTemplate([]byte(ws)); err != nil || tm.Runs != RunsWorkspace {
		t.Fatalf("a workspace job: %v", err)
	}
}

func TestOnlyAWorkspaceJobCallsTheHubAsItsOwnAgentWithinThePathsItNames(t *testing.T) {
	ws := strings.NewReplacer("runs: personal", "runs: workspace", personTools,
		"- { id: hub, authority: hub, paths: [/items, /kinds/], changes: true, undo: true, serve: { url: HUB_URL, token: HUB_TOKEN } }\n").Replace(job)
	tm, err := ParseTemplate([]byte(ws))
	if err != nil || !tm.HubTools() || tm.Tool("hub").Authority != AsHub {
		t.Fatalf("a workspace job with a hub tool: %v", err)
	}
	for name, src := range map[string]string{
		"a personal job":         strings.Replace(ws, "runs: workspace", "runs: personal", 1),
		"a conversation's agent": strings.Replace(ws, "runs: workspace\n", "", 1),
		"no paths":               strings.Replace(ws, "paths: [/items, /kinds/]", "paths: []", 1),
		"a path with the api":    strings.Replace(ws, "paths: [/items, /kinds/]", "paths: [/api/v1/items]", 1),
		"a product":              strings.Replace(ws, "authority: hub,", "authority: hub, product: https://vantage.example.com,", 1),
		"an action":              strings.Replace(ws, "authority: hub,", "authority: hub, action: acme_x,", 1),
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
		"a fenced workspace job":         strings.NewReplacer("runs: personal", "runs: workspace", personTools, "").Replace(said),
		"a template run on items fenced": strings.Replace(writer, "tests:", "fence: own\ntests:", 1),
	} {
		if _, err := ParseTemplate([]byte(src)); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
}

// A template's sandbox starts from the program's SandboxTemplate, unless
// it names its own (GRF-6010).
func TestATemplatesSandboxIsTheProgramsUnlessItNamesOne(t *testing.T) {
	tm, err := ParseTemplate([]byte(writer))
	if err != nil {
		t.Fatal(err)
	}
	if got := tm.SandboxTemplate("graft-work"); got != "graft-work" {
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

func TestAnAgentsToolIsServedAndNamesItsVariables(t *testing.T) {
	tm, err := ParseTemplate([]byte(writer))
	if err != nil {
		t.Fatal(err)
	}
	if got := tm.Served(); len(got) != 3 || got[0].ID != "files" || got[0].Serve.URL != "DRIVE_URL" || !tm.Hosted() {
		t.Fatalf("served %+v", got)
	}
	if !strings.Contains(tm.Reaches(), `"Served":true`) {
		t.Errorf("serving a tool is reach: %s", tm.Reaches())
	}
	for name, change := range map[string][2]string{
		"a machine tool":            {"tools:\n", "tools:\n- { id: lookup, authority: machine, action: acme_lookup, serve: { url: LOOKUP_URL } }\n"},
		"no url":                    {"url: DRIVE_URL, ", ""},
		"a lower-case name":         {"url: DRIVE_URL", "url: drive_url"},
		"a credential's name":       {"url: DRIVE_URL", "url: ANTHROPIC_BASE_URL"},
		"what the engine runs by":   {"token: DRIVE_TOKEN", "token: HOME"},
		"one name twice":            {"token: DRIVE_TOKEN", "token: DRIVE_URL"},
		"a tool only the hub reads": {"serve: { url: DRIVE_URL", "hub_only: true, serve: { url: DRIVE_URL"},
	} {
		if _, err := ParseTemplate([]byte(strings.Replace(writer, change[0], change[1], 1))); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
}

// A served tool may wait for its person's Send in a conversation, and a
// job has nobody to send it (GRF-2014).
func TestAConversationServesAToolThatWaitsAndAJobDoesNot(t *testing.T) {
	waits := func(src string) string { return strings.Replace(src, "risks:", "waits_for: [files]\nrisks:", 1) }
	if tm, err := ParseTemplate([]byte(waits(writer))); err != nil || !tm.ActWaits(tm.Tool("files")) {
		t.Fatalf("a conversation serving a tool that waits: %v", err)
	}
	if _, err := ParseTemplate([]byte(waits(job))); err == nil || !strings.Contains(err.Error(), "a job has nobody to send it") {
		t.Fatalf("a job serving a tool that waits: %v", err)
	}
}

func TestAJobMayAskForTheEstatesStrongestModelAndNothingElseMay(t *testing.T) {
	strongest := strings.Replace(job, "model: claude-sonnet-5-5", "model: strongest", 1)
	tm, err := ParseTemplate([]byte(strongest))
	if err != nil || tm.Model != Strongest {
		t.Fatalf("a job on the estate's strongest model: %+v %v", tm, err)
	}
	conversation := strings.Replace(writer, "model: claude-sonnet-5-5", "model: strongest", 1)
	if _, err := ParseTemplate([]byte(conversation)); err == nil || !strings.Contains(err.Error(), "only a job names strongest") {
		t.Fatalf("a conversation's agent on the word strongest: %v", err)
	}
	if _, err := ParseTemplate([]byte(strings.Replace(job, "model: claude-sonnet-5-5", "model: strong", 1))); err == nil {
		t.Fatal("a job on a word that is no model parsed")
	}
}

// A tool that reads the public web reaches no product and holds no
// credential: the gate fetches for it (GRF-2015).
func TestAPublicToolNamesNoProductAndOnlyReads(t *testing.T) {
	strangers := strings.Replace(writer, "risks: { private: true, acts: true }", "risks: { strangers: true, acts: true }", 1)
	strangers = strings.Replace(strangers, "- { id: send-mail", "- { id: web, authority: public, serve: {} }\n- { id: send-mail", 1)
	tm, err := ParseTemplate([]byte(strangers))
	if err != nil || tm.Tool("web") == nil {
		t.Fatalf("a public tool: %v", err)
	}
	for name, change := range map[string][2]string{
		"a product":             {"authority: public,", "authority: public, product: https://example.com,"},
		"paths":                 {"authority: public,", "authority: public, paths: [/],"},
		"changes":               {"authority: public,", "authority: public, changes: true,"},
		"a variable":            {"authority: public, serve: {}", "authority: public, serve: { url: WEB_URL }"},
		"no strangers declared": {"risks: { strangers: true, acts: true }", "risks: { acts: true }"},
		"not served":            {"authority: public, serve: {} }", "authority: public }"},
	} {
		if _, err := ParseTemplate([]byte(strings.Replace(strangers, change[0], change[1], 1))); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
}

// A forge tool lends git the person's sign-in at the forge, for the
// program's repositories: it names no product, changes, sends nothing out
// of the estate, is served by the forge door alone, and is no job's.
func TestAForgeToolNamesNoProductAndIsNoJobs(t *testing.T) {
	forge := strings.Replace(writer, "tools:\n", "tools:\n- { id: git, authority: forge, changes: true, serve: {} }\n", 1)
	tm, err := ParseTemplate([]byte(forge))
	if err != nil || !tm.ForgesAsPerson() || !tm.ChangesRepositories() {
		t.Fatalf("a forge tool: %v", err)
	}
	if slices.ContainsFunc(tm.Served(), func(tool TemplateTool) bool { return tool.ID == "git" }) {
		t.Fatal("a forge tool is served at an address of its own")
	}
	for name, change := range map[string][2]string{
		"a product":  {"authority: forge,", "authority: forge, product: https://example.com,"},
		"no change":  {"authority: forge, changes: true,", "authority: forge,"},
		"sends out":  {"authority: forge,", "authority: forge, sends_out: true,"},
		"a variable": {"changes: true, serve: {} }", "changes: true, serve: { url: GIT_URL } }"},
		"not served": {"changes: true, serve: {} }", "changes: true }"},
		"a job's":    {"identity: agent-writer", "identity: agent-writer\nruns: personal"},
	} {
		if _, err := ParseTemplate([]byte(strings.Replace(forge, change[0], change[1], 1))); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
}

// A cluster is served by a context in the sandbox's kubeconfig, and its
// own authority is trusted for its calls alone.
func TestAClusterToolNamesItsContextAndItsAuthority(t *testing.T) {
	ca := strings.ReplaceAll(testCA, "\n", "\n    ")
	cluster := strings.Replace(writer, "tools:\n", "tools:\n- id: cluster\n  authority: person\n  product: https://cluster.example.com\n  scopes: [api://cluster/.default]\n  paths: [/]\n  changes: true\n  serve: { kubeconfig: prod }\n  ca: |\n    "+ca+"\n", 1)
	tm, err := ParseTemplate([]byte(cluster))
	if err != nil || tm.Tool("cluster").Serve.Kubeconfig != "prod" || tm.Tool("cluster").CA == "" {
		t.Fatalf("a cluster tool: %v", err)
	}
	for name, change := range map[string][2]string{
		"a context that is no slug":  {"kubeconfig: prod", "kubeconfig: Prod_1"},
		"a ca that is no PEM":        {"BEGIN CERTIFICATE", "BEGIN NOTHING"},
		"a cluster that is MCP":      {"  changes: true\n  serve: { kubeconfig", "  changes: true\n  mcp: true\n  serve: { kubeconfig"},
		"a context named twice":      {"serve: { url: TIDY_URL }", "serve: { kubeconfig: prod }"},
		"neither url nor kubeconfig": {"serve: { kubeconfig: prod }", "serve: {}"},
	} {
		if _, err := ParseTemplate([]byte(strings.Replace(cluster, change[0], change[1], 1))); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
}

// testCA is a certificate authority's certificate, for a tool's ca.
const testCA = `-----BEGIN CERTIFICATE-----
MIIBXzCCAQSgAwIBAgIUQVq7Vgx+PrpSLsTUwAiO/Miw2IIwCgYIKoZIzj0EAwIw
FTETMBEGA1UEAwwKZXhhbXBsZS1jYTAeFw0yNjEyMjEwMjEyNDhaFw0zNjEyMTgw
MjEyNDhaMBUxEzARBgNVBAMMCmV4YW1wbGUtY2EwWTATBgcqhkjOPQIBBggqhkjO
PQMBBwNCAARPZ4G5oUcZIiBcLjwQc8Pgk00rbne8frX90KmkrCrUmcwfwxuruWEY
XbsoZFEj/8R5PJt++WirdH916cy7YPMEozIwMDAdBgNVHQ4EFgQUtEKhG64BjhhE
LyxrtZQ2Rr2tpcEwDwYDVR0TAQH/BAUwAwEB/zAKBggqhkjOPQQDAgNJADBGAiEA
9cKJ8c8iDwQs38YCteZ5VLVof8gJQn9cYTfsYAqRbYoCIQDCpfqbi1+PyCcioDt9
zUP9F6GEY0Hr5XipukMLC6XiiA==
-----END CERTIFICATE-----`
