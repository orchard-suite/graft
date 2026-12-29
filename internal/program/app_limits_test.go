package program

import (
	"slices"
	"testing"
)

// A limit an admin set must never leave a tool above it, from a template
// or a pack, and must never raise one.
func TestAnAppLimitOnlyEverNarrowsWhatATemplateAndAPackHold(t *testing.T) {
	p := &Program{Shelf: []ShelfTool{
		{ID: "notes", Levels: []Level{{Name: "read"}, {Name: "write", Changes: true}, {Name: "share", SendsOut: true}}},
		{ID: "post", Levels: []Level{{Name: "post", Changes: true, SendsOut: true}}},
	}}
	at := func(id, level string) TemplateTool { tool, _ := p.ShelfTool(id).At(level); return tool }
	tmpl := &Template{Name: "chat", WaitsFor: []string{"notes", "post"}, Tools: []TemplateTool{at("notes", "share"), at("post", "post")}}
	for _, c := range []struct {
		runs   string
		limits AppLimits
		notes  string
		post   bool
	}{
		{"", nil, "share", true},
		{"", AppLimits{"mail": "none"}, "share", true},
		{"", AppLimits{"notes": "change", "post": "change"}, "write", false},
		{"", AppLimits{"notes": "read"}, "read", true},
		{"", AppLimits{"notes": "none"}, "", true},
		{"", AppLimits{"notes": "a word from a newer hub"}, "", true},
		{"", AppLimits{"chat": "none"}, "share", true},
		{RunsLive, AppLimits{"chat": "read"}, "read", false},
		{RunsLive, AppLimits{"chat": "change", "notes": "read"}, "read", false},
	} {
		tmpl.Runs = c.runs
		got, off := p.HeldBack(tmpl, c.limits)
		level := ""
		if tool := got.Tool("notes"); tool != nil {
			level = tool.Level
		}
		if level != c.notes || (got.Tool("post") != nil) != c.post || len(got.Tools)+len(off) != 2 || len(got.WaitsFor) != len(got.Tools) || len(tmpl.Tools) != 2 {
			t.Errorf("%v on %q: notes at %q, tools %d, waits %v, off %v", c.limits, c.runs, level, len(got.Tools), got.WaitsFor, off)
		}
	}
	held, off := p.HoldBack([]Held{{"notes", "share"}, {"notes", "read"}, {"post", "post"}}, AppLimits{"notes": "change", "post": "read"})
	if !slices.Equal(held, []Held{{"notes", "write"}, {"notes", "read"}}) || len(off) != 1 {
		t.Fatalf("a pack's tools held back: %v, off %v", held, off)
	}
}
