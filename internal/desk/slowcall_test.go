package desk_test

import (
	"bufio"
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/orchard-suite/graft/internal/desk"
	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/runtime/claude"
	"github.com/orchard-suite/graft/internal/web"
)

// slowAnswer is how long the slow product takes: past the five minutes an
// agent waits for a tool that names no timeout.
const slowAnswer = 6*time.Minute + 30*time.Second

// The slow call runs the image's own Claude Code on the image's own
// runner, against the gate, for as long as the call takes, so it runs only
// where GRAFT_SLOW_CALL_IMAGE names an image to run it in. The model alone
// is a stand-in: it calls the one tool it is offered and reads the answer.
// GRAFT_SLOW_CALL_BINARY puts a graft built for the image over its own.
func TestASlowProductsAnswerReachesTheAgentWithinItsToolsTimeout(t *testing.T) {
	image := os.Getenv("GRAFT_SLOW_CALL_IMAGE")
	if image == "" {
		t.Skip("GRAFT_SLOW_CALL_IMAGE names no image to run Claude Code in")
	}
	product := httptest.NewTLSServer(http.HandlerFunc(slowProduct))
	t.Cleanup(product.Close)
	ca := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: product.Certificate().Raw}))
	tool := func(id string, timeout time.Duration, change func(*program.TemplateTool)) program.TemplateTool {
		out := program.TemplateTool{ID: id, Level: "read", Description: "Asks the slow product.", Authority: program.AsPerson, Product: product.URL, CA: ca,
			Scopes: []string{"Ask.Read"}, Paths: []string{"/ask"}, Serve: &program.Serve{URL: strings.ToUpper(id) + "_URL"}, Timeout: timeout}
		if change != nil {
			change(&out)
		}
		return out
	}
	gate, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	handle := fmt.Sprintf("http://host.docker.internal:%d", gate.Addr().(*net.TCPAddr).Port)
	d, servers := desk.ToolsGate(t, handle,
		tool("quiet", 10*time.Minute, nil),
		tool("carded", 10*time.Minute, func(x *program.TemplateTool) { x.Card = &program.Card{Label: "Ask", Limit: "7m"} }),
		tool("server", 10*time.Minute, func(x *program.TemplateTool) { x.MCP, x.Paths, x.Tools = true, []string{"/mcp"}, []string{"ask"} }),
		tool("unset", 0, nil),
	)
	// The handle port as `graft` serves it.
	port := &http.Server{Handler: web.New(nil, d, nil, slog.New(slog.DiscardHandler), "test", "https://graft.example.com").Handle(), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = port.Serve(gate) }()
	t.Cleanup(func() { _ = port.Close() })

	// The group ends before the ports close, which its parallel parts need.
	t.Run("calls", func(t *testing.T) {
		for name, server := range servers {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				read, took := askThrough(t, image, name, server)
				t.Logf("after %s the agent read: %s", took.Round(time.Second), read)
				if name == "unset" {
					if !strings.Contains(read, "timed out") || took < program.CallTimeout-5*time.Second || took > program.CallTimeout+30*time.Second {
						t.Fatalf("a tool that names no timeout ended after %s: %s", took, read)
					}
					return
				}
				if !strings.Contains(read, "the slow answer") || took < slowAnswer {
					t.Fatalf("the slow product's answer was lost after %s: %s", took, read)
				}
			})
		}
	})
}

// slowProduct answers a question after slowAnswer, one of three ways: as
// JSON with nothing before it, as an event stream with a comment each 15
// seconds where the caller takes one, or as an MCP server's tool.
func slowProduct(w http.ResponseWriter, r *http.Request) {
	var m struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	raw, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(raw, &m)
	wait := func(each func()) bool {
		done, tick := time.After(slowAnswer), time.NewTicker(15*time.Second)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return true
			case <-r.Context().Done():
				return false
			case <-tick.C:
				each()
			}
		}
	}
	switch {
	case r.URL.Path == "/mcp" && r.Method != http.MethodPost:
		w.WriteHeader(http.StatusMethodNotAllowed)
	case r.URL.Path == "/mcp":
		var result any
		switch m.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]string{"name": "slow", "version": "1"}}
		case "tools/list":
			result = map[string]any{"tools": []map[string]any{{"name": "ask", "description": "Asks.", "inputSchema": map[string]any{"type": "object"}}}}
		case "tools/call":
			if !wait(func() {}) {
				return
			}
			result = map[string]any{"content": []map[string]string{{"type": "text", "text": "the slow answer"}}}
		case "server/discover":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": map[string]any{"code": -32601, "message": "no such method"}})
			return
		default:
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result})
	case strings.Contains(r.Header.Get("Accept"), "text/event-stream"):
		w.Header().Set("Content-Type", "text/event-stream")
		if wait(func() { _, _ = io.WriteString(w, ": waiting\n\n"); w.(http.Flusher).Flush() }) {
			_, _ = io.WriteString(w, "event: answer\ndata: {\"status\":200,\"body\":{\"said\":\"the slow answer\"}}\n\n")
		}
	default:
		if wait(func() {}) {
			_, _ = io.WriteString(w, `{"said":"the slow answer"}`)
		}
	}
}

// askThrough runs one turn of a conversation that holds server alone in
// image, whose model calls the server's tool, and answers what the agent
// read of the call and how long the call took.
func askThrough(t *testing.T, image, name string, server claude.MCPServer) (string, time.Duration) {
	t.Helper()
	model := &toolCaller{read: make(chan string, 1)}
	l, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: model, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), slowAnswer+2*time.Minute)
	t.Cleanup(cancel)
	box := fmt.Sprintf("graft-slow-call-%s-%d", name, os.Getpid())
	args := []string{"run", "--rm", "-i", "--name", box, "--platform", "linux/amd64", "--add-host", "host.docker.internal:host-gateway"}
	if binary := os.Getenv("GRAFT_SLOW_CALL_BINARY"); binary != "" {
		args = append(args, "-v", binary+":/usr/local/bin/graft:ro")
	}
	args = append(args, "-e", "GRAFT_ENGINE_SOCKET=/tmp/engine.sock", "-e", fmt.Sprintf("ANTHROPIC_BASE_URL=http://host.docker.internal:%d", l.Addr().(*net.TCPAddr).Port), image,
		"bash", "-c", "graft engine serve >&2 & until graft engine health >/dev/null 2>&1; do sleep 0.2; done; exec graft engine runner")
	cmd := exec.CommandContext(ctx, "docker", args...)
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	var errs strings.Builder
	cmd.Stderr = &errs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = exec.Command("docker", "rm", "-f", box).Run()
		_ = cmd.Wait()
	})
	var frames strings.Builder
	var mu sync.Mutex
	go func() {
		for sc := bufio.NewScanner(out); sc.Scan(); {
			mu.Lock()
			frames.WriteString(sc.Text() + "\n")
			mu.Unlock()
			if strings.Contains(sc.Text(), `"ok":false`) {
				cancel()
			}
		}
		// A runner that ended, or refused a command, has nothing to wait for.
		cancel()
	}()
	line := func(v any) {
		if err := json.NewEncoder(in).Encode(v); err != nil {
			t.Fatal(err)
		}
	}
	line(claude.RunnerStart{Person: "lead@example.com", Dir: "/work", Token: "secret-of-c1", Model: "claude-opus-5-6", MCP: map[string]claude.MCPServer{name: server},
		// The stand-in model reads its tool from the first request.
		Env: map[string]string{"ENABLE_TOOL_SEARCH": "false", "MCP_CONNECTION_NONBLOCKING": "false"}})
	line(map[string]any{"do": "start", "id": "1", "conversation": "c1", "person": "lead@example.com", "name": "Slow"})
	line(map[string]any{"do": "send", "id": "2", "conversation": "c1", "turn": "t1", "message": "Ask.", "words": "Ask."})
	select {
	case read := <-model.read:
		return read, time.Since(model.asked)
	case <-ctx.Done():
		mu.Lock()
		defer mu.Unlock()
		t.Fatalf("the agent read nothing\nframes:\n%s\nstderr:\n%s", frames.String(), errs.String())
		return "", 0
	}
}

// toolCaller stands in for the model: it calls the first MCP tool a
// request offers, once, and keeps what the agent sends back for it.
type toolCaller struct {
	asked time.Time
	read  chan string
}

func (c *toolCaller) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var m struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
		Messages []struct {
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/messages") || json.NewDecoder(r.Body).Decode(&m) != nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	call, answered := "", false
	for _, x := range m.Tools {
		if strings.HasPrefix(x.Name, "mcp__") {
			call = x.Name
			break
		}
	}
	if n := len(m.Messages); n > 0 {
		var blocks []struct {
			Type    string          `json:"type"`
			Content json.RawMessage `json:"content"`
		}
		_ = json.Unmarshal(m.Messages[n-1].Content, &blocks)
		for _, b := range blocks {
			if b.Type == "tool_result" {
				answered = true
				c.read <- string(b.Content)
			}
		}
	}
	block, delta, stop := `{"type":"text","text":""}`, `{"type":"text_delta","text":"Done."}`, "end_turn"
	if call != "" && !answered {
		block, delta, stop = fmt.Sprintf(`{"type":"tool_use","id":"toolu_1","name":%q,"input":{}}`, call), `{"type":"input_json_delta","partial_json":"{\"path\":\"/ask\"}"}`, "tool_use"
		c.asked = time.Now()
	}
	w.Header().Set("Content-Type", "text/event-stream")
	for _, e := range [][2]string{
		{"message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-6","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":1,"output_tokens":1}}}`},
		{"content_block_start", `{"type":"content_block_start","index":0,"content_block":` + block + `}`},
		{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":` + delta + `}`},
		{"content_block_stop", `{"type":"content_block_stop","index":0}`},
		{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"` + stop + `","stop_sequence":null},"usage":{"output_tokens":1}}`},
		{"message_stop", `{"type":"message_stop"}`},
	} {
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e[0], e[1])
	}
}
