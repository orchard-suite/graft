package program

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const shelfOrrery = `id: catalog
description: The catalog, as the person.
authority: person
product: https://catalog.example.com
mcp: true
serve: {url: CATALOG_URL}
levels:
  - name: read
    scopes: [api://catalog/.default]
    paths: [/mcp]
    tools: [search, get]
  - name: write
    tools: [edit]
    changes: true
`

func shelfProgram(t *testing.T) *Program {
	t.Helper()
	dir := t.TempDir()
	// A tool file in the old shape, scopes on the tool, is set aside and
	// stops only itself: Graft and the rest of the shelf run (GRF-6009).
	old := "id: hunt\ndescription: Hunting.\nauthority: person\nproduct: https://hunt.example.com\nscopes: [Hunt.Read]\nserve: {url: HUNT_URL}\nlevels:\n  - name: use\n"
	for name, src := range map[string]string{"catalog.yaml": shelfOrrery, "hunt.yaml": old} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	tools, aside, err := LoadShelf(dir)
	if err != nil || len(tools) != 1 || len(aside) != 1 || aside[0].Name != "hunt" {
		t.Fatalf("a bad tool file: tools %v, set aside %v, %v", tools, aside, err)
	}
	// It says where its reach goes, so an estate moves it from the message.
	if !strings.Contains(aside[0].Why, "scopes is gone") || !strings.Contains(aside[0].Why, "move it under levels") {
		t.Fatalf("an old tool file does not say how to move it: %s", aside[0].Why)
	}
	return &Program{Shelf: tools}
}

func TestAHeldLevelNeverCarriesTheCallsOfALevelAboveIt(t *testing.T) {
	p := shelfProgram(t)
	read, _ := p.ShelfTool("catalog").At("read")
	write, _ := p.ShelfTool("catalog").At("write")
	if !slices.Equal(read.Tools, []string{"search", "get"}) || !slices.Equal(write.Tools, []string{"search", "get", "edit"}) || read.HoldsServerTool("edit") {
		t.Fatalf("read %v, write %v", read.Tools, write.Tools)
	}
	// Naming one more of the server's tools changes what a template reaches (GRF-5016).
	reach := func(tool TemplateTool) string { return (&Template{Tools: []TemplateTool{tool}}).Reaches() }
	more := read
	more.Tools = append(slices.Clone(read.Tools), "list")
	if reach(more) == reach(read) {
		t.Fatal("a level that names another server tool reaches the same")
	}
}

// An MCP server held by its one path is held to nothing, so a shelf file
// that names none of its tools does not load, and says what to write.
func TestAnMCPServerOnTheShelfNamesItsToolsAtEachLevel(t *testing.T) {
	for name, c := range map[string]struct{ old, new, why string }{
		"no tools at the lowest level": {"    tools: [search, get]\n", "", "level read: tool catalog: name the MCP server's tools"},
		"held by its path":             {"tools: [search, get]", "calls: [POST /mcp]", "drop calls, and name the server's tools"},
		"a pattern":                    {"[search, get]", "[\"*\"]", "one tool's whole name"},
		"no MCP server":                {"mcp: true\n", "", "say mcp: true"},
	} {
		src := strings.Replace(shelfOrrery, c.old, c.new, 1)
		if _, err := ParseShelfTool([]byte(src)); src == shelfOrrery || err == nil || !strings.Contains(err.Error(), c.why) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestAPackNeverEquipsATemplateBeyondItsOwnRisksOrWithoutIdentity(t *testing.T) {
	p := shelfProgram(t)
	quiet := &Template{Name: "chat", Identity: "agent-1"}
	if got, off := p.Equipped(quiet, []Held{{"catalog", "write"}}); len(got.Tools) != 0 || len(off) != 1 {
		t.Fatalf("a template that may not act took a tool that changes things: %v %v", got.Tools, off)
	}
	noID := &Template{Name: "chat", Risks: Risks{Acts: true}}
	if got, _ := p.Equipped(noID, []Held{{"catalog", "write"}}); len(got.Tools) != 0 {
		t.Fatal("a template with no identity took a tool that acts as the person")
	}
	acts := &Template{Name: "chat", Identity: "agent-1", Risks: Risks{Acts: true}}
	got, off := p.Equipped(acts, []Held{{"catalog", "write"}, {"nothing", "read"}})
	if len(got.Tools) != 1 || len(acts.Tools) != 0 || len(off) != 1 {
		t.Fatalf("equipped %v, template %v, off %v", got.Tools, acts.Tools, off)
	}
}

// A pack's tool that sends out, on a template that reads strangers and
// private data, waits for the person's Send in a conversation, and a job
// has nobody to send it (GRF-2014).
func TestAPacksSendingToolWaitsInAConversationAndIsLeftOffAJob(t *testing.T) {
	p := shelfProgram(t)
	p.Shelf[0].Levels[1].SendsOut = true
	risky := Risks{Acts: true, Strangers: true, Private: true}
	chat := &Template{Name: "chat", Identity: "agent-1", Risks: risky}
	got, off := p.Equipped(chat, []Held{{"catalog", "write"}})
	if len(got.Tools) != 1 || !got.ActWaits(&got.Tools[0]) || len(off) != 0 || len(chat.WaitsFor) != 0 {
		t.Fatalf("a conversation: tools %v, waits %v, off %v", got.Tools, got.WaitsFor, off)
	}
	job := &Template{Name: "sort", Identity: "agent-1", Runs: RunsPersonal, Risks: risky}
	if got, off := p.Equipped(job, []Held{{"catalog", "write"}}); len(got.Tools) != 0 || len(off) != 1 {
		t.Fatalf("a job took a sending tool: %v %v", got.Tools, off)
	}
}

const shelfWeb = `id: web
description: Reads public pages.
authority: public
serve: {}
levels:
  - name: read
`

// The public web is strangers' text: a conversation that reaches private
// data and holds it holds each tool that sends out to its person's Send,
// and a job that sends out is not given it (GRF-2010).
func TestAHeldPublicToolMakesATemplateReadStrangers(t *testing.T) {
	dir := t.TempDir()
	for name, src := range map[string]string{"catalog.yaml": shelfOrrery, "web.yaml": shelfWeb} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	tools, _, err := LoadShelf(dir)
	if err != nil {
		t.Fatal(err)
	}
	p := &Program{Shelf: tools}
	mail := TemplateTool{ID: "mail", Authority: AsPerson, SendsOut: true, Serve: &Serve{URL: "MAIL_URL"}}
	chat := &Template{Name: "chat", Identity: "agent-1", Tools: []TemplateTool{mail}, Risks: Risks{Private: true, Acts: true}}
	got, off := p.Equipped(chat, []Held{{"web", "read"}})
	if len(off) != 0 || got.Tool("web") == nil || !got.Risks.Strangers || !got.ActWaits(got.Tool("mail")) || chat.Risks.Strangers {
		t.Fatalf("a conversation: tools %v, risks %+v, waits %v, off %v", got.Tools, got.Risks, got.WaitsFor, off)
	}
	job := &Template{Name: "sort", Identity: "agent-1", Runs: RunsPersonal, Tools: []TemplateTool{mail}, Risks: Risks{Private: true, Acts: true}}
	if got, off := p.Equipped(job, []Held{{"web", "read"}}); got.Tool("web") != nil || len(off) != 1 {
		t.Fatalf("a job that sends out took the web: %v %v", got.Tools, off)
	}
	if got, off := p.Equipped(&Template{Name: "chat", Identity: "agent-1"}, []Held{{"web", "read"}}); got.Tool("web") == nil || len(off) != 0 {
		t.Fatalf("a template with no risks: %v %v", got.Tools, off)
	}
}

// A template that only reads systems holds a person's forge, cluster, and
// cloud at the highest level that changes nothing, whatever their packs
// hold, and none that has no such level; what is no system keeps its level
// (ORC-0080).
func TestAChatThatOnlyReadsSystemsHoldsNoLevelThatChangesOne(t *testing.T) {
	p := shelfProgram(t)
	for _, src := range []string{
		"id: git\ndescription: Git as you.\nauthority: forge\nserve: {}\nlevels:\n  - { name: read }\n  - { name: use, changes: true }\n",
		"id: cluster\ndescription: Kubernetes as you.\nauthority: person\nproduct: https://k8s.example.com\nserve: { kubeconfig: acme }\nlevels:\n  - { name: use, scopes: [api://k8s/.default], paths: [/], changes: true }\n",
		"id: repos\ndescription: Repositories as you.\nauthority: person\nproduct: https://repos.example.com\nserve: { git: [https://repos.example.com/acme/] }\nlevels:\n  - { name: read, scopes: [api://repos/read], paths: [/acme/] }\n  - { name: use, scopes: [api://repos/write], changes: true }\n",
	} {
		s, err := ParseShelfTool([]byte(src))
		if err != nil {
			t.Fatal(err)
		}
		p.Shelf = append(p.Shelf, *s)
	}
	held := []Held{{"git", "use"}, {"repos", "use"}, {"cluster", "use"}, {"catalog", "write"}}
	chat := &Template{Name: "chat", Identity: "agent-1", Systems: ReadOnly, Risks: Risks{Acts: true}}
	got, off := p.Equipped(chat, held)
	if g := got.Tool("git"); g == nil || g.Level != "read" || !got.ReachesForge() || got.ChangesRepositories() {
		t.Fatalf("the forge: %+v", g)
	}
	if r := got.Tool("repos"); r == nil || r.Level != "read" || got.ServesGitPushes() {
		t.Fatalf("a forge git reaches as the person's pass: %+v", r)
	}
	if got.Tool("cluster") != nil || len(off) != 1 || !strings.Contains(off[0], "changes nothing") {
		t.Fatalf("a cluster with no level that only reads: %v %v", got.Tools, off)
	}
	if c := got.Tool("catalog"); c == nil || c.Level != "write" {
		t.Fatalf("what is no system lost its level: %+v", c)
	}
	chat.Systems = ""
	if got, off := p.Equipped(chat, held); !got.ChangesRepositories() || !got.ServesGitPushes() || got.Tool("cluster") == nil || len(off) != 0 {
		t.Fatalf("a builder: %v %v", got.Tools, off)
	}
}

// A pack's forge tool lends a conversation git as its person; a job pushes
// to its template's repositories alone.
func TestAPacksForgeToolIsAConversationsAndNeverAJobs(t *testing.T) {
	dir := t.TempDir()
	src := "id: git\ndescription: Git as you.\nauthority: forge\nserve: {}\nlevels:\n  - { name: use, changes: true }\n"
	if err := os.WriteFile(filepath.Join(dir, "git.yaml"), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	tools, _, err := LoadShelf(dir)
	if err != nil {
		t.Fatal(err)
	}
	p := &Program{Shelf: tools}
	chat := &Template{Name: "chat", Risks: Risks{Acts: true}}
	if got, off := p.Equipped(chat, []Held{{"git", "use"}}); !got.ForgesAsPerson() || len(off) != 0 {
		t.Fatalf("a conversation: %v %v", got.Tools, off)
	}
	job := &Template{Name: "sort", Runs: RunsPersonal, Risks: Risks{Acts: true}}
	if got, off := p.Equipped(job, []Held{{"git", "use"}}); got.ForgesAsPerson() || len(off) != 1 {
		t.Fatalf("a job took the forge as its person: %v %v", got.Tools, off)
	}
}
