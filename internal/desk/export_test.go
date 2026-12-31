package desk

import (
	"testing"

	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/runtime/claude"
	"github.com/orchard-suite/graft/internal/vantage"
)

// ServerGate is a desk whose conversation c1, under the secret
// secret-of-c1, holds the MCP server at product as its tool catalog, with
// the server's tools named, for the handle port's own tests. Where waits
// is set, each of its acts waits for the person's Send.
func ServerGate(t *testing.T, product string, waits bool, tools ...string) (*Desk, *vantage.Fake) {
	t.Helper()
	fx, _ := servedFixture(t)
	tmpl := fx.d.prog.Agents[0]
	tool := tmpl.Tool("files")
	tool.ID, tool.Level, tool.Product, tool.Paths, tool.MCP, tool.Tools = "catalog", "read", product, []string{"/mcp"}, true, tools
	if waits {
		tmpl.WaitsFor = []string{"catalog"}
	}
	hostOn(fx, "c1", nil)
	return fx.d, fx.vantage
}

// ToolsGate is a desk whose conversation c1, under the secret
// secret-of-c1, holds tools in place of its template's own, and the MCP
// servers a runner behind the gate at handle is started with.
func ToolsGate(t *testing.T, handle string, tools ...program.TemplateTool) (*Desk, map[string]claude.MCPServer) {
	t.Helper()
	fx, _ := servedFixture(t)
	fx.d.cfg.HandleURL = handle
	fx.d.prog.Agents[0].Tools = tools
	hostOn(fx, "c1", nil)
	return fx.d, fx.d.servedOn(fx.d.prog.Agents[0], "secret-of-c1").MCP
}
