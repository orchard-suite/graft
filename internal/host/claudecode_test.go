package host

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The test binary stands in for Claude Code when GRAFT_FAKE_CLAUDE names a
// file: it writes its arguments there, and answers each user message it
// reads as Claude Code 2.1.332 does in stream-json with partial messages
// and replayed user messages. A message that says SLOW writes until it is
// interrupted, or until a message written into it with priority next cuts
// in, which it takes up in the same turn, or lets go when it says DROP; TOOL calls a tool; TODO writes its list; WAKE is answered
// again later, by itself; DIE ends the process, and HUNGRY has it killed for want of memory. ASK asks whether Bash may
// run, which must be let run as it was called, then asks its question
// tool, and says the answer the session gave it.
func TestMain(m *testing.M) {
	if file := os.Getenv("GRAFT_FAKE_CLAUDE"); file != "" {
		fakeClaude(file)
		return
	}
	os.Exit(m.Run())
}

func fakeClaude(file string) {
	f, _ := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	fmt.Fprintf(f, "args: %s\nno memory: %s%s\n", strings.Join(os.Args[1:], " "), os.Getenv("CLAUDE_CODE_DISABLE_AUTO_MEMORY"), os.Getenv("CLAUDE_CODE_DISABLE_ORG_MEMORY"))
	emit := func(v any) {
		b, _ := json.Marshal(v)
		os.Stdout.Write(append(b, '\n'))
	}
	stream := func(e map[string]any) {
		emit(map[string]any{"type": "stream_event", "parent_tool_use_id": nil, "event": e})
	}
	says := func(index int, text string) {
		stream(map[string]any{"type": "content_block_start", "index": index, "content_block": map[string]any{"type": "text", "text": ""}})
		stream(map[string]any{"type": "content_block_delta", "index": index, "delta": map[string]any{"type": "text_delta", "text": text}})
		stream(map[string]any{"type": "content_block_stop", "index": index})
	}
	assistant := func(content ...map[string]any) {
		emit(map[string]any{"type": "assistant", "parent_tool_use_id": nil, "message": map[string]any{"content": content, "usage": map[string]any{
			"input_tokens": 2, "output_tokens": 8, "cache_read_input_tokens": 900, "cache_creation_input_tokens": 90, "cache_creation": map[string]any{"ephemeral_1h_input_tokens": 90, "ephemeral_5m_input_tokens": 0}}}})
	}
	cost, model, wrote := 0.0, "claude-sonnet-5-5", map[string]any{}
	result := func(subtype, terminal string, isError bool) {
		cost += 0.25
		// What each model wrote is counted from the session's start, and
		// holds the suggestion Claude Code wrote after the turn before.
		for name, n := range map[string]int{model: 5, "claude-sonnet-5-5": 20} {
			last, _ := wrote[name].(map[string]any)
			had, _ := last["outputTokens"].(int)
			wrote[name] = map[string]any{"outputTokens": had + n}
		}
		emit(map[string]any{"type": "result", "subtype": subtype, "is_error": isError, "terminal_reason": terminal, "total_cost_usd": cost,
			"usage":      map[string]any{"input_tokens": 3, "output_tokens": 5, "cache_read_input_tokens": 7, "cache_creation_input_tokens": 11},
			"modelUsage": wrote})
	}
	// A turn begins with its init; a message is said back before the model
	// is called for it.
	begin := func(replay map[string]any) {
		emit(map[string]any{"type": "system", "subtype": "init", "model": model})
		if replay != nil {
			replay["isReplay"] = true
			emit(replay)
		}
		stream(map[string]any{"type": "message_start", "message": map[string]any{"model": model}})
	}
	lines := make(chan map[string]any)
	go func() {
		sc := bufio.NewScanner(os.Stdin)
		sc.Buffer(make([]byte, 64<<10), 16<<20)
		for sc.Scan() {
			var l map[string]any
			if json.Unmarshal(sc.Bytes(), &l) == nil {
				lines <- l
			}
		}
		close(lines)
	}()
	var wake <-chan time.Time
	for {
		select {
		case <-wake:
			wake = nil
			emit(map[string]any{"type": "system", "subtype": "task_notification"})
			begin(nil)
			says(0, "The work ended.")
			result("success", "completed", false)
		case l, ok := <-lines:
			if !ok {
				return
			}
			if l["type"] == "control_request" {
				r, _ := l["request"].(map[string]any)
				said := map[string]any{"subtype": "success", "request_id": l["request_id"], "response": map[string]any{}}
				switch r["subtype"] {
				case "set_model":
					if r["model"] == "gone" {
						said = map[string]any{"subtype": "error", "request_id": l["request_id"], "error": "Model 'gone' not found"}
						break
					}
					model = fmt.Sprintf("claude-%v-5-5", r["model"])
					said["response"] = map[string]any{"model": model}
				case "apply_flag_settings":
					fmt.Fprintf(f, "level: %v\n", r["settings"].(map[string]any)["effortLevel"])
				}
				emit(map[string]any{"type": "control_response", "response": said})
				continue
			}
			if l["type"] != "user" {
				continue
			}
			words := l["message"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
			begin(l)
			switch {
			case strings.Contains(words, "DIE"):
				fmt.Fprintln(os.Stderr, "some noise first")
				fmt.Fprintln(os.Stderr, "it broke")
				os.Exit(3)
			case strings.Contains(words, "HUNGRY"):
				_ = os.WriteFile(filepath.Join(filepath.Dir(file), "memory.events"), []byte("oom 1\noom_kill 1\n"), 0o600)
				_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
				select {}
			case strings.Contains(words, "SLOW"):
				says(0, "Working")
				steered := false
				for l := range lines {
					if l["type"] == "user" && l["priority"] == "next" {
						steer := l["message"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
						if strings.Contains(steer, "DROP") {
							emit(map[string]any{"type": "command_lifecycle", "command_uuid": l["uuid"], "state": "discarded"})
							continue
						}
						emit(map[string]any{"type": "command_lifecycle", "command_uuid": l["uuid"], "state": "started"})
						result("error_during_execution", "aborted_streaming", true)
						begin(l)
						says(0, "Read: "+steer)
						cost += 0.25
						emit(map[string]any{"type": "result", "subtype": "success", "terminal_reason": "completed", "total_cost_usd": cost, "user_message_uuids": []any{l["uuid"]},
							"usage": map[string]any{"input_tokens": 3, "output_tokens": 5, "cache_read_input_tokens": 7, "cache_creation_input_tokens": 11}})
						steered = true
						break
					}
					if l["type"] == "control_request" {
						emit(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": l["request_id"]}})
						break
					}
				}
				if !steered {
					emit(map[string]any{"type": "user", "parent_tool_use_id": nil, "message": map[string]any{"content": []map[string]any{{"type": "text", "text": "[Request interrupted by user]"}}}})
					result("error_during_execution", "aborted_streaming", true)
				}
			case strings.Contains(words, "TOOL"):
				stream(map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "thinking", "thinking": ""}})
				stream(map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "thinking_delta", "thinking": ""}})
				stream(map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "thinking_delta", "thinking": "A file to list."}})
				stream(map[string]any{"type": "content_block_start", "index": 1, "content_block": map[string]any{"type": "tool_use", "id": "toolu_1", "name": "Bash"}})
				assistant(map[string]any{"type": "tool_use", "id": "toolu_1", "name": "Bash", "input": map[string]any{"command": "ls"}})
				emit(map[string]any{"type": "user", "parent_tool_use_id": nil, "message": map[string]any{"content": []map[string]any{
					{"type": "tool_result", "tool_use_id": "toolu_1", "content": []map[string]any{{"type": "text", "text": "notes.md"}, {"type": "image"}}, "is_error": false}}}})
				// A second call of the model: its parts count on from the first's.
				stream(map[string]any{"type": "message_start", "message": map[string]any{"model": model}})
				says(0, "One file.")
				result("success", "completed", false)
			case strings.Contains(words, "ASK"):
				permit := func(id, tool string, input map[string]any) map[string]any {
					emit(map[string]any{"type": "control_request", "request_id": id, "request": map[string]any{"subtype": "can_use_tool", "tool_name": tool, "input": input, "tool_use_id": "toolu_" + id}})
					for l := range lines {
						if r, ok := l["response"].(map[string]any); ok && l["type"] == "control_response" && r["request_id"] == id {
							return r["response"].(map[string]any)
						}
					}
					return nil
				}
				if r := permit("bash", "Bash", map[string]any{"command": "ls"}); r["behavior"] != "allow" || r["updatedInput"].(map[string]any)["command"] != "ls" {
					fmt.Fprintf(f, "bash was answered %v\n", r)
					os.Exit(4)
				}
				question := map[string]any{"questions": []map[string]any{{"question": "Fig or Lime?", "header": "Fruit", "multiSelect": false,
					"options": []map[string]any{{"label": "Fig", "description": "Sweet"}, {"label": "Lime", "description": "Sour"}}}}}
				assistant(map[string]any{"type": "tool_use", "id": "toolu_ask", "name": "AskUserQuestion", "input": question})
				r := permit("ask", "AskUserQuestion", question)
				said := fmt.Sprint(r["message"])
				if in, ok := r["updatedInput"].(map[string]any); ok && r["behavior"] == "allow" {
					said = fmt.Sprint(in["answers"].(map[string]any)["Fig or Lime?"])
				}
				emit(map[string]any{"type": "user", "parent_tool_use_id": nil, "message": map[string]any{"content": []map[string]any{{"type": "tool_result", "tool_use_id": "toolu_ask", "content": said}}}})
				says(0, "Picked: "+said)
				result("success", "completed", false)
			case strings.Contains(words, "SECRET"):
				in := map[string]any{"name": "shop/till", "label": "The till token", "reason": "For the till."}
				assistant(map[string]any{"type": "tool_use", "id": "toolu_sec", "name": "mcp__sprout__request_secret", "input": in})
				emit(map[string]any{"type": "control_request", "request_id": "sec", "request": map[string]any{"subtype": "can_use_tool", "tool_name": "mcp__sprout__request_secret", "input": in, "tool_use_id": "toolu_sec"}})
				var r map[string]any
				for l := range lines {
					if got, ok := l["response"].(map[string]any); ok && l["type"] == "control_response" && got["request_id"] == "sec" {
						r = got["response"].(map[string]any)
						break
					}
				}
				said := fmt.Sprint(r["behavior"])
				if r["behavior"] != "allow" {
					said = fmt.Sprint(r["message"])
				}
				emit(map[string]any{"type": "user", "parent_tool_use_id": nil, "message": map[string]any{"content": []map[string]any{{"type": "tool_result", "tool_use_id": "toolu_sec", "content": said}}}})
				says(0, "Secret: "+said)
				result("success", "completed", false)
			case strings.Contains(words, "FULL"):
				emit(map[string]any{"type": "system", "subtype": "task_started", "task_id": "tk1", "description": "Count the till", "tool_use_id": "toolu_shot", "is_backgrounded": true})
				emit(map[string]any{"type": "assistant", "uuid": "u-a1", "parent_tool_use_id": nil, "message": map[string]any{"content": []map[string]any{{"type": "tool_use", "id": "toolu_shot", "name": "Screenshot", "input": map[string]any{}}}}})
				picture := func(typ string, b []byte) map[string]any {
					return map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": typ, "data": base64.StdEncoding.EncodeToString(b)}}
				}
				emit(map[string]any{"type": "user", "uuid": "u-r1", "parent_tool_use_id": nil, "message": map[string]any{"content": []map[string]any{{"type": "tool_result", "tool_use_id": "toolu_shot",
					"content": []map[string]any{{"type": "text", "text": "shot"}, picture("image/png", []byte("png-bytes")), picture("image/bmp", []byte("bmp-bytes"))}}}}})
				emit(map[string]any{"type": "system", "subtype": "compact_boundary", "compact_metadata": map[string]any{"trigger": "auto", "pre_tokens": 9000, "post_tokens": 1200}})
				for range 2 {
					emit(map[string]any{"type": "rate_limit_event", "rate_limit_info": map[string]any{"status": "allowed_warning", "rateLimitType": "five_hour", "utilization": 0.9, "resetsAt": 1798000000}})
				}
				emit(map[string]any{"type": "system", "subtype": "task_notification", "task_id": "tk1", "status": "completed", "summary": "Counted."})
				says(0, "Shot.")
				emit(map[string]any{"type": "assistant", "uuid": "u-a2", "parent_tool_use_id": nil, "message": map[string]any{"content": []map[string]any{{"type": "text", "text": "Shot."}}}})
				result("success", "completed", false)
				emit(map[string]any{"type": "prompt_suggestion", "suggestion": "Now price it."})
			case strings.Contains(words, "STEPS"):
				// Two calls in each answer, until one is refused: then it writes.
				said := ""
				for step := 0; said == ""; step++ {
					stream(map[string]any{"type": "message_start", "message": map[string]any{"model": model}})
					for _, half := range []string{"a", "b"} {
						id := fmt.Sprintf("toolu_%d%s", step, half)
						emit(map[string]any{"type": "assistant", "parent_tool_use_id": nil, "message": map[string]any{"id": fmt.Sprintf("msg_%d", step),
							"content": []map[string]any{{"type": "tool_use", "id": id, "name": "Bash", "input": map[string]any{"command": "ls"}}}}})
						emit(map[string]any{"type": "control_request", "request_id": id, "request": map[string]any{"subtype": "hook_callback", "callback_id": "before-tool", "tool_use_id": id}})
						for l := range lines {
							r, ok := l["response"].(map[string]any)
							if !ok || r["request_id"] != id {
								continue
							}
							if out, ok := r["response"].(map[string]any)["hookSpecificOutput"].(map[string]any); ok {
								said = fmt.Sprint(out["permissionDecision"], ": ", out["permissionDecisionReason"])
							}
							break
						}
						emit(map[string]any{"type": "user", "parent_tool_use_id": nil, "message": map[string]any{"content": []map[string]any{{"type": "tool_result", "tool_use_id": id, "content": "ok"}}}})
					}
				}
				says(0, said)
				result("success", "completed", false)
			case strings.Contains(words, "TODO"):
				assistant(map[string]any{"type": "tool_use", "id": "toolu_2", "name": "TodoWrite", "input": map[string]any{"todos": []map[string]any{
					{"content": "Write the notes", "status": "in_progress", "activeForm": "Writing the notes"}, {"content": "No status"}}}})
				emit(map[string]any{"type": "user", "parent_tool_use_id": nil, "message": map[string]any{"content": []map[string]any{{"type": "tool_result", "tool_use_id": "toolu_2", "content": "Todos saved"}}}})
				says(0, "Listed.")
				result("success", "completed", false)
			case strings.Contains(words, "REFUSED"):
				emit(map[string]any{"type": "result", "subtype": "success", "is_error": true, "result": "API Error: 400 the budget is spent", "total_cost_usd": cost})
			default:
				says(0, "Read: "+words)
				assistant(map[string]any{"type": "text", "text": "Read: " + words})
				result("success", "completed", false)
				if strings.Contains(words, "WAKE") {
					wake = time.After(20 * time.Millisecond)
				}
			}
		}
	}
}

// claudeHost is a runner whose agent is the stand-in for Claude Code. It
// answers the file the stand-in writes its arguments to.
func claudeHost(t *testing.T) (*Host, string) {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, "claude.log")
	return &Host{Person: ada, Kept: &Kept{Dir: dir}, Agent: &ClaudeCode{Binary: os.Args[0], Dir: dir, Model: "sonnet",
		Env: append(os.Environ(), "HOME="+dir, "GRAFT_FAKE_CLAUDE="+file, "CLAUDE_CODE_DISABLE_AUTO_MEMORY=0")}}, file
}

// A chat moves to another model between two turns in the process it has, so
// what it left running goes on; a model that cannot run fails the turn, and
// never answers on the old one.
func TestClaudeCodeMovesToAnotherModel(t *testing.T) {
	h, file := claudeHost(t)
	b := serve(t, h)
	b.start("c1")
	for _, at := range []struct {
		id      string
		runs    map[string]any
		model   string
		outcome string
	}{
		{"t0", nil, "claude-sonnet-5-5", "done"},
		{"t1", nil, "claude-sonnet-5-5", "done"},
		{"t2", map[string]any{"model": "opus", "effort": "high"}, "claude-opus-5-5", "done"},
		{"t3", map[string]any{"model": "opus", "effort": "high"}, "claude-opus-5-5", "done"},
		{"t4", map[string]any{"model": "gone"}, "claude-opus-5-5", "failed"},
		{"t5", map[string]any{"model": "opus"}, "claude-opus-5-5", "done"},
		{"t6", nil, "claude-opus-5-5", "done"},
	} {
		c := map[string]any{"do": "send", "conversation": "c1", "turn": at.id, "message": "m_" + at.id, "words": "Count " + at.id}
		if at.runs != nil {
			c["runs"] = at.runs
		}
		if r := b.ask(c); r["ok"] != true {
			t.Fatalf("a send was refused: %v", r)
		}
		started, ended := b.event("c1", "turn.started", turnOf(at.id)), b.event("c1", "turn.ended", turnOf(at.id))
		if started["model"] != at.model || ended["model"] != at.model || ended["outcome"] != at.outcome {
			t.Errorf("turn %s began on %v and ended %v on %v; want %s and %s", at.id, started["model"], ended["outcome"], ended["model"], at.model, at.outcome)
		}
	}
	log, _ := os.ReadFile(file)
	if n := strings.Count(string(log), "args: "); n != 1 {
		t.Errorf("Claude Code was started %d times", n)
	}
	if levels := regexp.MustCompile(`level: \S+`).FindAllString(string(log), -1); !slices.Equal(levels, []string{"level: high", "level: <nil>", "level: <nil>"}) {
		t.Errorf("the levels asked for were %q", levels)
	}
}

func turnOf(turn string) func(map[string]any) bool {
	return func(e map[string]any) bool { return e["turn"] == turn }
}

func TestClaudeCodeAnswersATurn(t *testing.T) {
	h, file := claudeHost(t)
	b := serve(t, h)
	session := b.start("cnv_1")
	if r := b.send("cnv_1", "trn_1", "Hello"); r["ok"] != true {
		t.Fatalf("send was refused: %v", r)
	}
	began := b.event("cnv_1", "turn.started", nil)
	if began["turn"] != "trn_1" || began["message"] != "msg_trn_1" || began["model"] != "claude-sonnet-5-5" {
		t.Fatalf("the turn began as %v", began)
	}
	if text := b.event("cnv_1", "text", nil); text["delta"] != "Read: Hello" || text["block"] != float64(0) {
		t.Fatalf("the turn said %v", text)
	}
	end := b.event("cnv_1", "turn.ended", nil)
	tokens := map[string]any{"input": float64(3), "output": float64(5), "cacheRead": float64(7), "cacheWrite": float64(11)}
	if end["outcome"] != "done" || end["model"] != "claude-sonnet-5-5" || end["costUsd"] != 0.25 || fmt.Sprint(end["tokens"]) != fmt.Sprint(tokens) {
		t.Fatalf("the turn ended as %v", end)
	}
	if context := fmt.Sprint(end["context"]); context != "map[cacheMs:3.6e+06 tokens:1000]" {
		t.Fatalf("the session was told to hold %v", context)
	}
	// A second turn costs what it added to Claude Code's running total.
	b.send("cnv_1", "trn_2", "Again")
	if end := b.event("cnv_1", "turn.ended", turnOf("trn_2")); end["costUsd"] != 0.25 {
		t.Fatalf("the second turn cost %v", end["costUsd"])
	}
	// One process ran both turns, as a new session with the conversation's name.
	args, _ := os.ReadFile(file)
	if strings.Count(string(args), "args: ") != 1 || !strings.Contains(string(args), "--session-id "+session) ||
		!strings.Contains(string(args), "--name A test") || !strings.Contains(string(args), "--model sonnet") ||
		!strings.Contains(string(args), "--permission-prompt-tool stdio") {
		t.Fatalf("Claude Code was started as:\n%s", args)
	}
	if !strings.Contains(string(args), "no memory: 11\n") {
		t.Fatalf("what the session was given turned Claude Code's memory back on:\n%s", args)
	}
}

func TestClaudeCodeResumesASessionThatAnswered(t *testing.T) {
	h, file := claudeHost(t)
	b := serve(t, h)
	session := b.start("cnv_1")
	b.send("cnv_1", "trn_1", "Hello")
	b.event("cnv_1", "turn.ended", nil)
	b.ask(map[string]any{"do": "stop", "conversation": "cnv_1"})
	r := b.ask(map[string]any{"do": "resume", "conversation": "cnv_1", "person": ada, "name": "A test", "session": session})
	if r["ok"] != true {
		t.Fatalf("resume was refused: %v", r)
	}
	b.send("cnv_1", "trn_2", "Again")
	b.event("cnv_1", "turn.ended", turnOf("trn_2"))
	if args, _ := os.ReadFile(file); !strings.Contains(string(args), "--resume "+session) {
		t.Fatalf("the resumed session was started as:\n%s", args)
	}
}

func TestClaudeCodeStopsATurn(t *testing.T) {
	h, _ := claudeHost(t)
	b := serve(t, h)
	b.start("cnv_1")
	b.send("cnv_1", "trn_1", "SLOW")
	b.event("cnv_1", "text", nil)
	if r := b.send("cnv_1", "trn_2", "Hello"); r["why"] != "busy" {
		t.Fatalf("a send while a turn ran answered %v", r)
	}
	b.ask(map[string]any{"do": "interrupt", "conversation": "cnv_1"})
	if end := b.event("cnv_1", "turn.ended", nil); end["outcome"] != "stopped" || end["error"] != nil {
		t.Fatalf("the interrupted turn ended as %v", end)
	}
	b.send("cnv_1", "trn_3", "Hello")
	if end := b.event("cnv_1", "turn.ended", turnOf("trn_3")); end["outcome"] != "done" {
		t.Fatalf("the turn after the interrupt ended as %v", end)
	}
}

func TestClaudeCodeTakesASteerIntoTheTurnAndTellsOneItLetGo(t *testing.T) {
	h, _ := claudeHost(t)
	b := serve(t, h)
	b.start("cnv_1")
	steer := func(turn, message, words string) map[string]any {
		return b.ask(map[string]any{"do": "steer", "conversation": "cnv_1", "turn": turn, "message": message, "words": words})
	}
	if r := steer("trn_1", "msg_s0", "Early"); r["why"] != "no-turn" {
		t.Fatalf("a steer with no turn running answered %v", r)
	}
	b.send("cnv_1", "trn_1", "SLOW")
	b.event("cnv_1", "text", nil)
	if r := steer("trn_1", "msg_s1", "Use PEAR"); r["ok"] != true {
		t.Fatalf("the steer was refused: %v", r)
	}
	// The answer the steer cut off is not the turn's end: the turn goes on with it.
	if s := b.event("cnv_1", "steered", nil); s["message"] != "msg_s1" || s["taken"] != true {
		t.Fatalf("the steer was told as %v", s)
	}
	if text := b.event("cnv_1", "text", func(e map[string]any) bool { return e["delta"] != "Working" }); text["turn"] != "trn_1" || text["delta"] != "Read: Use PEAR" {
		t.Fatalf("the turn went on as %v", text)
	}
	end := b.event("cnv_1", "turn.ended", nil)
	tokens := map[string]any{"input": float64(6), "output": float64(10), "cacheRead": float64(14), "cacheWrite": float64(22)}
	if end["turn"] != "trn_1" || end["outcome"] != "done" || fmt.Sprint(end["tokens"]) != fmt.Sprint(tokens) {
		t.Fatalf("the steered turn ended as %v", end)
	}
	// One Claude Code let go unread is told as not taken: the hub sends it as the next turn.
	b.send("cnv_1", "trn_2", "SLOW")
	b.event("cnv_1", "text", turnOf("trn_2"))
	steer("trn_2", "msg_s2", "DROP this")
	if s := b.event("cnv_1", "steered", func(e map[string]any) bool { return e["message"] == "msg_s2" }); s["taken"] != false {
		t.Fatalf("the steer let go was told as %v", s)
	}
}

func TestClaudeCodeTellsToolsThinkingAndTheList(t *testing.T) {
	h, _ := claudeHost(t)
	b := serve(t, h)
	b.start("cnv_1")
	b.send("cnv_1", "trn_1", "TOOL")
	if e := b.event("cnv_1", "thinking", nil); e["delta"] != "A file to list." || e["block"] != float64(0) {
		t.Fatalf("the thinking was told as %v", e)
	}
	call := b.event("cnv_1", "tool.started", nil)
	if call["call"] != "toolu_1" || call["name"] != "Bash" || fmt.Sprint(call["input"]) != "map[command:ls]" || call["parent"] != nil {
		t.Fatalf("the call was told as %v", call)
	}
	if e := b.event("cnv_1", "tool.ended", nil); e["call"] != "toolu_1" || e["output"] != "notes.md\n[image]" || e["error"] != false {
		t.Fatalf("the call's end was told as %v", e)
	}
	// The text after the tool is the turn's second part: parts count across the model's calls.
	if e := b.event("cnv_1", "text", nil); e["delta"] != "One file." || e["block"] != float64(1) {
		t.Fatalf("the text after the tool was told as %v", e)
	}
	b.event("cnv_1", "turn.ended", nil)

	b.send("cnv_1", "trn_2", "TODO")
	list := b.event("cnv_1", "todos", nil)
	want := "[map[activeForm:Writing the notes content:Write the notes status:in_progress]]"
	if fmt.Sprint(list["todos"]) != want {
		t.Fatalf("the list was told as %v", list["todos"])
	}
	b.event("cnv_1", "turn.ended", turnOf("trn_2"))
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, f := range b.frames {
		if e, ok := f["event"].(map[string]any); ok && (e["call"] == "toolu_2") {
			t.Fatalf("the list's own call was told as a tool call: %v", e)
		}
	}
}

func TestClaudeCodeTellsATurnTheAgentBegan(t *testing.T) {
	h, _ := claudeHost(t)
	b := serve(t, h)
	b.start("cnv_1")
	b.send("cnv_1", "trn_1", "WAKE")
	b.event("cnv_1", "turn.ended", turnOf("trn_1"))
	own := b.event("cnv_1", "turn.started", func(e map[string]any) bool { return e["turn"] != "trn_1" })
	turn := own["turn"].(string)
	if !strings.HasPrefix(turn, OwnTurn) || own["message"] != "" {
		t.Fatalf("the agent's own turn began as %v", own)
	}
	if e := b.event("cnv_1", "text", turnOf(turn)); e["delta"] != "The work ended." {
		t.Fatalf("the agent's own turn said %v", e)
	}
	if end := b.event("cnv_1", "turn.ended", turnOf(turn)); end["outcome"] != "done" {
		t.Fatalf("the agent's own turn ended as %v", end)
	}
}

func TestClaudeCodeFailsATurnAndSaysWhy(t *testing.T) {
	h, _ := claudeHost(t)
	b := serve(t, h)
	b.start("cnv_1")
	b.send("cnv_1", "trn_1", "REFUSED")
	if end := b.event("cnv_1", "turn.ended", nil); end["outcome"] != "failed" || end["error"] != "API Error: 400 the budget is spent" {
		t.Fatalf("the refused turn ended as %v", end)
	}
	b.send("cnv_1", "trn_2", "DIE")
	if end := b.event("cnv_1", "turn.ended", turnOf("trn_2")); end["outcome"] != "failed" || end["error"] != "it broke" {
		t.Fatalf("the turn of a process that ended was told as %v", end)
	}
	if e := b.event("cnv_1", "session.ended", nil); e["why"] != "exited" || e["error"] != "it broke" || e["ceiling"] != nil {
		t.Fatalf("the session ended as %v", e)
	}

	// The kernel kills the agent alone, so only the runner can say it was for memory, not "signal: killed".
	h, file := claudeHost(t)
	memory := filepath.Dir(file)
	h.Agent.(*ClaudeCode).Memory = Memory(memory)
	for name, v := range map[string]string{"memory.events": "oom 0\noom_kill 0\n", "memory.max": "1073741824\n"} {
		if err := os.WriteFile(filepath.Join(memory, name), []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	b = serve(t, h)
	b.start("cnv_1")
	b.send("cnv_1", "trn_1", "HUNGRY")
	if end := b.event("cnv_1", "turn.ended", nil); end["error"] != CeilingWhy(1<<30) || end["resumable"] != true {
		t.Fatalf("the turn of an agent killed for memory was told as %v", end)
	}
	if e := b.event("cnv_1", "session.ended", nil); e["ceiling"] != true {
		t.Fatalf("the shared host is not told of the kill: %v", e)
	}
}

func TestStopEndsClaudeCodeAndWhatItStarted(t *testing.T) {
	h, _ := claudeHost(t)
	b := serve(t, h)
	b.start("cnv_1")
	b.send("cnv_1", "trn_1", "SLOW")
	b.event("cnv_1", "text", nil)
	if r := b.ask(map[string]any{"do": "stop", "conversation": "cnv_1"}); r["ok"] != true {
		t.Fatalf("stop was refused: %v", r)
	}
	if end := b.event("cnv_1", "turn.ended", nil); end["outcome"] != "stopped" {
		t.Fatalf("the turn a stop ended was told as %v", end)
	}
	if e := b.event("cnv_1", "session.ended", nil); e["why"] != "stopped" {
		t.Fatalf("the session ended as %v", e)
	}
}

// Claude Code reads no AGENTS.md itself; a session here carries the
// person's own, as their own conversations on the machine do, before a
// template's instructions.
func TestClaudeCodePutsItsQuestionToThePersonAndGoesOnWithTheAnswer(t *testing.T) {
	h, file := claudeHost(t)
	b := serve(t, h)
	b.start("cnv_1")
	b.send("cnv_1", "trn_1", "ASK")
	asked := b.event("cnv_1", "asked", nil)
	ask, _ := json.Marshal(asked["ask"])
	if asked["turn"] != "trn_1" || asked["call"] != "toolu_ask" ||
		string(ask) != `{"kind":"question","questions":[{"header":"Fruit","multiSelect":false,"options":[{"description":"Sweet","label":"Fig"},{"description":"Sour","label":"Lime"}],"question":"Fig or Lime?"}]}` {
		t.Fatalf("the question was told as %v", asked)
	}
	if r := b.ask(map[string]any{"do": "answer", "conversation": "cnv_1", "call": "toolu_other", "answer": map[string]any{"answers": map[string]string{"Fig or Lime?": "Fig"}}}); r["why"] != "no-turn" {
		t.Fatalf("an answer to a call no question waits on was answered %v", r)
	}
	if r := b.ask(map[string]any{"do": "answer", "conversation": "cnv_1", "call": "toolu_ask", "answer": map[string]any{"answers": map[string]string{"Fig or Lime?": "Lime"}}}); r["ok"] != true {
		t.Fatalf("the answer was refused: %v", r)
	}
	if text := b.event("cnv_1", "text", nil); text["delta"] != "Picked: Lime" {
		t.Fatalf("the turn went on as %v", text)
	}
	if end := b.event("cnv_1", "turn.ended", nil); end["outcome"] != "done" {
		args, _ := os.ReadFile(file)
		t.Fatalf("the turn ended as %v\n%s", end, args)
	}
	// The question shows as the card, never as a tool call besides it.
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, f := range b.frames {
		if e, ok := f["event"].(map[string]any); ok && e["kind"] == "tool.started" {
			t.Fatalf("the question was told as a tool call too: %v", e)
		}
	}
}

func TestClaudeCodeCarriesThePersonsOwnInstructions(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude", "AGENTS.md"), []byte("Talk plainly.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a := &ClaudeCode{Env: []string{"HOME=" + home}, System: "Write briefs."}
	args := a.args(Start{ID: "s1"})
	i := slices.Index(args, "--append-system-prompt")
	if i < 0 || !strings.Contains(args[i+1], "Talk plainly.") || strings.Index(args[i+1], "Talk plainly.") > strings.Index(args[i+1], "Write briefs.") {
		t.Fatalf("Claude Code was not given the person's instructions before the template's: %q", args)
	}
	handed := (&ClaudeCode{Env: []string{"HOME=" + home}, System: "The hub's stack.", Handed: true}).args(Start{ID: "s3"})
	if j := slices.Index(handed, "--append-system-prompt"); j < 0 || strings.Contains(handed[j+1], "Talk plainly.") || !strings.Contains(handed[j+1], "The hub's stack.") {
		t.Fatalf("a session the hub handed its stack read an instruction file too: %q", handed)
	}
	if err := os.Symlink("AGENTS.md", filepath.Join(home, ".claude", "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	if linked := strings.Join(a.args(Start{ID: "s6"}), " "); strings.Contains(linked, "Talk plainly.") {
		t.Fatalf("Claude Code reads the person's instructions itself, and was given them again: %s", linked)
	}
	bare := (&ClaudeCode{Env: []string{"HOME=" + t.TempDir()}}).args(Start{ID: "s2"})
	if slices.Contains(bare, "--append-system-prompt") || slices.Contains(bare, "--effort") {
		t.Fatalf("a person with no instructions file and no level was given some: %q", bare)
	}
	thinks := (&ClaudeCode{Env: []string{"HOME=" + t.TempDir()}, Effort: "high"}).args(Start{ID: "s4"})
	if i := slices.Index(thinks, "--effort"); i < 0 || thinks[i+1] != "high" {
		t.Fatalf("the level the person picked did not reach Claude Code: %q", thinks)
	}
	// The hub's word on a conversation comes before the runner's own, on a resume too.
	for _, st := range []Start{{ID: "s5", Model: "sonnet", Effort: "low"}, {ID: "s5", Resume: true, Model: "sonnet", Effort: "low"}} {
		named := strings.Join((&ClaudeCode{Env: []string{"HOME=" + t.TempDir()}, Model: "opus", Effort: "high"}).args(st), " ")
		if !strings.Contains(named, "--model sonnet --effort low") || strings.Contains(named, "opus") {
			t.Fatalf("the hub named sonnet and the session starts with %q", named)
		}
	}
}

// Beside its answer a turn tells what else its session did: the tasks
// the agent set going, a compaction, the usage limits once each time they
// change, and the next thing the person might say, after the turn. Each
// picture a tool handed the agent is put in the runner's folder for them
// and named by where it is there, never by its bytes; one the chat does not
// show is left off. The turn ends at the newest entry of its session.
func TestClaudeCodeTellsWhatTheSessionDidBesideTheTurn(t *testing.T) {
	h, _ := claudeHost(t)
	pictures := filepath.Join(t.TempDir(), "pictures")
	h.Agent.(*ClaudeCode).Pictures = pictures
	b := serve(t, h)
	b.start("cnv_1")
	b.send("cnv_1", "trn_1", "FULL")
	if e := b.event("cnv_1", "task.started", nil); e["task"] != "tk1" || e["description"] != "Count the till" || e["call"] != "toolu_shot" || e["background"] != true {
		t.Fatalf("the task's start was told as %v", e)
	}
	shot := b.event("cnv_1", "tool.ended", nil)
	got, _ := shot["pictures"].([]any)
	if len(got) != 1 {
		t.Fatalf("the tool's pictures were told as %v", shot)
	}
	p := got[0].(map[string]any)
	if p["type"] != "image/png" || p["size"] != float64(len("png-bytes")) || p["data"] != nil || filepath.Dir(p["path"].(string)) != pictures {
		t.Fatalf("the picture was told as %v", p)
	}
	if b, err := os.ReadFile(p["path"].(string)); err != nil || string(b) != "png-bytes" {
		t.Fatalf("the picture is not where it was named: %q %v", b, err)
	}
	if e := b.event("cnv_1", "compacted", nil); e["trigger"] != "auto" || e["before"] != float64(9000) || e["after"] != float64(1200) {
		t.Fatalf("the compaction was told as %v", e)
	}
	if e := b.event("cnv_1", "limits", nil); e["status"] != "allowed_warning" || e["window"] != "five_hour" || e["used"] != 0.9 || e["resetsAt"] != "2026-12-23T04:26:40Z" {
		t.Fatalf("the usage limits were told as %v", e)
	}
	if e := b.event("cnv_1", "task.ended", nil); e["task"] != "tk1" || e["status"] != "completed" || e["summary"] != "Counted." {
		t.Fatalf("the task's end was told as %v", e)
	}
	if e := b.event("cnv_1", "turn.ended", nil); e["point"] != "u-a2" {
		t.Fatalf("the turn ended at %v, not its newest entry", e["point"])
	}
	if e := b.event("cnv_1", "suggestion", nil); e["turn"] != "trn_1" || e["text"] != "Now price it." {
		t.Fatalf("the suggestion was told as %v", e)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	limits := 0
	for _, f := range b.frames {
		if e, ok := f["event"].(map[string]any); ok && e["kind"] == "limits" {
			limits++
		}
	}
	if limits != 1 {
		t.Fatalf("the same limits were told %d times", limits)
	}
}

// Sprout's secret ask waits on its person as a card whose value the agent
// never sees: the call goes on once the hub says it saved it, and is
// turned down when it did not.
func TestClaudeCodeAsksForASecretAndGoesOnOnlyOnceItIsSaved(t *testing.T) {
	h, _ := claudeHost(t)
	b := serve(t, h)
	b.start("cnv_1")
	for i, saved := range []bool{true, false} {
		turn := fmt.Sprintf("trn_%d", i+1)
		b.send("cnv_1", turn, "SECRET")
		asked := b.event("cnv_1", "asked", turnOf(turn))
		ask, _ := json.Marshal(asked["ask"])
		if asked["call"] != "toolu_sec" || string(ask) != `{"kind":"secret","label":"The till token","name":"shop/till","reason":"For the till."}` {
			t.Fatalf("the secret ask was told as %v", asked)
		}
		if r := b.ask(map[string]any{"do": "answer", "conversation": "cnv_1", "call": "toolu_sec", "answer": map[string]any{"saved": saved}}); r["ok"] != true {
			t.Fatalf("the answer was refused: %v", r)
		}
		want := map[bool]string{true: "Secret: allow", false: "Secret: The person did not give it. Nothing was stored."}[saved]
		if text := b.event("cnv_1", "text", turnOf(turn)); text["delta"] != want {
			t.Fatalf("saved %v went on as %v", saved, text)
		}
		b.event("cnv_1", "turn.ended", turnOf(turn))
	}
}

// A resume at a point goes on from that entry of its session, and a fork
// goes on from another session's entry under an id of its own.
// A step is one answer with every tool it calls. The step past the limit
// has its tools refused with why, so the turn ends in the agent's own
// words, at its limit, for its person to go on with.
func TestClaudeCodeAtItsStepsWritesWhatItDidBeforeItStops(t *testing.T) {
	h, _ := claudeHost(t)
	b := serve(t, h)
	b.start("cnv_1")
	if r := b.ask(map[string]any{"do": "send", "conversation": "cnv_1", "turn": "trn_1", "message": "msg_1", "words": "STEPS", "limits": map[string]any{"usd": 1, "steps": 3}}); r["ok"] != true {
		t.Fatalf("the send was refused: %v", r)
	}
	text, _ := b.event("cnv_1", "text", turnOf("trn_1"))["delta"].(string)
	if !strings.HasPrefix(text, "deny: It reached its limit of 3 steps for one turn.") {
		t.Fatalf("the agent at its limit was told %q", text)
	}
	if end := b.event("cnv_1", "turn.ended", turnOf("trn_1")); end["outcome"] != "stopped" || end["limit"] != "steps" || end["resumable"] != true {
		t.Fatalf("the turn at its limit ended %v", end)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	calls := 0
	for _, f := range b.frames {
		if e, ok := f["event"].(map[string]any); ok && e["kind"] == "tool.started" {
			calls++
		}
	}
	if calls != 8 {
		t.Fatalf("three steps of two calls, and the refused one, showed %d calls", calls)
	}
}

func TestClaudeCodeResumesAtAPointAndForksAnothersSession(t *testing.T) {
	a := &ClaudeCode{}
	at := strings.Join(a.args(Start{ID: "ses_1", Resume: true, At: "u-9"}), " ")
	if !strings.HasSuffix(at, "--resume ses_1 --resume-session-at u-9") {
		t.Fatalf("a resume at a point runs %s", at)
	}
	fork := strings.Join(a.args(Start{ID: "ses_2", Fork: "ses_1", At: "u-9"}), " ")
	if !strings.HasSuffix(fork, "--resume ses_1 --fork-session --session-id ses_2 --resume-session-at u-9") {
		t.Fatalf("a fork runs %s", fork)
	}
}
