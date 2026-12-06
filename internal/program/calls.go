package program

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
)

// A tool that acts as the person reaches its paths, and reads there. What
// it may do past a read is either anything under those paths, for a tool
// that says it changes something, or exactly the calls it names. Naming
// them is how one tool writes a draft and cannot send it, where the
// product puts both under one path.

// callMethods are the methods a named call may use.
var callMethods = []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}

// checkCalls checks each call a tool names: a method that is not a read,
// and a path under one of the tool's paths.
func (tool *TemplateTool) checkCalls() error {
	for _, c := range tool.Calls {
		method, at, ok := strings.Cut(c, " ")
		under := false
		for _, p := range tool.Paths {
			under = under || strings.HasPrefix(at, p)
		}
		switch {
		case !ok || !slices.Contains(callMethods, method):
			return fmt.Errorf("tool %s: call %q: want a method and a path, as POST /v1.0/me/messages; a read needs no call", tool.ID, c)
		case !strings.HasPrefix(at, "/") || strings.Contains(at, "..") || strings.ContainsAny(at, "?# ") || strings.HasSuffix(at, "/"):
			return fmt.Errorf("tool %s: call %q: a path under the product, starting with / and ending in a name", tool.ID, c)
		case !under:
			return fmt.Errorf("tool %s: call %q is under none of its paths", tool.ID, c)
		}
		for _, part := range strings.Split(at, "/") {
			if strings.Contains(part, "*") && part != "*" {
				return fmt.Errorf("tool %s: call %q: * stands for one whole part of the path", tool.ID, c)
			}
		}
	}
	return nil
}

// NamesCall says a tool names this call: its method, at this path. A `*`
// in a named path takes one part of the path, and never one that hides a
// second part in it.
func (tool *TemplateTool) NamesCall(method, at string) bool {
	parts := strings.Split(strings.TrimSuffix(at, "/"), "/")
	for _, c := range tool.Calls {
		m, pattern, _ := strings.Cut(c, " ")
		want := strings.Split(pattern, "/")
		if m != method || len(want) != len(parts) {
			continue
		}
		match := true
		for i, w := range want {
			match = match && (w == parts[i] || (w == "*" && onePart(parts[i])))
		}
		if match {
			return true
		}
	}
	return false
}

// onePart says a part of a path is one part to the product too: not
// empty, and with no separator written another way.
func onePart(part string) bool {
	lower := strings.ToLower(part)
	return part != "" && !strings.Contains(lower, "%2f") && !strings.Contains(lower, "%5c") && !strings.Contains(part, "\\")
}
