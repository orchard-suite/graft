package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/orchard-suite/graft/internal/attach"
	"github.com/orchard-suite/graft/internal/auth"
	"github.com/orchard-suite/graft/internal/config"
	"github.com/orchard-suite/graft/internal/desk"
	"github.com/orchard-suite/graft/internal/hub"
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
- { path: acme/api, entity: "repository:acme-api" }
- { path: acme/web, entity: "repository:acme-web" }
approvers:
- { path: teams, values: [platform] }
lanes:
- id: user
  fallback: true
- id: developer
  members: [{ path: teams, values: [builders] }]
intake:
- { app: acme-web, repository: acme/web, environment: production }
- { app: acme-admin, repository: acme/web, environment: nonproduction }
- { app: acme-admin, repository: acme/api, environment: nonproduction }
`

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

// fakeDesk keeps what was submitted and answers lanes from a table of
// person to lanes.
type fakeDesk struct {
	counted  []countedCall
	st       *store.Store
	lanes    map[string][]string
	subs     []desk.Submission
	stopped  []string
	handles  map[string]*store.Request
	calls    []string
	evidence []string
	files    map[string][]byte
	// approves names who the program's approvers let in.
	approves map[string]bool
	// spent are the requests whose run's budget is spent, and why.
	spent map[string]string
	// back is where the consent asked last sends the person back, and ask
	// that pass as asked; fired are the jobs the events port started, and
	// hints the hints it gave.
	back  string
	ask   desk.Ask
	fired []desk.Fired
	hints int
	// live is what the desk holds of live sessions.
	live fakeLive
	// tests are the templates whose tests an admin asked to run again.
	tests []string
	// product is where a served tool's calls go.
	product string
	// working are the agent runs working now, by request; steered are the
	// stops and more time asked of them.
	working map[string]desk.Signs
	steered []string
}

// AskTest keeps the ask; the fake knows every template but "nope".
func (f *fakeDesk) AskTest(_ context.Context, name, _ string) error {
	if name == "nope" {
		return desk.ErrNoTests
	}
	f.tests = append(f.tests, name)
	return nil
}

// MayRetry and Retry judge as the desk does: a retry is for an approver,
// never the person who asked, of a request where a stage waits.
func (f *fakeDesk) MayRetry(_ context.Context, r *store.Request, person string) (bool, error) {
	return desk.Retryable(r) != nil && (f.approves[person] || strings.EqualFold(person, r.Person)), nil
}

func (f *fakeDesk) MayWithdraw(r *store.Request, person string) bool {
	return strings.EqualFold(person, r.Person) && (r.State == store.StateStalled || r.State == store.StateAwaitingPlan || r.State == store.StateHolding)
}

func (f *fakeDesk) Withdraw(ctx context.Context, id, by, _ string) (*store.Request, error) {
	r, err := f.st.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	switch {
	case !strings.EqualFold(by, r.Person):
		return nil, desk.ErrMayNotWithdraw
	case store.Ended(r.State):
		return nil, desk.ErrNothingToWithdraw
	case !f.MayWithdraw(r, by):
		return nil, desk.ErrBusy
	}
	r.State = store.StateDeclined
	return r, f.st.Save(ctx, r)
}

func (f *fakeDesk) Retry(ctx context.Context, id, by string) (*store.Request, error) {
	r, err := f.st.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	s := desk.Retryable(r)
	if s == nil {
		return nil, desk.ErrNothingToRetry
	}
	if may, _ := f.MayRetry(ctx, r, by); !may {
		return nil, desk.ErrMayNotRetry
	}
	r.State, r.Stall = s.Stage, nil
	return r, f.st.Save(ctx, r)
}

func (f *fakeDesk) Lanes(_ context.Context, person string) ([]string, error) {
	return f.lanes[person], nil
}

func (f *fakeDesk) Approves(_ context.Context, person string, _ *program.Repository) (bool, error) {
	return f.approves[person], nil
}

func (f *fakeDesk) Submit(ctx context.Context, s desk.Submission) (*store.Request, error) {
	f.subs = append(f.subs, s)
	if len(s.Text) < 10 {
		return nil, desk.Invalid("say a little more about what you need")
	}
	if len(f.lanes[s.Person]) == 0 {
		return nil, desk.ErrNoLane
	}
	files, err := attach.Check(s.Attachments)
	var refused attach.Refused
	if errors.As(err, &refused) {
		return nil, desk.Invalid(refused.Error())
	}
	r := &store.Request{Person: s.Person, Repo: s.Repository, App: s.App, Doc: store.Doc{Text: s.Text, Lane: "user", Environment: s.Environment, Attachments: files}}
	if f.files == nil {
		f.files = map[string][]byte{}
	}
	for i, a := range files {
		f.files[a.ID] = s.Attachments[i].Data
	}
	return r, f.st.Create(ctx, r)
}

func (f *fakeDesk) Attachment(_ context.Context, r *store.Request, id string) (attach.File, []byte, error) {
	for _, a := range r.Attachments {
		if a.ID == id {
			return a, f.files[id], nil
		}
	}
	return attach.File{}, nil, attach.ErrNotFound
}

func (f *fakeDesk) Stop(_ context.Context, repo *program.Repository, by, _ string) error {
	f.stopped = append(f.stopped, repo.Path+" by "+by)
	return nil
}
func (f *fakeDesk) Start(context.Context, *program.Repository, string) error { return nil }
func (f *fakeDesk) Log(context.Context, string) (string, error)              { return "", nil }
func (f *fakeDesk) RunSigns(request string) (desk.Signs, bool) {
	sg, ok := f.working[request]
	return sg, ok
}
func (f *fakeDesk) StopRun(_ context.Context, id, by, reason string) error {
	if _, ok := f.working[id]; !ok {
		return desk.ErrNoRun
	}
	f.steered = append(f.steered, "stop "+id+" by "+by+": "+reason)
	return nil
}
func (f *fakeDesk) ExtendRun(_ context.Context, id, by string, more time.Duration) (time.Time, error) {
	sg, ok := f.working[id]
	if !ok {
		return time.Time{}, desk.ErrNoRun
	}
	if more > 4*time.Hour {
		return time.Time{}, desk.ErrPastCeiling
	}
	f.steered = append(f.steered, fmt.Sprintf("extend %s by %s: %s", id, by, more))
	return sg.Until.Add(more), nil
}
func (f *fakeDesk) SessionAt(_ context.Context, address string) (string, error) {
	if address == "10.0.0.42" {
		return "r1", nil
	}
	return "", desk.ErrNoHandle
}

// Lend serves one tool, files, to session r1, which reaches /v1/ alone.
func (f *fakeDesk) Lend(_ context.Context, session, tool, method, at, query string) (*desk.Lent, error) {
	if session != "r1" {
		return nil, desk.ErrNoHandle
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
// the seat its template grants no forge.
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
func (f *fakeDesk) Consented(_ context.Context, state, code string) (desk.Consent, error) {
	if state != "s1" || code != "c1" {
		return desk.Consent{Back: f.back}, desk.ErrConsentRefused
	}
	return desk.Consent{Template: "writer", Back: f.back}, nil
}
func (f *fakeDesk) Declined(_ context.Context, state string) desk.Consent {
	return desk.Consent{Template: "writer", Back: f.back}
}
func (f *fakeDesk) Fire(_ context.Context, fired desk.Fired) (*store.Request, bool, error) {
	if fired.Install != "ins_1" {
		return nil, false, desk.ErrJobRefused("the hub holds no install " + fired.Install)
	}
	f.fired = append(f.fired, fired)
	return &store.Request{ID: "j1", State: store.StateWorking}, len(f.fired) > 1, nil
}
func (f *fakeDesk) Hint() { f.hints++ }

func (f *fakeDesk) ByHandle(_ context.Context, secret string) (*store.Request, error) {
	if r := f.handles[secret]; r != nil {
		return r, nil
	}
	return nil, desk.ErrNoHandle
}

func (f *fakeDesk) Tools(context.Context, *store.Request) (desk.ToolList, error) {
	return desk.ToolList{Default: program.NonProduction, Tools: []desk.ToolInfo{{ID: "queue-depth", Tier: "read"}}}, nil
}

func (f *fakeDesk) CallTool(_ context.Context, r *store.Request, id, env string, _ map[string]any) (*desk.ToolResult, error) {
	f.calls = append(f.calls, r.ID+" "+id+" "+env)
	if id != "queue-depth" {
		return nil, desk.ErrNoTool
	}
	return &desk.ToolResult{Evidence: 1, State: "succeeded", Text: "7"}, nil
}

func (f *fakeDesk) AddEvidence(_ context.Context, r *store.Request, ref, note string) (int, error) {
	f.evidence = append(f.evidence, r.ID+" "+ref+" "+note)
	return 2, nil
}

type site struct {
	t       *testing.T
	desk    *fakeDesk
	st      *store.Store
	session http.Handler
	intake  http.Handler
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
	dir := t.TempDir()
	for app, token := range map[string]string{"acme-web": "web-token", "acme-admin": "admin-token", "stranger": "stranger-token"} {
		if err := os.WriteFile(filepath.Join(dir, app), []byte(token), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fd := &fakeDesk{st: st, handles: map[string]*store.Request{}, lanes: map[string][]string{
		"user@example.com": {"user"},
		"dev@example.com":  {"developer"},
		// An approver in the lowest lane, and a stranger who signed in.
		"approver@example.com": {"user"},
		"stranger@example.com": {"user"},
	}, approves: map[string]bool{"approver@example.com": true}}
	srv := New(st, fd, prog, discard, "test", "https://graft.example.com")
	return &site{t: t, desk: fd, st: st, session: srv.Session(auth.Middleware(auth.ModeProxy, discard)), intake: srv.Intake(auth.Apps(dir, discard)), handle: srv.Handle()}
}

// call sends one request and decodes a JSON answer into out when given.
func (s *site) call(h http.Handler, method, path, body string, header map[string]string, out any) int {
	s.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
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

func token(t string) map[string]string { return map[string]string{"Authorization": "Bearer " + t} }

func TestIntakeTakesWhoIsSignedInFromTheAppAndTheRestFromTheProgram(t *testing.T) {
	s := newSite(t)
	var got View
	code := s.call(s.intake, "POST", "/v1/requests", `{"person":"User@Example.com","text":"the orders page is blank","repository":"","context":{"url":"https://app.example.com"}}`, token("web-token"), &got)
	if code != http.StatusCreated || got.Repo != "acme/web" || got.App != "acme-web" {
		t.Fatalf("status %d view %+v", code, got)
	}
	sub := s.desk.subs[0]
	if sub.Person != "user@example.com" || sub.Environment != program.Production || sub.App != "acme-web" {
		t.Errorf("submission: %+v", sub)
	}
	cases := map[string]struct {
		body, token string
		want        int
	}{
		"no token":                         {`{"person":"user@example.com","text":"the orders page is blank"}`, "", http.StatusUnauthorized},
		"an app the program does not list": {`{"person":"user@example.com","text":"the orders page is blank"}`, "stranger-token", http.StatusForbidden},
		"a repository the app is not for":  {`{"person":"user@example.com","text":"the orders page is blank","repository":"acme/api"}`, "web-token", http.StatusForbidden},
		"two repositories and none named":  {`{"person":"user@example.com","text":"the orders page is blank"}`, "admin-token", http.StatusForbidden},
		"nobody signed in":                 {`{"person":"","text":"the orders page is blank"}`, "web-token", http.StatusBadRequest},
		"too few words":                    {`{"person":"user@example.com","text":"help"}`, "web-token", http.StatusBadRequest},
		"a person with no lane there":      {`{"person":"nobody@example.com","text":"the orders page is blank"}`, "web-token", http.StatusForbidden},
		"a front door header and no token": {`{"person":"user@example.com","text":"the orders page is blank"}`, "", http.StatusUnauthorized},
	}
	for name, c := range cases {
		h := map[string]string{"X-Forwarded-Email": "dev@example.com"}
		if c.token != "" {
			h = token(c.token)
		}
		if code := s.call(s.intake, "POST", "/v1/requests", c.body, h, nil); code != c.want {
			t.Errorf("%s: status %d, want %d", name, code, c.want)
		}
	}
}

func TestAnAppSeesOnlyWhatItSentForThePersonItNames(t *testing.T) {
	s := newSite(t)
	var mine View
	s.call(s.intake, "POST", "/v1/requests", `{"person":"user@example.com","text":"the orders page is blank"}`, token("web-token"), &mine)
	var list []View
	if code := s.call(s.intake, "GET", "/v1/requests?person=user@example.com", "", token("web-token"), &list); code != http.StatusOK || len(list) != 1 {
		t.Fatalf("status %d list %+v", code, list)
	}
	if s.call(s.intake, "GET", "/v1/requests?person=user@example.com", "", token("admin-token"), &list); len(list) != 0 {
		t.Errorf("another app saw it: %+v", list)
	}
	if code := s.call(s.intake, "GET", "/v1/requests/"+mine.ID+"?person=other@example.com", "", token("web-token"), nil); code != http.StatusNotFound {
		t.Errorf("another person's ask: %d", code)
	}
	if code := s.call(s.intake, "GET", "/v1/requests", "", token("web-token"), nil); code != http.StatusBadRequest {
		t.Errorf("no person named: %d", code)
	}
	if code := s.call(s.intake, "GET", "/api/requests", "", token("web-token"), nil); code != http.StatusNotFound {
		t.Errorf("the page's routes on the token port: %d", code)
	}
}

// An app sees what a person sent on Graft's own page too, whatever case
// the page kept their address in, and never what another app sent.
func TestAnAppAlsoSeesWhatThePersonSentOnGraftsPage(t *testing.T) {
	s := newSite(t)
	ctx := context.Background()
	page := &store.Request{Person: "User@Example.com", Repo: "acme/web", App: program.PageApp, Doc: store.Doc{Text: "sent on the page", Lane: "user"}}
	other := &store.Request{Person: "user@example.com", Repo: "acme/web", App: "acme-admin", Doc: store.Doc{Text: "sent through another app", Lane: "user"}}
	for _, r := range []*store.Request{page, other} {
		if err := s.st.Create(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	var list []View
	if code := s.call(s.intake, "GET", "/v1/requests?person=user@example.com", "", token("web-token"), &list); code != http.StatusOK || len(list) != 1 || list[0].ID != page.ID {
		t.Fatalf("status %d list %+v", code, list)
	}
	if code := s.call(s.intake, "GET", "/v1/requests/"+page.ID+"?person=USER@example.com", "", token("web-token"), nil); code != http.StatusOK {
		t.Errorf("the page's request, read by id: %d", code)
	}
	if code := s.call(s.intake, "GET", "/v1/requests/"+other.ID+"?person=user@example.com", "", token("web-token"), nil); code != http.StatusNotFound {
		t.Errorf("another app's request: %d", code)
	}
}

func TestThePageShowsAPersonTheirOwnAndStaffTheirRepositorys(t *testing.T) {
	s := newSite(t)
	ctx := context.Background()
	r := &store.Request{Person: "user@example.com", Repo: "acme/web", App: "acme-web", Doc: store.Doc{Text: "the orders page is blank", Lane: "user",
		Verdict: &store.Verdict{Verdict: store.VerdictDefect, Summary: "the queue held order 42"}}}
	if err := s.st.Create(ctx, r); err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if code := s.call(s.session, "GET", "/api/requests/"+r.ID, "", as("user@example.com"), &raw); code != http.StatusOK || raw["staff"] != false {
		t.Fatalf("own request: %d %v", code, raw)
	}
	if _, has := raw["detail"]; has {
		t.Error("the person who asked saw what the agents wrote")
	}
	if code := s.call(s.session, "GET", "/api/requests/"+r.ID+"/evidence", "", as("user@example.com"), nil); code != http.StatusForbidden {
		t.Errorf("evidence for a person who is not staff: %d", code)
	}
	if code := s.call(s.session, "GET", "/api/requests/"+r.ID, "", as("dev@example.com"), &raw); code != http.StatusOK || raw["staff"] != true || raw["detail"] == nil {
		t.Fatalf("staff: %d %v", code, raw)
	}
	if code := s.call(s.session, "GET", "/api/requests/"+r.ID+"/evidence", "", as("dev@example.com"), nil); code != http.StatusOK {
		t.Errorf("evidence for staff: %d", code)
	}
	if code := s.call(s.session, "GET", "/api/requests/"+r.ID, "", as("stranger@example.com"), nil); code != http.StatusNotFound {
		t.Errorf("a stranger: %d", code)
	}
	var list []View
	if s.call(s.session, "GET", "/api/requests", "", as("dev@example.com"), &list); len(list) != 1 {
		t.Errorf("staff list: %+v", list)
	}
	if s.call(s.session, "GET", "/api/requests", "", as("stranger@example.com"), &list); len(list) != 0 {
		t.Errorf("a stranger's list: %+v", list)
	}
	if code := s.call(s.session, "GET", "/api/requests", "", token("web-token"), nil); code != http.StatusUnauthorized {
		t.Errorf("an app token on the page's port: %d", code)
	}
}

func TestThePageIsToldTheLaneARequestEntersByDefault(t *testing.T) {
	s := newSite(t)
	for person, want := range map[string]string{"user@example.com": "user", "dev@example.com": "developer"} {
		var me struct {
			Repositories []struct{ Lane string } `json:"repositories"`
		}
		// A lane is the program's: the person holds it on every repository.
		if code := s.call(s.session, "GET", "/api/me", "", as(person), &me); code != http.StatusOK || len(me.Repositories) != 2 || me.Repositories[0].Lane != want || me.Repositories[1].Lane != want {
			t.Errorf("%s: %d %+v, want the %s lane", person, code, me, want)
		}
	}
}

func TestOnlyStaffStopARepositoryAndOnlyFromThePage(t *testing.T) {
	s := newSite(t)
	body := `{"repository":"acme/web","reason":"bad deploy"}`
	if code := s.call(s.session, "POST", "/api/repositories/stop", body, as("user@example.com"), nil); code != http.StatusForbidden {
		t.Errorf("a user: %d", code)
	}
	foreign := map[string]string{"X-Forwarded-Email": "dev@example.com", "Origin": "https://evil.example.com"}
	if code := s.call(s.session, "POST", "/api/repositories/stop", body, foreign, nil); code != http.StatusForbidden || len(s.desk.stopped) != 0 {
		t.Errorf("a foreign origin: %d", code)
	}
	if code := s.call(s.session, "POST", "/api/repositories/stop", body, as("dev@example.com"), nil); code != http.StatusOK || len(s.desk.stopped) != 1 {
		t.Errorf("staff: %d %v", code, s.desk.stopped)
	}
}

func TestTheHandlePortTrustsOnlyAWorkingRequestsSecret(t *testing.T) {
	s := newSite(t)
	s.desk.handles["s3cret"] = &store.Request{ID: "abc"}
	if code := s.call(s.handle, "GET", "/tools", "", token("nope"), nil); code != http.StatusUnauthorized {
		t.Errorf("a wrong secret: %d", code)
	}
	if code := s.call(s.handle, "GET", "/tools", "", as("dev@example.com"), nil); code != http.StatusUnauthorized {
		t.Errorf("a front door header: %d", code)
	}
	var list desk.ToolList
	if code := s.call(s.handle, "GET", "/tools", "", token("s3cret"), &list); code != http.StatusOK || len(list.Tools) != 1 {
		t.Fatalf("tools: %d %+v", code, list)
	}
	var res desk.ToolResult
	if code := s.call(s.handle, "POST", "/tools/queue-depth/call", `{"env":"production","inputs":{"q":"orders"}}`, token("s3cret"), &res); code != http.StatusOK || res.Evidence != 1 {
		t.Fatalf("call: %d %+v", code, res)
	}
	if s.desk.calls[0] != "abc queue-depth production" {
		t.Errorf("call: %v", s.desk.calls)
	}
	if code := s.call(s.handle, "POST", "/tools/drop-tables/call", `{}`, token("s3cret"), nil); code != http.StatusNotFound {
		t.Errorf("an undeclared tool: %d", code)
	}
	var n map[string]int
	if code := s.call(s.handle, "POST", "/evidence", `{"ref":"main.go:10","note":"nil map"}`, token("s3cret"), &n); code != http.StatusCreated || n["evidence"] != 2 {
		t.Errorf("evidence: %d %v", code, n)
	}
	if code := s.call(s.handle, "GET", "/api/requests", "", token("s3cret"), nil); code != http.StatusNotFound {
		t.Errorf("the page's routes on the handle port: %d", code)
	}
}

// A picture and a PDF as their first bytes say.
var (
	png = append([]byte("\x89PNG\r\n\x1a\n"), []byte("a picture of the portal")...)
	pdf = []byte("%PDF-1.7\nthe marked-up form\n%%EOF")
)

// form is a multipart body: the request part, then each file as an
// attachments part, with any other parts given.
func form(t *testing.T, request string, files map[string][]byte, order []string, extra map[string]string) (string, string) {
	t.Helper()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	if request != "" {
		h := map[string][]string{"Content-Disposition": {`form-data; name="request"`}, "Content-Type": {"application/json"}}
		part, _ := w.CreatePart(h)
		_, _ = part.Write([]byte(request))
	}
	for _, name := range order {
		part, _ := w.CreateFormFile("attachments", name)
		_, _ = part.Write(files[name])
	}
	for k, v := range extra {
		_ = w.WriteField(k, v)
	}
	_ = w.Close()
	return b.String(), w.FormDataContentType()
}

func with(h map[string]string, contentType string) map[string]string {
	out := map[string]string{"Content-Type": contentType}
	for k, v := range h {
		out[k] = v
	}
	return out
}

func TestAnAppSendsFilesWithTheRequestAndOnlyItReadsThemBack(t *testing.T) {
	s := newSite(t)
	body, kind := form(t, `{"person":"user@example.com","text":"the save button on the Delta Portal form does nothing"}`, map[string][]byte{"portal.png": png, "markup.pdf": pdf}, []string{"portal.png", "markup.pdf"}, nil)
	var got View
	if code := s.call(s.intake, "POST", "/v1/requests", body, with(token("web-token"), kind), &got); code != http.StatusCreated {
		t.Fatalf("status %d", code)
	}
	if len(got.Attachments) != 2 || got.Attachments[0].Name != "portal.png" || got.Attachments[0].ContentType != attach.PNG || got.Attachments[1].ContentType != attach.PDF || got.Attachments[1].Size != len(pdf) {
		t.Fatalf("attachments %+v", got.Attachments)
	}
	if s.desk.subs[0].Person != "user@example.com" || s.desk.subs[0].App != "acme-web" {
		t.Errorf("the request part is read as the JSON body is: %+v", s.desk.subs[0])
	}
	path := "/v1/requests/" + got.ID + "/attachments/" + got.Attachments[0].ID
	req := httptest.NewRequest("GET", path+"?person=user@example.com", nil)
	req.Header.Set("Authorization", "Bearer web-token")
	rec := httptest.NewRecorder()
	s.intake.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), png) || rec.Header().Get("Content-Type") != attach.PNG || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("the file: %d %q %v", rec.Code, rec.Body.String(), rec.Header())
	}
	for name, c := range map[string]struct{ path, token string }{
		"another person":   {path + "?person=other@example.com", "web-token"},
		"another app":      {path + "?person=user@example.com", "admin-token"},
		"no such file":     {"/v1/requests/" + got.ID + "/attachments/0000000000000000?person=user@example.com", "web-token"},
		"a file elsewhere": {"/v1/requests/" + got.ID + "/attachments/..%2F..%2Fgraft.db?person=user@example.com", "web-token"},
	} {
		if code := s.call(s.intake, "GET", c.path, "", token(c.token), nil); code != http.StatusNotFound {
			t.Errorf("%s: %d", name, code)
		}
	}
	// The page gives the person their own file, staff theirs, and a stranger nothing.
	page := "/api/requests/" + got.ID + "/attachments/" + got.Attachments[1].ID
	for who, want := range map[string]int{"user@example.com": http.StatusOK, "dev@example.com": http.StatusOK, "stranger@example.com": http.StatusNotFound} {
		if code := s.call(s.session, "GET", page, "", as(who), nil); code != want {
			t.Errorf("the page, for %s: %d, want %d", who, code, want)
		}
	}
}

func TestAFormIsRefusedInWordsAPersonReads(t *testing.T) {
	s := newSite(t)
	request := `{"person":"user@example.com","text":"the save button on the Delta Portal form does nothing"}`
	big := append(append([]byte{}, png...), make([]byte, attach.MaxFile)...)
	six := map[string][]byte{}
	var names []string
	for _, n := range []string{"a.png", "b.png", "c.png", "d.png", "e.png", "f.png"} {
		six[n], names = png, append(names, n)
	}
	cases := map[string]struct {
		request string
		files   map[string][]byte
		order   []string
		extra   map[string]string
		want    string
	}{
		"a file that is not a picture or a PDF": {request, map[string][]byte{"notes.png": []byte("just words, called a picture")}, []string{"notes.png"}, nil, "notes.png is not a picture (PNG, JPEG, GIF, or WebP) or a PDF"},
		"a file past 10 MB":                     {request, map[string][]byte{"huge.png": big}, []string{"huge.png"}, nil, "huge.png is larger than 10 MB"},
		"six files":                             {request, six, names, nil, "send at most 5 files"},
		"no request part":                       {"", map[string][]byte{"a.png": png}, []string{"a.png"}, nil, "needs a request part"},
		"a part it does not take":               {request, nil, nil, map[string]string{"comment": "hi"}, `has a part "comment"`},
	}
	for name, c := range cases {
		body, kind := form(t, c.request, c.files, c.order, c.extra)
		var e struct{ Error string }
		if code := s.call(s.intake, "POST", "/v1/requests", body, with(token("web-token"), kind), &e); code != http.StatusBadRequest || !strings.Contains(e.Error, c.want) {
			t.Errorf("%s: %d %q", name, code, e.Error)
		}
	}
	var total struct{ Error string }
	parts := map[string][]byte{}
	var order []string
	for _, n := range []string{"a.pdf", "b.pdf", "c.pdf"} {
		parts[n] = append(append([]byte{}, pdf...), make([]byte, 9<<20)...)
		order = append(order, n)
	}
	body, kind := form(t, request, parts, order, nil)
	if code := s.call(s.intake, "POST", "/v1/requests", body, with(token("web-token"), kind), &total); code != http.StatusBadRequest || !strings.Contains(total.Error, "larger than 25 MB") {
		t.Errorf("past 25 MB together: %d %q", code, total.Error)
	}
}

func TestThePageSendsFilesTheSameWay(t *testing.T) {
	s := newSite(t)
	body, kind := form(t, `{"repository":"acme/web","text":"the save button on the Delta Portal form does nothing"}`, map[string][]byte{"shot.png": png}, []string{"shot.png"}, nil)
	var got View
	if code := s.call(s.session, "POST", "/api/requests", body, with(as("dev@example.com"), kind), &got); code != http.StatusCreated || len(got.Attachments) != 1 {
		t.Fatalf("status %d %+v", code, got)
	}
	var plain View
	if code := s.call(s.session, "POST", "/api/requests", `{"repository":"acme/web","text":"a plain request with no file"}`, as("dev@example.com"), &plain); code != http.StatusCreated || plain.Attachments == nil || len(plain.Attachments) != 0 {
		t.Errorf("JSON still works and says it has no files: %d %+v", code, plain)
	}
}

func TestThePersonWhoAskedSeesWhereTheirPlanIsDecidedAndHowItWas(t *testing.T) {
	s := newSite(t)
	r := &store.Request{Person: "user@example.com", Repo: "acme/web", App: "acme-web", Doc: store.Doc{Text: "the orders page is blank", Lane: "user",
		PlanRound: 1, RunURL: "https://hub.example.com/actions/runs/run1", Decision: store.DecisionApproved, DecidedBy: "user@example.com", DecidedAt: "2026-11-18T15:04:05Z", DecisionNote: "Go ahead."}}
	if err := s.st.Create(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	var got View
	if code := s.call(s.session, "GET", "/api/requests/"+r.ID, "", as("user@example.com"), &got); code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	want := PlanView{Round: 1, URL: "https://hub.example.com/actions/runs/run1", Decision: "approved", DecidedBy: "user@example.com", DecidedAt: "2026-11-18T15:04:05Z", Note: "Go ahead."}
	if got.Plan == nil || *got.Plan != want {
		t.Errorf("plan: %+v", got.Plan)
	}
}

// TestAPersonTheHubShowsNothingIsTakenFromAnAppInTheUserLane runs the real
// desk and the real hub client against a hub that lets the person into no
// lane's members and would show them nothing.
func TestAPersonTheHubShowsNothingIsTakenFromAnAppInTheUserLane(t *testing.T) {
	st := storetest.Open(t)
	prog, err := program.Parse([]byte(file))
	if err != nil {
		t.Fatal(err)
	}
	var asked []string
	orrery := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.Method+" "+r.URL.Path)
		if r.URL.Path != "/v1/access/lets-in" {
			t.Errorf("the hub was asked %s %s: a lane is the program file's, never what the person sees", r.Method, r.URL)
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"letsIn":false}`))
	}))
	t.Cleanup(orrery.Close)
	h, err := hub.New(prog, orrery.URL, "machine", "source", "", discard)
	if err != nil {
		t.Fatal(err)
	}
	d := desk.New(config.Config{Program: prog}, desk.Deps{Store: st, Hub: h, Log: discard})
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "acme-web"), []byte("web-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	intake := New(st, d, prog, discard, "test", "https://graft.example.com").Intake(auth.Apps(dir, discard))
	req := httptest.NewRequest("POST", "/v1/requests", strings.NewReader(`{"person":"amanda@example.com","text":"the save button on the form does nothing"}`))
	req.Header.Set("Authorization", "Bearer web-token")
	rec := httptest.NewRecorder()
	intake.ServeHTTP(rec, req)
	var got View
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusCreated || got.Lane != "user" {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if len(asked) != 1 {
		t.Errorf("the hub was asked %v: one membership check, for the one lane that names members", asked)
	}
}

// TestWhoeverDecidesAPlanReadsTheRequestAndItsFiles runs the real desk and
// the real hub client against a hub whose access check lets in only the
// program's approvers. The approver holds no lane above the lowest: what
// lets them read the request is that they decide its plan.
func TestWhoeverDecidesAPlanReadsTheRequestAndItsFiles(t *testing.T) {
	st := storetest.Open(t)
	prog, err := program.Parse([]byte(file))
	if err != nil {
		t.Fatal(err)
	}
	checks := 0
	orrery := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Address string          `json:"address"`
			Grants  []program.Grant `json:"grants"`
		}
		if r.URL.Path != "/v1/access/lets-in" || json.NewDecoder(r.Body).Decode(&in) != nil {
			http.NotFound(w, r)
			return
		}
		checks++
		approvers := len(in.Grants) == 1 && in.Grants[0].Path == "teams" && in.Grants[0].Values[0] == "platform"
		_ = json.NewEncoder(w).Encode(map[string]bool{"letsIn": approvers && in.Address == "approver@example.com"})
	}))
	t.Cleanup(orrery.Close)
	h, err := hub.New(prog, orrery.URL, "machine", "source", "", discard)
	if err != nil {
		t.Fatal(err)
	}
	d := desk.New(config.Config{Program: prog}, desk.Deps{Store: st, Hub: h, Log: discard})
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "acme-web"), []byte("web-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := New(st, d, prog, discard, "test", "https://graft.example.com")
	s := &site{t: t, st: st, session: srv.Session(auth.Middleware(auth.ModeProxy, discard)), intake: srv.Intake(auth.Apps(dir, discard))}

	body, kind := form(t, `{"person":"user@example.com","text":"the save button on the Delta Portal form does nothing"}`, map[string][]byte{"portal.png": png, "markup.pdf": pdf}, []string{"portal.png", "markup.pdf"}, nil)
	var sent View
	if code := s.call(s.intake, "POST", "/v1/requests", body, with(token("web-token"), kind), &sent); code != http.StatusCreated || len(sent.Attachments) != 2 {
		t.Fatalf("status %d %+v", code, sent)
	}
	ctx := context.Background()
	if err := st.AddEvent(ctx, sent.ID, sent.State, "notice held: graft.report_answered to person user@example.com"); err != nil {
		t.Fatal(err)
	}
	page := "/api/requests/" + sent.ID
	files := map[string]struct {
		id   string
		data []byte
		kind string
	}{"picture": {sent.Attachments[0].ID, png, attach.PNG}, "PDF": {sent.Attachments[1].ID, pdf, attach.PDF}}

	// The approver reads the whole request, its steps, and each file, shown
	// in place under a policy that runs nothing.
	var full Full
	if code := s.call(s.session, "GET", page, "", as("approver@example.com"), &full); code != http.StatusOK || !full.Staff || full.Detail == nil || full.Text != sent.Text {
		t.Fatalf("the approver reads the request: %d %+v", code, full)
	}
	var events []store.Event
	if code := s.call(s.session, "GET", page+"/events", "", as("approver@example.com"), &events); code != http.StatusOK || !held(events) {
		t.Errorf("the approver reads the steps, the held notice among them: %d %+v", code, events)
	}
	for name, f := range files {
		rec := get(s.session, page+"/attachments/"+f.id, "approver@example.com")
		hd := rec.Header()
		if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), f.data) || hd.Get("Content-Type") != f.kind || !strings.HasPrefix(hd.Get("Content-Disposition"), "inline") ||
			hd.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(hd.Get("Content-Security-Policy"), "default-src 'none'") {
			t.Errorf("the approver opens the %s in place: %d %v", name, rec.Code, hd)
		}
	}
	var list []View
	if s.call(s.session, "GET", "/api/requests", "", as("approver@example.com"), &list); len(list) != 1 || list[0].ID != sent.ID {
		t.Errorf("the approver's list holds the request: %+v", list)
	}
	var me struct{ Reads []string }
	if s.call(s.session, "GET", "/api/me", "", as("approver@example.com"), &me); len(me.Reads) != 2 {
		t.Errorf("the page is told the approver reads both repositories: %+v", me)
	}
	if code := s.call(s.session, "POST", "/api/repositories/stop", `{"repository":"acme/web","reason":"no"}`, as("approver@example.com"), nil); code != http.StatusForbidden {
		t.Errorf("deciding plans is not running the repository: the approver stopped it: %d", code)
	}

	// The person who asked still reads their own request and its files.
	full = Full{}
	if code := s.call(s.session, "GET", page, "", as("user@example.com"), &full); code != http.StatusOK || full.Staff || full.Detail != nil {
		t.Errorf("the requester reads their own request, and not what the agents wrote: %d %+v", code, full)
	}
	for name, f := range files {
		if rec := get(s.session, page+"/attachments/"+f.id, "user@example.com"); rec.Code != http.StatusOK {
			t.Errorf("the requester opens their %s: %d", name, rec.Code)
		}
	}

	// Someone signed in who neither asked nor decides is told none of it
	// exists.
	for _, path := range []string{page, page + "/events", page + "/attachments/" + files["picture"].id, page + "/attachments/" + files["PDF"].id} {
		var e struct{ Error string }
		if code := s.call(s.session, "GET", path, "", as("stranger@example.com"), &e); code != http.StatusNotFound || e.Error != "no such request" {
			t.Errorf("a stranger, %s: %d %q", path, code, e.Error)
		}
	}
	if s.call(s.session, "GET", "/api/requests", "", as("stranger@example.com"), &list); len(list) != 0 {
		t.Errorf("a stranger's list: %+v", list)
	}
	if checks > 8 {
		t.Errorf("the hub was asked %d times: an answer is kept a minute", checks)
	}
}

func held(events []store.Event) bool {
	for _, e := range events {
		if strings.HasPrefix(e.Message, "notice held: ") {
			return true
		}
	}
	return false
}

// get reads one path on a port as a person, for the headers.
func get(h http.Handler, path, person string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", path, nil)
	for k, v := range as(person) {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// Nothing calls Graft to say a ticket changed: no port takes a forge's
// webhook, and the sweep reads each item (GRF-5007).
func TestNoPortTakesAForgesWebhook(t *testing.T) {
	s := newSite(t)
	for name, h := range map[string]http.Handler{"session": s.session, "intake": s.intake, "handle": s.handle} {
		if code := s.call(h, "POST", "/hooks/gitlab", `{"object_kind": "note"}`, map[string]string{"X-Gitlab-Token": "a secret"}, nil); code != http.StatusNotFound && code != http.StatusUnauthorized && code != http.StatusForbidden {
			t.Errorf("the %s port took a forge's webhook: %d", name, code)
		}
	}
}

func TestThePersonWhoAskedOrAnApproverRetriesAStalledRequestFromThePage(t *testing.T) {
	s := newSite(t)
	ctx := context.Background()
	r := &store.Request{ID: store.NewID(), Person: "user@example.com", Repo: "acme/api", App: "acme-web", State: store.StateStalled,
		Doc: store.Doc{Lane: "user", Text: "the orders page is blank", Stall: &store.Stall{Stage: store.StateBuilding, Round: 1, Cause: "the builder ran past its $3.00 budget", Tries: 1}}}
	if err := s.st.Create(ctx, r); err != nil {
		t.Fatal(err)
	}
	r.State = store.StateStalled
	if err := s.st.Save(ctx, r); err != nil {
		t.Fatal(err)
	}
	var full Full
	s.call(s.session, "GET", "/api/requests/"+r.ID, "", as("approver@example.com"), &full)
	if !full.MayRetry || full.Retry == nil || full.Retry.Stage != store.StateBuilding || full.Retry.Cause != "the builder ran past its $3.00 budget" {
		t.Fatalf("an approver is offered the retry: %+v %+v", full.MayRetry, full.Retry)
	}
	var theirs Full
	s.call(s.session, "GET", "/api/requests/"+r.ID, "", as("user@example.com"), &theirs)
	if !theirs.MayRetry || theirs.Retry == nil || !theirs.MayWithdraw || theirs.Detail != nil || theirs.Spend != nil {
		t.Errorf("the person who asked is not offered the retry and the withdraw alone: %+v", theirs)
	}
	if code := s.call(s.session, "POST", "/api/requests/"+r.ID+"/retry", "", as("stranger@example.com"), nil); code != http.StatusNotFound {
		t.Errorf("a stranger retries: %d", code)
	}
	if code := s.call(s.session, "POST", "/api/requests/"+r.ID+"/retry", "", map[string]string{"X-Forwarded-Email": "approver@example.com", "Origin": "https://elsewhere.example.com"}, nil); code != http.StatusForbidden {
		t.Errorf("a retry from another origin: %d", code)
	}
	if code := s.call(s.session, "POST", "/api/requests/"+r.ID+"/retry", "", as("approver@example.com"), &full); code != http.StatusOK || full.State != store.StateBuilding {
		t.Fatalf("an approver retries: %d %s", code, full.State)
	}
	if code := s.call(s.session, "POST", "/api/requests/"+r.ID+"/retry", "", as("approver@example.com"), nil); code != http.StatusConflict {
		t.Errorf("a retry with nothing to retry: %d", code)
	}
}

func TestThePersonWhoAskedWithdrawsTheirRequestFromThePage(t *testing.T) {
	s := newSite(t)
	ctx := context.Background()
	r := &store.Request{ID: store.NewID(), Person: "user@example.com", Repo: "acme/api", App: "acme-web",
		Doc: store.Doc{Lane: "user", Text: "the orders page is blank", Stall: &store.Stall{Stage: store.StateBuilding, Round: 1, Cause: "the builder stopped", Tries: 1}}}
	if err := s.st.Create(ctx, r); err != nil {
		t.Fatal(err)
	}
	r.State = store.StateStalled
	if err := s.st.Save(ctx, r); err != nil {
		t.Fatal(err)
	}
	var full Full
	s.call(s.session, "GET", "/api/requests/"+r.ID, "", as("approver@example.com"), &full)
	if full.MayWithdraw {
		t.Errorf("an approver is offered the withdraw")
	}
	if code := s.call(s.session, "POST", "/api/requests/"+r.ID+"/withdraw", "", as("approver@example.com"), nil); code != http.StatusForbidden {
		t.Errorf("an approver withdraws: %d", code)
	}
	if code := s.call(s.session, "POST", "/api/requests/"+r.ID+"/withdraw", "", map[string]string{"X-Forwarded-Email": "user@example.com", "Origin": "https://elsewhere.example.com"}, nil); code != http.StatusForbidden {
		t.Errorf("a withdraw from another origin: %d", code)
	}
	if code := s.call(s.session, "POST", "/api/requests/"+r.ID+"/withdraw", "", as("user@example.com"), &full); code != http.StatusOK || full.State != store.StateDeclined || full.MayWithdraw {
		t.Fatalf("the person who asked withdraws: %d %s %v", code, full.State, full.MayWithdraw)
	}
	if code := s.call(s.session, "POST", "/api/requests/"+r.ID+"/withdraw", "", as("user@example.com"), nil); code != http.StatusConflict {
		t.Errorf("a second withdraw: %d", code)
	}
}

func TestThePersonWhoAskedNeverSeesWhatItCost(t *testing.T) {
	s := newSite(t)
	ctx := context.Background()
	r := &store.Request{Person: "user@example.com", Repo: "acme/web", App: "acme-web", Doc: store.Doc{Text: "the orders page is blank", Lane: "user"}}
	if err := s.st.Create(ctx, r); err != nil {
		t.Fatal(err)
	}
	for _, a := range []store.AgentRun{
		{Request: r.ID, Stage: store.SpendScreen, Cost: store.CostReported, CostUSD: 0.01, Turns: 1, Outcome: store.AgentDone, Model: "claude-haiku-5-5"},
		{Request: r.ID, Stage: store.SpendInvestigate, Round: 1, Run: 1, Cost: store.CostReported, CostUSD: 1.84, Turns: 30, Outcome: store.AgentCapped, Model: "claude-sonnet-5-5"},
	} {
		if err := s.st.AddAgentRun(ctx, &a); err != nil {
			t.Fatal(err)
		}
	}
	for name, get := range map[string]func() (int, string){
		"the page":   func() (int, string) { return s.raw(s.session, "/api/requests/"+r.ID, as("user@example.com")) },
		"their list": func() (int, string) { return s.raw(s.session, "/api/requests", as("user@example.com")) },
		"the app": func() (int, string) {
			return s.raw(s.intake, "/v1/requests/"+r.ID+"?person=user@example.com", token("web-token"))
		},
		"the app's list": func() (int, string) {
			return s.raw(s.intake, "/v1/requests?person=user@example.com", token("web-token"))
		},
	} {
		code, body := get()
		if code != http.StatusOK || strings.Contains(body, "spend") || strings.Contains(body, "1.85") || strings.Contains(body, "costUsd") {
			t.Errorf("%s shows the person who asked what it cost: %d %s", name, code, body)
		}
	}
	var full Full
	if code := s.call(s.session, "GET", "/api/requests/"+r.ID, "", as("dev@example.com"), &full); code != http.StatusOK || full.Spend == nil {
		t.Fatalf("staff: %d %+v", code, full)
	}
	if sp := full.Spend; sp.Runs != 2 || sp.TotalUSD < 1.849 || sp.TotalUSD > 1.851 || len(sp.Parts) != 2 || len(sp.AgentRuns) != 2 {
		t.Errorf("what staff see it spent: %+v", sp)
	}
}

// raw is a GET's status and body, as the reader gets it.
func (s *site) raw(h http.Handler, path string, header map[string]string) (int, string) {
	s.t.Helper()
	var body json.RawMessage
	code := s.call(h, http.MethodGet, path, "", header, &body)
	return code, string(body)
}
