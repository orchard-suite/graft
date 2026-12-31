package program

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const homeCloud = `- id: azure
  description: The home tenant's Azure.
  authority: person
  product: https://management.example.com
  serve: { azure: acme }
  levels: [{ name: read, scopes: [https://management.example.com/user_impersonation], paths: [/] }]
`

const oldCloud = `- id: azure-old
  description: The old tenant's Azure.
  authority: person
  product: https://management.example.com
  tenant: old
  serve: { azure: acme }
  levels:
    - name: read
      scopes: [https://management.example.com/user_impersonation]
      paths: [/]
      calls: [POST /providers/Microsoft.ResourceGraph/resources]
- id: graph-old
  description: The old tenant's directory.
  authority: person
  product: https://graph.example.com
  tenant: old
  serve: { azure: acme, endpoint: graph }
  levels: [{ name: read, scopes: [https://graph.example.com/Directory.Read.All], paths: [/v1.0/] }]
`

// A pack that names another tenant's tool gives it only to a template with
// an identity there, beside the home tenant's tool on the same cloud, and
// each tenant's Graph needs its own Resource Manager.
func TestATemplateHoldsAnotherTenantsToolOnlyWithAnIdentityThere(t *testing.T) {
	p := &Program{Shelf: mustShelf(t, homeCloud+oldCloud), Tenants: map[string]Tenant{"old": {ID: "t-old", Identities: map[string]string{"chat": "agent-old"}}}}
	all := []Held{{"azure", "read"}, {"azure-old", "read"}, {"graph-old", "read"}}
	chat := &Template{Name: "chat", Identity: "agent-1", Systems: ReadOnly}
	got, off := p.Equipped(chat, all)
	if len(got.Tools) != 3 || len(off) != 0 || got.Tools[1].Tenant != "old" || got.Tools[1].Changes {
		t.Fatalf("held %+v, off %v", got.Tools, off)
	}
	if err := got.checkTools(); err != nil {
		t.Fatalf("two tenants on one cloud: %v", err)
	}
	other := &Template{Name: "builder", Identity: "agent-2"}
	if got, off := p.Equipped(other, all); len(got.Tools) != 1 || got.Tools[0].ID != "azure" || len(off) != 2 || !strings.Contains(off[0], "tenant old") {
		t.Fatalf("a template with no identity there held %+v, off %v", got.Tools, off)
	}
	if got, off := p.Equipped(chat, []Held{all[0], all[2]}); len(got.Tools) != 1 || len(off) != 1 {
		t.Fatalf("the other tenant's Graph stood on the home Resource Manager: %+v %v", got.Tools, off)
	}
}

// A tenant with a mistake in it stops Graft with what to write, and a tool
// in a tenant nobody named is set aside alone.
func TestATenantIsCheckedWhole(t *testing.T) {
	const base = "program: acme\nforge: { kind: github, owners: [acme] }\ncommitter: { email: bot@example.com }\n"
	for name, c := range map[string]struct{ yaml, why string }{
		"no id":         {"tenants: { old: { identities: { chat: a } } }", "id is the tenant's id"},
		"no identities": {"tenants: { old: { id: t } }", "identities names"},
		"one id twice":  {"tenants: { a: { id: t, identities: { chat: x } }, b: { id: t, identities: { chat: y } } }", "already"},
	} {
		if _, err := Parse([]byte(base + c.yaml)); err == nil || !strings.Contains(err.Error(), c.why) {
			t.Errorf("%s: %v", name, err)
		}
	}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "shelf"), 0o700); err != nil {
		t.Fatal(err)
	}
	one := strings.ReplaceAll(strings.TrimPrefix(homeCloud, "- "), "\n  ", "\n")
	for file, text := range map[string]string{"program.yaml": base + "shelf: shelf\n", "shelf/azure.yaml": one, "shelf/old.yaml": strings.Replace(one, "id: azure\n", "id: azure-old\ntenant: old\n", 1)} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p, err := Load(filepath.Join(dir, "program.yaml"), nil)
	if err != nil || len(p.Shelf) != 1 || len(p.ShelfAside) != 1 || !strings.Contains(p.ShelfAside[0].Why, "tenant old") {
		t.Fatalf("shelf %+v, aside %+v, %v", p.Shelf, p.ShelfAside, err)
	}
}
