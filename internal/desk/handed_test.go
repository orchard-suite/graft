package desk

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/orchard-suite/graft/internal/hub"
	"github.com/orchard-suite/graft/internal/store"
	"github.com/orchard-suite/graft/internal/vantage"
)

// A chat on the shared host takes what the hub hands it beside its words
// (ORC-0063 point 11): the files its person sent go into its work folder,
// and its words say where, with one the hub named outside the
// conversation said missing; what its turn may spend holds at the gate
// from its send on; Sprout's own tools are the hub's, handed on under
// Graft's token; and a picture a tool handed the agent goes to the hub
// before the event that names it, so the line never carries its bytes.
func TestAChatOnTheSharedHostTakesWhatTheHubHandsIt(t *testing.T) {
	fx, boxes := conversationFixture(t)
	line := &sharedLine{down: make(chan string), up: make(chan string, 1000)}
	boxes.work = filepath.Join(t.TempDir(), "work")
	fx.d.line, fx.d.cfg.SharedHost, fx.d.cfg.WorkDir = line, true, boxes.work
	fx.vantage.PutShared(vantage.Shared{ID: "conv-a", Person: "ana@example.com", Open: true, BudgetUSD: 2, Sprout: true, Web: &vantage.Web{On: true, Block: []string{"blocked.example.com"}}})
	fx.vantage.PutShared(vantage.Shared{ID: "conv-c", Person: "ana@example.com", Open: true, BudgetUSD: 2})
	fx.vantage.PutFile("/sprout/shared/conv-a/attachments/f1.txt", []byte("the till counts"))
	fx.vantage.PutFile("/sprout/shared/conv-a/attachments/f3.txt", []byte("last week's counts"))
	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		fx.d.workers.Wait()
	}()
	go fx.d.HostShared(ctx)
	line.heard(t, func(m map[string]any) bool { _, ok := m["hello"]; return ok })
	line.down <- `{"id":"c1","do":"start","conversation":"conv-a","person":"ana@example.com","name":""}`
	started := line.heard(t, re("c1"))
	fx.d.mu.Lock()
	h := fx.d.hosted["conv-a"]
	fx.d.mu.Unlock()

	// Sprout's tools are on the runner's start, at the gate, and the gate hands their calls to the hub.
	boxes.mu.Lock()
	start := boxes.runners[len(boxes.runners)-1]
	boxes.mu.Unlock()
	if s, ok := start.MCP["sprout"]; !ok || !strings.HasSuffix(s.URL, "/sprout/mcp") || !strings.HasPrefix(s.Headers["Authorization"], "Bearer ") {
		t.Fatalf("the chat's runner holds no Sprout tools at the gate: %+v", start.MCP)
	}
	message := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if _, err := fx.d.SproutMCP(ctx, "conversation:conv-a", message); err != nil || !slices.Equal(fx.vantage.SproutCalls("conv-a"), []string{string(message)}) {
		t.Fatalf("a call of Sprout's tools did not reach the hub: %v %q", err, fx.vantage.SproutCalls("conv-a"))
	}
	if _, err := fx.d.SproutMCP(ctx, "conversation:conv-c", message); !errors.Is(err, ErrNoSprout) {
		t.Fatalf("a conversation that holds no Sprout tools reached them: %v", err)
	}

	sent := fx.d.handIn(ctx, h, `{"id":"c2","do":"send","conversation":"conv-a","turn":"t1","message":"m1","words":"Read them.",`+
		`"files":[{"name":"till.txt","type":"text/plain","size":15,"path":"/sprout/shared/conv-a/attachments/f1.txt"},{"name":"till.txt","type":"text/plain","size":18,"path":"/sprout/shared/conv-a/attachments/f3.txt"},{"name":"../other.txt","type":"text/plain","size":3,"path":"/sprout/shared/conv-b/attachments/f2.txt"}],`+
		`"limits":{"usd":0.4,"steps":30}}`)
	var got map[string]any
	if err := json.Unmarshal([]byte(sent), &got); err != nil {
		t.Fatal(err)
	}
	words := got["words"].(string)
	if _, has := got["files"]; has || !strings.HasPrefix(words, "Read them.\n\n") || !strings.Contains(words, "- attachments/m1/till.txt (text/plain, 15 bytes)") ||
		!strings.Contains(words, "- .._other.txt: it did not reach your folder (the hub named it outside this conversation)") || got["limits"] == nil {
		t.Fatalf("the send was handed in as %s", sent)
	}
	if b, err := os.ReadFile(filepath.Join(boxes.work, "attachments", "m1", "till.txt")); err != nil || string(b) != "the till counts" {
		t.Fatalf("the file is not in the work folder: %q %v", b, err)
	}
	// Two files of one name, as two pasted pictures are, both reach the folder.
	if b, err := os.ReadFile(filepath.Join(boxes.work, "attachments", "m1", "till-2.txt")); err != nil || string(b) != "last week's counts" || !strings.Contains(words, "- attachments/m1/till-2.txt (text/plain, 18 bytes)") {
		t.Fatalf("a second file of the same name was lost: %v %q in %s", err, b, words)
	}
	if b, err := fx.st.Budget(ctx, "conversation:conv-a"); err != nil || b == nil || b.USD != 0.4 {
		t.Fatalf("the turn's cost limit is not held at the gate: %+v %v", b, err)
	}

	// A turn moves to the model its person picked, and back to the template's where they pick none.
	for asked, want := range map[string]string{`"runs":{"model":"opus","effort":"high"}`: `"runs":{"model":"opus","effort":"high"}`, `"runs":{"model":"default"}`: `"runs":{"model":"` + h.model + `","effort":""}`} {
		if sent := fx.d.handIn(ctx, h, `{"id":"c9","do":"send","conversation":"conv-a","turn":"t9","message":"m9","words":"Go on.",`+asked+`}`); !strings.Contains(sent, want) {
			t.Fatalf("a send that asked for %s was handed in as %s", asked, sent)
		}
	}

	// A picture goes to the hub, and the event names it there; one outside the sandbox's folder is left off.
	shot := filepath.Join(boxes.work, ".conversation", "runner", "pictures", "abc.png")
	if err := os.MkdirAll(filepath.Dir(shot), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(shot, []byte("png"), 0o644); err != nil {
		t.Fatal(err)
	}
	ended := func(pictures ...vantage.File) string {
		b, _ := json.Marshal(map[string]any{"conversation": "conv-a", "n": 4, "event": map[string]any{"kind": "tool.ended", "call": "k1", "output": "", "error": false, "pictures": pictures}})
		return string(b)
	}
	var shown struct {
		Event struct {
			Pictures []vantage.File `json:"pictures"`
		} `json:"event"`
	}
	_ = json.Unmarshal([]byte(fx.d.shown(ctx, h, ended(vantage.File{Name: "abc.png", Type: "image/png", Size: 3, Path: shot}, vantage.File{Name: "x.png", Type: "image/png", Size: 3, Path: "/etc/passwd"}))), &shown)
	if len(shown.Event.Pictures) != 1 || !strings.HasPrefix(shown.Event.Pictures[0].Path, "/sprout/shared/conv-a/attachments/") {
		t.Fatalf("the pictures were named %+v", shown.Event.Pictures)
	}
	if r, err := fx.vantage.File(ctx, shown.Event.Pictures[0].Path); err != nil {
		t.Fatalf("the hub keeps no picture there: %v", err)
	} else if b, _ := io.ReadAll(r); string(b) != "png" {
		t.Fatalf("the hub keeps %q", b)
	}
	if _, err := os.Stat(shot); !os.IsNotExist(err) {
		t.Fatalf("the picture handed on is still in the sandbox: %v", err)
	}

	// A turn the gate stopped at its cost ends at that limit, for its person to go on with.
	if err := fx.st.SpendBudget(ctx, "conversation:conv-a", "The turn spent what it may."); err != nil {
		t.Fatal(err)
	}
	var end struct {
		Event map[string]any `json:"event"`
	}
	_ = json.Unmarshal([]byte(limited(`{"conversation":"conv-a","n":5,"event":{"kind":"turn.ended","turn":"t1","outcome":"done"}}`, fx.d.spentTurn(ctx, h))), &end)
	if end.Event["outcome"] != "stopped" || end.Event["limit"] != "cost" || end.Event["resumable"] != true || end.Event["error"] != "The turn spent what it may." {
		t.Fatalf("the spent turn ended %v", end.Event)
	}

	// The gate reads the web its person's estate lets Sprout read.
	v, err := fx.d.gateViewOf(ctx, "conv-a")
	if err != nil {
		t.Fatal(err)
	}
	if lets, why := v.web.Lets("www.blocked.example.com"); lets || why != "The organization blocks www.blocked.example.com." {
		t.Fatalf("a blocked site was let through: %v %q", lets, why)
	}
	if lets, _ := v.web.Lets("news.example.org"); !lets {
		t.Fatal("a site no list names was kept off")
	}

	// A copy starts from its source's files as they stand.
	fork, _ := json.Marshal(map[string]any{"id": "c3", "do": "resume", "conversation": "conv-c", "person": "ana@example.com", "name": "", "session": started["session"], "from": map[string]any{"at": "p1", "fork": "conv-a"}})
	line.down <- string(fork)
	line.heard(t, re("c3"))
	if entries := packed(t, fx.vantage, "conv-a"); !slices.Contains(entries, "./attachments/m1/till.txt") {
		t.Fatalf("the source's files were not kept for its copy: %q", entries)
	}
}

func TestTheWebLetsThroughOnlyWhatTheEstateLets(t *testing.T) {
	for _, c := range []struct {
		web  *store.Web
		host string
		lets bool
	}{
		{nil, "anything.example.com", true},
		{&store.Web{On: false}, "example.com", false},
		{&store.Web{On: true, Allow: []string{"example.com"}}, "docs.example.com", true},
		{&store.Web{On: true, Allow: []string{"example.com"}}, "example.org", false},
		{&store.Web{On: true, Allow: []string{"example.com"}, Block: []string{"private.example.com"}}, "private.example.com", false},
		{&store.Web{On: true, Block: []string{"example.com"}}, "notexample.com", true},
	} {
		if lets, _ := c.web.Lets(c.host); lets != c.lets {
			t.Errorf("%+v lets %s: %v, want %v", c.web, c.host, lets, c.lets)
		}
	}
}

// A turn on the shared host costs what the gate counted of its session
// since it began, never the agent's own running total, which carries a
// resumed session's earlier turns: a send marks where its turn starts, its
// end is priced from there, and a turn the agent begins itself after it
// counts from that end. A model the catalog gives no price leaves the
// agent's own count.
func TestASharedTurnCostsWhatTheGateCountedOfItAlone(t *testing.T) {
	fx, boxes := conversationFixture(t)
	line := &sharedLine{down: make(chan string), up: make(chan string, 1000)}
	boxes.work = filepath.Join(t.TempDir(), "work")
	fx.d.line, fx.d.cfg.SharedHost, fx.d.cfg.WorkDir = line, true, boxes.work
	fx.hub.models = map[string]hub.ModelPrice{"claude-sonnet-5-5": sonnet}
	fx.vantage.PutShared(vantage.Shared{ID: "conv-a", Person: "ana@example.com", Open: true, BudgetUSD: 2})
	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		fx.d.workers.Wait()
	}()
	go fx.d.HostShared(ctx)
	line.heard(t, func(m map[string]any) bool { _, ok := m["hello"]; return ok })
	line.down <- `{"id":"c1","do":"resume","conversation":"conv-a","person":"ana@example.com","name":"","session":"ses-1"}`
	line.heard(t, re("c1"))
	fx.d.mu.Lock()
	h := fx.d.hosted["conv-a"]
	fx.d.mu.Unlock()
	count := func(model string, tokens store.Tokens) {
		if err := fx.st.CountCall(ctx, "conversation:conv-a", model, tokens, true); err != nil {
			t.Fatal(err)
		}
	}
	cost := func(line string) float64 {
		var f struct {
			Event struct {
				CostUSD float64 `json:"costUsd"`
			} `json:"event"`
		}
		_ = json.Unmarshal([]byte(line), &f)
		return f.Event.CostUSD
	}
	// The session's earlier turns, which the agent's resumed total carries.
	count("claude-sonnet-5-5", store.Tokens{Input: 2_000_000, Output: 200_000})
	fx.d.handIn(ctx, h, `{"id":"c2","do":"send","conversation":"conv-a","turn":"t1","message":"m1","words":"Once more."}`)
	count("claude-sonnet-5-5", store.Tokens{Input: 100_000, Output: 10_000, CacheRead: 1_000_000})
	end := `{"conversation":"conv-a","n":3,"event":{"kind":"turn.ended","turn":"t1","outcome":"done","costUsd":9.45}}`
	if got := cost(fx.d.costed(ctx, h, end)); math.Abs(got-0.75) > 1e-9 {
		t.Fatalf("the resumed turn cost %v; the gate counted $0.75 of it", got)
	}
	// One held to a cost of its own is told as it nears it, and moves to the
	// bigger budget its send allowed, never the runner's number, counted from
	// where the turn began; then it is told again as it nears that.
	fx.d.handIn(ctx, h, `{"id":"c3","do":"send","conversation":"conv-a","turn":"t2","message":"m2","words":"Again.","limits":{"usd":0.35,"steps":40,"more":{"usd":0.7,"steps":400}}}`)
	told := func(usd float64) bool {
		t.Helper()
		fx.d.nearCost(ctx, h)
		b, err := fx.st.Budget(ctx, "conversation:conv-a")
		if err != nil || b.USD != usd {
			t.Fatalf("the gate holds the turn to %+v, %v; want $%v", b, err, usd)
		}
		return b.Told
	}
	if told(0.35) {
		t.Fatal("a turn that spent nothing was told it nears its cost")
	}
	count("claude-sonnet-5-5", store.Tokens{Output: 20_000})
	if !told(0.35) {
		t.Fatal("a turn four fifths through its cost was not told")
	}
	if got := cost(fx.d.grew(ctx, h, `{"conversation":"conv-a","n":5,"event":{"kind":"turn.grew","turn":"t2","why":"cost","usd":900,"steps":400}}`)); math.Abs(got-0.3) > 1e-9 {
		t.Fatalf("the turn that grew had spent %v; the gate counted $0.30 of it", got)
	}
	if told(0.7) {
		t.Fatal("a turn that grew was told at once that it nears its bigger budget")
	}
	fx.d.grew(ctx, h, `{"conversation":"conv-a","n":5,"event":{"kind":"turn.grew","turn":"t2","why":"cost","usd":900,"steps":400}}`)
	if told(0.7) {
		t.Fatal("a turn grew twice")
	}
	if err := fx.d.Admit(ctx, "conversation:conv-a"); err != nil {
		t.Fatalf("the gate refused a turn within its bigger budget: %v", err)
	}
	if got := cost(fx.d.costed(ctx, h, `{"conversation":"conv-a","n":6,"event":{"kind":"turn.ended","turn":"own_1","outcome":"done","costUsd":10.05}}`)); math.Abs(got-0.3) > 1e-9 {
		t.Fatalf("the agent's own turn cost %v; the gate counted $0.30 of it", got)
	}
	count("claude-unpriced", store.Tokens{Output: 5})
	if got := cost(fx.d.costed(ctx, h, `{"conversation":"conv-a","n":8,"event":{"kind":"turn.ended","turn":"own_2","outcome":"done","costUsd":0.01}}`)); got != 0.01 {
		t.Fatalf("a turn on a model with no price cost %v; it keeps the agent's count", got)
	}
}
