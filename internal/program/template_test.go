package program

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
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
tools: { files: read, tidy: tidy, send-mail: send }
risks: { private: true, acts: true }
tests:
- { task: Say hello., expect: [hello] }
`

// shelf holds the writer's tools: each acts as the person, served on the
// gate, as every tool of a template with an agent is; the rest are on it
// for the templates the tests write.
const shelf = `
- { id: files, authority: person, product: https://graph.example.com, serve: { url: DRIVE_URL, token: DRIVE_TOKEN }, levels: [{ name: read, scopes: [Files.Read.All], paths: [/v1.0/me/drive/] }] }
- { id: tidy, authority: person, product: https://graph.example.com, undo: true, serve: { url: TIDY_URL }, levels: [{ name: tidy, scopes: [Files.ReadWrite], paths: [/v1.0/me/drive/items], changes: true }] }
- { id: send-mail, authority: person, product: https://graph.example.com, serve: { url: MAIL_URL }, levels: [{ name: send, scopes: [Mail.Send], paths: [/v1.0/me/sendMail], changes: true, sends_out: true }] }
- { id: hub, authority: hub, undo: true, serve: { url: HUB_URL, token: HUB_TOKEN }, levels: [{ name: work, paths: [/items, /kinds/], changes: true }] }
- { id: web, authority: public, serve: {}, levels: [{ name: read }] }
- { id: git, authority: forge, serve: {}, levels: [{ name: use, changes: true }] }
- { id: lookup, authority: machine, action: acme_lookup, levels: [{ name: use }] }
`

// personTools are the writer's picks of the tools that act as the person.
const personTools = "files: read, tidy: tidy, send-mail: send"

// writeShelf writes each tool of a shelf, a YAML list, to its own file in
// dir, as an estate keeps them.
func writeShelf(t *testing.T, dir, raw string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	var nodes []yaml.Node
	if err := yaml.Unmarshal([]byte(raw), &nodes); err != nil {
		t.Fatal(err)
	}
	for i, n := range nodes {
		b, err := yaml.Marshal(&n)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("tool-%d.yaml", i)), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// parseWriter reads a template on the tests' shelf.
func parseWriter(template string) (*Template, error) { return parseOn(template, shelf) }

func TestATemplateIsParsedStrictly(t *testing.T) {
	tm, err := parseWriter(writer)
	if err != nil {
		t.Fatal(err)
	}
	if tm.Key() != "brief-writer@3" || tm.RunLives().Hours() != 2 || tm.Runs != "" || tm.Job() || tm.Live() {
		t.Fatalf("template %+v", tm)
	}
	for name, change := range map[string][2]string{
		"a key it does not know":             {"lives: 2h", "lives: 2h\nlive: 2h"},
		"a repository that is no path":       {"reach:", "repositories: [api]\nreach:"},
		"a plugin from no repository":        {"reach:", "plugins: [{ repository: handbook }]\nreach:"},
		"a plugin at a ref that is a flag":   {"reach:", "plugins: [{ repository: acme/handbook, ref: --upload-pack=x }]\nreach:"},
		"no version":                         {"version: 3", "version: 0"},
		"a window below one run":             {"window: 200", "window: 1"},
		"a person's tool and no identity":    {"identity: agent-writer\n", ""},
		"a machine tool":                     {"tools: {", "tools: { lookup: use,"},
		"a tool the shelf lacks":             {"tools: {", "tools: { calendar: read,"},
		"a level the shelf lacks":            {"files: read", "files: write"},
		"a tool named twice":                 {"tidy: tidy,", "tidy: tidy, files: read,"},
		"acts it does not declare":           {"risks: { private: true, acts: true }", "risks: { private: true }"},
		"a held tool it does not have":       {"risks:", "waits_for: [nope]\nrisks:"},
		"no test task":                       {"- { task: Say hello., expect: [hello] }", ""},
		"a reach that is no host":            {"[registry.npmjs.org]", "[https://registry.npmjs.org/]"},
		"a sandbox that is no template name": {"reach:", "sandbox: Graft Work\nreach:"},
		"a way to run it does not know":      {"reach:", "runs: nightly\nreach:"},
	} {
		if _, err := parseWriter(strings.Replace(writer, change[0], change[1], 1)); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
}

// A shelf tool is checked as it loads, at every level, so a template that
// names it holds only a tool that would have passed in the template itself.
func TestAShelfToolIsCheckedAtEveryLevel(t *testing.T) {
	for name, change := range map[string][2]string{
		"a person's tool with no scopes":     {"scopes: [Files.Read.All], ", ""},
		"a person's tool with no paths":      {", paths: [/v1.0/me/drive/]", ""},
		"a product that is no address":       {"product: https://graph.example.com", "product: files"},
		"a tool it does not serve":           {", serve: { url: TIDY_URL }", ""},
		"an authority it does not know":      {"authority: person", "authority: anyone"},
		"undo on a tool that changes nought": {"serve: { url: DRIVE_URL", "undo: true, serve: { url: DRIVE_URL"},
		"no levels":                          {", levels: [{ name: read }] }", " }"},
		"a level named twice":                {"levels: [{ name: read }]", "levels: [{ name: read }, { name: read }]"},
		"a level that is no slug":            {"levels: [{ name: read }]", "levels: [{ name: Read All }]"},
		"a call under none of its paths":     {"paths: [/v1.0/me/sendMail], changes", "paths: [/v1.0/me/sendMail], calls: [POST /v1.0/me/events], changes"},
		"a key it does not know":             {"undo: true, serve: { url: TIDY_URL }", "undo: true, reach: [x], serve: { url: TIDY_URL }"},
	} {
		if _, err := shelfOf(strings.Replace(shelf, change[0], change[1], 1)); err == nil {
			t.Errorf("%s: loaded", name)
		}
	}
}

// A template names its tools from the shelf and writes none out (ORC-1023
// point 5): one that does is refused, with where its tools go.
func TestATemplateThatWritesAToolOutIsRefused(t *testing.T) {
	full := strings.Replace(writer, "tools: { files: read, tidy: tidy, send-mail: send }", "tools:\n- { id: files, authority: person, product: https://graph.example.com, scopes: [Files.Read.All], paths: [/v1.0/me/drive/], serve: { url: DRIVE_URL } }", 1)
	if _, err := parseWriter(full); err == nil || !strings.Contains(err.Error(), "ORC-1023") || !strings.Contains(err.Error(), "shelf folder") {
		t.Fatalf("a tool written out in full: %v", err)
	}
}

// A level holds what every level below it holds, and what it adds: its
// scopes, paths, calls, and whether it changes or sends out.
func TestALevelHoldsEveryLevelBelowIt(t *testing.T) {
	mail := mustShelf(t, `
- id: mail
  description: The person's mail.
  authority: person
  product: https://graph.example.com
  undo: true
  serve: { url: MAIL_URL }
  levels:
  - { name: read, description: Reads it., scopes: [Mail.Read], paths: [/v1.0/me/messages] }
  - { name: draft, description: Writes drafts., scopes: [Mail.ReadWrite], calls: [POST /v1.0/me/messages], changes: true }
  - { name: send, description: Sends them., scopes: [Mail.Send], paths: [/v1.0/me/sendMail], calls: [POST /v1.0/me/sendMail], sends_out: true }
`)[0]
	read, _ := mail.At("read")
	draft, _ := mail.At("draft")
	send, _ := mail.At("send")
	switch {
	case read.Changes || read.Undo || read.SendsOut || len(read.Calls) != 0 || read.Level != "read":
		t.Fatalf("read %+v", read)
	case !draft.Changes || !draft.Undo || draft.SendsOut || !slices.Equal(draft.Scopes, []string{"Mail.Read", "Mail.ReadWrite"}) || !slices.Equal(draft.Calls, []string{"POST /v1.0/me/messages"}):
		t.Fatalf("draft %+v", draft)
	case draft.NamesCall("POST", "/v1.0/me/sendMail"):
		t.Fatal("a draft level may send")
	case !send.SendsOut || !slices.Equal(send.Paths, []string{"/v1.0/me/messages", "/v1.0/me/sendMail"}) || !send.NamesCall("POST", "/v1.0/me/sendMail"):
		t.Fatalf("send %+v", send)
	case send.Description != "The person's mail. Reads it. Writes drafts. Sends them.":
		t.Fatalf("description %q", send.Description)
	}
	if _, ok := mail.At("admin"); ok {
		t.Fatal("a level the tool lacks")
	}
}

// A live session, a run on an item, and a job hold a shelf tool the same
// way (ORC-1023 point 6): the one declaration, at the level each names. A
// live template has no sandbox, so it holds the tool unserved.
func TestALiveSessionAnItemsRunAndAJobHoldAShelfToolTheSameWay(t *testing.T) {
	conversation, err := parseWriter(writer)
	if err != nil {
		t.Fatal(err)
	}
	personal, err := parseWriter(job)
	if err != nil {
		t.Fatal(err)
	}
	live, err := parseWriter(liveOn(personTools))
	if err != nil {
		t.Fatal(err)
	}
	for _, tm := range []*Template{personal, live} {
		for _, want := range conversation.Tools {
			got := tm.Tool(want.ID)
			if got == nil || got.Product != want.Product || !slices.Equal(got.Scopes, want.Scopes) || !slices.Equal(got.Paths, want.Paths) || got.Changes != want.Changes || got.Level != want.Level {
				t.Fatalf("%s holds %s as %+v, the conversation as %+v", tm.Name, want.ID, got, want)
			}
		}
	}
	if live.Tool("files").Serve != nil || conversation.Tool("files").Serve == nil {
		t.Fatal("a live template holds its tools unserved, and a conversation's served")
	}
}

// A change to a shelf tool's reach changes the reach of every template
// that names it, so each is vetted again (ORC-1023 point 9, GRF-5016);
// a change to its words does not.
func TestAShelfToolsNewReachVetsEveryTemplateThatNamesIt(t *testing.T) {
	before, _ := parseWriter(writer)
	words, err := parseOn(writer, strings.Replace(shelf, "id: tidy,", "id: tidy, description: Tidies the drive.,", 1))
	if err != nil {
		t.Fatal(err)
	}
	if before.Reaches() != words.Reaches() {
		t.Fatal("a shelf tool's new words changed the reach of a template that names it")
	}
	wider, err := parseOn(writer, strings.Replace(shelf, "paths: [/v1.0/me/drive/items]", "paths: [/v1.0/me/drive]", 1))
	if err != nil {
		t.Fatal(err)
	}
	if before.Reaches() == wider.Reaches() {
		t.Fatal("a shelf tool that reaches more left the reach of a template that names it unchanged")
	}
}

// A tool taken off the shelf fails the load of each template that names
// it, and the load says which (ORC-1023).
func TestATemplateWhoseToolLeftTheShelfIsSetAsideSayingWhich(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "writer.yaml"), []byte(writer), 0o600); err != nil {
		t.Fatal(err)
	}
	tools := mustShelf(t, shelf)
	tools = slices.DeleteFunc(tools, func(s ShelfTool) bool { return s.ID == "tidy" })
	ts, broken, err := LoadTemplates(dir, tools, nil)
	if err != nil || len(ts) != 0 || len(broken) != 1 || !strings.Contains(broken[0].Why, "tool tidy: the shelf holds no such tool") {
		t.Fatalf("templates %v, set aside %+v, %v", ts, broken, err)
	}
}

func TestAnAgentThatReadsStrangersAndPrivateDataMayNotSendOut(t *testing.T) {
	strangers := strings.Replace(writer, "risks: { private: true", "risks: { strangers: true, private: true", 1)
	if _, err := parseWriter(strangers); err == nil || !strings.Contains(err.Error(), "send-mail") {
		t.Fatalf("parsed: %v", err)
	}
	if _, err := parseOn(strangers, strings.Replace(shelf, "changes: true, sends_out: true", "changes: true", 1)); err != nil {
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
	if err := os.WriteFile(file, []byte(sample+"templates: agents\nshelf: shelf\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeShelf(t, filepath.Join(dir, "shelf"), shelf)
	p, err := Load(file, nil)
	if err != nil {
		t.Fatal(err)
	}
	if p.Template("brief-writer") == nil || p.TemplateAction("brief-writer") != "graft_acme_agent_brief_writer" || TemplateEntity("brief-writer") != "agent_template:brief-writer" {
		t.Fatalf("templates %+v", p.Agents)
	}
	if err := os.WriteFile(filepath.Join(dir, "agents", "again.yml"), []byte(writer), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err = Load(file, nil)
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
	if err := os.WriteFile(file, []byte(sample+"templates: agents\nshelf: shelf\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeShelf(t, filepath.Join(dir, "shelf"), shelf)
	p, err := Load(file, nil)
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
	tm, err := parseWriter(strings.Replace(writer, "reach:", "repositories: [acme/billing]\nreach:", 1))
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
		_, err := parseWriter(strings.Replace(writer, c.from, c.to, 1))
		if err == nil || !strings.Contains(err.Error(), c.says) || !strings.Contains(err.Error(), "ORC-0077") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestATemplateWhoseModelIsNotAClaudeModelRefusesToLoad(t *testing.T) {
	for _, model := range []string{"gpt-5", "gemini-3-pro", "sonnet"} {
		_, err := parseWriter(strings.Replace(writer, "model: claude-sonnet-5-5", "model: "+model, 1))
		if err == nil || !strings.Contains(err.Error(), "is not a Claude model") || !strings.Contains(err.Error(), "Claude Code") {
			t.Errorf("%s: %v", model, err)
		}
	}
	if _, err := parseWriter(writer); err != nil {
		t.Fatal(err)
	}
}

// job is the writer as a personal job: an install fires it, so it names no
// kinds and nobody who hands it work (GRF-5010).
var job = strings.Replace(writer, "identity: agent-writer", "identity: agent-writer\nruns: personal", 1)

func TestATemplateSaysHowItRunsAndAJobNamesNoItemsOrWorkspaces(t *testing.T) {
	tm, err := parseWriter(job)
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
		if _, err := parseWriter(src); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
	ws := strings.NewReplacer("runs: personal", "runs: workspace", personTools, "").Replace(job)
	if tm, err := parseWriter(ws); err != nil || tm.Runs != RunsWorkspace {
		t.Fatalf("a workspace job: %v", err)
	}
}

func TestOnlyAWorkspaceJobCallsTheHubAsItsOwnAgentWithinThePathsItNames(t *testing.T) {
	ws := strings.NewReplacer("runs: personal", "runs: workspace", personTools, "hub: work").Replace(job)
	tm, err := parseWriter(ws)
	if err != nil || !tm.HubTools() || tm.Tool("hub").Authority != AsHub {
		t.Fatalf("a workspace job with a hub tool: %v", err)
	}
	for name, src := range map[string]string{
		"a personal job":         strings.Replace(ws, "runs: workspace", "runs: personal", 1),
		"a conversation's agent": strings.Replace(ws, "runs: workspace\n", "", 1),
	} {
		if _, err := parseWriter(src); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
	for name, change := range map[string][2]string{
		"no paths":            {"paths: [/items, /kinds/]", "paths: []"},
		"a path with the api": {"paths: [/items, /kinds/]", "paths: [/api/v1/items]"},
		"a product":           {"authority: hub,", "authority: hub, product: https://vantage.example.com,"},
		"an action":           {"authority: hub,", "authority: hub, action: acme_x,"},
	} {
		if _, err := shelfOf(strings.Replace(shelf, change[0], change[1], 1)); err == nil {
			t.Errorf("%s: loaded", name)
		}
	}
}

func TestAJobSaysWhereItFitsWhatEachPersonPicksAndItsFence(t *testing.T) {
	said := strings.Replace(job, "tests:", "fits: [personal, 'program:SHOP']\nsettings:\n- { name: times, choices: [morning 07:00, end of day 17:00] }\n- { name: tone, choices: [short, full] }\nwork: each\nfence: own\nafter: inbox-sort\ntests:", 1)
	tm, err := parseWriter(said)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(tm.Fits, "; ") != "personal; program:SHOP" || tm.SettingsLine() != "times: morning 07:00, end of day 17:00; tone: short, full" || tm.Work != WorkEach || tm.Fence != FenceOwn || tm.After != "inbox-sort" {
		t.Fatalf("the job says %+v", tm)
	}
	// A job that starts after one no template here runs would wait on a run that never comes.
	if kept, aside := afterJobs([]*Template{tm}, nil); len(kept) != 0 || len(aside) != 1 {
		t.Errorf("a job after one that is not here: kept %d", len(kept))
	}
	if kept, _ := afterJobs([]*Template{tm, {Name: "inbox-sort", Runs: RunsPersonal}}, nil); len(kept) != 2 {
		t.Errorf("a job after one that is here: kept %d", len(kept))
	}
	for name, src := range map[string]string{
		"a kind of space nobody has":     strings.Replace(said, "fits: [personal,", "fits: [everywhere,", 1),
		"a setting with no choices":      strings.Replace(said, "choices: [short, full]", "choices: []", 1),
		"a setting named twice":          strings.Replace(said, "name: tone", "name: times", 1),
		"a choice the hub would split":   strings.Replace(said, "choices: [short, full]", "choices: ['short; full']", 1),
		"work nobody counts":             strings.Replace(said, "work: each", "work: often", 1),
		"a fence nobody holds":           strings.Replace(said, "fence: own", "fence: team", 1),
		"a fenced workspace job":         strings.NewReplacer("runs: personal", "runs: workspace", personTools, "").Replace(said),
		"a job after itself":             strings.Replace(said, "after: inbox-sort", "after: "+tm.Name, 1),
		"a template run on items fenced": strings.Replace(writer, "tests:", "fence: own\ntests:", 1),
	} {
		if _, err := parseWriter(src); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
}

// A template's sandbox starts from the program's SandboxTemplate, unless
// it names its own (GRF-6010).
func TestATemplatesSandboxIsTheProgramsUnlessItNamesOne(t *testing.T) {
	tm, err := parseWriter(writer)
	if err != nil {
		t.Fatal(err)
	}
	if got := tm.SandboxTemplate("graft-work"); got != "graft-work" {
		t.Fatalf("default sandbox %q", got)
	}
	tm, err = parseWriter(strings.Replace(writer, "reach:", "sandbox: graft-mail\nreach:", 1))
	if err != nil {
		t.Fatal(err)
	}
	if got := tm.SandboxTemplate("graft"); got != "graft-mail" {
		t.Fatalf("named sandbox %q", got)
	}
}

func TestAnAgentsToolIsServedAndNamesItsVariables(t *testing.T) {
	tm, err := parseWriter(writer)
	if err != nil {
		t.Fatal(err)
	}
	if got := tm.Served(); len(got) != 3 || got[0].ID != "files" || got[0].Serve.URL != "DRIVE_URL" || !tm.Hosted() {
		t.Fatalf("served %+v", got)
	}
	if !strings.Contains(tm.Reaches(), `"Served":true`) {
		t.Errorf("serving a tool is reach: %s", tm.Reaches())
	}
	if _, err := parseWriter(strings.Replace(writer, "tools: {", "tools: { lookup: use,", 1)); err == nil {
		t.Error("a conversation's template holds a machine tool")
	}
	if _, err := parseOn(writer, strings.Replace(shelf, "url: TIDY_URL", "url: DRIVE_URL", 1)); err == nil {
		t.Error("two tools of one template set one variable")
	}
	for name, change := range map[string][2]string{
		"no url":                    {"url: DRIVE_URL, ", ""},
		"a lower-case name":         {"url: DRIVE_URL", "url: drive_url"},
		"a credential's name":       {"url: DRIVE_URL", "url: ANTHROPIC_BASE_URL"},
		"what the engine runs by":   {"token: DRIVE_TOKEN", "token: HOME"},
		"one name twice":            {"token: DRIVE_TOKEN", "token: DRIVE_URL"},
		"a tool only the hub reads": {"serve: { url: DRIVE_URL", "hub_only: true, serve: { url: DRIVE_URL"},
	} {
		if _, err := shelfOf(strings.Replace(shelf, change[0], change[1], 1)); err == nil {
			t.Errorf("%s: loaded", name)
		}
	}
}

// A machine tool is lent to the person who is there, on a live template,
// or to a workspace job's own agent, served on the gate (GRF-2018).
func TestAWorkspaceJobServesAMachineToolAndNoOtherAgentDoes(t *testing.T) {
	served := strings.Replace(shelf, "action: acme_lookup,", "action: acme_lookup, inputs: { month: The month to review, as 2026-12 }, serve: { url: LOOKUP_URL, token: LOOKUP_TOKEN },", 1)
	ws := strings.NewReplacer("runs: personal", "runs: workspace", personTools, "lookup: use").Replace(job)
	tm, err := parseOn(ws, served)
	if err != nil {
		t.Fatalf("a workspace job serving a machine tool: %v", err)
	}
	got := tm.Served()
	if len(got) != 1 || got[0].Authority != AsMachine || got[0].Action != "acme_lookup" || got[0].Serve.URL != "LOOKUP_URL" || got[0].Serve.Token != "LOOKUP_TOKEN" {
		t.Fatalf("served %+v", got)
	}
	// A live template holds the same shelf tool unserved.
	if lt, err := parseOn(live, served); err != nil || lt.Tool("lookup").Serve != nil {
		t.Fatalf("a live template on a served machine tool: %v", err)
	}
	for name, c := range map[string]struct{ src, shelf, says string }{
		"unserved on a workspace job": {ws, shelf, "name serve: { url: <VARIABLE> }"},
		"on a personal job":           {strings.Replace(ws, "runs: workspace", "runs: personal", 1), served, "a personal job works for its person"},
		"on a conversation":           {strings.Replace(ws, "runs: workspace\n", "", 1), served, "a conversation's tools act as its person"},
		"served by no variable":       {ws, strings.Replace(served, "url: LOOKUP_URL, ", "", 1), "serve names url"},
		"as an MCP server":            {ws, strings.Replace(served, "action: acme_lookup,", "action: acme_lookup, mcp: true,", 1), "mcp says its product is one MCP server"},
		"waiting on a job":            {strings.Replace(ws, "risks:", "waits_for: [lookup]\nrisks:", 1), served, "a job has nobody to send it"},
	} {
		_, err := parseOn(c.src, c.shelf)
		if err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := parseOn(live, shelf); err != nil {
		t.Errorf("a live template on an unserved machine tool: %v", err)
	}
	if _, err := shelfOf(strings.Replace(served, "action: acme_lookup,", "action: acme_lookup, card: { label: Lookup },", 1)); err == nil || !strings.Contains(err.Error(), "card") {
		t.Errorf("a served machine tool with a card: %v", err)
	}
}

// A served tool may wait for its person's Send in a conversation, and a
// job has nobody to send it (GRF-2014).
func TestAConversationServesAToolThatWaitsAndAJobDoesNot(t *testing.T) {
	waits := func(src string) string { return strings.Replace(src, "risks:", "waits_for: [files]\nrisks:", 1) }
	if tm, err := parseWriter(waits(writer)); err != nil || !tm.ActWaits(tm.Tool("files")) {
		t.Fatalf("a conversation serving a tool that waits: %v", err)
	}
	if _, err := parseWriter(waits(job)); err == nil || !strings.Contains(err.Error(), "a job has nobody to send it") {
		t.Fatalf("a job serving a tool that waits: %v", err)
	}
}

func TestAJobMayAskForTheEstatesStrongestModelAndNothingElseMay(t *testing.T) {
	strongest := strings.Replace(job, "model: claude-sonnet-5-5", "model: strongest", 1)
	tm, err := parseWriter(strongest)
	if err != nil || tm.Model != Strongest {
		t.Fatalf("a job on the estate's strongest model: %+v %v", tm, err)
	}
	conversation := strings.Replace(writer, "model: claude-sonnet-5-5", "model: strongest", 1)
	if _, err := parseWriter(conversation); err == nil || !strings.Contains(err.Error(), "only a job names strongest") {
		t.Fatalf("a conversation's agent on the word strongest: %v", err)
	}
	if _, err := parseWriter(strings.Replace(job, "model: claude-sonnet-5-5", "model: strong", 1)); err == nil {
		t.Fatal("a job on a word that is no model parsed")
	}
}

// A tool that reads the public web reaches no product and holds no
// credential: the gate fetches for it (GRF-2015).
func TestAPublicToolNamesNoProductAndOnlyReads(t *testing.T) {
	strangers := strings.Replace(writer, "risks: { private: true, acts: true }", "risks: { strangers: true, acts: true }", 1)
	strangers = strings.Replace(strangers, "tools: {", "tools: { web: read,", 1)
	tm, err := parseWriter(strangers)
	if err != nil || tm.Tool("web") == nil {
		t.Fatalf("a public tool: %v", err)
	}
	if _, err := parseWriter(strings.Replace(strangers, "risks: { strangers: true, acts: true }", "risks: { acts: true }", 1)); err == nil {
		t.Error("no strangers declared: parsed")
	}
	for name, change := range map[string][2]string{
		"a product":  {"authority: public,", "authority: public, product: https://example.com,"},
		"paths":      {"levels: [{ name: read }] }\n- { id: git", "levels: [{ name: read, paths: [/] }] }\n- { id: git"},
		"changes":    {"levels: [{ name: read }] }\n- { id: git", "levels: [{ name: read, changes: true }] }\n- { id: git"},
		"a variable": {"authority: public, serve: {}", "authority: public, serve: { url: WEB_URL }"},
		"not served": {"authority: public, serve: {},", "authority: public,"},
	} {
		if _, err := shelfOf(strings.Replace(shelf, change[0], change[1], 1)); err == nil {
			t.Errorf("%s: loaded", name)
		}
	}
}

// A forge tool lends git the person's sign-in at the forge, for the
// program's repositories: it names no product, pushes only at a level that
// changes, sends nothing out of the estate, is served by the forge door
// alone, and is no job's.
func TestAForgeToolNamesNoProductAndIsNoJobs(t *testing.T) {
	forge := strings.Replace(writer, "tools: {", "tools: { git: use,", 1)
	tm, err := parseWriter(forge)
	if err != nil || !tm.ForgesAsPerson() || !tm.ChangesRepositories() {
		t.Fatalf("a forge tool: %v", err)
	}
	if slices.ContainsFunc(tm.Served(), func(tool TemplateTool) bool { return tool.ID == "git" }) {
		t.Fatal("a forge tool is served at an address of its own")
	}
	reads, err := parseOn(forge, strings.Replace(shelf, "name: use, changes: true }", "name: use }", 1))
	if err != nil || !reads.ReachesForge() || reads.ChangesRepositories() {
		t.Fatalf("a forge tool at a level that only reads: %v", err)
	}
	if _, err := parseWriter(strings.Replace(forge, "identity: agent-writer", "identity: agent-writer\nsystems: read", 1)); err == nil || !strings.Contains(err.Error(), "only reads") {
		t.Errorf("a template that only reads systems took the forge at a level that pushes: %v", err)
	}
	if _, err := parseWriter(strings.Replace(forge, "identity: agent-writer", "identity: agent-writer\nruns: personal", 1)); err == nil {
		t.Error("a job's: parsed")
	}
	for name, change := range map[string][2]string{
		"a product":  {"authority: forge,", "authority: forge, product: https://example.com,"},
		"sends out":  {"name: use, changes: true }", "name: use, changes: true, sends_out: true }"},
		"a variable": {"authority: forge, serve: {}", "authority: forge, serve: { url: GIT_URL }"},
		"not served": {"authority: forge, serve: {},", "authority: forge,"},
	} {
		if _, err := shelfOf(strings.Replace(shelf, change[0], change[1], 1)); err == nil {
			t.Errorf("%s: loaded", name)
		}
	}
}

// A cluster is served by a context in the sandbox's kubeconfig, and its
// own authority is trusted for its calls alone.
func TestAClusterToolNamesItsContextAndItsAuthority(t *testing.T) {
	ca := strings.ReplaceAll(testCA, "\n", "\n    ")
	cluster := shelf + "- id: cluster\n  authority: person\n  product: https://cluster.example.com\n  serve: { kubeconfig: prod }\n  ca: |\n    " + ca + "\n  levels:\n  - { name: use, scopes: [api://cluster/.default], paths: [/], changes: true }\n"
	template := strings.Replace(writer, "tools: {", "tools: { cluster: use,", 1)
	tm, err := parseOn(template, cluster)
	if err != nil || tm.Tool("cluster").Serve.Kubeconfig != "prod" || tm.Tool("cluster").CA == "" {
		t.Fatalf("a cluster tool: %v", err)
	}
	if _, err := parseOn(template, strings.Replace(cluster, "serve: { url: TIDY_URL }", "serve: { kubeconfig: prod }", 1)); err == nil {
		t.Error("a context named twice: parsed")
	}
	for name, change := range map[string][2]string{
		"a context that is no slug":  {"kubeconfig: prod", "kubeconfig: Prod_1"},
		"a ca that is no PEM":        {"BEGIN CERTIFICATE", "BEGIN NOTHING"},
		"a cluster that is MCP":      {"  serve: { kubeconfig", "  mcp: true\n  serve: { kubeconfig"},
		"neither url nor kubeconfig": {"serve: { kubeconfig: prod }", "serve: {}"},
	} {
		if _, err := shelfOf(strings.Replace(cluster, change[0], change[1], 1)); err == nil {
			t.Errorf("%s: loaded", name)
		}
	}
}

// A cloud is served by a cloud in the sandbox's Azure configuration, at
// its Resource Manager's https address, as the person.
func TestACloudToolNamesItsCloudAndActsAsThePerson(t *testing.T) {
	cloud := shelf + "- id: cloud\n  authority: person\n  product: https://management.example.com\n  serve: { azure: acme }\n  levels:\n  - { name: read, scopes: [https://management.example.com/user_impersonation], paths: [/] }\n  - { name: use, changes: true }\n"
	template := strings.Replace(writer, "tools: {", "tools: { cloud: read,", 1)
	tm, err := parseOn(template, cloud)
	if err != nil || tm.Tool("cloud").Serve.Azure != "acme" || tm.Tool("cloud").Serve.Named() != "azure:acme" {
		t.Fatalf("a cloud tool: %v", err)
	}
	for name, change := range map[string][2]string{
		"a cloud that is no slug": {"azure: acme", "azure: Acme_1"},
		"a cloud that is MCP":     {"  serve: { azure", "  mcp: true\n  serve: { azure"},
		"a product with no TLS":   {"product: https://management.example.com", "product: http://management.example.com"},
		"a cloud and a cluster":   {"serve: { azure: acme }", "serve: { azure: acme, kubeconfig: prod }"},
		"a cloud with no person":  {"id: cloud\n  authority: person", "id: cloud\n  authority: public"},
		"a product with a path":   {"product: https://management.example.com", "product: https://management.example.com/v1"},
		"an unknown endpoint":     {"azure: acme }", "azure: acme, endpoint: grpah }"},
		"an endpoint of no cloud": {"serve: { azure: acme }", "serve: { url: CLOUD_URL, endpoint: graph }"},
	} {
		if _, err := shelfOf(strings.Replace(cloud, change[0], change[1], 1)); err == nil {
			t.Errorf("%s: loaded", name)
		}
	}

	// Microsoft Graph is a tool of its own on the same cloud, with its own
	// scopes; without the cloud's Resource Manager nothing signs in.
	graph := cloud + "- id: graph\n  authority: person\n  product: https://graph.example.com\n  serve: { azure: acme, endpoint: graph }\n  levels:\n  - { name: read, scopes: [https://graph.example.com/Group.Read.All, https://graph.example.com/Directory.Read.All], paths: [/v1.0/, /beta/] }\n"
	both := strings.Replace(template, "tools: {", "tools: { graph: read,", 1)
	tm, err = parseOn(both, graph)
	if err != nil || tm.Tool("graph").Serve.Named() != "azure:acme/graph" || tm.Tool("graph").CloudHost() != "graph.example.com" || len(tm.Tool("graph").Scopes) != 2 {
		t.Fatalf("a cloud's Graph: %v", err)
	}
	if _, err := parseOn(strings.Replace(writer, "tools: {", "tools: { graph: read,", 1), graph); err == nil || !strings.Contains(err.Error(), "Resource Manager") {
		t.Errorf("a Graph with no Resource Manager: %v", err)
	}
	if _, err := parseOn(both, strings.Replace(graph, "https://graph.example.com\n", "https://management.example.com\n", 1)); err == nil {
		t.Error("two tools on one host: loaded")
	}

	// A person's pack is held to the same.
	shelfTools, err := shelfOf(graph)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := parseOn(writer, shelf)
	if err != nil {
		t.Fatal(err)
	}
	p := &Program{Shelf: shelfTools}
	if got, off := p.Equipped(plain, []Held{{Tool: "graph", Level: "read"}}); got.Tool("graph") != nil || len(off) != 1 || !strings.Contains(off[0], "Resource Manager") {
		t.Errorf("a pack's Graph alone: %v", off)
	}
	if got, off := p.Equipped(plain, []Held{{Tool: "graph", Level: "read"}, {Tool: "cloud", Level: "read"}}); got.Tool("graph") == nil || got.Tool("cloud") == nil || len(off) != 0 {
		t.Errorf("a pack's Graph and its cloud: %v", off)
	}
	if got := p.CloudHosts(); len(got) != 2 || got[0] != "management.example.com" || got[1] != "graph.example.com" {
		t.Errorf("the hosts served: %v", got)
	}
}

// A forge that takes the person's pass is served to git by the addresses
// its repositories are cloned from, on its own host and inside its paths.
func TestAGitToolNamesItsAddressesAndActsAsThePerson(t *testing.T) {
	repos := shelf + "- id: repos\n  authority: person\n  product: https://repos.example.com\n  serve: { git: [https://repos.example.com/acme/, https://acme@repos.example.com/acme/] }\n  levels:\n  - { name: read, scopes: [api://repos/read], paths: [/acme/] }\n  - { name: use, changes: true }\n"
	tm, err := parseOn(strings.Replace(writer, "tools: {", "tools: { repos: read,", 1), repos)
	if err != nil || !tm.Tool("repos").ServesGit() || !tm.Tool("repos").System() {
		t.Fatalf("a git tool: %v", err)
	}
	for name, change := range map[string][2]string{
		"an address on another host":     {"https://acme@repos.example.com/", "https://other.example.com/"},
		"an address outside its paths":   {"https://acme@repos.example.com/acme/", "https://repos.example.com/other/"},
		"an address with a password":     {"https://acme@repos", "https://acme:pw@repos"},
		"an address that ends in a name": {"https://acme@repos.example.com/acme/", "https://acme@repos.example.com/acme"},
		"an address twice":               {"https://acme@repos.example.com/acme/", "https://repos.example.com/acme/"},
		"a product with no TLS":          {"product: https://repos", "product: http://repos"},
		"git and a cluster":              {"serve: { git", "serve: { kubeconfig: prod, git"},
		"git that is MCP":                {"  serve: { git", "  mcp: true\n  serve: { git"},
	} {
		if _, err := shelfOf(strings.Replace(repos, change[0], change[1], 1)); err == nil {
			t.Errorf("%s: loaded", name)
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
