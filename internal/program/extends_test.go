package program

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The estate's layer, a domain on it, and a program's builder on that.
const (
	estateBase = `
name: globex
base: true
version: 2
owner: lead@example.com
instructions: Globex's rules bind every run.
image: registry.example.com/graft-engineering:18
model: claude-sonnet-5-5
budget: { run: 10, window: 400, per: 7d }
lives: 4h
reach: [mirror.globex.example.com]
tools: { catalog: work }
risks: { private: true, acts: true }
identity: agent-globex
`
	domainBase = `
name: engineering
base: true
extends: globex
version: 5
owner: lead@example.com
repositories: [acme/api, acme/web]
instructions: Write the test first.
reach: [proxy.golang.org]
`
	builder = `
name: shop-builder
extends: engineering
version: 1
owner: lead@example.com
instructions: The shop's repositories are Go.
budget: { run: 6 }
reach: [registry.npmjs.org]
tools: { catalog: read }
tests:
- { task: Say hello., expect: [hello] }
`
)

// catalogShelf is the shelf the layers name their tool from.
const catalogShelf = `
- id: catalog
  authority: person
  product: https://catalog.example.com
  serve: { url: CATALOG_URL }
  levels:
  - { name: read, scopes: [read], paths: [/api/v1/items] }
  - { name: work, changes: true }
  - { name: all, scopes: [write], paths: [/api/v1] }
`

func folder(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name+".yaml"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestATemplateStacksItsChainOfBasesLowestFirst(t *testing.T) {
	ts, broken, err := LoadTemplates(folder(t, map[string]string{"globex": estateBase, "engineering": domainBase, "shop-builder": builder}), mustShelf(t, catalogShelf), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(broken) != 0 || len(ts) != 1 {
		t.Fatalf("templates %v, set aside %+v: want the builder alone, since a base never runs", ts, broken)
	}
	b := ts[0]
	if want := "Globex's rules bind every run.\n\nWrite the test first.\n\nThe shop's repositories are Go."; b.Instructions != want {
		t.Fatalf("instructions %q, want each layer's in order %q", b.Instructions, want)
	}
	if !slices.Equal(b.Reach, []string{"mirror.globex.example.com", "proxy.golang.org", "registry.npmjs.org"}) {
		t.Fatalf("reach %v: want each layer's hosts added", b.Reach)
	}
	if !slices.Equal(b.Stack, []string{"globex@2", "engineering@5"}) {
		t.Fatalf("stack %v", b.Stack)
	}
	if b.Key() != "shop-builder@1" || !slices.Equal(b.Repositories, []string{"acme/api", "acme/web"}) || b.Image != "registry.example.com/graft-engineering:18" || b.Identity != "agent-globex" {
		t.Fatalf("template %+v: want its own name and its bases' repositories, image, and identity", b)
	}
	if b.Budget.Run != 6 || b.Budget.Window != 400 || !b.Risks.Private {
		t.Fatalf("budget %+v, risks %+v: want its own run budget under the base's window", b.Budget, b.Risks)
	}
	if c := b.Tool("catalog"); c == nil || !slices.Equal(c.Paths, []string{"/api/v1/items"}) || !slices.Equal(c.Scopes, []string{"read"}) {
		t.Fatalf("catalog %+v: want the builder's narrower tool", c)
	}
}

func TestATemplateNeverLoosensItsBase(t *testing.T) {
	if ts, broken, err := LoadTemplates(folder(t, map[string]string{"globex": strings.Replace(estateBase, "base: true", "base: true\nsystems: read", 1), "engineering": strings.ReplaceAll(domainBase, "repositories:", "#"), "shop-builder": strings.ReplaceAll(builder, "repositories:", "#")}), mustShelf(t, catalogShelf), nil); err != nil || len(ts) != 1 || ts[0].Systems != ReadOnly {
		t.Fatalf("a base that only reads systems: %v, set aside %+v, %v", ts, broken, err)
	}
	for name, change := range map[string][3]string{
		"a higher level":             {"catalog: read", "catalog: all", "never a higher one"},
		"a level the shelf lacks":    {"catalog: read", "catalog: admin", "no level admin"},
		"a tool the shelf lacks":     {"catalog: read", "ledger: read", "the shelf holds no such tool"},
		"a raised budget":            {"budget: { run: 6 }", "budget: { run: 60 }", "budget.run 60"},
		"a longer life":              {"budget: { run: 6 }", "budget: { run: 6 }\nlives: 9h", "lives"},
		"a repository past its base": {"budget: { run: 6 }", "budget: { run: 6 }\nrepositories: [acme/billing]", "repositories acme/billing"},
	} {
		dir := folder(t, map[string]string{"globex": estateBase, "engineering": domainBase, "shop-builder": strings.Replace(builder, change[0], change[1], 1)})
		ts, broken, err := LoadTemplates(dir, mustShelf(t, catalogShelf), nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(ts) != 0 || len(broken) != 1 || !strings.Contains(broken[0].Why, change[2]) {
			t.Errorf("%s: loaded %v, set aside %+v; want it set aside naming %q", name, ts, broken, change[2])
		}
	}
}

func TestABrokenChainSetsAsideWhatStandsOnIt(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"a base that is missing":       {"engineering": domainBase, "shop-builder": builder},
		"a base that runs":             {"globex": estateBase, "engineering": strings.Replace(domainBase, "base: true\n", "", 1), "shop-builder": builder},
		"a base that says how it runs": {"globex": estateBase + "runs: personal\n", "engineering": domainBase, "shop-builder": builder},
		"a chain back to itself":       {"globex": strings.Replace(estateBase, "base: true\n", "base: true\nextends: engineering\n", 1), "engineering": domainBase, "shop-builder": builder},
	} {
		ts, broken, err := LoadTemplates(folder(t, files), mustShelf(t, catalogShelf), nil)
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(ts, func(x *Template) bool { return x.Name == "shop-builder" }) {
			t.Errorf("%s: the builder loaded", name)
		}
		if !slices.ContainsFunc(broken, func(b Broken) bool { return b.Name == "shop-builder" }) {
			t.Errorf("%s: the builder is not set aside with why: %+v", name, broken)
		}
	}
}

func TestABasesNewReachVetsEveryTemplateOnItAgainAndItsNewImageDoesNot(t *testing.T) {
	load := func(domain string) *Template {
		ts, broken, err := LoadTemplates(folder(t, map[string]string{"globex": estateBase, "engineering": domain, "shop-builder": builder}), mustShelf(t, catalogShelf), nil)
		if err != nil || len(ts) != 1 {
			t.Fatalf("templates %v, set aside %+v, %v", ts, broken, err)
		}
		return ts[0]
	}
	before := load(domainBase)
	words := load(strings.Replace(strings.Replace(domainBase, "version: 5", "version: 6", 1), "Write the test first.", "Write the test first, and run it.", 1))
	if before.Reaches() != words.Reaches() {
		t.Fatalf("a base's new version that changed only its words changed the reach of a template on it, so it would be vetted again (GRF-5016)")
	}
	if before.ReachesAsVersioned() == words.ReachesAsVersioned() {
		t.Fatal("the versioned form does not name the base's version")
	}
	wider := load(strings.Replace(strings.Replace(domainBase, "version: 5", "version: 6", 1), "reach: [proxy.golang.org]", "reach: [proxy.golang.org, sum.golang.org]", 1))
	if before.Reaches() == wider.Reaches() {
		t.Fatal("a base that reaches a new host left the reach of a template on it unchanged, so it would not be vetted again")
	}
}

func TestATemplateOnABaseIsNotParsedAlone(t *testing.T) {
	if _, err := parseOn(builder, catalogShelf); err == nil || !strings.Contains(err.Error(), "loads with its folder") {
		t.Fatalf("err %v", err)
	}
	if _, err := parseOn(domainBase, catalogShelf); err != nil {
		t.Fatalf("a base parses alone: %v", err)
	}
}

// A template that names no image loads, and runs on the estate's own: an
// image named only to say "Graft's own" would go stale with every release.
func TestATemplateThatNamesNoImageLoads(t *testing.T) {
	job := `
name: journal
version: 1
owner: lead@example.com
runs: personal
instructions: Write the day's page.
model: claude-sonnet-5-5
budget: { run: 1, window: 10, per: 7d }
lives: 1h
risks: { private: true, acts: true }
tests:
- { task: Say hello., expect: [hello] }
`
	ts, broken, err := LoadTemplates(folder(t, map[string]string{"journal": job}), nil, nil)
	if err != nil || len(broken) > 0 || len(ts) != 1 || ts[0].Image != "" {
		t.Fatalf("a template with no image did not load: %v %v %v", ts, broken, err)
	}
}
