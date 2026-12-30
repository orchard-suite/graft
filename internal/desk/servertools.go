package desk

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/orchard-suite/graft/internal/program"
)

// A tool whose product is an MCP server is held to the server's tools its
// level names (ORC-1023 point 4). The gate reads the tool each tools/call
// names and refuses one the level does not list, and takes every other
// tool out of the server's list on its way to the agent, so a tool the
// server adds later is neither seen nor called until a level names it.

// serverTalk are the methods of a client's own talk with an MCP server.
// They reach nothing of the product's. A server's resources and prompts
// reach what no level names, so the gate takes no method for them.
var serverTalk = map[string]bool{"initialize": true, "server/discover": true, "ping": true, "logging/setLevel": true, "tools/list": true}

// serverRefusal is why the gate refuses a call to a tool's MCP server, or
// nothing. rpc is the message a POST carries, as ReadRPC read it.
func serverRefusal(tool *program.TemplateTool, method string, rpc RPC) string {
	switch {
	case method == http.MethodGet || method == http.MethodHead || method == http.MethodDelete:
		// The client opens the server's stream, or ends its session.
		return ""
	case !rpc.Whole:
		return fmt.Sprintf("%s is an MCP server: %s", tool.ID, ErrNotRPC)
	case rpc.Method == "tools/call":
		if tool.HoldsServerTool(rpc.Name) {
			return ""
		}
		if len(tool.Tools) == 0 {
			return fmt.Sprintf("%s names none of its server's tools in what this session holds, so it may call none; a new conversation takes the shelf as it is now", tool.ID)
		}
		// The name is the agent's own word, so the reason leaves it out.
		return fmt.Sprintf("%s at %s may call only these of its server's tools: %s", tool.ID, tool.Level, strings.Join(tool.Tools, ", "))
	case rpc.Method == "" || serverTalk[rpc.Method] || strings.HasPrefix(rpc.Method, "notifications/"):
		return ""
	}
	return fmt.Sprintf("%s holds its server's tools alone: the gate takes tools/list and tools/call, and none of its resources or prompts", tool.ID)
}

// serverInputs is the message a live session's call hands a tool's MCP
// server, and the body to send, or why the gate refuses it.
func serverInputs(tool *program.TemplateTool, inputs map[string]any) (RPC, []byte, string) {
	method, _, _, body, why := toolCall(tool, inputs)
	if why != "" {
		return RPC{}, nil, why
	}
	for _, key := range []string{"file", "save"} {
		if v := inputs[key]; v != nil && v != "" && v != false {
			return RPC{}, nil, fmt.Sprintf("%s is an MCP server: its calls carry no file", tool.ID)
		}
	}
	rpc, sent, err := ReadRPC(body)
	if body != nil && err != nil {
		return RPC{}, nil, fmt.Sprintf("%s is an MCP server: %s", tool.ID, err)
	}
	return rpc, sent, serverRefusal(tool, method, rpc)
}

// onlyHeld takes out of an MCP server's answer each tool the level does
// not name. A list comes as the JSON answer to a tools/list, or on any of
// the server's streams, which may tell a client again what it missed. An
// answer the gate cannot read is not passed on.
func onlyHeld(tool *program.TemplateTool, rpc RPC) func(*http.Response) error {
	return func(resp *http.Response) error {
		stream := strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream")
		if !stream && (rpc.Method != "tools/list" || resp.StatusCode >= 300) {
			return nil
		}
		if e := resp.Header.Get("Content-Encoding"); e != "" && e != "identity" {
			return fmt.Errorf("the MCP server answered in %s, which the gate does not read", e)
		}
		if stream {
			resp.Body = &heldStream{tool: tool, from: bufio.NewReader(resp.Body), body: resp.Body}
			resp.ContentLength = -1
			resp.Header.Del("Content-Length")
			return nil
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, streamMost+1))
		resp.Body.Close()
		switch {
		case err != nil:
			return err
		case len(raw) > streamMost || !json.Valid(raw):
			return errors.New("the MCP server's list of tools was not read")
		}
		raw = heldList(tool, raw)
		resp.Body = io.NopCloser(bytes.NewReader(raw))
		resp.ContentLength = int64(len(raw))
		resp.Header.Set("Content-Length", fmt.Sprint(len(raw)))
		return nil
	}
}

// heldList is one JSON-RPC message with only the tools the level names in
// the list it answers; a message that answers no list comes back as it is.
func heldList(tool *program.TemplateTool, raw []byte) []byte {
	var msg, result map[string]json.RawMessage
	if json.Unmarshal(raw, &msg) != nil || json.Unmarshal(msg["result"], &result) != nil || result["tools"] == nil {
		return raw
	}
	var all []json.RawMessage
	_ = json.Unmarshal(result["tools"], &all)
	held := []json.RawMessage{}
	for _, one := range all {
		var fields map[string]json.RawMessage
		var name string
		if json.Unmarshal(one, &fields) == nil && json.Unmarshal(fields["name"], &name) == nil && tool.HoldsServerTool(name) {
			held = append(held, one)
		}
	}
	result["tools"], _ = json.Marshal(held)
	msg["result"], _ = json.Marshal(result)
	out, _ := json.Marshal(msg)
	return out
}

// heldStream is an MCP server's event stream, passed on an event at a
// time, each list of tools in it cut to the ones the level names.
type heldStream struct {
	tool *program.TemplateTool
	from *bufio.Reader
	body io.Closer
	// out is what is read and not yet passed on, and err how the stream
	// ended.
	out []byte
	err error
}

func (s *heldStream) Close() error { return s.body.Close() }

func (s *heldStream) Read(p []byte) (int, error) {
	for len(s.out) == 0 {
		if s.err != nil {
			return 0, s.err
		}
		s.out, s.err = s.next()
	}
	n := copy(p, s.out)
	s.out = s.out[n:]
	return n, nil
}

// next is the stream's next event, or a comment outside one, which keeps
// a quiet stream open and so passes on at once.
func (s *heldStream) next() ([]byte, error) {
	var event, rest []byte
	var data [][]byte
	for {
		line, err := s.line(streamMost - len(event))
		event = append(event, line...)
		text := bytes.TrimRight(line, "\r\n")
		if errors.Is(err, errLongEvent) {
			return nil, err
		}
		if value, ok := bytes.CutPrefix(text, []byte("data:")); ok {
			data = append(data, bytes.TrimPrefix(value, []byte(" ")))
		} else if len(text) > 0 {
			rest = append(append(rest, text...), '\n')
		}
		if err == nil && len(text) > 0 && (len(event) > len(line) || text[0] != ':') {
			continue
		}
		whole := bytes.Join(data, []byte("\n"))
		if held := heldList(s.tool, whole); !bytes.Equal(held, whole) {
			event = append(append(append(rest, "data: "...), held...), "\n\n"...)
		}
		return event, err
	}
}

var errLongEvent = errors.New("the MCP server sent an event longer than the gate reads")

// line reads one line of at most most bytes, its end included.
func (s *heldStream) line(most int) ([]byte, error) {
	var out []byte
	for {
		part, err := s.from.ReadSlice('\n')
		if len(out)+len(part) > most {
			return nil, errLongEvent
		}
		out = append(out, part...)
		if !errors.Is(err, bufio.ErrBufferFull) {
			return out, err
		}
	}
}
