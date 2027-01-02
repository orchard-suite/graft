package host

import (
	"encoding/json"
	"slices"
	"testing"
	"time"
)

// t3Events is a thread's stream as T3 Code 0.1.14 sends it, cut to the
// fields the reader takes.
func t3Events(t *testing.T, r *t3Reader, events ...string) []Event {
	t.Helper()
	var out []Event
	for _, e := range events {
		var ev t3Event
		if err := json.Unmarshal([]byte(e), &ev); err != nil {
			t.Fatalf("a test event is not JSON: %v", err)
		}
		out = append(out, r.take(ev)...)
	}
	return out
}

func kinds(events []Event) []string {
	k := make([]string, 0, len(events))
	for _, e := range events {
		k = append(k, e.kind())
	}
	return k
}

func TestT3CodeRunsAreToldAsTurns(t *testing.T) {
	r := &t3Reader{now: time.Now, output: func(string) string { return "MARCO\n" }}
	r.begin("trn_1", "msg_1", "m1")
	got := t3Events(t, r,
		`{"type":"run.created","payload":{"id":"run1","status":"starting","userMessageId":"m1","modelSelection":{"model":"claude-opus-5-5"}}}`,
		`{"type":"run.updated","payload":{"id":"run1","status":"running","userMessageId":"m1"}}`,
		`{"type":"turn-item.updated","payload":{"id":"i1","runId":"run1","type":"reasoning","status":"running","text":"Thinking"}}`,
		`{"type":"turn-item.updated","payload":{"id":"i2","runId":"run1","type":"command_execution","status":"running","input":"echo MARCO","nativeItemRef":{"nativeId":"toolu_1"}}}`,
		`{"type":"turn-item.updated","payload":{"id":"i2","runId":"run1","type":"command_execution","status":"completed","input":"echo MARCO","outputOmitted":true,"nativeItemRef":{"nativeId":"toolu_1"}}}`,
		`{"type":"turn-item.updated","payload":{"id":"i3","runId":"run1","type":"assistant_message","status":"running","text":"MAR"}}`,
		`{"type":"turn-item.updated","payload":{"id":"i3","runId":"run1","type":"assistant_message","status":"completed","text":"MARCO"}}`,
		// A compaction is told once, when it is over.
		`{"type":"turn-item.updated","payload":{"id":"i4","runId":"run1","type":"compaction","status":"running"}}`,
		`{"type":"turn-item.updated","payload":{"id":"i4","runId":"run1","type":"compaction","status":"completed","beforeTokenCount":232000,"afterTokenCount":19000}}`,
		`{"type":"turn-item.updated","payload":{"id":"i4","runId":"run1","type":"compaction","status":"completed","beforeTokenCount":232000,"afterTokenCount":19000}}`,
		`{"type":"provider-turn.updated","payload":{"runId":"run1","model":"claude-opus-5-5","turnTokenUsage":{"inputTokens":100,"outputTokens":5,"cachedInputTokens":60,"cacheCreationTokens":30},"tokenUsage":{"usedTokens":1000,"promptCacheTtlMs":3600000}}}`,
		`{"type":"run.updated","payload":{"id":"run1","status":"completed"}}`,
		// The same end, told twice, ends the turn once.
		`{"type":"run.updated","payload":{"id":"run1","status":"completed"}}`,
	)
	want := []string{"turn.started", "thinking", "tool.started", "tool.ended", "text", "text", "compacted", "turn.ended"}
	if g := kinds(got); len(g) != len(want) {
		t.Fatalf("the run was told as %v, and %v was expected", g, want)
	}
	for i, k := range kinds(got) {
		if k != want[i] {
			t.Fatalf("the run was told as %v, and %v was expected", kinds(got), want)
		}
	}
	if s := got[0].(TurnStarted); s.Turn != "trn_1" || s.Message != "msg_1" {
		t.Errorf("the run began as turn %s for %s, and the message sent was trn_1's", s.Turn, s.Message)
	}
	if c := got[2].(ToolStarted); c.Name != "Bash" || string(c.Input) != `{"command":"echo MARCO"}` {
		t.Errorf("the call was told as %s %s", c.Name, c.Input)
	}
	if e := got[3].(ToolEnded); e.Call != "toolu_1" || e.Output != "MARCO\n" || e.Error {
		t.Errorf("the call ended as %+v, with T3 Code's own answer read back", e)
	}
	if a, b := got[4].(Text), got[5].(Text); a.Delta+b.Delta != "MARCO" || a.Block != b.Block {
		t.Errorf("the answer was told as %q and %q", a.Delta, b.Delta)
	}
	if c := got[6].(Compacted); c.Before != 232000 || c.After == nil || *c.After != 19000 {
		t.Errorf("the compaction was told as %+v", c)
	}
	end := got[7].(TurnEnded)
	if end.Outcome != Done || end.Model != "claude-opus-5-5" || end.Tokens != (Tokens{Input: 10, Output: 5, CacheRead: 60, CacheWrite: 30}) {
		t.Errorf("the turn ended as %+v", end)
	}
	if end.Context == nil || *end.Context != (Context{Tokens: 1000, CacheMs: 3_600_000}) {
		t.Errorf("the session was told to hold %+v", end.Context)
	}
}

func TestT3CodeCallIsToldWithWhatItAsksFor(t *testing.T) {
	r := &t3Reader{now: time.Now}
	r.begin("trn_1", "msg_1", "m1")
	call := func(id, status, input string) string {
		return `{"type":"turn-item.updated","payload":{"id":"` + id + `","runId":"run1","type":"dynamic_tool","toolName":"find","status":"` + status + `","input":` + input + `,"output":"ok"}}`
	}
	got := t3Events(t, r,
		`{"type":"run.created","payload":{"id":"run1","status":"running","userMessageId":"m1"}}`,
		// Told as it is written: nothing, then one field, then all of it.
		call("i1", "running", `{}`),
		call("i1", "running", `{"q":"plum"}`),
		call("i1", "running", `{"q":"plum","kind":"fruit"}`),
		call("i1", "completed", `{"q":"plum","kind":"fruit"}`),
		// One that asks for nothing is told once it ended.
		call("i2", "running", `{}`),
		call("i2", "completed", `{}`),
	)
	want := []string{"turn.started", "tool.started", "tool.ended", "tool.started", "tool.ended"}
	if g := kinds(got); !slices.Equal(g, want) {
		t.Fatalf("the calls were told as %v, and %v was expected", g, want)
	}
	if s := got[1].(ToolStarted); string(s.Input) != `{"q":"plum"}` {
		t.Errorf("the call began with %s", s.Input)
	}
	if e := got[2].(ToolEnded); string(e.Input) != `{"q":"plum","kind":"fruit"}` {
		t.Errorf("the call ended with the input %s, and its whole input was expected", e.Input)
	}
	if e := got[4].(ToolEnded); e.Input != nil {
		t.Errorf("a call told whole told its input again: %s", e.Input)
	}
}

func TestT3CodeAnswerIsToldOutOfItsWrapping(t *testing.T) {
	for wrapped, want := range map[string]string{
		`[{"type":"text","text":"plum"},{"type":"text","text":"fig"}]`: "plum\nfig",
		// A tool's own list is its answer.
		`[{"type":"fruit","text":"plum"}]`: `[{"type":"fruit","text":"plum"}]`,
	} {
		if got := unwrapped(wrapped); got != want {
			t.Errorf("%s was told as %q, and %q was expected", wrapped, got, want)
		}
	}
}

func TestT3CodeRunTheHubDidNotSendIsTheAgentsOwnTurn(t *testing.T) {
	r := &t3Reader{now: time.Now}
	got := t3Events(t, r,
		// A run that was under way before the reader began is not its to tell.
		`{"type":"run.updated","payload":{"id":"old","status":"completed"}}`,
		`{"type":"run.created","payload":{"id":"run2","status":"starting","userMessageId":"notice"}}`,
		`{"type":"turn-item.updated","payload":{"id":"i1","runId":"run2","type":"assistant_message","status":"completed","text":"WOKE"}}`,
		`{"type":"run.updated","payload":{"id":"run2","status":"interrupted"}}`,
	)
	if len(got) != 3 {
		t.Fatalf("the runs were told as %v", kinds(got))
	}
	s := got[0].(TurnStarted)
	if s.Message != "" || len(s.Turn) <= len(OwnTurn) || s.Turn[:len(OwnTurn)] != OwnTurn {
		t.Errorf("a run the hub never sent began as turn %s for %q", s.Turn, s.Message)
	}
	if end := got[2].(TurnEnded); end.Turn != s.Turn || end.Outcome != Stopped {
		t.Errorf("an interrupted run ended as %+v", end)
	}
}

func TestT3CodeWorkAThreadLeftRunningIsToldUntilItEnds(t *testing.T) {
	a := &T3Code{}
	var told []Event
	s := &t3Session{a: a, current: true, reader: &t3Reader{}, st: Start{ID: "t1", Emit: func(e Event) { told = append(told, e) }}}
	a.list.follow(s, true)
	listed := func(more string) t3Listed {
		var th t3Listed
		if err := json.Unmarshal([]byte(`{"id":"t1","status":"completed","latestRunId":"run1","latestRunCompletedAt":"2026-01-02T10:00:00Z"`+more+`}`), &th); err != nil {
			t.Fatal(err)
		}
		return th
	}
	if _, ok := a.list.at("t1", "run1", time.Millisecond); ok {
		t.Error("the list said a run ended before it was read")
	}
	go a.list.saw(listed(`,"pendingBackgroundTasks":[{"taskId":"b1","description":"make check"}]`))
	if th, ok := a.list.at("t1", "run1", 10*time.Second); !ok || len(th.Background) != 1 {
		t.Fatalf("the end of the run was read as %+v", th)
	}
	s.Left()
	a.list.saw(listed(`,"pendingBackgroundTasks":[]`))
	if got := kinds(told); len(got) != 2 || got[0] != "task.started" || got[1] != "task.ended" {
		t.Errorf("a command the thread left running was told as %v", got)
	}
}

func TestT3CodeOnlyAThreadThatIsThroughCloses(t *testing.T) {
	done := `"status":"completed","latestRunId":"run1","latestRunCompletedAt":"2026-01-02T10:00:00Z","activeRunId":null,"pendingBackgroundTasks":[],"pendingRuntimeRequest":null,"settledOverride":null,"archivedAt":null,"deletedAt":null`
	for _, c := range []struct {
		why, more string
		settles   bool
	}{
		{"its last run ended done", ``, true},
		{"its last run failed", `,"status":"failed"`, false},
		{"its last run was stopped", `,"status":"interrupted"`, false},
		{"a run is under way", `,"activeRunId":"run2"`, false},
		{"work it left running is still under way", `,"pendingBackgroundTasks":[{"taskId":"b1"}]`, false},
		{"it asks its person something", `,"pendingRuntimeRequest":{"id":"q1"}`, false},
		{"it is settled already", `,"settledOverride":"settled"`, false},
		{"its person brought it back after its run ended", `,"unsettledAt":"2026-01-02T11:00:00Z"`, false},
		{"a run ended after its person brought it back", `,"unsettledAt":"2026-01-02T09:00:00Z"`, true},
	} {
		var th t3Listed
		if err := json.Unmarshal([]byte(`{"id":"t1",`+done+c.more+`}`), &th); err != nil {
			t.Fatal(err)
		}
		if got := th.through(); got != c.settles {
			t.Errorf("when %s, the runner said it is through: %v, and %v was expected", c.why, got, c.settles)
		}
	}
}
