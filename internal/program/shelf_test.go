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
