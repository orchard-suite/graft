package program

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

const shelfOrrery = `id: catalog
description: The catalog, as the person.
authority: person
product: https://catalog.example.com
scopes: [api://catalog/.default]
paths: [/mcp]
mcp: true
changes: true
serve: {url: CATALOG_URL}
levels:
  - name: read
    calls: []
  - name: write
    calls: [POST /mcp]
`

func shelfProgram(t *testing.T) *Program {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "catalog.yaml"), []byte(shelfOrrery), 0o600); err != nil {
		t.Fatal(err)
	}
	tools, err := LoadShelf(dir)
	if err != nil {
		t.Fatal(err)
	}
	return &Program{Shelf: tools}
}

func TestAHeldLevelNeverCarriesTheCallsOfALevelAboveIt(t *testing.T) {
	p := shelfProgram(t)
	read, _ := p.ShelfTool("catalog").At("read")
	write, _ := p.ShelfTool("catalog").At("write")
	if len(read.Calls) != 0 || !slices.Equal(write.Calls, []string{"POST /mcp"}) {
		t.Fatalf("read %v, write %v", read.Calls, write.Calls)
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
	p.Shelf[0].SendsOut = true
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
