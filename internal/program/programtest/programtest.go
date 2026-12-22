// Package programtest reads a shelf and a template written inline, for
// tests in other packages.
package programtest

import (
	"testing"

	"github.com/orchard-suite/graft/internal/program"
	"gopkg.in/yaml.v3"
)

// Shelf reads a shelf written as one YAML list of tools, each checked as
// a shelf tool file is.
func Shelf(t testing.TB, raw string) []program.ShelfTool {
	t.Helper()
	tools, err := ParseShelf(raw)
	if err != nil {
		t.Fatal(err)
	}
	return tools
}

// ParseShelf reads a shelf written as one YAML list of tools.
func ParseShelf(raw string) ([]program.ShelfTool, error) {
	var nodes []yaml.Node
	if err := yaml.Unmarshal([]byte(raw), &nodes); err != nil {
		return nil, err
	}
	var out []program.ShelfTool
	for _, n := range nodes {
		b, err := yaml.Marshal(&n)
		if err != nil {
			return nil, err
		}
		s, err := program.ParseShelfTool(b)
		if err != nil {
			return nil, err
		}
		out = append(out, *s)
	}
	return out, nil
}

// Template reads a template whose tools are on shelf, a YAML list.
func Template(t testing.TB, template, shelf string) *program.Template {
	t.Helper()
	tm, err := Parse(template, shelf)
	if err != nil {
		t.Fatal(err)
	}
	return tm
}

// Parse reads a template whose tools are on shelf, a YAML list.
func Parse(template, shelf string) (*program.Template, error) {
	tools, err := ParseShelf(shelf)
	if err != nil {
		return nil, err
	}
	return program.ParseTemplate([]byte(template), tools)
}
