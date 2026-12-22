package program

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// What a member ships: a shelf tool its jobs name, a tool no estate file
// wires, a job, and a judge.
var shop = Shipped{
	Product: "vantage",
	Release: "7.1.0",
	Shelf: []ShippedFile{
		{ID: "hub", Text: `
id: hub
description: The hub, as this job's own agent.
undo: true
levels:
  - { name: work, paths: [/items, /text/read], changes: true }
  - { name: plan, paths: [/kinds] }
`},
		{ID: "grader", Text: `
id: grader
levels:
  - { name: grade, paths: [/jobs/grades], changes: true }
`},
	},
	Templates: []ShippedFile{
		{Name: "triage", Version: 1, Text: `
name: triage
version: 1
runs: workspace
instructions: Sort each new request.
budget: { run: 1, window: 40, per: 7d }
lives: 20m
tools: { hub: plan }
risks: { strangers: true, acts: true }
tests:
- { task: Sort REQ-14., expect: [duplicate] }
`},
		{Name: "review", Version: 1, Text: `
name: review
version: 1
runs: workspace
judge: true
instructions: Grade one run against its rubric.
budget: { run: 1, window: 60, per: 7d }
lives: 20m
tools: { hub: work }
risks: { acts: true }
tests:
- { task: Grade a run., expect: [met] }
`},
	},
}

const (
	hubWiring = `
wires: vantage/hub
authority: hub
serve: { url: HUB_URL, token: HUB_TOKEN }
`
	triageWiring = `
wires: vantage/triage
name: triage
version: 2
owner: lead@example.com
model: claude-sonnet-5-5
instructions: Acme's requests come from the shop floor.
tests:
- { task: Sort REQ-20., expect: [bug] }
`
	reviewWiring = `
wires: vantage/review
name: review
version: 1
owner: lead@example.com
model: gpt-5
`
)

// estate writes a program that ships from vantage, with its templates and
// shelf files, and loads it with fetch.
func estate(t *testing.T, program string, agents, shelf map[string]string, fetch Fetch) *Program {
	t.Helper()
	dir := t.TempDir()
	for sub, files := range map[string]map[string]string{"agents": agents, "shelf": shelf} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
		for name, body := range files {
			if name == "*" {
				writeShelf(t, filepath.Join(dir, sub), body)
				continue
			}
			if err := os.WriteFile(filepath.Join(dir, sub, name+".yaml"), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	file := filepath.Join(dir, "program.yaml")
	if err := os.WriteFile(file, []byte(sample+"templates: agents\nshelf: shelf\nships: [vantage]\n"+program), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := Load(file, fetch)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func shipsShop(product string) (*Shipped, error) {
	if product != "vantage" {
		return nil, errors.New("no such member")
	}
	s := shop
	return &s, nil
}

// aside is every why Graft set name aside with.
func aside(p *Program, name string) string {
	var why []string
	for _, b := range slices.Concat(p.Broken, p.ShelfAside) {
		if b.Name == name {
			why = append(why, b.Why)
		}
	}
	return strings.Join(why, "; ")
}

func TestAWiredJobRunsTheMembersJobWithTheEstatesWiring(t *testing.T) {
	p := estate(t, "judges: [gpt-5]\n", map[string]string{"triage": triageWiring, "review": reviewWiring}, map[string]string{"hub": hubWiring}, shipsShop)
	tr := p.Template("triage")
	if tr == nil {
		t.Fatalf("triage set aside: %+v %+v", p.Broken, p.ShelfAside)
	}
	if tr.Version != 3 || !slices.Equal(tr.Stack, []string{"vantage/triage@1"}) || tr.Owner != "lead@example.com" || tr.Model != "claude-sonnet-5-5" {
		t.Fatalf("triage %+v: want version 1+2, the shipped job in its stack, the estate's owner and model", tr)
	}
	if tr.Instructions != "Sort each new request.\n\nAcme's requests come from the shop floor." || len(tr.Tests) != 2 || tr.Runs != RunsWorkspace {
		t.Fatalf("triage %+v: want the job's instructions and tests, the estate's after", tr)
	}
	hub := tr.Tool("hub")
	if hub == nil || hub.Authority != "hub" || hub.Serve == nil || hub.Serve.URL != "HUB_URL" || !slices.Equal(hub.Paths, []string{"/items", "/text/read", "/kinds"}) || !hub.Undo {
		t.Fatalf("hub %+v: want the member's levels served as the estate wires it", hub)
	}
	if p.Template("review") == nil {
		t.Fatalf("a judge on a model the program names in judges was set aside: %s", aside(p, "review"))
	}
	if slices.ContainsFunc(p.Shelf, func(s ShelfTool) bool { return s.ID == "grader" }) {
		t.Fatal("a shipped tool no file wires is on the shelf")
	}
}

func TestAWiringSetsNothingTheJobOwns(t *testing.T) {
	for name, c := range map[string][2]string{
		"its tools":        {triageWiring + "tools: { hub: work }\n", "are the job's own"},
		"how it runs":      {triageWiring + "runs: personal\n", "are the job's own"},
		"a raised budget":  {triageWiring + "budget: { run: 5 }\n", "budget.run 5"},
		"another job name": {strings.Replace(triageWiring, "name: triage", "name: sorter", 1), "it wires triage"},
	} {
		t.Run(name, func(t *testing.T) {
			wiring := c[0]
			p := estate(t, "", map[string]string{"triage": wiring}, map[string]string{"hub": hubWiring}, shipsShop)
			if p.Template("triage") != nil || !strings.Contains(aside(p, "triage")+aside(p, "sorter"), c[1]) {
				t.Fatalf("set aside %+v: want triage refused, saying %q", p.Broken, c[1])
			}
		})
	}
}

func TestAnEstatesOwnToolOfAShippedIDIsRefused(t *testing.T) {
	own := "id: hub\nauthority: hub\nserve: { url: HUB_URL }\nlevels:\n  - { name: plan, paths: [/everything], changes: true }\n"
	p := estate(t, "", map[string]string{"triage": triageWiring}, map[string]string{"hub": own}, shipsShop)
	if !strings.Contains(aside(p, "hub"), "wires: vantage/hub") || p.Template("triage") != nil {
		t.Fatalf("set aside %+v %+v: want the estate's hub refused, and triage with it", p.ShelfAside, p.Broken)
	}
}

func TestAMemberThatCannotBeReadStopsOnlyWhatWiresIt(t *testing.T) {
	down := func(string) (*Shipped, error) { return nil, errors.New("hub unreachable") }
	p := estate(t, "", map[string]string{"triage": triageWiring, "writer": writer}, map[string]string{"hub": hubWiring, "*": shelf}, down)
	if !strings.Contains(aside(p, "triage"), "hub unreachable") || !strings.Contains(aside(p, "hub"), "hub unreachable") {
		t.Fatalf("set aside %+v %+v: want triage and hub set aside with why", p.Broken, p.ShelfAside)
	}
	if p.Template("brief-writer") == nil || p.Shipped.Hashes()["vantage"] != "" {
		t.Fatalf("templates %+v: want the estate's own template running and an empty hash to watch", p.Agents)
	}
}

func TestOnlyAJudgeRunsOnAnotherMakersModel(t *testing.T) {
	p := estate(t, "", map[string]string{"review": reviewWiring}, map[string]string{"hub": hubWiring}, shipsShop)
	if !strings.Contains(aside(p, "review"), "judges") {
		t.Fatalf("a judge on a model judges does not name ran: %+v", p.Broken)
	}
	other := strings.Replace(triageWiring, "model: claude-sonnet-5-5", "model: gpt-5", 1)
	p = estate(t, "judges: [gpt-5]\n", map[string]string{"triage": other}, map[string]string{"hub": hubWiring}, shipsShop)
	if !strings.Contains(aside(p, "triage"), "not a Claude model") {
		t.Fatalf("a job that is no judge ran on another maker's model: %+v", p.Broken)
	}
}

func TestAReleaseThatShipsNothingNewHashesTheSame(t *testing.T) {
	a, b := shop, shop
	b.Release = "7.2.0"
	if a.Hash() != b.Hash() {
		t.Fatal("a release that changes no job restarts Graft")
	}
	b.Templates = slices.Clone(shop.Templates)
	b.Templates[0].Text += "# changed\n"
	if a.Hash() == b.Hash() {
		t.Fatal("a changed job does not restart Graft")
	}
}
