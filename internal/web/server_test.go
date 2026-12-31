package web

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/orchard-suite/graft/internal/auth"
	"github.com/orchard-suite/graft/internal/desk"
	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/store"
	"github.com/orchard-suite/graft/internal/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

const file = `
program: acme
forge: { kind: gitlab, url: https://gitlab.example.com }
committer: { email: graft@example.com }
repositories:
- { path: acme/api }
- { path: acme/web }
admins:
- { path: teams, values: [platform] }
`

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

// fakeDesk answers the site as the desk does, from tables the tests set.
type fakeDesk struct {
	counted []countedCall
	st      *store.Store
	// admins are who run the program.
	admins map[string]bool
	// spent are the sessions whose budget is spent, and why.
	spent map[string]string
	// back is where the consent asked last sends the person back, and ask
	// that pass as asked.
	back string
	ask  desk.Ask
	// live is what the desk holds of live sessions.
	live fakeLive
	// tests are the templates whose tests an admin asked to run again.
	tests []string
	// found are the addresses a model's web search found for r1.
	found []string
	// lent are the methods each served call was lent as.
	lent []string
	// product is where a served tool's calls go.
	product string
	// hostTLS is the certificate of the one cloud host files serves.
	hostTLS *tls.Certificate
}

func (f *fakeDesk) Admin(_ context.Context, person string) (bool, error) {
	return f.admins[person], nil
}

// AskTest keeps the ask; the fake knows every template but "nope".
func (f *fakeDesk) AskTest(_ context.Context, name, _ string) error {
	if name == "nope" {
		return desk.ErrNoTests
	}
	f.tests = append(f.tests, name)
	return nil
}

func (f *fakeDesk) SessionAt(_ context.Context, address string) (string, error) {
	if address == "10.0.0.42" {
		return "r1", nil
	}
	return "", desk.ErrNoHandle
}

// Identity answers session r1's secret a stand-in.
func (f *fakeDesk) Identity(_ context.Context, secret, resource, _ string) (desk.IdentityToken, error) {
	if secret != "live-secret" {
		return desk.IdentityToken{}, desk.ErrNoHandle
	}
	return desk.IdentityToken{AccessToken: desk.StandIn(secret, "tenant", resource, time.Unix(2000000000, 0)), Resource: resource, TokenType: "Bearer"}, nil
}

// HostTLS and CloudTool: files serves one host, where the desk holds its
// certificate.
func (f *fakeDesk) HostTLS(host string) *tls.Certificate {
	if host != "management.example.com" {
		return nil
	}
	return f.hostTLS
}

func (f *fakeDesk) CloudTool(_ context.Context, session, host, _ string) (string, error) {
	if session != "r1" || host != "management.example.com" {
		return "", desk.CloudRefusal{Refusal: &desk.Refusal{Status: http.StatusForbidden, Why: "no tool of this conversation reaches " + host}}
	}
	return "files", nil
}

// Lend serves one tool, files, to session r1, which reaches /v1/ alone.
func (f *fakeDesk) CardFeed(context.Context, string, string, string, map[string]any) *desk.Feed {
	return nil
}

func (f *fakeDesk) ServedTool(_ context.Context, session, id string) (*program.TemplateTool, error) {
	if session != "r1" {
		return nil, desk.ErrNoHandle
	}
	if id == "web" {
		return &program.TemplateTool{ID: "web", Description: "Reads public pages.", Authority: program.AsPublic, Serve: &program.Serve{}}, nil
	}
	if id == "lookup" {
		return &program.TemplateTool{ID: "lookup", Description: "Looks up a month's spend.", Authority: program.AsMachine, Action: "acme_lookup", Inputs: map[string]string{"month": "The month, as 2026-12"}, Serve: &program.Serve{URL: "LOOKUP_URL"}}, nil
	}
	if id != "files" {
		return nil, desk.ErrNotServed
	}
	return &program.TemplateTool{ID: "files", Description: "Reads files.", Paths: []string{"/v1/"}, Serve: &program.Serve{URL: "FILES_URL"}}, nil
}

func (f *fakeDesk) SproutMCP(context.Context, string, []byte) ([]byte, error) {
	return nil, desk.ErrNoSprout
}

func (f *fakeDesk) CallServed(ctx context.Context, session, id string, args map[string]any) (desk.ServedAnswer, error) {
	at, _ := args["path"].(string)
	if _, err := f.Lend(ctx, session, id, "GET", at, ""); err != nil {
		return desk.ServedAnswer{Text: err.Error(), Error: true}, nil
	}
	return desk.ServedAnswer{Text: "200 OK\n{}"}, nil
}

// CallServedMachine calls lookup for session r1 as its agent: a month
// the hub refuses is refused, and any other answers what it was asked.
func (f *fakeDesk) CallServedMachine(_ context.Context, session, id string, inputs map[string]any) (*desk.ToolResult, error) {
	switch {
	case session != "r1":
		return nil, desk.ErrNoHandle
	case id != "lookup":
		return nil, desk.ErrNotServed
	case inputs["month"] == "1999-01":
		return &desk.ToolResult{State: "refused", Text: "the agent does not hold the tier"}, nil
	}
	return &desk.ToolResult{State: "succeeded", Text: fmt.Sprintf("spend for %v", inputs["month"])}, nil
}

// FetchPublic fetches for session r1 by its tool web an address its
// search found, and nothing else.
func (f *fakeDesk) FetchPublic(_ context.Context, session, id, address string, offset int) (desk.ServedAnswer, error) {
	if session != "r1" || id != "web" {
		return desk.ServedAnswer{}, desk.ErrNotServed
	}
	if !slices.Contains(f.found, address) {
		return desk.ServedAnswer{Text: "not held", Error: true}, nil
	}
	return desk.ServedAnswer{Text: fmt.Sprintf("%s from %d", address, offset)}, nil
}

func (f *fakeDesk) Found(_ context.Context, session string, urls []string) {
	if session == "r1" {
		f.found = append(f.found, urls...)
	}
}

func (f *fakeDesk) Bridge(context.Context, *desk.Lent, string, desk.RPC, []byte) (desk.Bridged, error) {
	return desk.Bridged{}, nil
}

func (f *fakeDesk) Lend(_ context.Context, session, tool, method, at, query string) (*desk.Lent, error) {
	f.lent = append(f.lent, method)
	if session != "r1" {
		return nil, desk.ErrNoHandle
	}
	if tool == "lookup" {
		return nil, desk.ErrMachineTool
	}
	if tool != "files" {
		return nil, desk.ErrNotServed
	}
	if !strings.HasPrefix(at, "/v1/") {
		return nil, &desk.Refusal{Status: http.StatusForbidden, Why: "files reaches only /v1/"}
	}
	target, _ := url.Parse(f.product + at)
	target.RawQuery = query
	return &desk.Lent{Target: target, Header: http.Header{"Authorization": {"Bearer the-persons-pass"}}}, nil
}

// Forge lends session r1 a fetch or a push of acme/api alone, and tells
// the session its template grants no forge.
func (f *fakeDesk) Forge(_ context.Context, session, repo, method, at, query string) (*desk.Lent, error) {
	switch {
	case session == "seat:seat-turn-1":
		return nil, &desk.Refusal{Status: http.StatusForbidden, Why: "this template grants no forge"}
	case session != "r1":
		return nil, desk.ErrNoHandle
	case repo != "acme/api":
		return nil, &desk.Refusal{Status: http.StatusForbidden, Why: "refused"}
	}
	target, _ := url.Parse(f.product + "/" + repo + ".git" + at)
	target.RawQuery = query
	return &desk.Lent{Target: target, Header: http.Header{"Authorization": {"Basic Zm9yZ2U="}}}, nil
}

func (f *fakeDesk) Sign(context.Context, string, []byte, uint32) ([]byte, error) {
	return nil, desk.ErrNoHandle
}

func (f *fakeDesk) CountCall(_ context.Context, request string, c desk.ModelCall) error {
	f.counted = append(f.counted, countedCall{request, c})
	return nil
}

// Admit refuses a request whose run's budget the test spent.
func (f *fakeDesk) Admit(_ context.Context, request string) error {
	if why := f.spent[request]; why != "" {
		return &desk.ErrSpent{Why: why}
	}
	return nil
}

type countedCall struct {
	request string
	call    desk.ModelCall
}

func (f *fakeDesk) Session(_ context.Context, secret string) (string, error) {
	switch secret {
	case "live-secret":
		return "r1", nil
	case "seat-secret":
		return "seat:seat-turn-1", nil
	}
	return "", desk.ErrNoHandle
}
func (f *fakeDesk) ConsentURL(_ context.Context, a desk.Ask) (string, error) {
	if a.Template != "" && a.Template != "writer" {
		return "", desk.ErrNoTool
	}
	if a.Back != "" && !strings.HasPrefix(a.Back, "https://vantage.example.com/") {
		return "", desk.ErrNoReturn
	}
	f.back, f.ask = a.Back, a
	return "https://signin.example.com/authorize?for=" + a.Person, nil
}
func (f *fakeDesk) Holds(_ context.Context, person string) (bool, error) {
	return person == "user@example.com", nil
}
func (f *fakeDesk) ForgeAPI(_ context.Context, session, _, at, query string) (*desk.Lent, error) {
	if session != "r1" {
		return nil, desk.ErrNoHandle
	}
	target, err := url.Parse(f.product + desk.ForgeAPIPath + at)
	if err != nil {
		return nil, err
	}
	target.RawQuery = query
	return &desk.Lent{Target: target, Header: http.Header{"Authorization": {"Bearer the-persons-pass"}}}, nil
}
func (f *fakeDesk) ForgeConnect(_ context.Context, person string) (string, error) {
	return "https://forge.example.com/login/oauth/authorize?state=f1&for=" + person, nil
}
func (f *fakeDesk) ForgeConnected(_ context.Context, person, state, _ string) error {
	if state != "f1" || person != "user@example.com" {
		return desk.ErrConsentRefused
	}
	return nil
}
func (f *fakeDesk) ForgeDeclined(context.Context, string) {}
func (f *fakeDesk) Consented(_ context.Context, state, code string) (desk.Consent, error) {
	if state != "s1" || code != "c1" {
		return desk.Consent{Back: f.back}, desk.ErrConsentRefused
	}
	return desk.Consent{Template: "writer", Back: f.back}, nil
}
func (f *fakeDesk) Declined(_ context.Context, state string) desk.Consent {
	return desk.Consent{Template: "writer", Back: f.back}
}

type site struct {
	t       *testing.T
	desk    *fakeDesk
	st      *store.Store
	session http.Handler
	handle  http.Handler
	// log is the events port's log, when a test reads it.
	log *slog.Logger
}

func newSite(t *testing.T) *site {
	t.Helper()
	st := storetest.Open(t)
	prog, err := program.Parse([]byte(file))
	if err != nil {
		t.Fatal(err)
	}
	fd := &fakeDesk{st: st, admins: map[string]bool{"lead@example.com": true}}
	srv := New(st, fd, prog, discard, "test", "https://graft.example.com")
	return &site{t: t, desk: fd, st: st, session: srv.Session(auth.Middleware(auth.ModeProxy, discard)), handle: srv.Handle()}
}

// call sends one request and decodes a JSON answer into out when given.
func (s *site) call(h http.Handler, method, path, body string, header map[string]string, out any) int {
	s.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Host = "graft.example.com"
	for k, v := range header {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if out != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			s.t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body.String())
		}
	}
	return rec.Code
}

func as(email string) map[string]string {
	return map[string]string{"X-Forwarded-Email": email, "Origin": "https://graft.example.com"}
}

// No port takes a forge's webhook: nothing on a forge drives Graft.
func TestNoPortTakesAForgesWebhook(t *testing.T) {
	s := newSite(t)
	for name, h := range map[string]http.Handler{"session": s.session, "handle": s.handle} {
		if code := s.call(h, "POST", "/hooks/gitlab", `{"object_kind": "note"}`, map[string]string{"X-Gitlab-Token": "a secret"}, nil); code != http.StatusNotFound && code != http.StatusUnauthorized && code != http.StatusForbidden {
			t.Errorf("the %s port took a forge's webhook: %d", name, code)
		}
	}
}
