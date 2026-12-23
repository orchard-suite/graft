package host

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// The test binary stands in for Claude Code when GRAFT_FAKE_CLAUDE names a
// file: it writes its arguments there, and answers each user message it
// reads as Claude Code 2.1.332 does in stream-json with partial messages
// and replayed user messages. A message that says SLOW writes until it is
// interrupted, or until a message written into it with priority next cuts
// in, which it takes up in the same turn, or lets go when it says DROP; TOOL calls a tool; TODO writes its list; WAKE is answered
// again later, by itself; DIE ends the process. ASK asks whether Bash may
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
	fmt.Fprintf(f, "args: %s\n", strings.Join(os.Args[1:], " "))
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
		emit(map[string]any{"type": "assistant", "parent_tool_use_id": nil, "message": map[string]any{"content": content}})
	}
	cost := 0.0
	result := func(subtype, terminal string, isError bool) {
		cost += 0.25
		emit(map[string]any{"type": "result", "subtype": subtype, "is_error": isError, "terminal_reason": terminal, "total_cost_usd": cost,
			"usage":      map[string]any{"input_tokens": 3, "output_tokens": 5, "cache_read_input_tokens": 7, "cache_creation_input_tokens": 11},
			"modelUsage": map[string]any{"claude-sonnet-5-5": map[string]any{"outputTokens": 5}, "claude-haiku-5-5": map[string]any{"outputTokens": 1}}})
	}
	// A turn begins with its init; a message is said back before the model
	// is called for it.
	begin := func(replay map[string]any) {
		emit(map[string]any{"type": "system", "subtype": "init", "model": "claude-sonnet-5-5"})
		if replay != nil {
			replay["isReplay"] = true
			emit(replay)
		}
		stream(map[string]any{"type": "message_start"})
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
				stream(map[string]any{"type": "message_start"})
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
		Env: append(os.Environ(), "HOME="+dir, "GRAFT_FAKE_CLAUDE="+file)}}, file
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
	if e := b.event("cnv_1", "session.ended", nil); e["why"] != "exited" || e["error"] != "it broke" {
		t.Fatalf("the session ended as %v", e)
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
	bare := (&ClaudeCode{Env: []string{"HOME=" + t.TempDir()}}).args(Start{ID: "s2"})
	if slices.Contains(bare, "--append-system-prompt") || slices.Contains(bare, "--effort") {
		t.Fatalf("a person with no instructions file and no level was given some: %q", bare)
	}
	thinks := (&ClaudeCode{Env: []string{"HOME=" + t.TempDir()}, Effort: "high"}).args(Start{ID: "s4"})
	if i := slices.Index(thinks, "--effort"); i < 0 || thinks[i+1] != "high" {
		t.Fatalf("the level the person picked did not reach Claude Code: %q", thinks)
	}
}
