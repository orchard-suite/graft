package desk

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"runtime/debug"
	"strings"
)

// A person tool's product may be an MCP server, one Streamable HTTP
// endpoint. MCP wants a request's headers to say what its JSON-RPC body
// says, and a server refuses a call whose headers are missing or differ,
// or that names a protocol version it does not speak. The agent writes
// only the body; the gate derives the headers from it, so they always
// agree, and names the version the server said it speaks.

// mcpVersion is the newest MCP protocol version the gate speaks: what it
// offers a server, and what it sends one that never says its own.
const mcpVersion = "2026-07-28"

// mcpVersionMeta is where in a request's params._meta its protocol
// version is.
const mcpVersionMeta = "io.modelcontextprotocol/protocolVersion"

// mcpNamed is, for each method that names its target, the param that
// names it.
var mcpNamed = map[string]string{
	"tools/call":     "name",
	"resources/read": "uri",
	"prompts/get":    "name",
}

// mcpMethod is the method of a JSON-RPC request, or empty for any other
// body.
func mcpMethod(body []byte) string {
	var msg struct {
		JSONRPC string `json:"jsonrpc"`
		Method  string `json:"method"`
	}
	if json.Unmarshal(body, &msg) != nil || msg.JSONRPC == "" {
		return ""
	}
	return msg.Method
}

// mcpRequest answers the body to send and the MCP headers for it, when
// body is a JSON-RPC request; any other body comes back as it is, with no
// headers. A request that names no protocol version is given version's in
// params._meta, and the header says it too; version is asked only then.
func mcpRequest(body []byte, version func() string) ([]byte, http.Header) {
	var msg map[string]json.RawMessage
	if json.Unmarshal(body, &msg) != nil || msg["jsonrpc"] == nil {
		return body, nil
	}
	var method string
	if json.Unmarshal(msg["method"], &method) != nil || method == "" {
		return body, nil
	}
	h := http.Header{}
	h.Set("Mcp-Method", mcpHeaderValue(method))
	params := map[string]json.RawMessage{}
	if raw, ok := msg["params"]; ok && string(raw) != "null" {
		if json.Unmarshal(raw, &params) != nil {
			// Params that are not an object cannot carry a version.
			return body, h
		}
	}
	if param, ok := mcpNamed[method]; ok {
		var name string
		if json.Unmarshal(params[param], &name) == nil && name != "" {
			h.Set("Mcp-Name", mcpHeaderValue(name))
		}
	}
	meta := map[string]json.RawMessage{}
	if raw, ok := params["_meta"]; ok && string(raw) != "null" {
		if json.Unmarshal(raw, &meta) != nil {
			return body, h
		}
	}
	if raw, ok := meta[mcpVersionMeta]; ok {
		var own string
		if json.Unmarshal(raw, &own) != nil || own == "" {
			return body, h
		}
		h.Set("MCP-Protocol-Version", own)
		return body, h
	}
	v := version()
	meta[mcpVersionMeta], _ = json.Marshal(v)
	params["_meta"], _ = json.Marshal(meta)
	msg["params"], _ = json.Marshal(params)
	sent, err := json.Marshal(msg)
	if err != nil {
		return body, h
	}
	h.Set("MCP-Protocol-Version", v)
	return sent, h
}

// mcpShaped is a JSON-RPC body to the MCP server at target, with the MCP
// headers that say what it says and the version the server speaks in its
// params when it names none; any other body comes back as it is, with no
// headers. send makes one request to the server as the call's authority.
func (d *Desk) mcpShaped(ctx context.Context, target string, body []byte, send func(*http.Request) (*http.Response, error)) ([]byte, http.Header) {
	return mcpRequest(body, func() string {
		if mcpMethod(body) == "initialize" {
			return mcpVersion
		}
		// Each server is asked once which version it speaks.
		return d.mcpVersionOf(ctx, target, send)
	})
}

// withMCP puts a shaped call's MCP headers on req, over whatever the agent
// sent: an MCP server answers in JSON or as an event stream.
func withMCP(req *http.Request, mcp http.Header) {
	if mcp == nil {
		return
	}
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range mcp {
		req.Header[k] = v
	}
}

// mcpAnswered forgets the version kept for a server that refused a shaped
// call: it may no longer speak it, so the next call asks it again.
func (d *Desk) mcpAnswered(target string, mcp http.Header, status int) {
	if mcp != nil && status == http.StatusBadRequest {
		d.forgetMCPVersion(target)
	}
}

// mcpVersionOf is the protocol version the MCP server at target speaks:
// what it answered the gate's initialize, or mcpVersion when it answers
// none, kept for the server until it refuses a call. call sends one request to the server
// with the person's pass and the run's headers.
func (d *Desk) mcpVersionOf(ctx context.Context, target string, call func(*http.Request) (*http.Response, error)) string {
	d.mu.Lock()
	v, ok := d.mcpVersions[target]
	d.mu.Unlock()
	if ok {
		return v
	}
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 0, "method": "initialize", "params": map[string]any{
		"protocolVersion": mcpVersion, "capabilities": map[string]any{}, "clientInfo": map[string]string{"name": "graft", "version": buildVersion()},
	}})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return mcpVersion
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Method", "initialize")
	resp, err := call(req)
	if err != nil {
		d.log.Warn("mcp version not asked: the server did not answer", "server", target, "error", err)
		return mcpVersion
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	v = mcpAnswerVersion(raw, resp.Header.Get("Content-Type"))
	if resp.StatusCode >= 300 || v == "" {
		// A stateless server has no initialize: it takes mcpVersion, and
		// a refusal of a call asks it again.
		v = mcpVersion
		d.log.Info("mcp version asked: the server named none, so it gets the newest", "server", target, "status", resp.StatusCode, "version", v)
	} else {
		d.log.Info("mcp version asked", "server", target, "version", v)
	}
	d.mu.Lock()
	d.mcpVersions[target] = v
	d.mu.Unlock()
	return v
}

// forgetMCPVersion drops the version kept for a server that refused a
// call, so the next call asks it again.
func (d *Desk) forgetMCPVersion(target string) {
	d.mu.Lock()
	delete(d.mcpVersions, target)
	d.mu.Unlock()
}

// mcpAnswerVersion is the protocol version an initialize answer names,
// in JSON or as the data of an event stream, or empty.
func mcpAnswerVersion(raw []byte, contentType string) string {
	if strings.HasPrefix(contentType, "text/event-stream") {
		sc := bufio.NewScanner(bytes.NewReader(raw))
		sc.Buffer(make([]byte, 0, 64<<10), maxAnswer)
		for sc.Scan() {
			if data, ok := strings.CutPrefix(sc.Text(), "data:"); ok {
				if v := mcpAnswerVersion([]byte(strings.TrimSpace(data)), "application/json"); v != "" {
					return v
				}
			}
		}
		return ""
	}
	var msg struct {
		Result struct {
			ProtocolVersion string `json:"protocolVersion"`
		} `json:"result"`
	}
	if json.Unmarshal(raw, &msg) != nil {
		return ""
	}
	return msg.Result.ProtocolVersion
}

// mcpHeaderValue is a value as an MCP header carries it: plain ASCII as it
// is, anything else as the base64 of its UTF-8 in `=?base64?...?=`.
func mcpHeaderValue(v string) string {
	plain := v != "" && v[0] != ' ' && v[len(v)-1] != ' '
	for i := 0; plain && i < len(v); i++ {
		plain = v[i] >= 0x20 && v[i] < 0x7f
	}
	if plain {
		return v
	}
	return "=?base64?" + base64.StdEncoding.EncodeToString([]byte(v)) + "?="
}

// buildVersion is the module version Graft was built at, for the client
// it names to an MCP server.
func buildVersion() string {
	if b, ok := debug.ReadBuildInfo(); ok && b.Main.Version != "" {
		return b.Main.Version
	}
	return "dev"
}
