package program

import (
	"strings"
	"testing"
)

const sample = `
program: acme
trusted: false
forge:
  kind: gitlab
  url: https://gitlab.example.com/
committer:
  email: graft@example.com
admins:
- { path: teams, values: [platform] }
repositories:
- path: acme/api
- path: acme/web
`

func parse(t *testing.T, doc string) *Program {
	t.Helper()
	p, err := Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestParseFillsDefaults(t *testing.T) {
	p := parse(t, sample)
	if p.Forge.URL != "https://gitlab.example.com" {
		t.Errorf("forge url = %q", p.Forge.URL)
	}
	if p.Committer.Name != "Graft" {
		t.Errorf("committer name = %q", p.Committer.Name)
	}
	if p.Limits.Tokens != 10_000_000 {
		t.Errorf("limits = %+v", p.Limits)
	}
	if api := p.Repository("ACME/api"); api == nil || api.Path != "acme/api" {
		t.Fatalf("api = %+v", api)
	}
}

func TestParseRefuses(t *testing.T) {
	cases := map[string][2]string{
		"an unknown key":               {"trusted: false", "trusted: false\nplan_approval: false"},
		"a trusted program, retired":   {"trusted: false", "trusted: true"},
		"an admin with no values":      {"{ path: teams, values: [platform] }", "{ path: teams }"},
		"a forge it does not speak":    {"kind: gitlab", "kind: bitbucket"},
		"no committer address":         {"  email: graft@example.com", "  name: Graft"},
		"a program no action fits":     {"program: acme", "program: 9lives"},
		"a repository twice":           {"path: acme/web", "path: acme/api"},
		"negative tokens":              {"trusted: false", "trusted: false\nlimits: { tokens: -1 }"},
		"a listed repository withheld": {"  url: https://gitlab.example.com/", "  url: https://gitlab.example.com/\n  withheld: [acme]"},
		"an owner as a pattern":        {"  url: https://gitlab.example.com/", "  url: https://gitlab.example.com/\n  owners: [\"acme/*\"]"},
		"a withheld star with no name": {"  url: https://gitlab.example.com/", "  url: https://gitlab.example.com/\n  withheld: [\"acme/*\"]"},
		"a withheld star mid-path":     {"  url: https://gitlab.example.com/", "  url: https://gitlab.example.com/\n  withheld: [\"acme/lz-*/state\"]"},
		"a withheld star on an owner":  {"  url: https://gitlab.example.com/", "  url: https://gitlab.example.com/\n  withheld: [\"ac*\"]"},
	}
	for name, c := range cases {
		doc := strings.Replace(sample, c[0], c[1], 1)
		if doc == sample {
			t.Fatalf("%s: the sample has no %q", name, c[0])
		}
		if _, err := Parse([]byte(doc)); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
}

func TestAKeyOfTheRequestDeskIsRefusedWithWhatTookItsPlace(t *testing.T) {
	for name, c := range map[string]struct{ from, to, says string }{
		"approvers":            {"admins:", "approvers:", "approvers is gone"},
		"lanes":                {"trusted: false", "trusted: false\nlanes: [{ id: user, fallback: true }]", "lanes is gone"},
		"intake":               {"trusted: false", "trusted: false\nintake: [{ app: acme-web, repository: acme/web }]", "intake is gone"},
		"items":                {"trusted: false", "trusted: false\nitems: [{ kind: CR }]", "items is gone"},
		"a protected path":     {"- path: acme/api", "- path: acme/api\n  protected: [deploy/]", "repositories 1: protected is gone"},
		"a repository's entry": {"- path: acme/api", "- path: acme/api\n  entity: repository:acme-api", "repositories 1: entity is gone"},
		"a stage's spend":      {"trusted: false", "trusted: false\nlimits: { spend_usd: 8 }", "limits.spend_usd is gone"},
		"the captured context": {"trusted: false", "trusted: false\nlimits: { context_days: 30 }", "limits.context_days is gone"},
	} {
		doc := strings.Replace(sample, c.from, c.to, 1)
		if doc == sample {
			t.Fatalf("%s: the sample has no %q", name, c.from)
		}
		_, err := Parse([]byte(doc))
		if err == nil || !strings.Contains(err.Error(), c.says) || !strings.Contains(err.Error(), "ORC-0077") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
