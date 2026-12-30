package program

import (
	"fmt"
	"regexp"
	"slices"
)

// An MCP server takes every call on one path, so a path cannot tell a read
// from a send there. A tool whose product is one is held to the server's
// tools its level names, and a tool the server adds later is held by
// nobody until a level names it (ORC-1023 point 4).

// serverTool is the name of an MCP server's tool, as MCP spells one.
var serverTool = regexp.MustCompile(`^[A-Za-z0-9_./-]{1,128}$`)

// checkServer checks a tool whose product is an MCP server: it acts as the
// person at one path, and names the server's tools and no calls.
func (tool *TemplateTool) checkServer() error {
	if !tool.MCP {
		if len(tool.Tools) > 0 {
			return fmt.Errorf("tool %s: a level's tools are an MCP server's own, by name; say mcp: true where its product is one", tool.ID)
		}
		return nil
	}
	switch {
	case tool.Authority != AsPerson || len(tool.Paths) != 1:
		return fmt.Errorf("tool %s: mcp says its product is one MCP server that acts as the person, at its one path; name authority: person and that path alone in paths", tool.ID)
	case len(tool.Calls) > 0:
		return fmt.Errorf("tool %s: an MCP server takes every call as one POST, so calls holds it to nothing (ORC-1023 point 4); drop calls, and name the server's tools each level may call in its tools", tool.ID)
	case len(tool.Tools) == 0:
		return fmt.Errorf("tool %s: name the MCP server's tools each level may call in its tools, as tools: [search, get] (ORC-1023 point 4); the server's tools/list says what it offers", tool.ID)
	}
	for _, name := range tool.Tools {
		if !serverTool.MatchString(name) {
			return fmt.Errorf("tool %s: tools: %q: want one tool's whole name, as the server's tools/list gives it, and no pattern", tool.ID, name)
		}
	}
	return nil
}

// HoldsServerTool says the level names this tool of its MCP server.
func (tool *TemplateTool) HoldsServerTool(name string) bool {
	return slices.Contains(tool.Tools, name)
}
