package desk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/seal"
	"github.com/orchard-suite/graft/internal/signin"
	"github.com/orchard-suite/graft/internal/store"
	"github.com/orchard-suite/graft/internal/vantage"
)

// product is a stand-in for a product that judges each person by a pass.
type product struct {
	mu    sync.Mutex
	calls []string
	// runs are the run and run kind each call named, or " " for neither.
	runs []string
	// headers and bodies are what each call sent.
	headers []http.Header
	bodies  []string
	// speaks is the MCP protocol version the product answers an
	// initialize with, and the only one it takes on a call; empty, it
	// answers an initialize as any other call. inits counts them.
	speaks string
	inits  int
	// url is where the product listens.
	url string
}

func (p *product) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Mcp-Method") == "initialize" {
		p.mu.Lock()
		p.inits++
		p.mu.Unlock()
		if p.speaks != "" {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":0,\"result\":{\"protocolVersion\":%q}}\n\n", p.speaks)
			return
		}
		// A product that is no MCP server answers as it does any call.
		fmt.Fprint(w, `{"files":["plan.docx"]}`)
		return
	}
	p.mu.Lock()
	p.calls = append(p.calls, r.Method+" "+r.URL.RequestURI()+" "+r.Header.Get("Authorization"))
	p.runs = append(p.runs, r.Header.Get(vantage.RunHeader)+" "+r.Header.Get(vantage.RunKindHeader))
	p.headers = append(p.headers, r.Header.Clone())
	raw, _ := io.ReadAll(r.Body)
	p.bodies = append(p.bodies, string(raw))
	p.mu.Unlock()
	if p.speaks != "" && r.Header.Get("Mcp-Method") != "" && r.Header.Get("MCP-Protocol-Version") != p.speaks {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprintf(w, `{"jsonrpc":"2.0","error":{"code":-32000,"message":"Bad Request: Unsupported protocol version: %s"},"id":null}`, r.Header.Get("MCP-Protocol-Version"))
		return
	}
	if strings.HasSuffix(r.URL.Path, "/report") {
		// The hub keeps a fenced run's report and answers its page.
		fmt.Fprint(w, `{"url":"https://hub.example.com/w/user-restricted/goals-run"}`)
		return
	}
	fmt.Fprint(w, `{"files":["plan.docx"]}`)
}

// gateFixture is the brief writer with a tool that acts as the person, a
// sign-in provider in memory, and a seal of a key file.
func gateFixture(t *testing.T) (*fixture, *signin.Fake, *product) {
	t.Helper()
	fx, _ := workFixture(t, true)
	p := &product{}
	srv := httptest.NewTLSServer(p)
	t.Cleanup(srv.Close)
	p.url = srv.URL
	src := strings.Replace(briefWriter, "tools:\n", "identity: agent-writer\ntools:\n- { id: files, authority: person, product: "+srv.URL+", scopes: [Files.Read.All], paths: [/v1.0/me/drive/], description: Reads your files. }\n", 1)
	tmpl, err := program.ParseTemplate([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	fx.d.prog.Agents = []*program.Template{tmpl}
	key := filepath.Join(t.TempDir(), "seal")
	if err := os.WriteFile(key, []byte(strings.Repeat("ab", 32)), 0o600); err != nil {
		t.Fatal(err)
	}
	sealer, err := seal.FromFile(key)
	if err != nil {
		t.Fatal(err)
	}
	provider := &signin.Fake{}
	fx.d.signin, fx.d.sealer, fx.d.products = provider, sealer, srv.Client()
	return fx, provider, p
}

func TestAToolActsAsThePersonOnlyAfterTheyConsentOnceAndOnlyWithinItsReach(t *testing.T) {
	fx, provider, p := gateFixture(t)
	ctx := context.Background()
	var answers []*ToolResult
	fx.rt.work = func(dir, prompt string) error {
		answers = append(answers, fx.agentCalls(dir, "files", map[string]any{"path": "/v1.0/me/drive/root/children"}))
		writeEvidence(t, dir, workOut{Lines: []workLine{{Line: 1, Kind: "yes"}}, Left: []string{"more"}})
		return nil
	}
	key, r := fx.hand("lead@example.com")
	r = fx.work(r)
	if answers[0].State != "waiting" || !r.Work.Consent || len(p.calls) != 0 {
		t.Fatalf("before consent: %+v consent %v product calls %v", answers[0], r.Work.Consent, p.calls)
	}
	asked := fx.vantage.Item(key).Asked
	if !strings.Contains(asked[len(asked)-1], "next time you open the hub") || strings.Contains(asked[len(asked)-1], "graft.example.com") {
		t.Fatalf("the item asks %q", asked)
	}
	// Somebody else cannot answer the pass asked for the person.
	u, err := fx.d.ConsentURL(ctx, Ask{Person: "lead@example.com", Template: "brief-writer", Back: ""})
	if err != nil {
		t.Fatal(err)
	}
	q, _ := url.Parse(u)
	state := q.Query().Get("state")
	if q.Query().Get("agent") != "agent-writer" || q.Query().Get("redirect_uri") != "https://graft.example.com/api/consent/callback" {
		t.Fatalf("consent url %s", u)
	}
	if _, err := fx.d.Consented(ctx, state, "code:other@example.com"); err == nil {
		t.Fatal("someone else answered the person's consent")
	}
	u, _ = fx.d.ConsentURL(ctx, Ask{Person: "lead@example.com", Template: "brief-writer", Back: ""})
	q, _ = url.Parse(u)
	if _, err := fx.d.Consented(ctx, q.Query().Get("state"), "code:other@example.com"); err == nil {
		t.Fatal("a consent signed in at the provider as someone else was taken")
	}
	u, _ = fx.d.ConsentURL(ctx, Ask{Person: "lead@example.com", Template: "brief-writer", Back: ""})
	q, _ = url.Parse(u)
	if c, err := fx.d.Consented(ctx, q.Query().Get("state"), "code:lead@example.com"); err != nil || c.Template != "brief-writer" {
		t.Fatalf("consented: %+v %v", c, err)
	}
	sealed, err := fx.st.Grant(ctx, "lead@example.com")
	if err != nil || sealed == nil || strings.Contains(sealed.Data+sealed.Wrap, "refresh") {
		t.Fatalf("the grant is not kept sealed: %+v %v", sealed, err)
	}
	if r = fx.reread(r); r.State != store.StateWorking || r.Work.Consent {
		t.Fatalf("after consent the run is %s, consent %v", r.State, r.Work.Consent)
	}
	r = fx.work(r)
	last := answers[len(answers)-1]
	if last.State != "succeeded" || !strings.Contains(last.Text, "plan.docx") || len(p.calls) != 1 || !strings.Contains(p.calls[0], " Bearer pass-") ||
		!strings.HasPrefix(p.calls[0], "GET /v1.0/me/drive/root/children") {
		t.Fatalf("the call as the person: %+v %v", last, p.calls)
	}
	if want := "agent-writer|lead@example.com|"; len(provider.Passes) != 1 || !strings.HasPrefix(provider.Passes[0], want) || !strings.HasSuffix(provider.Passes[0], "|Files.Read.All") {
		t.Fatalf("passes %v", provider.Passes)
	}
	// The renewed grant is sealed again in its place.
	again, _ := fx.st.Grant(ctx, "lead@example.com")
	if again.Data == sealed.Data {
		t.Error("the renewed grant was not kept")
	}
}

func TestTheGateHoldsACallAsThePersonToTheToolsReach(t *testing.T) {
	fx, _, p := gateFixture(t)
	tool := fx.d.prog.Agents[0].Tool("files")
	for name, inputs := range map[string]map[string]any{
		"a path it does not reach": {"path": "/v1.0/users/ceo@example.com/drive/"},
		"a path that climbs out":   {"path": "/v1.0/me/drive/../../users/"},
		"a change by a reader":     {"path": "/v1.0/me/drive/x", "method": "DELETE"},
		"a query in the path":      {"path": "/v1.0/me/drive/?$top=1"},
	} {
		if _, _, _, _, why := toolCall(tool, inputs); why == "" {
			t.Errorf("%s: let through", name)
		}
	}
	if m, at, q, _, why := toolCall(tool, map[string]any{"path": "/v1.0/me/drive/root", "query": map[string]any{"$top": 5}}); why != "" || m != "GET" || at != "/v1.0/me/drive/root" || q.Encode() != "%24top=5" {
		t.Errorf("a read in reach: %s %s %s %s", m, at, q.Encode(), why)
	}
	if len(p.calls) != 0 {
		t.Error("a refused call reached the product")
	}
}

func TestACallFromTheHandleSendsItsTextQueryAndBodyAsTheyAre(t *testing.T) {
	fx, _, _ := gateFixture(t)
	tool := *fx.d.prog.Agents[0].Tool("files")
	tool.Changes = true
	// graft tool call passes every input as text.
	m, at, q, raw, why := toolCall(&tool, map[string]any{"method": "POST", "path": "/v1.0/me/drive/root", "query": "$top=5&a=b c", "body": `{"value": 40, "note": "Four signed."}`})
	if why != "" || m != "POST" || at != "/v1.0/me/drive/root" || q.Encode() != "%24top=5&a=b+c" {
		t.Fatalf("call: %s %s %s %s", m, at, q.Encode(), why)
	}
	if string(raw) != `{"value": 40, "note": "Four signed."}` {
		t.Errorf("body %s", raw)
	}
	if _, _, _, _, why := toolCall(&tool, map[string]any{"method": "POST", "path": "/v1.0/me/drive/root", "body": "value=40"}); !strings.Contains(why, "body is JSON") {
		t.Errorf("a body that is not JSON: %q", why)
	}
}

func TestTheGateRefusesAQueryThatIsNotNameValuePairs(t *testing.T) {
	fx, _, p := gateFixture(t)
	tool := fx.d.prog.Agents[0].Tool("files")
	for query, want := range map[string]string{
		`{"address":"a b"}`:         "query is name=value pairs joined by &; send address=a+b",
		` {"top": 5, "skip": 10}`:   "query is name=value pairs joined by &; send skip=10&top=5",
		`{"filter": {"name": "x"}}`: queryRefusal,
		`["address", "a"]`:          queryRefusal,
		"address":                   queryRefusal,
		"top=5&address":             queryRefusal,
	} {
		_, _, _, _, why := toolCall(tool, map[string]any{"path": "/v1.0/me/drive/root", "query": query})
		if why != want {
			t.Errorf("query %q: refused with %q, want %q", query, why, want)
		}
	}
	if _, _, q, _, why := toolCall(tool, map[string]any{"path": "/v1.0/me/drive/root", "query": "address=a%20b&flag="}); why != "" || q.Get("address") != "a b" || !q.Has("flag") {
		t.Errorf("pairs refused: %q %v", why, q)
	}
	if len(p.calls) != 0 {
		t.Error("a refused call reached the product")
	}
}

func TestAGrantTakenBackAtTheProviderAsksForConsentAgain(t *testing.T) {
	fx, provider, _ := gateFixture(t)
	ctx := context.Background()
	u, _ := fx.d.ConsentURL(ctx, Ask{Person: "lead@example.com", Template: "brief-writer", Back: ""})
	q, _ := url.Parse(u)
	if _, err := fx.d.Consented(ctx, q.Query().Get("state"), "code:lead@example.com"); err != nil {
		t.Fatal(err)
	}
	provider.Revoke("lead@example.com")
	var got *ToolResult
	fx.rt.work = func(dir, prompt string) error {
		got = fx.agentCalls(dir, "files", map[string]any{"path": "/v1.0/me/drive/"})
		writeEvidence(t, dir, workOut{Lines: []workLine{{Line: 1, Kind: "yes"}}, Left: []string{"waits"}})
		return nil
	}
	_, r := fx.hand("lead@example.com")
	r = fx.work(r)
	if got.State != "waiting" || !r.Work.Consent {
		t.Fatalf("%+v consent %v", got, r.Work.Consent)
	}
	if g, _ := fx.st.Grant(ctx, "lead@example.com"); g != nil {
		t.Fatal("a grant taken back is still kept")
	}
}

func TestAnAgentTheOrganizationHasNotGrantedKeepsThePersonsGrant(t *testing.T) {
	fx, provider, p := gateFixture(t)
	ctx := context.Background()
	u, _ := fx.d.ConsentURL(ctx, Ask{Person: "lead@example.com", Template: "brief-writer", Back: ""})
	q, _ := url.Parse(u)
	if _, err := fx.d.Consented(ctx, q.Query().Get("state"), "code:lead@example.com"); err != nil {
		t.Fatal(err)
	}
	provider.Withheld = map[string]bool{"agent-writer": true}
	var got *ToolResult
	fx.rt.work = func(dir, prompt string) error {
		got = fx.agentCalls(dir, "files", map[string]any{"path": "/v1.0/me/drive/"})
		writeEvidence(t, dir, workOut{Lines: []workLine{{Line: 1, Kind: "yes"}}, Left: []string{"refused"}})
		return nil
	}
	_, r := fx.hand("lead@example.com")
	r = fx.work(r)
	if got.State != "refused" || !strings.Contains(got.Text, "An admin grants them") || r.Work.Consent {
		t.Fatalf("%+v consent %v", got, r.Work.Consent)
	}
	if g, _ := fx.st.Grant(ctx, "lead@example.com"); g == nil {
		t.Fatal("the person's grant was dropped for the agent's missing scopes")
	}
	if len(p.calls) != 0 {
		t.Error("a call with no pass reached the product")
	}
}

// personCall calls the gate's files tool as the person, once they have
// consented, with the tool allowed to change things.
func personCall(t *testing.T, inputs map[string]any) (*ToolResult, *product) {
	t.Helper()
	res, p := personCalls(t, "", inputs)
	return res[0], p
}

// personCalls makes each call in turn to a product that speaks the MCP
// version speaks, or answers none when it is empty.
func personCalls(t *testing.T, speaks string, calls ...map[string]any) ([]*ToolResult, *product) {
	t.Helper()
	fx, _, p := gateFixture(t)
	p.speaks = speaks
	ctx := context.Background()
	u, _ := fx.d.ConsentURL(ctx, Ask{Person: "lead@example.com", Template: "brief-writer", Back: ""})
	q, _ := url.Parse(u)
	if _, err := fx.d.Consented(ctx, q.Query().Get("state"), "code:lead@example.com"); err != nil {
		t.Fatal(err)
	}
	tmpl := fx.d.prog.Agents[0]
	tool := tmpl.Tool("files")
	tool.Changes = true
	var out []*ToolResult
	for _, inputs := range calls {
		res, why, err := fx.d.callAsPerson(ctx, &store.Request{ID: "r1", Person: "lead@example.com"}, tmpl, tool, inputs)
		if err != nil || why != "" {
			t.Fatalf("call: %v %s", err, why)
		}
		out = append(out, res)
	}
	if len(p.calls) != len(calls) {
		t.Fatalf("product calls %v", p.calls)
	}
	return out, p
}

func TestTheGateSpeaksTheMCPVersionTheServerSaysAndAsksItOnce(t *testing.T) {
	list := map[string]any{"method": "POST", "path": "/v1.0/me/drive/mcp", "body": `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`}
	res, p := personCalls(t, "2025-11-25", list, list)
	for i, r := range res {
		if r.State != "succeeded" {
			t.Fatalf("call %d: %+v", i, r)
		}
		if v := p.headers[i].Get("MCP-Protocol-Version"); v != "2025-11-25" {
			t.Errorf("call %d sent version %q", i, v)
		}
	}
	if !strings.Contains(p.bodies[0], `"io.modelcontextprotocol/protocolVersion":"2025-11-25"`) {
		t.Errorf("body %s", p.bodies[0])
	}
	if p.inits != 1 {
		t.Errorf("the server was asked its version %d times", p.inits)
	}
}

func TestTheGateAsksAgainAfterAServerRefusesItsVersion(t *testing.T) {
	fx, _, p := gateFixture(t)
	p.speaks = "2025-11-25"
	fx.d.mcpVersions[p.url+"/v1.0/me/drive/mcp"] = "2026-07-28"
	ctx := context.Background()
	u, _ := fx.d.ConsentURL(ctx, Ask{Person: "lead@example.com", Template: "brief-writer", Back: ""})
	q, _ := url.Parse(u)
	if _, err := fx.d.Consented(ctx, q.Query().Get("state"), "code:lead@example.com"); err != nil {
		t.Fatal(err)
	}
	tmpl := fx.d.prog.Agents[0]
	tool := tmpl.Tool("files")
	tool.Changes = true
	list := map[string]any{"method": "POST", "path": "/v1.0/me/drive/mcp", "body": `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`}
	first, _, _ := fx.d.callAsPerson(ctx, &store.Request{ID: "r1", Person: "lead@example.com"}, tmpl, tool, list)
	second, _, _ := fx.d.callAsPerson(ctx, &store.Request{ID: "r1", Person: "lead@example.com"}, tmpl, tool, list)
	if first.State != "failed" || second.State != "succeeded" || p.inits != 1 {
		t.Errorf("first %s, second %s, asked %d times", first.State, second.State, p.inits)
	}
}

func TestAToolThatReachesOnePathIsCalledThereWhenTheAgentNamesNone(t *testing.T) {
	res, p := personCall(t, map[string]any{"method": "GET"})
	if res.State != "succeeded" || !strings.HasPrefix(p.calls[0], "GET /v1.0/me/drive/ ") {
		t.Errorf("%+v %v", res, p.calls)
	}
}

func TestTheGateSetsTheMCPHeadersAnMCPRequestsBodySays(t *testing.T) {
	res, p := personCall(t, map[string]any{"method": "POST", "path": "/v1.0/me/drive/mcp",
		"body": `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_messages","arguments":{"top":5}}}`})
	if res.State != "succeeded" {
		t.Fatalf("answer %+v", res)
	}
	h := p.headers[0]
	if h.Get("MCP-Protocol-Version") != "2026-07-28" || h.Get("Mcp-Method") != "tools/call" || h.Get("Mcp-Name") != "list_messages" {
		t.Errorf("headers %v", h)
	}
	if !strings.Contains(h.Get("Accept"), "text/event-stream") {
		t.Errorf("accept %q", h.Get("Accept"))
	}
	// The body names the version the header says, and keeps the rest.
	var sent struct {
		Method string
		Params struct {
			Name      string
			Arguments map[string]any
			Meta      map[string]string `json:"_meta"`
		}
	}
	if err := json.Unmarshal([]byte(p.bodies[0]), &sent); err != nil {
		t.Fatal(err)
	}
	if sent.Params.Meta["io.modelcontextprotocol/protocolVersion"] != "2026-07-28" || sent.Params.Name != "list_messages" || sent.Params.Arguments["top"] != float64(5) {
		t.Errorf("body %s", p.bodies[0])
	}
}

func TestTheGateKeepsAnMCPRequestsOwnVersionAndEncodesANameThatIsNotASCII(t *testing.T) {
	body := `{"jsonrpc":"2.0","id":2,"method":"resources/read","params":{"uri":"file:///Notizen/Größe.md","_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`
	_, p := personCall(t, map[string]any{"method": "POST", "path": "/v1.0/me/drive/mcp", "body": body})
	h := p.headers[0]
	if want := "=?base64?ZmlsZTovLy9Ob3RpemVuL0dyw7bDn2UubWQ=?="; h.Get("Mcp-Name") != want {
		t.Errorf("name %q, want %q", h.Get("Mcp-Name"), want)
	}
	if h.Get("Mcp-Method") != "resources/read" || h.Get("MCP-Protocol-Version") != "2026-07-28" {
		t.Errorf("headers %v", h)
	}
	if p.bodies[0] != body {
		t.Errorf("a body that names its version was changed: %s", p.bodies[0])
	}
	if mcpHeaderValue("send_mail") != "send_mail" || mcpHeaderValue(" x") == " x" {
		t.Error("plain ASCII is sent as it is, and only that")
	}
}

func TestTheGateSendsARestBodyWithNoMCPHeaders(t *testing.T) {
	body := `{"value": 40, "method": "card"}`
	_, p := personCall(t, map[string]any{"method": "POST", "path": "/v1.0/me/drive/root", "body": body})
	h := p.headers[0]
	for _, k := range []string{"MCP-Protocol-Version", "Mcp-Method", "Mcp-Name"} {
		if h.Get(k) != "" {
			t.Errorf("%s: %q", k, h.Get(k))
		}
	}
	if h.Get("Accept") != "application/json" || p.bodies[0] != body {
		t.Errorf("accept %q body %s", h.Get("Accept"), p.bodies[0])
	}
}

func TestAPersonToolTellsTheAgentGraftSetsTheMCPHeaders(t *testing.T) {
	fx, _, _ := gateFixture(t)
	if b := fx.d.prog.Agents[0].Tool("files").Brief(); !strings.Contains(b, "Reads your files.") || !strings.Contains(b, "Graft sets the MCP headers") {
		t.Errorf("brief %q", b)
	}
}

func TestAPassIsFiledUnderWhoTheProviderSignedInAndNeverForAnother(t *testing.T) {
	fx, _, _ := gateFixture(t)
	ctx := context.Background()
	pass := func(a Ask, who string) error {
		u, err := fx.d.ConsentURL(ctx, a)
		if err != nil {
			t.Fatal(err)
		}
		q, _ := url.Parse(u)
		if got := q.Query().Get("prompt"); (got == "none") != a.Silent {
			t.Fatalf("silent %v asks the provider for prompt %q", a.Silent, got)
		}
		_, err = fx.d.Consented(ctx, q.Query().Get("state"), "code:"+who)
		return err
	}
	// An admin's browser on a pass the hub asked for someone else keeps
	// nothing, for either of them.
	if err := pass(Ask{Person: "Member@example.com", Silent: true}, "admin@example.com"); !errors.Is(err, ErrConsentRefused) {
		t.Fatalf("a pass for one person taken by another: %v", err)
	}
	for _, who := range []string{"member@example.com", "admin@example.com"} {
		if held, err := fx.d.Holds(ctx, who); err != nil || held {
			t.Fatalf("%s held %v %v", who, held, err)
		}
	}
	// The pass the hub asked for the person, in their own browser.
	if err := pass(Ask{Person: "Member@example.com", Silent: true}, "member@example.com"); err != nil {
		t.Fatal(err)
	}
	// A pass that names nobody is filed under who signed in.
	if err := pass(Ask{}, "Lead@Example.com"); err != nil {
		t.Fatal(err)
	}
	for who, want := range map[string]bool{"MEMBER@example.com": true, "lead@example.com": true, "admin@example.com": false} {
		if held, err := fx.d.Holds(ctx, who); err != nil || held != want {
			t.Errorf("%s held %v %v, want %v", who, held, err, want)
		}
	}
}

func TestAStatelessMCPServerIsAskedItsVersionOnce(t *testing.T) {
	list := map[string]any{"method": "POST", "path": "/v1.0/me/drive/mcp", "body": `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`}
	res, p := personCalls(t, "", list, list)
	for i, r := range res {
		if r.State != "succeeded" || p.headers[i].Get("MCP-Protocol-Version") != mcpVersion {
			t.Errorf("call %d: %s, version %q", i, r.State, p.headers[i].Get("MCP-Protocol-Version"))
		}
	}
	if p.inits != 1 {
		t.Errorf("a server that names no version was asked %d times", p.inits)
	}
}
