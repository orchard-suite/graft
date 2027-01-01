package desk

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/orchard-suite/graft/internal/annals"
	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/store"
	"github.com/orchard-suite/graft/internal/vantage"
)

// servedFixture is the gate fixture whose files tool is served, with the
// person's consent kept.
func servedFixture(t *testing.T) (*fixture, *product) {
	t.Helper()
	fx, _, p := gateFixture(t)
	tool := fx.d.prog.Agents[0].Tool("files")
	tool.Serve = &program.Serve{URL: "FILES_URL", Token: "FILES_TOKEN"}
	ctx := context.Background()
	u, _ := fx.d.ConsentURL(ctx, Ask{Person: "lead@example.com", Template: "brief-writer"})
	q, _ := url.Parse(u)
	if _, err := fx.d.Consented(ctx, q.Query().Get("state"), "code:lead@example.com"); err != nil {
		t.Fatal(err)
	}
	return fx, p
}

// hostOn holds a conversation for lead@example.com on the brief writer,
// as the shared host does once its start was taken, and answers its session.
func hostOn(fx *fixture, id string, job *store.Job) string {
	hold(fx, &hosted{id: id, person: "lead@example.com", template: fx.d.prog.Agents[0], job: job, box: &Box{}})
	return hostedSession + id
}

func TestAConversationIsToldWhereItsServedToolIsAndTheGateLendsItThePersonsPass(t *testing.T) {
	fx, p := servedFixture(t)
	ctx := context.Background()
	served := fx.d.servedOn(fx.d.prog.Agents[0], "s3cret")
	env, servers := served.Env, served.MCP
	if env["FILES_URL"] != ServedURL(fx.d.cfg.HandleURL, "files") || env["FILES_TOKEN"] != "s3cret" {
		t.Fatalf("the agent was told %v", env)
	}
	// Claude Code reaches it as an MCP server, never as text to call by hand.
	if s := servers["files"]; s.URL != strings.TrimRight(fx.d.cfg.HandleURL, "/")+"/mcp/files" || s.Headers["Authorization"] != "Bearer s3cret" {
		t.Fatalf("its MCP server is %+v", s)
	}
	session := hostOn(fx, "c1", nil)
	lent, err := fx.d.Lend(ctx, session, "files", "GET", "/v1.0/me/drive/root", "top=2")
	if err != nil || lent.Target.String() != p.url+"/v1.0/me/drive/root?top=2" || !strings.HasPrefix(lent.Header.Get("Authorization"), "Bearer ") {
		t.Fatalf("lent %+v %v", lent, err)
	}
	if run := lent.Header.Get(vantage.RunHeader); run != "" {
		t.Fatalf("a product that is not the hub was told a run: %q", run)
	}
	// A pass is lent again while it has life left, and traded anew before a product that trades it on would refuse it as nearly over.
	first, now := lent.Header.Get("Authorization"), fx.d.now
	for _, at := range []struct {
		in    time.Duration
		again bool
	}{{45 * time.Minute, true}, {54 * time.Minute, false}} {
		fx.d.now = func() time.Time { return now().Add(at.in) }
		if lent, err := fx.d.Lend(ctx, session, "files", "GET", "/v1.0/me/drive/root", ""); err != nil || (lent.Header.Get("Authorization") == first) != at.again {
			t.Fatalf("after %s the same pass was lent: want %v, %v", at.in, at.again, err)
		}
	}
	fx.d.now = now
	// On the hub, a person's conversation is one run across its turns, so a wait it asked for wakes it, and its claim is its own, after it resumes.
	fx.d.cfg.VantageURL = p.url
	if lent, err := fx.d.Lend(ctx, session, "files", "GET", "/v1.0/me/drive/root", ""); err != nil || lent.Header.Get(vantage.RunHeader) != session {
		t.Fatalf("the hub was not told the conversation's run: %v %v", lent, err)
	}
	fx.d.cfg.VantageURL = ""
	_, refused := fx.d.Lend(ctx, session, "files", "GET", "/v1.0/me/mail", "")
	var f *Refusal
	if !errors.As(refused, &f) || f.Status != http.StatusForbidden {
		t.Fatalf("a path outside the tool's paths: %v", refused)
	}
	if _, other := fx.d.Lend(ctx, session, "nope", "GET", "/", ""); !errors.Is(other, ErrNotServed) {
		t.Fatalf("a tool the template does not hold: %v", other)
	}
	if _, err := fx.d.Lend(ctx, "r1", "files", "GET", "/v1.0/me/drive/root", ""); !errors.Is(err, ErrNoHandle) {
		t.Fatalf("a session no conversation holds: %v", err)
	}
	// The gate's MCP server makes the call the agent asks for, and answers a refusal as words.
	got, err := fx.d.CallServed(ctx, session, "files", map[string]any{"path": "/v1.0/me/drive/root", "query": map[string]any{"top": "2"}})
	if err != nil || got.Error || !strings.HasPrefix(got.Text, "200 ") {
		t.Fatalf("a served call: %+v %v", got, err)
	}
	if no, _ := fx.d.CallServed(ctx, session, "files", map[string]any{"path": "/v1.0/me/mail"}); !no.Error {
		t.Fatalf("a path outside the tool's paths answered %+v", no)
	}
	// An agent writes an address whole, its query on the path: it is the same call, and a part named after # stays in its value.
	for _, args := range []map[string]any{
		{"path": "/v1.0/me/drive/root?address=SHOP-1#card&top=2"},
		{"path": "/v1.0/me/drive/root?address=SHOP-1#card", "query": map[string]any{"top": "2"}},
	} {
		if got, err := fx.d.CallServed(ctx, session, "files", args); err != nil || got.Error {
			t.Fatalf("a query on the path: %+v %v", got, err)
		}
		if call := p.calls[len(p.calls)-1]; !strings.HasPrefix(call, "GET /v1.0/me/drive/root?address=SHOP-1%23card&top=2 ") {
			t.Fatalf("a query on the path arrived as %s", call)
		}
	}
	if two, _ := fx.d.CallServed(ctx, session, "files", map[string]any{"path": "/v1.0/me/drive/root?top=1", "query": map[string]any{"top": "2"}}); !two.Error {
		t.Fatalf("one name with two values answered %+v", two)
	}
	// A JSON-RPC body to a product that is an MCP server carries the MCP headers its gateway checks.
	fx.d.prog.Agents[0].Tool("files").Changes = true
	session = hostOn(fx, "c2", nil)
	rpc, err := fx.d.CallServed(ctx, session, "files", map[string]any{"method": "POST", "path": "/v1.0/me/drive/mcp",
		"body": map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "search_emails", "arguments": map[string]any{}}}})
	if err != nil || rpc.Error {
		t.Fatalf("an MCP call: %+v %v", rpc, err)
	}
	h := p.headers[len(p.headers)-1]
	if h.Get("MCP-Protocol-Version") == "" || h.Get("Mcp-Method") != "tools/call" || h.Get("Mcp-Name") != "search_emails" || !strings.HasPrefix(h.Get("Authorization"), "Bearer ") {
		t.Fatalf("an MCP call went with %v", h)
	}
	if h.Get("Idempotency-Key") != "" {
		t.Fatalf("a product that is not the hub was sent the hub's key: %v", h)
	}
	// The hub takes no write without a key, and an agent has no headers to set: the gate gives each write its own.
	fx.d.cfg.VantageURL = p.url
	keys := map[string]bool{}
	for range 2 {
		if _, err := fx.d.CallServed(ctx, session, "files", map[string]any{"method": "POST", "path": "/v1.0/me/drive/notes", "body": map[string]any{"text": "hi"}}); err != nil {
			t.Fatal(err)
		}
		keys[p.headers[len(p.headers)-1].Get("Idempotency-Key")] = true
	}
	if len(keys) != 2 || keys[""] {
		t.Fatalf("two writes to the hub carried the keys %v", keys)
	}
}

func TestAToolWhoseProductIsAnMCPServerIsReachedThroughTheGateAtItsPath(t *testing.T) {
	fx, _ := servedFixture(t)
	tool := fx.d.prog.Agents[0].Tool("files")
	tool.MCP, tool.Paths = true, []string{"/mcp"}
	servers := fx.d.servedOn(fx.d.prog.Agents[0], "s3cret").MCP
	if servers["files"].URL != ServedURL(fx.d.cfg.HandleURL, "files")+"/mcp" {
		t.Fatalf("its MCP server is %+v", servers["files"])
	}
}

func TestAToolsTimeoutReachesItsServerItsCardAndALiveSessionsCaller(t *testing.T) {
	fx, _ := servedFixture(t)
	tmpl := fx.d.prog.Agents[0]
	tool := tmpl.Tool("files")
	tool.Card = &program.Card{Label: "Files", Limit: "7m"}
	for call, want := range map[time.Duration]int64{0: 300000, 10 * time.Minute: 600000} {
		tool.Timeout = call
		if got := fx.d.servedOn(tmpl, "s3cret").MCP["files"].TimeoutMs; got != want {
			t.Errorf("a tool with timeout %s waits %d ms, want %d", call, got, want)
		}
		id := fmt.Sprintf("t%d", want)
		fx.d.CardFeed(context.Background(), hostOn(fx, id, nil), "files", "toolu_1", nil).Close()
		if facts := told(t, fx, id, "toolu_1", 1); len(facts) != 1 || facts[0].Card.Cap != want {
			t.Errorf("a tool with timeout %s told its card %+v", call, facts)
		}
		// The hub waits as it chooses where the tool names no timeout.
		if got := templateTools(tmpl).Tools[0].TimeoutMs; got != call.Milliseconds() {
			t.Errorf("a tool with timeout %s tells a live session's caller %d ms", call, got)
		}
	}
}

func TestOnlyAJobsConversationIsLentItsAgentAtTheHub(t *testing.T) {
	fx, _ := servedFixture(t)
	tool := fx.d.prog.Agents[0].Tool("files")
	tool.Authority, tool.Product, tool.Scopes, tool.Paths = program.AsHub, "", nil, []string{"/items"}
	_, refused := fx.d.Lend(context.Background(), hostOn(fx, "c1", nil), "files", "GET", "/api/v1/items", "")
	var f *Refusal
	if !errors.As(refused, &f) || !strings.Contains(f.Why, "workspace job") {
		t.Fatalf("a person's own conversation lent the template's agent: %v", refused)
	}
}

// Annals keeps one event for each key, so each call a conversation makes
// is its own record: a second call is never dropped as a repeat of the first.
func TestEachServedCallIsItsOwnRecordInAnnals(t *testing.T) {
	fx, _ := servedFixture(t)
	log := &heard{}
	srv := httptest.NewServer(log)
	t.Cleanup(srv.Close)
	fx.d.annals = annals.New(srv.URL, "annals-token", "ion", slog.New(slog.NewTextHandler(io.Discard, nil)))
	session := hostOn(fx, "c1", nil)
	for range 2 {
		if _, err := fx.d.Lend(context.Background(), session, "files", "GET", "/v1.0/me/drive/root", ""); err != nil {
			t.Fatal(err)
		}
	}
	keys := map[string]bool{}
	for _, e := range log.events {
		var ev struct {
			Key    string `json:"event_key"`
			Action struct {
				Verb string `json:"verb"`
			} `json:"action"`
		}
		if json.Unmarshal([]byte(e), &ev) == nil && ev.Action.Verb == "conversation.tool_called" {
			keys[ev.Key] = true
		}
	}
	if len(keys) != 2 {
		t.Fatalf("two calls made %d distinct records: %v", len(keys), log.events)
	}
}

// A tool whose product is an MCP server is heard in Annals only when the
// agent calls a tool through it, never for the client's handshake or its
// tool list.
func TestAnMCPToolIsRecordedOnlyWhenTheAgentCallsATool(t *testing.T) {
	fx, _ := servedFixture(t)
	tool := fx.d.prog.Agents[0].Tool("files")
	tool.MCP, tool.Paths, tool.Tools = true, []string{"/mcp"}, []string{"search"}
	log := &heard{}
	srv := httptest.NewServer(log)
	t.Cleanup(srv.Close)
	fx.d.annals = annals.New(srv.URL, "annals-token", "ion", slog.New(slog.NewTextHandler(io.Discard, nil)))
	session := hostOn(fx, "c1", nil)
	ctx := context.Background()
	for _, rpc := range []RPC{{Method: "notifications/initialized"}, {Method: "initialize"}, {Method: "tools/list"}, {Method: "tools/call", Name: "search"}} {
		rpc.Whole = true
		if _, err := fx.d.Lend(WithRPC(ctx, rpc), session, "files", "POST", "/mcp", ""); err != nil {
			t.Fatal(err)
		}
	}
	var called []string
	for _, e := range log.events {
		if strings.Contains(e, `"verb":"conversation.tool_called"`) {
			called = append(called, e)
		}
	}
	if len(called) != 1 || !strings.Contains(called[0], `"mcp_tool":"search"`) {
		t.Fatalf("Annals heard %d tool calls, want the one tools/call: %v", len(called), called)
	}
}

// A served act that waits must never reach the product before its person
// sends it, must go once, and only as the card showed it (GRF-2014).
func TestAConversationsActThatWaitsGoesOnlyOnItsPersonsSendAndOnlyAsHeld(t *testing.T) {
	fx, p := servedFixture(t)
	ctx := context.Background()
	tmpl := fx.d.prog.Agents[0]
	tmpl.Tool("files").Changes = true
	tmpl.WaitsFor = []string{"files"}
	session := hostOn(fx, "c1", nil)
	calls := func() int { p.mu.Lock(); defer p.mu.Unlock(); return len(p.calls) }

	// A read of a tool that waits is no act, and goes at once.
	if got, err := fx.d.CallServed(ctx, session, "files", map[string]any{"path": "/v1.0/me/drive/root"}); err != nil || got.Error {
		t.Fatalf("a read: %+v %v", got, err)
	}
	before := calls()
	act := map[string]any{"method": "POST", "path": "/v1.0/me/drive/root/children", "body": map[string]any{"name": "plan.md", "size": 12}}
	got, err := fx.d.CallServed(ctx, session, "files", act)
	if err != nil || got.Error || got.Text != heldText || calls() != before {
		t.Fatalf("an act that waits answered %+v %v, and the product heard %d calls", got, err, calls()-before)
	}
	held := fx.vantage.HeldActs("c1")
	if len(held) != 1 || held[0].Tool != "files" || held[0].Act == "" {
		t.Fatalf("the hub was told %+v", held)
	}
	// The hub keeps the inputs as JSON and hands them back as JSON.
	raw, _ := json.Marshal(held[0].Inputs)
	var back map[string]any
	_ = json.Unmarshal(raw, &back)

	fx.vantage.PutShared(vantage.Shared{ID: "c1", Person: "lead@example.com", Open: true, Apps: map[string]string{"files": "read"}})
	if _, err := fx.d.SendHeld(ctx, "c1", held[0].Act, "lead@example.com", back); !isRefused(err) || calls() != before {
		t.Fatalf("an act of a tool an admin holds back since: %v", err)
	}
	fx.vantage.PutShared(vantage.Shared{ID: "c1", Person: "lead@example.com", Open: true})

	other := plain(back)
	other["path"] = "/v1.0/me/drive/root/children/x"
	if _, err := fx.d.SendHeld(ctx, "c1", held[0].Act, "lead@example.com", other); !isRefused(err) || calls() != before {
		t.Fatalf("other inputs than the card showed: %v", err)
	}
	if _, err := fx.d.SendHeld(ctx, "c1", held[0].Act, "someone@example.com", back); !isRefused(err) || calls() != before {
		t.Fatalf("another person's send: %v", err)
	}
	res, err := fx.d.SendHeld(ctx, "c1", held[0].Act, "Lead@example.com", back)
	if err != nil || res.State != "succeeded" || calls() != before+1 || !strings.Contains(p.bodies[len(p.bodies)-1], "plan.md") {
		t.Fatalf("the person's send: %+v %v", res, err)
	}
	if _, err := fx.d.SendHeld(ctx, "c1", held[0].Act, "lead@example.com", back); !isRefused(err) || calls() != before+1 {
		t.Fatalf("a second send of one act: %v", err)
	}

	// Cancel forgets an act, so it can never be sent.
	if _, err := fx.d.CallServed(ctx, session, "files", act); err != nil {
		t.Fatal(err)
	}
	again := fx.vantage.HeldActs("c1")[1]
	if err := fx.d.CancelHeld(ctx, "c1", again.Act, "lead@example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.d.SendHeld(ctx, "c1", again.Act, "lead@example.com", back); !isRefused(err) || calls() != before+1 {
		t.Fatalf("a cancelled act sent: %v", err)
	}

	// A job has nobody to send it, so its act is refused, never held.
	job := hostOn(fx, "c2", &store.Job{Install: "i1", Run: "r1"})
	if got, _ := fx.d.CallServed(ctx, job, "files", act); !got.Error || len(fx.vantage.HeldActs("c2")) != 0 || calls() != before+1 {
		t.Fatalf("a job's act answered %+v", got)
	}
}

// An MCP server answers a tool that failed with a 200: a sent card must
// say it failed, never that it went.
func TestASentActReadsAsWhatItsMCPToolSaid(t *testing.T) {
	for _, c := range []struct {
		raw, kind, text string
		failed          bool
	}{
		{`{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"posted 17"}]}}`, "application/json", "posted 17", false},
		{"event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":2,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"no such chat\"}],\"isError\":true}}\n\n", "text/event-stream", "no such chat", true},
		{`{"jsonrpc":"2.0","id":2,"error":{"code":-32602,"message":"bad chat_id"}}`, "application/json", "The server refused the call: bad chat_id", true},
		{`<html>sign in</html>`, "text/html", "", true},
	} {
		if !toolsCall(&program.TemplateTool{}, map[string]any{"body": map[string]any{"jsonrpc": "2.0", "method": "tools/call"}}) {
			t.Fatal("a tools/call an agent sent through a tool that is no MCP server is not read as one")
		}
		got := toolAnswer(ServedAnswer{Text: "200 OK\n" + c.raw, raw: []byte(c.raw), kind: c.kind})
		if got.Error != c.failed || (c.text != "" && got.Text != c.text) {
			t.Errorf("%s read as %+v", c.raw, got)
		}
	}
}

func isRefused(err error) bool {
	var refused ErrLiveRefused
	return errors.As(err, &refused)
}

// A cluster is told to kubectl as a context on the gate, under the
// session's secret, and is no MCP server; Claude Code's own fetch is
// denied where the gate serves the public web.
func TestAClusterIsAContextInTheSandboxsKubeconfig(t *testing.T) {
	fx, _ := servedFixture(t)
	tmpl := fx.d.prog.Agents[0]
	tmpl.Tool("files").Serve = &program.Serve{Kubeconfig: "prod"}
	tmpl.Tools = append(tmpl.Tools, program.TemplateTool{ID: "web", Authority: program.AsPublic, Serve: &program.Serve{}})
	served := fx.d.servedOn(tmpl, "s3cret")
	var config struct {
		Current  string `yaml:"current-context"`
		Clusters []struct {
			Name    string `yaml:"name"`
			Cluster struct {
				Server string `yaml:"server"`
			} `yaml:"cluster"`
		} `yaml:"clusters"`
		Users []struct {
			User struct {
				Token string `yaml:"token"`
			} `yaml:"user"`
		} `yaml:"users"`
	}
	if err := yaml.Unmarshal([]byte(served.Kubeconfig), &config); err != nil {
		t.Fatal(err)
	}
	if config.Current != "prod" || len(config.Clusters) != 1 || config.Clusters[0].Cluster.Server != ServedURL(fx.d.cfg.HandleURL, "files") || config.Users[0].User.Token != "s3cret" {
		t.Fatalf("the kubeconfig is %s", served.Kubeconfig)
	}
	if _, ok := served.MCP["files"]; ok {
		t.Fatal("a cluster was told to Claude Code as an MCP server")
	}
	if s := served.MCP["web"]; s.URL != strings.TrimRight(fx.d.cfg.HandleURL, "/")+"/mcp/web" || !slices.Equal(served.Deny, []string{"WebFetch"}) {
		t.Fatalf("the public web is %+v, denied %v", s, served.Deny)
	}
}

// A product its own authority signs is trusted for its tool's calls
// alone, and by no other.
func TestAToolsOwnAuthorityIsTrustedForItsCallsAlone(t *testing.T) {
	fx, p := servedFixture(t)
	ctx := context.Background()
	conn, err := tls.Dial("tcp", strings.TrimPrefix(p.url, "https://"), &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatal(err)
	}
	cert := conn.ConnectionState().PeerCertificates[0]
	_ = conn.Close()
	fx.d.products = &http.Client{}
	session := hostOn(fx, "c1", nil)
	call := map[string]any{"path": "/v1.0/me/drive/root"}
	if got, err := fx.d.CallServed(ctx, session, "files", call); err != nil || !got.Error {
		t.Fatalf("a product no trusted authority signs answered: %+v %v", got, err)
	}
	fx.d.prog.Agents[0].Tool("files").CA = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw}))
	// A session holds its template as it opened: the next one holds the CA.
	session = hostOn(fx, "c2", nil)
	if got, err := fx.d.CallServed(ctx, session, "files", call); err != nil || got.Error {
		t.Fatalf("a product its tool's authority signs: %+v %v", got, err)
	}
	lent, err := fx.d.Lend(ctx, session, "files", "GET", "/v1.0/me/drive/root", "")
	if err != nil || lent.Transport == nil {
		t.Fatalf("lent %+v %v", lent, err)
	}
}

// hold holds h on the shared host as a start that was taken does: here,
// and in the store under a session of its own, where every copy's gate
// reads what it lends.
func hold(fx *fixture, h *hosted) {
	ctx := context.Background()
	session := HashSecret("secret-of-" + h.id)
	if err := fx.d.store.OpenSession(ctx, session, hostedSession+h.id, time.Now().Add(time.Hour)); err != nil {
		panic(err)
	}
	if err := fx.d.keepGateView(ctx, h, session); err != nil {
		panic(err)
	}
	fx.d.mu.Lock()
	fx.d.hosted[h.id] = h
	fx.d.mu.Unlock()
}
