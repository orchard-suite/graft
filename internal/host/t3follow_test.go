package host

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// t3Stand is a stand-in for T3 Code's server with one thread. It hands the
// thread whole to whoever subscribes, as T3 Code does to a reader that was
// away, and each change of it after.
type t3Stand struct {
	t    *testing.T
	home string
	srv  *httptest.Server

	mu     sync.Mutex
	seq    int
	thread string
	// works is the folder the thread works in, once it has one.
	works string
	runs  []map[string]any
	items []map[string]any
	sent  []string
	list  map[string]any
	// did is each command T3 Code was given, by its type. deaf has it take
	// none, as while it starts.
	did []string
	// models is the model each message moved its thread to, nil for none.
	models []any
	follow map[*websocket.Conn][2]string
}

func newT3Stand(t *testing.T) *t3Stand {
	f := &t3Stand{t: t, home: t.TempDir(), seq: 10, list: map[string]any{"status": "idle"}, follow: map[*websocket.Conn][2]string{}}
	for name, words := range map[string]string{"bin/t3": "#!/bin/sh\necho a-session\n", "userdata/environment-id": "env-here\n"} {
		file := filepath.Join(f.home, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(words), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	f.up()
	t.Cleanup(f.down)
	return f
}

func (f *t3Stand) up() {
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	b, _ := json.Marshal(map[string]string{"origin": f.srv.URL})
	if err := os.WriteFile(filepath.Join(f.home, "userdata", "server-runtime.json"), b, 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *t3Stand) down() {
	f.mu.Lock()
	for c := range f.follow {
		_ = c.CloseNow()
	}
	f.follow = map[*websocket.Conn][2]string{}
	f.mu.Unlock()
	f.srv.Close()
}

func (f *t3Stand) say(c *websocket.Conn, id string, value any) {
	b, _ := json.Marshal(map[string]any{"_tag": "Chunk", "requestId": id, "values": []any{value}})
	_ = c.Write(f.t.Context(), websocket.MessageText, b)
}

func (f *t3Stand) serve(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = conn.CloseNow() }()
	for {
		_, b, err := conn.Read(r.Context())
		if err != nil {
			return
		}
		var ask struct {
			Tag     string         `json:"tag"`
			ID      string         `json:"id"`
			Payload map[string]any `json:"payload"`
		}
		_ = json.Unmarshal(b, &ask)
		if ask.Tag == "" {
			continue
		}
		f.mu.Lock()
		on := f.follow[conn]
		var answer any = map[string]any{}
		switch ask.Tag {
		case "orchestration.subscribeShell":
			on[0], answer = ask.ID, nil
			f.follow[conn] = on
			f.say(conn, ask.ID, map[string]any{"kind": "snapshot", "snapshot": map[string]any{"threads": []any{f.listed()}}})
		case "orchestration.subscribeThread":
			on[1], answer = ask.ID, nil
			f.follow[conn] = on
			messages := []map[string]string{}
			for _, m := range f.sent {
				messages = append(messages, map[string]string{"id": m})
			}
			f.say(conn, ask.ID, map[string]any{"kind": "snapshot", "snapshotSequence": f.seq, "projection": map[string]any{"runs": f.runs, "turnItems": f.items, "messages": messages}})
		case "orchestration.getThreadProjection":
			answer = map[string]any{"thread": map[string]any{"worktreePath": f.works}}
		case "orchestration.launchThread":
			f.thread, _ = ask.Payload["threadId"].(string)
		case "orchestration.dispatchCommand":
			kind, _ := ask.Payload["type"].(string)
			f.did = append(f.did, kind)
			if id, ok := ask.Payload["messageId"].(string); ok {
				f.sent, f.models = append(f.sent, id), append(f.models, ask.Payload["modelSelection"])
			}
		case "server.getConfig":
			answer = map[string]any{"settings": map[string]any{"defaultModelSelection": map[string]string{"instanceId": "claude", "model": "claude-opus-5-5"}},
				"providers": []any{map[string]any{"instanceId": "claude", "enabled": true, "models": []any{map[string]any{"slug": "claude-opus-5-5"}, map[string]any{"slug": "claude-sonnet-5-5"}}}}}
		}
		if answer != nil {
			b, _ := json.Marshal(map[string]any{"_tag": "Exit", "requestId": ask.ID, "exit": map[string]any{"_tag": "Success", "value": answer}})
			_ = conn.Write(r.Context(), websocket.MessageText, b)
		}
		f.mu.Unlock()
	}
}

func (f *t3Stand) listed() map[string]any {
	l := map[string]any{"id": f.thread, "updatedAt": fmt.Sprintf("2026-01-02T10:00:%02dZ", f.seq%60)}
	for k, v := range f.list {
		l[k] = v
	}
	return l
}

// lists changes what T3 Code's list says of the thread.
func (f *t3Stand) lists(l map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.list = l
	for c, on := range f.follow {
		if on[0] != "" {
			f.say(c, on[0], map[string]any{"kind": "thread-updated", "thread": f.listed()})
		}
	}
}

func (f *t3Stand) event(kind string, payload map[string]any) {
	f.seq++
	for c, on := range f.follow {
		if on[1] != "" {
			f.say(c, on[1], map[string]any{"kind": "event", "sequence": f.seq, "event": map[string]any{"type": kind, "payload": payload}})
		}
	}
}

// run puts run number n in a state; the first is made for the last message
// sent, any other for a notice of T3 Code's own.
func (f *t3Stand) run(n int, status string) {
	// The runner answers the hub's send before its message is here.
	f.until("message", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.sent) > 0
	})
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.runs) < n {
		message := "notice"
		if n == 1 {
			message = f.sent[len(f.sent)-1]
		}
		f.runs = append(f.runs, map[string]any{"id": fmt.Sprintf("run%d", n), "ordinal": n, "userMessageId": message, "status": status})
		f.event("run.created", f.runs[n-1])
		return
	}
	f.runs[n-1]["status"] = status
	f.event("run.updated", f.runs[n-1])
}

// item puts an item in a run, in place of the one with its id.
func (f *t3Stand) item(n int, id string, more map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	it := map[string]any{"id": id, "runId": fmt.Sprintf("run%d", n)}
	for k, v := range more {
		it[k] = v
	}
	if at := slices.IndexFunc(f.items, func(i map[string]any) bool { return i["id"] == id }); at >= 0 {
		it["ordinal"], f.items[at] = f.items[at]["ordinal"], it
	} else {
		it["ordinal"] = len(f.items) + 1
		f.items = append(f.items, it)
	}
	f.event("turn-item.updated", it)
}

func (f *t3Stand) words(n int, id, text string) {
	f.item(n, id, map[string]any{"type": "assistant_message", "status": "running", "text": text})
}

func (f *t3Stand) had(command string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, d := range f.did {
		if d == command {
			n++
		}
	}
	return n
}

func (f *t3Stand) until(what string, is func() bool) {
	f.t.Helper()
	for end := time.Now().Add(10 * time.Second); !is(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			f.t.Fatalf("no %s came", what)
		}
	}
}

// runner is a runner on this machine, with what the last one kept.
func (f *t3Stand) runner(dir string) *Host {
	return &Host{Person: ada, Kept: &Kept{Dir: dir}, Agent: &T3Code{Home: f.home, Binary: filepath.Join(f.home, "bin", "t3")}}
}

// said is all the words a conversation was told, and every kind of event.
func (b *bench) said(conversation string) (words string, told []string, places []int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, f := range b.frames {
		if e, ok := f["event"].(map[string]any); ok && f["conversation"] == conversation {
			if e["kind"] == "text" {
				words += e["delta"].(string)
			}
			told, places = append(told, e["kind"].(string)), append(places, int(f["n"].(float64)))
		}
	}
	return words, told, places
}

const agentTask = "node:agent"

var agentAtWork = map[string]any{"status": "completed", "latestRunId": "run1", "latestRunCompletedAt": "2026-01-02T10:00:00Z", "pendingBackgroundTasks": []any{map[string]string{"taskId": agentTask, "description": "Count the plums"}}}

func agentItem(status string) map[string]any {
	return map[string]any{"type": "subagent", "status": status, "origin": "app_owned", "subagentId": agentTask, "prompt": "Count the plums", "remoteChild": map[string]string{"environmentId": "env-there", "threadId": "mcp:agent"}}
}

// A runner that ends mid-turn, by a new release, a restart, or its
// machine's shutdown, takes nothing with it: the next one tells the rest
// of the turn, the agent it left at work, and the turn its result begins.
func TestT3CodeChatOutlivesItsRunner(t *testing.T) {
	f, dir := newT3Stand(t), t.TempDir()
	h := f.runner(dir)
	h.Work = time.Millisecond
	first := serve(t, h)
	first.start("c1")
	first.send("c1", "trn_1", "Count the plums")
	f.run(1, "running")
	f.words(1, "i1", "Count")
	first.event("c1", "text", nil)
	first.close()

	f.words(1, "i1", "Counting")
	f.item(1, "i2", agentItem("running"))
	f.lists(agentAtWork)
	f.run(1, "completed")

	next := f.runner(dir)
	next.Idle, next.Work = 20*time.Millisecond, 20*time.Millisecond
	second := serve(t, next)
	hello := second.wait("hello", func(f map[string]any) bool { return f["hello"] != nil })
	if holds, _ := hello["holds"].([]any); len(holds) != 1 || holds[0] != "c1" {
		t.Fatalf("the next runner said hello with %v, and it holds c1", hello)
	}
	if end := second.event("c1", "turn.ended", nil); end["turn"] != "trn_1" || end["outcome"] != "done" || end["running"] != true {
		t.Errorf("the turn the last runner left ended as %v", end)
	}
	if task := second.event("c1", "task.started", nil); task["link"] != "t3code://threads/env-there/mcp:agent" {
		t.Errorf("the agent left at work was told as %v, with a link to its own thread", task)
	}
	was, _, placed := first.said("c1")
	words, _, places := second.said("c1")
	if was+words != "Counting" {
		t.Errorf("the answer was told as %q and then %q", was, words)
	}
	if places[0] != placed[len(placed)-1]+1 {
		t.Errorf("the next runner went on from place %d, and the last had told %d", places[0], placed[len(placed)-1])
	}
	// What the hub missed of the last runner is there to ask for.
	if r := second.ask(map[string]any{"do": "stream", "conversation": "c1", "after": placed[len(placed)-1] - 1}); r["ok"] != true || r["gap"] != nil {
		t.Errorf("the last runner's newest event was asked for, and the answer was %v", r)
	}
	// An agent at work has no time limit, and its result is told when it comes.
	time.Sleep(60 * time.Millisecond)
	f.run(2, "running")
	f.item(1, "i2", agentItem("completed"))
	f.words(2, "i3", ", 12 plums")
	f.lists(map[string]any{"status": "completed", "latestRunId": "run2", "latestRunCompletedAt": "2026-01-02T11:00:00Z"})
	f.run(2, "completed")
	second.event("c1", "task.ended", func(e map[string]any) bool { return e["task"] == agentTask && e["status"] == "completed" })
	if end := second.event("c1", "session.ended", nil); end["why"] != "idle" || end["error"] != nil {
		t.Errorf("a chat at rest ended as %v", end)
	}
	if words, _, _ := second.said("c1"); !strings.HasSuffix(words, ", 12 plums") {
		t.Errorf("the turn the agent's result began was told as %q", words)
	}
	if n := f.had("thread.stop"); n != 0 {
		t.Errorf("T3 Code was told to stop the thread %d times, and nobody pressed stop", n)
	}
	if left := (&Kept{Dir: dir}).stood("t3-code"); len(left) != 0 {
		t.Errorf("a chat that ended is still kept as open: %v", left)
	}
}

// T3 Code goes away when it updates itself or its app is closed.
func TestT3CodeChatOutlivesT3CodeItself(t *testing.T) {
	f := newT3Stand(t)
	b := serve(t, f.runner(t.TempDir()))
	b.start("c1")
	b.send("c1", "trn_1", "Count the plums")
	f.run(1, "running")
	b.event("c1", "turn.started", nil)
	f.down()
	f.words(1, "i1", "Counted")
	f.run(1, "interrupted")
	f.lists(map[string]any{"status": "interrupted", "latestRunId": "run1", "latestRunCompletedAt": "2026-01-02T10:00:00Z"})
	f.run(2, "running")
	f.up()
	b.event("c1", "turn.ended", func(e map[string]any) bool { return e["turn"] == "trn_1" && e["outcome"] == "stopped" })
	b.event("c1", "turn.started", func(e map[string]any) bool { return e["turn"] != "trn_1" })
	if _, told, _ := b.said("c1"); slices.Contains(told, "session.ended") {
		t.Errorf("the chat was told as %v, and T3 Code only started again", told)
	}
	// Its person's own stop does stop it.
	b.ask(map[string]any{"do": "stop", "conversation": "c1"})
	f.until("stop", func() bool { return f.had("thread.stop") == 1 })
}

// A runner that was killed wrote nothing as it went. The next one says
// that places are missing, and that a message T3 Code never had failed.
func TestT3CodeChatOutlivesAKilledRunner(t *testing.T) {
	f, dir := newT3Stand(t), t.TempDir()
	k := &Kept{Dir: dir}
	f.thread = "t1"
	stands, _ := json.Marshal(t3Stands{t3Place: t3Place{Sent: &t3Sent{Turn: "trn_1", Message: "msg_1", ID: "m1"}}})
	if err := k.stand(stand{Agent: "t3-code", Conversation: "c1", Session: "t1", N: 7, Sent: "trn_1", SentMessage: "msg_1", Took: []string{"trn_1"}, Done: true, Stands: stands}); err != nil {
		t.Fatal(err)
	}
	b := serve(t, f.runner(dir))
	if end := b.event("c1", "turn.ended", nil); end["turn"] != "trn_1" || end["outcome"] != "failed" {
		t.Errorf("a message T3 Code never had was told as %v", end)
	}
	if r := b.ask(map[string]any{"do": "stream", "conversation": "c1", "after": 9}); r["gap"] != true {
		t.Errorf("events nobody wrote down were asked for, and the answer was %v", r)
	}
	if r := b.send("c1", "trn_1", "Count the plums"); r["ok"] != true || f.had("message.dispatch") != 0 {
		t.Errorf("a turn the last runner took was taken again: %v", r)
	}
	if r := b.send("c1", "trn_2", "Count them again"); r["ok"] != true {
		t.Errorf("the chat took no more messages: %v", r)
	}
	f.until("message", func() bool { return f.had("message.dispatch") == 1 })
}

// The hub names what each turn runs on. The thread is moved only when that
// changes, so a model its person picks in T3 Code itself is not taken back
// at every message, and the next runner knows what the last one was told.
func TestT3CodeMovesToAnotherModel(t *testing.T) {
	f, dir := newT3Stand(t), t.TempDir()
	first := serve(t, f.runner(dir))
	first.ask(map[string]any{"do": "start", "conversation": "c1", "person": ada, "name": "", "model": "claude-sonnet-5-5"})
	n := 0
	send := func(b *bench, runs map[string]any) any {
		t.Helper()
		n++
		turn := fmt.Sprintf("trn_%d", n)
		b.ask(map[string]any{"do": "send", "conversation": "c1", "turn": turn, "message": "msg_" + turn, "words": "Count", "runs": runs})
		f.until("message", func() bool { return f.had("message.dispatch") == n })
		f.mu.Lock()
		message, model := f.sent[n-1], f.models[n-1]
		f.runs = append(f.runs, map[string]any{"id": "run_" + turn, "ordinal": n, "userMessageId": message, "status": "completed"})
		f.event("run.created", f.runs[n-1])
		f.mu.Unlock()
		f.lists(map[string]any{"status": "completed", "latestRunId": "run_" + turn, "latestRunCompletedAt": "2026-01-02T10:00:00Z"})
		b.event("c1", "turn.ended", turnOf(turn))
		return model
	}
	opus := map[string]any{"model": "claude-opus-5-5", "effort": "high"}
	if m := send(first, map[string]any{"model": "claude-sonnet-5-5", "effort": ""}); m != nil {
		t.Errorf("a turn on the model the thread started on moved it to %v", m)
	}
	want := map[string]any{"instanceId": "claude", "model": "claude-opus-5-5", "options": []any{map[string]any{"id": "effort", "value": "high"}}}
	if m := send(first, opus); !reflect.DeepEqual(m, want) {
		t.Errorf("the thread moved to %v, not %v", m, want)
	}
	first.close()
	second := serve(t, f.runner(dir))
	if m := send(second, opus); m != nil {
		t.Errorf("the next runner moved the thread again, to %v", m)
	}
	if m := send(second, map[string]any{"model": "claude-opus-5-5", "effort": ""}); !reflect.DeepEqual(m, map[string]any{"instanceId": "claude", "model": "claude-opus-5-5"}) {
		t.Errorf("a turn with no level of its own moved the thread to %v", m)
	}
}
