package desk

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
)

// A person tool's product may be an MCP server, one Streamable HTTP
// endpoint. MCP 2026-07-28 wants a request's headers to say what its
// JSON-RPC body says, and a server refuses a call whose headers are
// missing or differ. The agent writes only the body; the gate derives the
// headers from it, so they always agree.

// mcpVersion is the MCP protocol version the gate speaks for a body that
// names none.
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

// mcpRequest answers the body to send and the MCP headers for it, when
// body is a JSON-RPC request; any other body comes back as it is, with no
// headers. A request that names no protocol version is given this one in
// params._meta, and the header says it too.
func mcpRequest(body []byte) ([]byte, http.Header) {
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
	var version string
	if raw, ok := meta[mcpVersionMeta]; ok {
		if json.Unmarshal(raw, &version) != nil || version == "" {
			return body, h
		}
		h.Set("MCP-Protocol-Version", version)
		return body, h
	}
	meta[mcpVersionMeta], _ = json.Marshal(mcpVersion)
	params["_meta"], _ = json.Marshal(meta)
	msg["params"], _ = json.Marshal(params)
	sent, err := json.Marshal(msg)
	if err != nil {
		return body, h
	}
	h.Set("MCP-Protocol-Version", mcpVersion)
	return sent, h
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
