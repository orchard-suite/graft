package claude

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/orchard-suite/graft/internal/host"
	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/shell"
)

// On the shared host each conversation runs the runner a person's machine
// runs (ORC-0077 point 3), in a sandbox of its own. The engine runs it
// here, where Claude Code and the gate's address are, for as long as the
// conversation is open: the first line names who it runs for, the rest is
// the host contract's commands, and what comes back is the runner's
// replies and events as they come. Claude Code reaches the model only
// through the gate, under the sandbox's own secret.

// RunnerStart names a conversation's runner.
type RunnerStart struct {
	// Person is who the conversation runs for, by sign-in address: the
	// runner refuses any other.
	Person string `json:"person"`
	// Dir is the folder the agent works in: the sandbox's workspace.
	Dir string `json:"dir"`
	// IdleSeconds ends a session no turn ran in for this long; 0 never.
	IdleSeconds int `json:"idleSeconds,omitempty"`
	// WorkSeconds is how long work a turn left running, such as a test run,
	// keeps its session from resting; 0 never ends one.
	WorkSeconds int `json:"workSeconds,omitempty"`
	// Token is the conversation's secret: Claude Code presents it to the
	// gate, at the address the engine was given.
	Token string `json:"token,omitempty"`
	// State is where the runner keeps its sessions and Claude Code its
	// own, so a pack of the sandbox's folder carries the conversation to
	// the next sandbox (ORC-0077 point 9); empty keeps them in the
	// engine's own folder.
	State string `json:"state,omitempty"`
	// Model, Instructions, and Env come from the agent template the
	// conversation runs on (ORC-0077 point 10): the model it asks for, what
	// is added to the agent's own instructions, and where its served tools
	// are. None of them where it runs on no template.
	Model string `json:"model,omitempty"`
	// Effort is how hard the model thinks, as the conversation's person
	// picked it; empty is the model's own.
	Effort       string            `json:"effort,omitempty"`
	Instructions string            `json:"instructions,omitempty"`
	Env          map[string]string `json:"env,omitempty"`
	// MCP are the template's served tools as MCP servers, by name: each an
	// address on the gate and the headers that carry the secret.
	MCP map[string]MCPServer `json:"mcp,omitempty"`
	// Kubeconfig is the kubeconfig that reaches each cluster the template
	// serves through the gate, under the conversation's secret; the runner
	// writes it outside the conversation's kept folder and points
	// KUBECONFIG at it. Empty where the template serves no cluster.
	Kubeconfig string `json:"kubeconfig,omitempty"`
	// Azure is how the Azure command line reaches each cloud the template
	// serves through the gate; the runner writes its configuration outside
	// the conversation's kept folder. Nil where the template serves none.
	Azure *AzureCLI `json:"azure,omitempty"`
	// Deny are Claude Code's own tools the agent may not use, because a
	// served tool does their work through the gate.
	Deny []string `json:"deny,omitempty"`
	// Holds keeps the conversation to the plugins and skills its person's
	// packs hold; nil loads every one the image installs.
	Holds *Holds `json:"holds,omitempty"`
	// Plugins are the repositories it fetches a plugin from as it starts,
	// beside those Holds names; one its person may not read is left out.
	Plugins []PluginRepository `json:"plugins,omitempty"`
	// Skills are those the person's spaces wrote in the hub, which load
	// beside what Holds names.
	Skills []SpaceSkill `json:"skills,omitempty"`
	// Signer is where the agent's landing proof is signed, for a
	// conversation that lands its own change; nil for any other.
	Signer *Signer `json:"signer,omitempty"`
	// Key keeps the runner going when its caller goes, under this key, and
	// a caller that comes with the same key attaches to it (GRF-1005);
	// empty runs it for its one caller alone.
	Key string `json:"key,omitempty"`
	// Attach only attaches to the key's runner, and starts none: the rest
	// of the start was the first caller's.
	Attach bool `json:"attach,omitempty"`
	// Handed says the hub handed the conversation its person's whole
	// stack, in Instructions: no instruction file in the session's home
	// or Claude Code's folder counts, so none is read, a stray one is
	// taken away at each start, and the Vantage plugin's hook refuses an
	// agent's write to one (VANTAGE_STACK_HANDED).
	Handed bool `json:"handed,omitempty"`
	// Drawn says the hub's chat draws the conversation's words, and
	// titles every key they name itself, so the Vantage plugin's Stop
	// hook that sends a reply back for its keys' titles passes
	// (VANTAGE_CHAT_DRAWN): its line would only repeat the answer.
	Drawn bool `json:"drawn,omitempty"`
}

// MCPServer is one HTTP MCP server a conversation's Claude Code reaches.
type MCPServer struct {
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
	// TimeoutMs is how long Claude Code waits for one call's answer, in
	// milliseconds; 0 waits MCPToolWait.
	TimeoutMs int64 `json:"timeoutMs,omitempty"`
}

// MCPToolWait is how long Claude Code waits for one tool call's answer
// from a server in its --mcp-config that names no wait of its own. The gate sets no limit of its own on
// a product's answer, so the agent's wait is the call's only bound: left
// unset, Claude Code gives an HTTP server's call one minute, and a slow
// product's answer is lost. It is a wall-clock limit that progress does
// not extend.
const MCPToolWait = program.CallTimeout

// mcpConfig is Claude Code's --mcp-config for the servers, or empty.
func mcpConfig(servers map[string]MCPServer) string {
	if len(servers) == 0 {
		return ""
	}
	out := map[string]any{}
	for name, s := range servers {
		wait := s.TimeoutMs
		if wait <= 0 {
			wait = MCPToolWait.Milliseconds()
		}
		out[name] = map[string]any{"type": "http", "url": s.URL, "headers": s.Headers, "timeout": wait}
	}
	b, _ := json.Marshal(map[string]any{"mcpServers": out})
	return string(b)
}

// pushedBefore is how far back a runner that starts looks for pushes.
const pushedBefore = 10 * time.Minute

// Runner runs a conversation's runner on this engine, with the contract's
// commands from in and its frames to out: until in ends, or, for a keyed
// runner, until the runner ends, its caller going first leaving it kept.
func (e *Engine) Runner(ctx context.Context, s RunnerStart, in io.Reader, out io.Writer) error {
	if s.Key == "" {
		return e.runner(s, in, out)
	}
	return e.kept.Run(ctx, s, in, out, e.runner)
}

// runner runs a conversation's runner until in ends.
func (e *Engine) runner(s RunnerStart, in io.Reader, out io.Writer) error {
	if s.Person == "" || s.Dir == "" || s.Token == "" {
		return ErrLaunch("a runner names its person, its folder, and its secret")
	}
	vars, _ := env(Request{Token: s.Token, Env: s.Env})
	spare, err := e.spareAgent()
	if err != nil {
		return ErrLaunch("the agent's commands could not be set to end before it: " + err.Error())
	}
	vars = append(vars, spare...)
	kept := filepath.Join(e.Dir, "runner")
	settings := ""
	if s.State != "" {
		kept = filepath.Join(s.State, "runner")
		conv := filepath.Join(s.State, "claude")
		if err := carryConfig(ownConfig(), conv); err != nil {
			return ErrLaunch("the image's Claude Code configuration did not carry into the conversation: " + err.Error())
		}
		if s.Handed {
			if err := clearInstructions(ownConfig(), conv); err != nil {
				return ErrLaunch("the conversation's own instruction files could not be cleared: " + err.Error())
			}
		}
		vars = append(vars, "CLAUDE_CONFIG_DIR="+conv)
		if s.Holds != nil {
			if settings, err = holdTo(ownConfig(), conv, *s.Holds); err != nil {
				return ErrLaunch("the conversation could not be held to its person's packs: " + err.Error())
			}
		}
	}
	if s.Kubeconfig != "" {
		at, err := writeKubeconfig(s.Token, s.Kubeconfig)
		if err != nil {
			return ErrLaunch("the conversation's kubeconfig could not be written: " + err.Error())
		}
		vars = append(vars, "KUBECONFIG="+at)
	}
	if s.Azure != nil {
		az, err := writeAzure(s.Token, *s.Azure)
		if err != nil {
			return ErrLaunch("the conversation's Azure configuration could not be written: " + err.Error())
		}
		vars = append(vars, az...)
	}
	if settings, err = denied(settings, s.Deny); err != nil {
		return ErrLaunch("the conversation's settings could not be made: " + err.Error())
	}
	plugins := append(fetchPlugins(s.Token, s.Plugins, vars), writeSpaceSkills(s.Token, s.Skills)...)
	if s.Handed {
		vars = append(vars, "VANTAGE_STACK_HANDED=1")
	}
	if s.Drawn {
		vars = append(vars, "VANTAGE_CHAT_DRAWN=1")
	}
	if s.Signer != nil {
		sock, stop, err := ServeSigner(filepath.Join(kept, "agent"), s.Token, s.Signer)
		if err != nil {
			return err
		}
		defer stop()
		vars = append(vars, "SSH_AUTH_SOCK="+sock)
	}
	h := &host.Host{
		Person: s.Person,
		Kept:   &host.Kept{Dir: kept},
		Idle:   time.Duration(s.IdleSeconds) * time.Second,
		Work:   time.Duration(s.WorkSeconds) * time.Second,
		// A runner that starts again looks a little back, for a push that
		// landed as the last one ended; the hub keeps a commit once.
		Pushes: &host.Pushes{Roots: []string{s.Dir, os.TempDir()}, Since: time.Now().Add(-pushedBefore)},
		Agent:  &host.ClaudeCode{Binary: e.Binary, Dir: s.Dir, Env: vars, Model: s.Model, Effort: s.Effort, System: s.Instructions, MCPConfig: mcpConfig(s.MCP), Settings: settings, Plugins: plugins, Handed: s.Handed, Pictures: filepath.Join(kept, "pictures"), Memory: sandboxMemory},
	}
	return h.Serve(in, out)
}

// runnerError is the trailer a runner's response ends with when the
// runner stopped on an error.
const runnerError = "Runner-Error"

// serveRunner runs a conversation's runner: the request's first line is
// its start, the rest of its body the contract's commands; the response is
// its frames as they come.
func serveRunner(w http.ResponseWriter, r *http.Request, e *Engine) {
	rc := http.NewResponseController(w)
	_ = rc.EnableFullDuplex()
	body := bufio.NewReaderSize(r.Body, 64<<10)
	head, err := body.ReadBytes('\n')
	var s RunnerStart
	if err == nil {
		err = json.Unmarshal(head, &s)
	}
	if err != nil {
		http.Error(w, "the first line is the runner's start", http.StatusBadRequest)
		return
	}
	w.Header().Set("Trailer", runnerError)
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	_ = rc.Flush()
	if err := e.Runner(r.Context(), s, body, flusher{w}); err != nil {
		w.Header().Set(runnerError, firstLine(err.Error()))
	}
}

// Runner runs a conversation's runner on the engine: in carries the
// contract's commands and out takes its frames as they come.
func (c *Client) Runner(ctx context.Context, s RunnerStart, in io.Reader, out io.Writer) error {
	head, err := json.Marshal(s)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://engine/runner", io.MultiReader(bytes.NewReader(append(head, '\n')), in))
	if err != nil {
		return err
	}
	resp, err := c.http().Do(req)
	if err != nil {
		return fmt.Errorf("claude code: no engine for the runner: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return fmt.Errorf("claude code engine /runner: %s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	if _, err := io.Copy(out, resp.Body); err != nil {
		return err
	}
	if why := resp.Trailer.Get(runnerError); why != "" {
		return errors.New(why)
	}
	return nil
}

// Runner runs a conversation's runner in this process's engine.
func (l *Local) Runner(ctx context.Context, s RunnerStart, in io.Reader, out io.Writer) error {
	return l.Engine.Runner(ctx, s, in, out)
}

// Runner runs a conversation's runner on the sandbox's own engine, through
// `graft engine runner`: the start is the first line of its input, the
// rest the contract's commands, and its frames come back as they go.
func (c *Remote) Runner(ctx context.Context, s RunnerStart, in io.Reader, out io.Writer) error {
	p, ok := c.In.(Pipes)
	if !ok {
		return errors.New("claude code: this sandbox's workspace cannot pipe a runner")
	}
	head, err := json.Marshal(s)
	if err != nil {
		return err
	}
	_, err = p.Pipe(ctx, shell.Cmd{Dir: c.Scratch, Args: []string{"graft", "engine", "runner"}}, io.MultiReader(bytes.NewReader(append(head, '\n')), in), out)
	return err
}
