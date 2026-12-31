package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
)

// The model's provider does things for whoever asks it: it calls servers,
// reads addresses, and opens files, all from outside the sandbox's fence.
// So the gate reads each ask, and passes one that only talks to the model
// and uses the tools it knows. What a new kind of ask reaches is decided
// here before it passes.

// modelBody is the most one ask may hold: more than the provider takes.
const modelBody = 48 << 20

// modelTools are the kinds of tool the gate passes: the agent's own, which
// run in its sandbox, and the provider's that reach no address the ask names.
var modelTools = []string{"custom", "web_search_", "bash_", "text_editor_", "computer_", "memory_", "tool_search_tool_", "code_execution_", "advisor_"}

// modelAsk reads an ask to the model, puts it back, and says why it does not
// pass, or "".
func modelAsk(r *http.Request) string {
	if e := r.Header.Get("Content-Encoding"); e != "" && !strings.EqualFold(e, "identity") {
		return "it is packed, and the gate reads it plain"
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, modelBody+1))
	if err != nil {
		return "it was not read whole"
	}
	if len(raw) > modelBody {
		return "it is too big"
	}
	r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(raw)), int64(len(raw))
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	v, err := oneMeaning(dec)
	if err == nil && dec.More() {
		err = errTwice
	}
	ask, ok := v.(map[string]any)
	if err != nil || !ok {
		return "it is not one JSON object that reads one way"
	}
	if _, ok := ask["mcp_servers"]; ok {
		return "it asks the provider to call a server"
	}
	tools, _ := ask["tools"].([]any)
	for _, t := range tools {
		tool, _ := t.(map[string]any)
		kind, _ := tool["type"].(string)
		if kind != "" && !slices.ContainsFunc(modelTools, func(k string) bool { return kind == k || strings.HasSuffix(k, "_") && strings.HasPrefix(kind, k) }) {
			return fmt.Sprintf("it holds a tool of a kind the gate does not know, %q", kind)
		}
	}
	if why := blocksReach(ask["system"]); why != "" {
		return why
	}
	messages, _ := ask["messages"].([]any)
	for _, m := range messages {
		message, _ := m.(map[string]any)
		if why := blocksReach(message["content"]); why != "" {
			return why
		}
	}
	return ""
}

// blocksReach says what a message's blocks ask the provider to fetch or
// open, or "". What an agent passes its own tools is theirs, and is not read.
func blocksReach(content any) string {
	blocks, _ := content.([]any)
	for _, b := range blocks {
		block, _ := b.(map[string]any)
		switch block["type"] {
		case "container_upload":
			return "it asks the provider to open a file it keeps"
		case "tool_result":
			if why := blocksReach(block["content"]); why != "" {
				return why
			}
		case "image", "document":
			source, _ := block["source"].(map[string]any)
			switch source["type"] {
			case "base64", "text":
			case "content":
				if why := blocksReach(source["content"]); why != "" {
					return why
				}
			default:
				return "a picture or a document must be sent in the ask itself, never by an address"
			}
		}
	}
	return ""
}

var errTwice = errors.New("the object says something twice")

// oneMeaning reads the next JSON value, and refuses an object that names a
// key twice: two readers may each take another of them.
func oneMeaning(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch tok {
	case json.Delim('{'):
		out := map[string]any{}
		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				return nil, err
			}
			name, _ := key.(string)
			if _, twice := out[name]; twice {
				return nil, errTwice
			}
			if out[name], err = oneMeaning(dec); err != nil {
				return nil, err
			}
		}
		_, err := dec.Token()
		return out, err
	case json.Delim('['):
		out := []any{}
		for dec.More() {
			v, err := oneMeaning(dec)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		_, err := dec.Token()
		return out, err
	}
	return tok, nil
}
