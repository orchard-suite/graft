package host

import (
	"encoding/json"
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
		`{"type":"provider-turn.updated","payload":{"runId":"run1","model":"claude-opus-5-5","turnTokenUsage":{"inputTokens":100,"outputTokens":5,"cachedInputTokens":60,"cacheCreationTokens":30}}}`,
		`{"type":"run.updated","payload":{"id":"run1","status":"completed"}}`,
		// The same end, told twice, ends the turn once.
		`{"type":"run.updated","payload":{"id":"run1","status":"completed"}}`,
	)
	want := []string{"turn.started", "thinking", "tool.started", "tool.ended", "text", "text", "turn.ended"}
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
	end := got[6].(TurnEnded)
	if end.Outcome != Done || end.Model != "claude-opus-5-5" || end.Tokens != (Tokens{Input: 10, Output: 5, CacheRead: 60, CacheWrite: 30}) {
		t.Errorf("the turn ended as %+v", end)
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

func TestT3CodeOnlyARunThatEndedDoneClosesItsThread(t *testing.T) {
	for _, c := range []struct{ status, settles string }{{"completed", "run1"}, {"interrupted", ""}, {"failed", ""}} {
		r := &t3Reader{now: time.Now, output: func(string) string { return "" }}
		r.begin("trn_1", "msg_1", "m1")
		t3Events(t, r, `{"type":"run.created","payload":{"id":"run1","status":"running","userMessageId":"m1"}}`)
		end := `{"type":"run.updated","payload":{"id":"run1","status":"` + c.status + `"}}`
		var ev t3Event
		_ = json.Unmarshal([]byte(end), &ev)
		if got := finished(ev, r.take(ev)); got != c.settles {
			t.Errorf("a run that ended %s closed %q, and %q was expected: a stopped or failed run stays in its person's sight", c.status, got, c.settles)
		}
	}
	// A run the reader never followed is not its to close.
	r := &t3Reader{now: time.Now, output: func(string) string { return "" }}
	var ev t3Event
	_ = json.Unmarshal([]byte(`{"type":"run.updated","payload":{"id":"old","status":"completed"}}`), &ev)
	if got := finished(ev, r.take(ev)); got != "" {
		t.Errorf("a run from before the reader began closed its thread (%q)", got)
	}
}
