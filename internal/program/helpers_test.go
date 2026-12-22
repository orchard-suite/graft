package program

import (
	"testing"

	"gopkg.in/yaml.v3"
)

// shelfOf reads a shelf written as one YAML list of tools, each checked as
// a shelf tool file is.
func shelfOf(raw string) ([]ShelfTool, error) {
	var nodes []yaml.Node
	if err := yaml.Unmarshal([]byte(raw), &nodes); err != nil {
		return nil, err
	}
	var out []ShelfTool
	for _, n := range nodes {
		b, err := yaml.Marshal(&n)
		if err != nil {
			return nil, err
		}
		s, err := ParseShelfTool(b)
		if err != nil {
			return nil, err
		}
		out = append(out, *s)
	}
	return out, nil
}

func mustShelf(t testing.TB, raw string) []ShelfTool {
	t.Helper()
	s, err := shelfOf(raw)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// parseOn reads a template whose tools are on shelf, a YAML list.
func parseOn(template, shelf string) (*Template, error) {
	tools, err := shelfOf(shelf)
	if err != nil {
		return nil, err
	}
	return ParseTemplate([]byte(template), tools)
}
