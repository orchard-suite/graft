package desk

import (
	"context"
	"fmt"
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
}

func (p *product) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	p.calls = append(p.calls, r.Method+" "+r.URL.RequestURI()+" "+r.Header.Get("Authorization"))
	p.runs = append(p.runs, r.Header.Get(vantage.RunHeader)+" "+r.Header.Get(vantage.RunKindHeader))
	p.mu.Unlock()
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
	if !strings.Contains(asked[len(asked)-1], "https://graft.example.com/api/consent/brief-writer") {
		t.Fatalf("the item asks %q", asked)
	}
	// Somebody else cannot answer the consent asked of the person.
	u, err := fx.d.ConsentURL(ctx, "lead@example.com", "brief-writer", "")
	if err != nil {
		t.Fatal(err)
	}
	q, _ := url.Parse(u)
	state := q.Query().Get("state")
	if q.Query().Get("agent") != "agent-writer" || q.Query().Get("redirect_uri") != "https://graft.example.com/api/consent/callback" {
		t.Fatalf("consent url %s", u)
	}
	if _, err := fx.d.Consented(ctx, "other@example.com", state, "code:other@example.com"); err == nil {
		t.Fatal("someone else answered the person's consent")
	}
	u, _ = fx.d.ConsentURL(ctx, "lead@example.com", "brief-writer", "")
	q, _ = url.Parse(u)
	if _, err := fx.d.Consented(ctx, "lead@example.com", q.Query().Get("state"), "code:other@example.com"); err == nil {
		t.Fatal("a consent signed in at the provider as someone else was taken")
	}
	u, _ = fx.d.ConsentURL(ctx, "lead@example.com", "brief-writer", "")
	q, _ = url.Parse(u)
	if c, err := fx.d.Consented(ctx, "lead@example.com", q.Query().Get("state"), "code:lead@example.com"); err != nil || c.Template != "brief-writer" {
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

func TestAGrantTakenBackAtTheProviderAsksForConsentAgain(t *testing.T) {
	fx, provider, _ := gateFixture(t)
	ctx := context.Background()
	u, _ := fx.d.ConsentURL(ctx, "lead@example.com", "brief-writer", "")
	q, _ := url.Parse(u)
	if _, err := fx.d.Consented(ctx, "lead@example.com", q.Query().Get("state"), "code:lead@example.com"); err != nil {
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
