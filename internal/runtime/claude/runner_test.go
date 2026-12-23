package claude

import (
	"encoding/json"
	"testing"
)

// Every served tool Claude Code reaches as an MCP server waits five
// minutes for a call's answer, not Claude Code's one minute.
func TestEachMCPServerWaitsFiveMinutesForAToolsAnswer(t *testing.T) {
	got := mcpConfig(map[string]MCPServer{
		"files": {URL: "http://gate.example.com/mcp/files", Headers: map[string]string{"Authorization": "Bearer s3cret"}},
		"mail":  {URL: "http://gate.example.com/serve/mail/mcp", Headers: map[string]string{"Authorization": "Bearer s3cret"}},
	})
	var config struct {
		MCPServers map[string]struct {
			Type    string            `json:"type"`
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
			Timeout int64             `json:"timeout"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(got), &config); err != nil {
		t.Fatalf("the config %s does not parse: %v", got, err)
	}
	if len(config.MCPServers) != 2 {
		t.Fatalf("the config names %d servers: %s", len(config.MCPServers), got)
	}
	for name, s := range config.MCPServers {
		if s.Type != "http" || s.URL == "" || s.Headers["Authorization"] != "Bearer s3cret" || s.Timeout != 300000 {
			t.Fatalf("server %s is %+v", name, s)
		}
	}
}

// A template that serves no tool adds no MCP server.
func TestNoServedToolAddsNoMCPConfig(t *testing.T) {
	if got := mcpConfig(nil); got != "" {
		t.Fatalf("no servers wrote %s", got)
	}
}
