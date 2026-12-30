package desk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
)

// An MCP client opens a server in one of two ways. The older one sends
// initialize and then speaks the version the two agreed on. The newer one
// (mcpVersion) has no handshake: every request says its version, and
// server/discover says what the server is. A server may take the newer way
// alone, and refuse an initialize. The sandbox's client opens every server
// the older way, so the gate stands between: it answers the handshake from
// what the server says of itself, and gives each later request the version
// and headers the server wants.

// The parts of a request's params._meta that name its client, which the
// newer way sends with each request in place of the handshake.
const (
	mcpClientMeta       = "io.modelcontextprotocol/clientInfo"
	mcpCapabilitiesMeta = "io.modelcontextprotocol/clientCapabilities"
	mcpServerMeta       = "io.modelcontextprotocol/serverInfo"
)

// mcpHandshakeVersion is the newest version that has the handshake, for a
// client whose initialize names none.
const mcpHandshakeVersion = "2025-11-25"

// discovered is what a server says of itself to server/discover.
type discovered struct {
	SupportedVersions []string                   `json:"supportedVersions"`
	Capabilities      json.RawMessage            `json:"capabilities"`
	Instructions      string                     `json:"instructions"`
	Meta              map[string]json.RawMessage `json:"_meta"`
}

// Bridged is what the gate does with a client's message to an MCP server.
type Bridged struct {
	// Body is the message to send on, when the gate wrote it again.
	Body []byte
	// Status is set when the gate answers the message itself, with Answer
	// as its JSON when it has one.
	Status int
	Answer map[string]any
}

// Bridge stands between a client that opened an MCP server the older way
// and a server that takes only the newer. It leaves alone a message that
// names its own version, and any to a server with a handshake. An error is
// a server that did not answer.
func (d *Desk) Bridge(ctx context.Context, lent *Lent, method string, rpc RPC, body []byte) (Bridged, error) {
	if method == http.MethodPost && (rpc.Method == "" || namesVersion(body)) {
		return Bridged{}, nil
	}
	target := lent.Target.String()
	d.mu.Lock()
	newer, known := d.mcpNewer[target]
	d.mu.Unlock()
	var said *discovered
	if !known || (newer && rpc.Method == "initialize") {
		var err error
		if said, err = d.discover(ctx, lent); err != nil {
			return Bridged{}, err
		}
		if known && said == nil {
			return Bridged{}, errors.New("the MCP server did not say what it is")
		}
		newer = said != nil
	}
	answer := lent.Answer
	lent.Answer = func(resp *http.Response) error {
		if resp.StatusCode == http.StatusBadRequest {
			// The server may have changed which way it takes.
			d.mu.Lock()
			delete(d.mcpNewer, target)
			d.mu.Unlock()
		}
		if answer == nil {
			return nil
		}
		return answer(resp)
	}
	if !newer {
		return Bridged{}, nil
	}
	reply := func(result any) Bridged {
		return Bridged{Status: http.StatusOK, Answer: map[string]any{"jsonrpc": "2.0", "id": rpc.ID, "result": result}}
	}
	switch {
	case method != http.MethodPost:
		// The newer way has no stream to open and no session to end.
		return Bridged{Status: http.StatusMethodNotAllowed}, nil
	case rpc.Method == "initialize":
		return reply(said.handshake(lent.Tool, body)), nil
	case rpc.Method == "ping" || rpc.Method == "logging/setLevel":
		return reply(map[string]any{}), nil
	case strings.HasPrefix(rpc.Method, "notifications/"):
		return Bridged{Status: http.StatusAccepted}, nil
	}
	sent, headers := mcpNewerRequest(body)
	for k, v := range headers {
		lent.Header[k] = v
	}
	return Bridged{Body: sent}, nil
}

// discover asks an MCP server what it is the newer way, and keeps whether
// it takes it. It answers nil for a server that does not.
func (d *Desk) discover(ctx context.Context, lent *Lent) (*discovered, error) {
	target := lent.Target.String()
	body, headers := mcpNewerRequest([]byte(`{"jsonrpc":"2.0","id":0,"method":"server/discover"}`))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	withMCP(req, headers)
	for k, v := range lent.Header {
		req.Header[k] = v
	}
	start := time.Now()
	resp, err := d.clientFor(lent.Transport).Do(req)
	if err != nil {
		LogCall(ctx, d.log, lent.Tool, http.MethodPost, 0, time.Since(start), err)
		return nil, fmt.Errorf("the MCP server did not answer: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	LogCall(ctx, d.log, lent.Tool, http.MethodPost, resp.StatusCode, time.Since(start), err)
	if err != nil {
		return nil, fmt.Errorf("the MCP server's answer was not read: %w", err)
	}
	var said *discovered
	for _, msg := range mcpMessages(raw, resp.Header.Get("Content-Type")) {
		var one struct {
			Result *discovered `json:"result"`
		}
		if json.Unmarshal(msg, &one) == nil && one.Result != nil && slices.Contains(one.Result.SupportedVersions, mcpVersion) {
			said = one.Result
		}
	}
	switch code := resp.StatusCode; {
	case said == nil && (code == http.StatusUnauthorized || code == http.StatusForbidden || code == http.StatusTooManyRequests || code >= 500):
		// It said nothing of which way it takes, so the next message asks.
		return nil, nil
	default:
		d.mu.Lock()
		d.mcpNewer[target] = said != nil
		d.mu.Unlock()
		d.log.InfoContext(ctx, "mcp server asked which way it opens", "server", target, "status", code, "handshake", said == nil)
	}
	return said, nil
}

// handshake is the answer to a client's initialize, in the version the
// client asked for.
func (s *discovered) handshake(tool string, body []byte) map[string]any {
	var msg struct {
		Params struct {
			ProtocolVersion string `json:"protocolVersion"`
		} `json:"params"`
	}
	_ = json.Unmarshal(body, &msg)
	out := map[string]any{
		"protocolVersion": msg.Params.ProtocolVersion,
		"capabilities":    map[string]any{"tools": map[string]any{}},
		"serverInfo":      map[string]string{"name": tool, "version": "unknown"},
	}
	if msg.Params.ProtocolVersion == "" {
		out["protocolVersion"] = mcpHandshakeVersion
	}
	if len(s.Capabilities) > 0 && string(s.Capabilities) != "null" {
		out["capabilities"] = s.Capabilities
	}
	if info := s.Meta[mcpServerMeta]; len(info) > 0 && string(info) != "null" {
		out["serverInfo"] = info
	}
	if s.Instructions != "" {
		out["instructions"] = s.Instructions
	}
	return out
}

// mcpNewerRequest is a request as the newer way sends it: its version and
// its client in params._meta, and the headers that say the same.
func mcpNewerRequest(body []byte) ([]byte, http.Header) {
	sent, headers := mcpRequest(body, func() string { return mcpVersion })
	var msg, params, meta map[string]json.RawMessage
	if json.Unmarshal(sent, &msg) != nil || json.Unmarshal(msg["params"], &params) != nil || json.Unmarshal(params["_meta"], &meta) != nil || meta == nil {
		return sent, headers
	}
	if meta[mcpClientMeta] == nil {
		meta[mcpClientMeta], _ = json.Marshal(map[string]string{"name": "graft", "version": buildVersion()})
	}
	if meta[mcpCapabilitiesMeta] == nil {
		meta[mcpCapabilitiesMeta] = json.RawMessage("{}")
	}
	params["_meta"], _ = json.Marshal(meta)
	msg["params"], _ = json.Marshal(params)
	if whole, err := json.Marshal(msg); err == nil {
		return whole, headers
	}
	return sent, headers
}

// namesVersion says a request names its protocol version itself, as a
// client that speaks the newer way does.
func namesVersion(body []byte) bool {
	var msg struct {
		Params struct {
			Meta map[string]json.RawMessage `json:"_meta"`
		} `json:"params"`
	}
	return json.Unmarshal(body, &msg) == nil && msg.Params.Meta[mcpVersionMeta] != nil
}

// mcpMessages are the JSON-RPC messages of an MCP server's answer, in JSON
// or as the data of an event stream.
func mcpMessages(raw []byte, contentType string) [][]byte {
	if !strings.HasPrefix(contentType, "text/event-stream") {
		return [][]byte{raw}
	}
	var out [][]byte
	for line := range bytes.Lines(raw) {
		if data, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			out = append(out, bytes.TrimSpace(data))
		}
	}
	return out
}
