package desk

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/orchard-suite/platformkit/v3/orrery"

	"github.com/orchard-suite/graft/internal/annals"
	"github.com/orchard-suite/graft/internal/hub"
	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/program/programtest"
	"github.com/orchard-suite/graft/internal/vantage"
)

// desk is a live template: tools the hub's own agent calls for a person
// who is there, with no agent, image, or sandbox of its own (ORC-0063).
const deskLive = `
name: desk
version: 2
owner: lead@example.com
runs: live
covers: workspace
identity: agent-desk
tools: { files: read, send: send, lookup: use }
risks: { private: true, acts: true }
`

// deskShelf holds the desk's tools.
const deskShelf = `
- { id: files, authority: person, product: PRODUCT, description: Reads your files., serve: { url: FILES_URL }, levels: [{ name: read, scopes: [Files.Read.All], paths: [/v1.0/me/drive/] }] }
- { id: send, authority: person, product: PRODUCT, description: Sends a mail., serve: { url: SEND_URL }, levels: [{ name: send, scopes: [Mail.Send], paths: [/v1.0/me/sendMail], changes: true, sends_out: true }] }
- { id: lookup, authority: machine, action: acme_lookup, description: Looks a customer up., levels: [{ name: use }] }
`

// liveFixture is the gate's fixture with the desk template in place of
// the brief writer, and its install in the hub: live, in sales, on for
// user@example.com and other@example.com and off for off@example.com.
func liveFixture(t *testing.T) (*fixture, *product) {
	t.Helper()
	fx, _, p := gateFixture(t)
	tmpl := programtest.Template(t, deskLive, strings.ReplaceAll(deskShelf, "PRODUCT", fx.d.prog.Agents[0].Tool("files").Product))
	fx.d.prog.Agents = []*program.Template{tmpl}
	fx.vantage.PutInstall(vantage.Install{ID: "ins_live", Template: "desk", Workspace: "sales", Mode: vantage.ModeLive, On: true, By: "admin@example.com"},
		map[string]bool{"user@example.com": true, "other@example.com": true, "off@example.com": false})
	fx.hub.tool = func(string) (*orrery.ToolAnswer, error) {
		return &orrery.ToolAnswer{State: "succeeded", Text: "Acme"}, nil
	}
	return fx, p
}

// hubLive is the live session the hub holds for a person: the desk
// template through its install, and the hub's own tools, which read text
// from strangers and of which one publishes.
func hubLive(id, person string) vantage.Live {
	return vantage.Live{ID: id, Person: person, Open: true,
		Grants: []vantage.LiveGrant{{Template: "desk", Install: "ins_live", Workspace: "sales"}},
		Hub: vantage.LiveHub{Risks: vantage.LiveRisks{Strangers: true, Private: true, Acts: true},
			Tools: []vantage.LiveHubTool{{ID: "vantage_read"}, {ID: "vantage_publish", SendsOut: true}}}}
}

// opened opens the live session the hub holds under id.
func (fx *fixture) opened(l vantage.Live) *LiveOpened {
	fx.t.Helper()
	fx.vantage.PutLive(l)
	out, err := fx.d.OpenLive(context.Background(), l.ID, l.Person)
	if err != nil {
		fx.t.Fatalf("open %s: %v", l.ID, err)
	}
	return out
}

// calls is the hub's agent calling a tool on the gate with the session's
// secret.
func (fx *fixture) calls(secret, tool string, inputs map[string]any) *ToolResult {
	fx.t.Helper()
	ctx := context.Background()
	ls, err := fx.d.LiveBySecret(ctx, secret)
	if err != nil {
		fx.t.Fatalf("the secret serves no session: %v", err)
	}
	res, err := fx.d.CallLive(ctx, ls, tool, inputs)
	if err != nil {
		fx.t.Fatalf("call %s: %v", tool, err)
	}
	return res
}

// consents is the person passing through the sign-in provider once, from
// the hub.
func (fx *fixture) consents(person string) {
	fx.t.Helper()
	ctx := context.Background()
	u, err := fx.d.ConsentURL(ctx, Ask{Person: person, Template: "desk"})
	if err != nil {
		fx.t.Fatal(err)
	}
	q, _ := url.Parse(u)
	if _, err := fx.d.Consented(ctx, q.Query().Get("state"), "code:"+person); err != nil {
		fx.t.Fatal(err)
	}
}

func refusedLive(err error, want string) bool {
	var refused ErrLiveRefused
	return errors.As(err, &refused) && strings.Contains(string(refused), want)
}

func TestTheHubOpensALiveSessionAndGraftReadsItBackBeforeItAnswersASecret(t *testing.T) {
	fx, _ := liveFixture(t)
	ctx := context.Background()
	if _, err := fx.d.OpenLive(ctx, "live-0", "user@example.com"); !refusedLive(err, "holds no live session live-0") {
		t.Fatalf("a session the hub does not hold: %v", err)
	}
	fx.vantage.PutLive(hubLive("live-1", "other@example.com"))
	if _, err := fx.d.OpenLive(ctx, "live-1", "user@example.com"); !refusedLive(err, "acts for someone else") {
		t.Fatalf("a session the hub holds for someone else: %v", err)
	}
	over := hubLive("live-2", "user@example.com")
	over.Open = false
	fx.vantage.PutLive(over)
	if _, err := fx.d.OpenLive(ctx, "live-2", "user@example.com"); !refusedLive(err, "is over") {
		t.Fatalf("a session whose person left: %v", err)
	}
	fx.vantage.Down = true
	if _, err := fx.d.OpenLive(ctx, "live-2", "user@example.com"); err == nil || refusedLive(err, "") {
		t.Fatalf("a hub that does not answer is no refusal: %v", err)
	}
	fx.vantage.Down = false

	out := fx.opened(hubLive("live-3", "user@example.com"))
	if len(out.Secret) != 64 || out.Grant || len(out.Skipped) != 0 {
		t.Fatalf("opened: %+v", out)
	}
	if lives := out.Until.Sub(time.Now()); lives < 11*time.Hour || lives > 13*time.Hour {
		t.Errorf("the session lives %s", lives)
	}
	var ids []string
	for _, tool := range out.Tools {
		ids = append(ids, tool.ID)
	}
	if got := strings.Join(ids, " "); got != "desk.files desk.send desk.lookup" {
		t.Fatalf("its tools: %s", got)
	}
	// A tool that acts as the person names its product's host and whether
	// it changes anything, so a caller finds it by them; never a scope or
	// a path. A machine tool names no product.
	host := strings.TrimPrefix(strings.TrimPrefix(fx.d.prog.Agents[0].Tool("files").Product, "http://"), "https://")
	files, send, lookup := out.Tools[0], out.Tools[1], out.Tools[2]
	if files.Product != host || files.Changes || send.Product != host || !send.Changes || lookup.Product != "" {
		t.Fatalf("products: files %q %v, send %q %v, lookup %q", files.Product, files.Changes, send.Product, send.Changes, lookup.Product)
	}
	if raw, _ := json.Marshal(out.Tools); strings.Contains(string(raw), "Files.Read.All") || strings.Contains(string(raw), "/v1.0/me/drive/") {
		t.Fatalf("the list names a scope or a path: %s", raw)
	}
	ls, err := fx.d.LiveBySecret(ctx, out.Secret)
	if err != nil || ls.ID != "live-3" || ls.Person != "user@example.com" || !ls.Holds("desk") || ls.Grants[0].Version != 2 || ls.Grants[0].Install != "ins_live" {
		t.Fatalf("the secret serves %+v %v", ls, err)
	}
	if _, err := fx.d.LiveBySecret(ctx, strings.Repeat("0", 64)); !errors.Is(err, ErrNoLive) {
		t.Fatalf("another secret: %v", err)
	}
	// Opened again, the session takes a new secret and the old one stops.
	again := fx.opened(hubLive("live-3", "user@example.com"))
	if _, err := fx.d.LiveBySecret(ctx, out.Secret); !errors.Is(err, ErrNoLive) || again.Secret == out.Secret {
		t.Fatalf("the secret before still works: %v", err)
	}
}

func TestALiveSessionHoldsOnlyWhatAnInstallGivesItsPerson(t *testing.T) {
	fx, _ := liveFixture(t)
	ctx := context.Background()
	fx.vantage.PutInstall(vantage.Install{ID: "ins_job", Template: "desk", Workspace: "sales", Mode: vantage.ModePersonal, On: true}, map[string]bool{"user@example.com": true})
	fx.vantage.PutInstall(vantage.Install{ID: "ins_off", Template: "desk", Workspace: "ops", Mode: vantage.ModeLive}, map[string]bool{"user@example.com": true})
	for name, c := range map[string]struct {
		person string
		grant  vantage.LiveGrant
		why    string
	}{
		"a template Graft does not hold":       {"user@example.com", vantage.LiveGrant{Template: "mail", Install: "ins_live", Workspace: "sales"}, "mail is not a template"},
		"another version":                      {"user@example.com", vantage.LiveGrant{Template: "desk", Version: 1, Install: "ins_live", Workspace: "sales"}, "says version 2 runs"},
		"no install":                           {"user@example.com", vantage.LiveGrant{Template: "desk"}, "no install gives desk"},
		"an install the hub does not hold":     {"user@example.com", vantage.LiveGrant{Template: "desk", Install: "ins_9", Workspace: "sales"}, "holds no install ins_9"},
		"an install in another workspace":      {"user@example.com", vantage.LiveGrant{Template: "desk", Install: "ins_live", Workspace: "ops"}, "is in sales, not ops"},
		"an install that is a job":             {"user@example.com", vantage.LiveGrant{Template: "desk", Install: "ins_job", Workspace: "sales"}, "not a live template"},
		"an install switched off":              {"user@example.com", vantage.LiveGrant{Template: "desk", Install: "ins_off", Workspace: "ops"}, "desk is off in ops"},
		"an install that does not name them":   {"stranger@example.com", vantage.LiveGrant{Template: "desk", Install: "ins_live", Workspace: "sales"}, "does not name the person"},
		"an install that is off for them":      {"off@example.com", vantage.LiveGrant{Template: "desk", Install: "ins_live", Workspace: "sales"}, "desk is off for the person"},
		"the version the hub names, as served": {"user@example.com", vantage.LiveGrant{Template: "desk", Version: 2, Install: "ins_live", Workspace: "sales"}, ""},
	} {
		l := hubLive("live-"+strings.NewReplacer(" ", "-", ",", "").Replace(name), c.person)
		l.Grants = []vantage.LiveGrant{c.grant}
		out := fx.opened(l)
		switch {
		case c.why == "" && (len(out.Skipped) != 0 || len(out.Tools) != 3):
			t.Errorf("%s: %+v", name, out)
		case c.why != "" && (len(out.Tools) != 0 || len(out.Skipped) != 1 || !strings.Contains(out.Skipped[0].Why, c.why)):
			t.Errorf("%s: skipped %+v, tools %d, want %q", name, out.Skipped, len(out.Tools), c.why)
		}
	}
	// The hub decides which copy runs (ORC-2008): nothing is lent when it
	// names one Graft never kept, or while it has not said.
	in, _ := fx.vantage.Install(ctx, "ins_live", "user@example.com")
	people := map[string]bool{"user@example.com": true, "off@example.com": false}
	in.Serves = &vantage.Served{Name: "desk", Version: 1, Mark: "before"}
	fx.vantage.PutInstall(in, people)
	if out := fx.opened(hubLive("live-waits", "user@example.com")); len(out.Tools) != 0 || !strings.Contains(out.Skipped[0].Why, "keeps no copy") {
		t.Errorf("a version that waits at the hub: %+v", out)
	}
	in.Serves = nil
	fx.vantage.PutInstall(in, people)
	runs := fx.vantage.Runs
	fx.vantage.Runs = nil
	if out := fx.opened(hubLive("live-unsaid", "user@example.com")); len(out.Tools) != 0 || !strings.Contains(out.Skipped[0].Why, "has not said") {
		t.Errorf("a template the hub said nothing of: %+v", out)
	}
	fx.vantage.Runs = runs
	// A session with a template it cannot hold still holds the rest.
	l := hubLive("live-mixed", "user@example.com")
	l.Grants = append([]vantage.LiveGrant{{Template: "mail", Install: "ins_live", Workspace: "sales"}}, l.Grants...)
	out := fx.opened(l)
	if len(out.Skipped) != 1 || len(out.Tools) != 3 {
		t.Fatalf("a mixed session: %+v", out)
	}
	ls, _ := fx.d.LiveBySecret(ctx, out.Secret)
	if _, err := fx.d.CallLive(ctx, ls, "mail.read", nil); !errors.Is(err, ErrNoTool) {
		t.Errorf("a tool of a template the session does not hold: %v", err)
	}
}

// heard is an Annals that keeps each event's body.
type heard struct {
	mu     sync.Mutex
	events []string
}

func (h *heard) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	h.mu.Lock()
	h.events = append(h.events, string(raw))
	h.mu.Unlock()
	w.WriteHeader(http.StatusAccepted)
}

func TestALiveSessionsToolCallIsMadeAsThePersonWithinTheToolsReachAndItsShapeGoesToAnnals(t *testing.T) {
	fx, p := liveFixture(t)
	ctx := context.Background()
	log := &heard{}
	srv := httptest.NewServer(log)
	t.Cleanup(srv.Close)
	fx.d.annals = annals.New(srv.URL, "annals-token", "ion", slog.New(slog.NewTextHandler(io.Discard, nil)))
	out := fx.opened(hubLive("live-1", "user@example.com"))
	inputs := map[string]any{"path": "/v1.0/me/drive/root/children"}

	if res := fx.calls(out.Secret, "desk.files", inputs); res.State != "refused" || !res.Consent || len(p.calls) != 0 {
		t.Fatalf("before the person's pass: %+v, product calls %v", res, p.calls)
	}
	fx.consents("user@example.com")
	if again := fx.opened(hubLive("live-1", "user@example.com")); !again.Grant {
		t.Fatal("the open does not say Graft holds the person's grant")
	} else {
		out = again
	}
	res := fx.calls(out.Secret, "desk.files", inputs)
	if res.State != "succeeded" || !strings.Contains(res.Text, "plan.docx") || res.Evidence != 0 || len(p.calls) != 1 ||
		!strings.HasPrefix(p.calls[0], "GET /v1.0/me/drive/root/children") || !strings.Contains(p.calls[0], " Bearer pass-") {
		t.Fatalf("the call as the person: %+v %v", res, p.calls)
	}
	if p.runs[0] != " " {
		t.Errorf("a live session's call named a run: %q", p.runs[0])
	}
	if res := fx.calls(out.Secret, "desk.files", map[string]any{"path": "/v1.0/users"}); res.State != "refused" || len(p.calls) != 1 {
		t.Fatalf("a path past the tool's reach: %+v %v", res, p.calls)
	}
	ls, _ := fx.d.LiveBySecret(ctx, out.Secret)
	for _, id := range []string{"files", "desk.nope", "other.files", "desk."} {
		if _, err := fx.d.CallLive(ctx, ls, id, inputs); !errors.Is(err, ErrNoTool) {
			t.Errorf("%s: %v", id, err)
		}
	}
	// A machine tool goes through the hub's tool door, lent to the person.
	if res := fx.calls(out.Secret, "desk.lookup", map[string]any{"customer": "harbor-large"}); res.State != "succeeded" || res.Text != "Acme" {
		t.Fatalf("the machine tool: %+v", res)
	}
	if lend := fx.hub.lends[0]; lend.Person != "user@example.com" || lend.Action != "graft_acme_agent_desk" || lend.Entity != "agent_template:desk" {
		t.Errorf("the tool was lent as %+v", lend)
	}
	// Annals gets a call's shape alone.
	all := strings.Join(log.events, "\n")
	for _, want := range []string{`"verb":"live.opened"`, `"verb":"live.tool_called"`, `"on_behalf_of":"user@example.com"`, `"kind":"live_session"`, `"id":"desk/files"`, `"outcome":"refused"`, `"install":"ins_live"`} {
		if !strings.Contains(all, want) {
			t.Errorf("Annals lacks %s in\n%s", want, all)
		}
	}
	for _, never := range []string{"root/children", "plan.docx", "harbor-large", out.Secret} {
		if strings.Contains(all, never) {
			t.Errorf("Annals was sent %q", never)
		}
	}
	// A new version waits for its own yes, so the session does not carry over.
	fx.d.prog.Agents[0].Version = 3
	if res := fx.calls(out.Secret, "desk.files", inputs); res.State != "refused" || !strings.Contains(res.Text, "opens the session again") || len(p.calls) != 1 {
		t.Fatalf("a call after the template changed: %+v", res)
	}
}

func TestALiveSessionEndsWhenTheHubSaysItsPersonLeftAndItsSecretStopsWorking(t *testing.T) {
	fx, _ := liveFixture(t)
	ctx := context.Background()
	out := fx.opened(hubLive("live-1", "user@example.com"))
	if was, err := fx.d.EndLive(ctx, "live-1"); err != nil || !was {
		t.Fatalf("end: %v %v", was, err)
	}
	if _, err := fx.d.LiveBySecret(ctx, out.Secret); !errors.Is(err, ErrNoLive) {
		t.Fatalf("the secret after the end: %v", err)
	}
	if was, err := fx.d.EndLive(ctx, "live-1"); err != nil || was {
		t.Fatalf("ended twice: %v %v", was, err)
	}
	// A session the hub never ends stops at its end.
	fx.d.now = func() time.Time { return time.Now().Add(-liveLives - time.Minute) }
	old := fx.opened(hubLive("live-2", "user@example.com"))
	if _, err := fx.d.LiveBySecret(ctx, old.Secret); !errors.Is(err, ErrNoLive) {
		t.Fatalf("a secret past its end: %v", err)
	}
}

func TestTheThreeRisksAreCheckedOnALiveSessionsWholeSetTheHubsToolsIncluded(t *testing.T) {
	fx, p := liveFixture(t)
	fx.consents("user@example.com")
	mail := map[string]any{"path": "/v1.0/me/sendMail", "method": "POST", "body": map[string]any{"to": "customer@example.com"}}
	waits := func(out *LiveOpened) string {
		var ids []string
		for _, tool := range out.Tools {
			if tool.Waits {
				ids = append(ids, tool.ID)
			}
		}
		return strings.Join(ids, " ")
	}
	// The template alone reads no stranger's text, so its send goes ahead.
	quiet := hubLive("live-quiet", "user@example.com")
	quiet.Hub.Risks.Strangers = false
	out := fx.opened(quiet)
	if out.AllRisks || waits(out) != "" || len(out.HubWaits) != 0 {
		t.Fatalf("a set without all three risks: %+v", out)
	}
	if res := fx.calls(out.Secret, "desk.send", mail); res.State != "succeeded" || res.Act != "" || len(p.calls) != 1 {
		t.Fatalf("its send: %+v %v", res, p.calls)
	}
	// With the hub's tools the set has all three: it is not refused, and
	// each tool that sends out waits, the hub's own too (ORC-0068).
	out = fx.opened(hubLive("live-all", "user@example.com"))
	if !out.AllRisks || waits(out) != "desk.send" || strings.Join(out.HubWaits, " ") != "vantage_publish" || len(out.Tools) != 3 {
		t.Fatalf("a set with all three risks: %+v", out)
	}
	if res := fx.calls(out.Secret, "desk.send", mail); res.State != "waiting" || res.Act == "" || len(p.calls) != 1 {
		t.Fatalf("its send: %+v %v", res, p.calls)
	}
	if res := fx.calls(out.Secret, "desk.files", map[string]any{"path": "/v1.0/me/drive/root"}); res.State != "succeeded" {
		t.Fatalf("a tool that sends nothing out: %+v", res)
	}
	// A tool its template holds waits whatever the set is.
	fx.d.prog.Agents[0].WaitsFor = []string{"lookup"}
	out = fx.opened(quiet)
	if waits(out) != "desk.lookup" {
		t.Fatalf("a tool named in waits_for: %s", waits(out))
	}
	if res := fx.calls(out.Secret, "desk.lookup", map[string]any{"customer": "acme"}); res.State != "waiting" || len(fx.hub.lends) != 0 {
		t.Fatalf("its call: %+v", res)
	}
}

func TestAnActThatWaitsIsHeldUntilTheHubSaysThePersonClickedSend(t *testing.T) {
	fx, p := liveFixture(t)
	ctx := context.Background()
	fx.consents("user@example.com")
	out := fx.opened(hubLive("live-1", "user@example.com"))
	mail := map[string]any{"path": "/v1.0/me/sendMail", "method": "POST", "body": map[string]any{"to": "customer@example.com"}}
	held := fx.calls(out.Secret, "desk.send", mail)
	if held.State != "waiting" || held.Act == "" || len(p.calls) != 0 {
		t.Fatalf("the act: %+v %v", held, p.calls)
	}
	// Asked again before the person answers, it is the same act, still held.
	if again := fx.calls(out.Secret, "desk.send", mail); again.State != "waiting" || again.Act != held.Act {
		t.Fatalf("asked again: %+v", again)
	}
	// Nobody but the session of the act's person sends it.
	fx.opened(hubLive("live-other", "other@example.com"))
	if err := fx.d.SendLiveAct(ctx, "live-other", held.Act); !refusedLive(err, "no such act") {
		t.Fatalf("another person's session sent the act: %v", err)
	}
	if err := fx.d.SendLiveAct(ctx, "live-gone", held.Act); !refusedLive(err, "no live session live-gone") {
		t.Fatalf("a session that is not open sent the act: %v", err)
	}
	if err := fx.d.SendLiveAct(ctx, "live-1", "act-nobody-holds"); !refusedLive(err, "no such act") {
		t.Fatalf("an act nobody holds: %v", err)
	}
	if err := fx.d.SendLiveAct(ctx, "live-1", held.Act); err != nil {
		t.Fatal(err)
	}
	// The yes lets through exactly what the person read, once.
	other := map[string]any{"path": "/v1.0/me/sendMail", "method": "POST", "body": map[string]any{"to": "stranger@example.com"}}
	if res := fx.calls(out.Secret, "desk.send", other); res.State != "waiting" || res.Act == held.Act || len(p.calls) != 0 {
		t.Fatalf("another mail after the yes: %+v %v", res, p.calls)
	}
	if res := fx.calls(out.Secret, "desk.send", mail); res.State != "succeeded" || len(p.calls) != 1 || !strings.HasPrefix(p.calls[0], "POST /v1.0/me/sendMail") || !strings.Contains(p.bodies[0], "customer@example.com") {
		t.Fatalf("the act the person sent: %+v %v", res, p.calls)
	}
	next := fx.calls(out.Secret, "desk.send", mail)
	if next.State != "waiting" || next.Act == held.Act || len(p.calls) != 1 {
		t.Fatalf("the same mail again remembers the yes: %+v %v", next, p.calls)
	}
	// Cancelled, the act is forgotten, and asking again holds a new one.
	if err := fx.d.CancelLiveAct(ctx, "live-1", next.Act); err != nil {
		t.Fatal(err)
	}
	if err := fx.d.SendLiveAct(ctx, "live-1", next.Act); !refusedLive(err, "no such act") {
		t.Fatalf("a cancelled act was sent: %v", err)
	}
	if res := fx.calls(out.Secret, "desk.send", mail); res.State != "waiting" || res.Act == next.Act || len(p.calls) != 1 {
		t.Fatalf("after a cancel: %+v %v", res, p.calls)
	}
}

func TestAScheduledTurnsSessionEndsWithItsTurnAndLeavesAnActAsACardForItsPerson(t *testing.T) {
	fx, p := liveFixture(t)
	ctx := context.Background()
	fx.consents("user@example.com")
	turn := hubLive("turn-1", "user@example.com")
	turn.Scheduled = true
	out := fx.opened(turn)
	if lives := out.Until.Sub(time.Now()); lives > liveTurnLives || lives < liveTurnLives-time.Minute {
		t.Fatalf("a scheduled turn's session lives %s", lives)
	}
	if res := fx.calls(out.Secret, "desk.files", map[string]any{"path": "/v1.0/me/drive/root"}); res.State != "succeeded" {
		t.Fatalf("the turn's read as its person: %+v", res)
	}
	mail := map[string]any{"path": "/v1.0/me/sendMail", "method": "POST", "body": map[string]any{"to": "customer@example.com"}}
	held := fx.calls(out.Secret, "desk.send", mail)
	if held.State != "waiting" || held.Act == "" || !strings.Contains(held.Text, "nobody is here") || len(p.calls) != 1 {
		t.Fatalf("the turn's act: %+v %v", held, p.calls)
	}
	// Nobody is there to click, so the turn's own session sends nothing.
	if err := fx.d.SendLiveAct(ctx, "turn-1", held.Act); !refusedLive(err, "scheduled turn") {
		t.Fatalf("a scheduled turn sent its act: %v", err)
	}
	if was, err := fx.d.EndLive(ctx, "turn-1"); err != nil || !was {
		t.Fatalf("the turn's end: %v %v", was, err)
	}
	if _, err := fx.d.LiveBySecret(ctx, out.Secret); !errors.Is(err, ErrNoLive) {
		t.Fatalf("the turn's secret after its end: %v", err)
	}
	// The person reads the card later, in their own session, and sends it.
	own := fx.opened(hubLive("live-1", "user@example.com"))
	if err := fx.d.SendLiveAct(ctx, "live-1", held.Act); err != nil {
		t.Fatal(err)
	}
	if res := fx.calls(own.Secret, "desk.send", mail); res.State != "succeeded" || len(p.calls) != 2 {
		t.Fatalf("the card sent from the person's own session: %+v %v", res, p.calls)
	}
}

func TestOnlyTheSenderTheEstateNamesSpeaksForLiveSessions(t *testing.T) {
	fx, _ := liveFixture(t)
	if fx.d.LiveSender("vantage") || fx.d.LiveSender("") {
		t.Fatal("a Graft with no live sender set let one in")
	}
	fx.d.cfg.LiveSender = "vantage"
	if !fx.d.LiveSender("vantage") || fx.d.LiveSender("broker") || fx.d.LiveSender("") {
		t.Fatal("the live sender is not the one the estate names")
	}
}

func TestALiveTemplateIsACatalogEntryWithNoTestsToRun(t *testing.T) {
	fx, _ := liveFixture(t)
	ctx := context.Background()
	fx.d.prog.Shelf = programtest.Shelf(t, strings.ReplaceAll(deskShelf, "PRODUCT", "https://files.example.com")+`
- { id: catalog, authority: person, product: "https://catalog.example.com", description: The catalog., mcp: true, serve: { url: CATALOG_URL }, levels: [{ name: read, scopes: ["api://catalog/.default"], paths: [/mcp], tools: [search] }, { name: use, tools: [edit], changes: true }, { name: run }] }
`)
	fx.d.KeepTemplates(ctx)
	if got, err := fx.st.TemplateTest(ctx, "desk", 2); err != nil || got != nil {
		t.Fatalf("a live template was tested: %+v %v", got, err)
	}
	if len(fx.hub.templates) == 0 || !strings.Contains(fx.hub.templates[0], "desk") {
		t.Fatalf("the catalog's entries: %v", fx.hub.templates)
	}
	// The conversations' hub is told of it too, by the mark Graft keeps its
	// copy under, or the hub could name no version to run.
	told := fx.vantage.Announced()
	if len(told) == 0 || !fx.d.announced.Load() {
		t.Fatal("the hub was not told which templates exist")
	}
	a := told[0].Templates[0]
	if got, err := fx.d.keptCopy(ctx, a.Name, a.Version, a.Mark); err != nil || got == nil || got.Name != "desk" || a.Runs != "live" || a.Reaches == "" || a.Tools == "" {
		t.Fatalf("the hub was told %+v, and Graft keeps %v of it: %v", a, got, err)
	}
	// It is told the shelf in words, and each tool the template holds.
	if want := []vantage.HeldTool{{Tool: "files", Level: "read"}, {Tool: "send", Level: "send", Waits: slices.Contains(fx.d.prog.Agents[0].WaitsFor, "send")}, {Tool: "lookup", Level: "use"}}; !slices.Equal(a.Holds, want) {
		t.Fatalf("the hub was told the template holds %+v", a.Holds)
	}
	raw, err := json.Marshal(told[0].Shelf)
	if err != nil || len(told[0].Shelf) != 4 {
		t.Fatalf("the hub was told the shelf as %s: %v", raw, err)
	}
	for _, s := range told[0].Shelf {
		switch top := s.Levels[len(s.Levels)-1]; s.ID {
		case "files":
			if s.Product == "" || top.Changes || top.SendsOut || s.Description != "Reads your files." {
				t.Fatalf("files was told as %+v", s)
			}
		case "send":
			if !top.Changes || !top.SendsOut {
				t.Fatalf("send was told as %+v", s)
			}
		case "lookup":
			if s.Product != "" || s.Authority != program.AsMachine {
				t.Fatalf("lookup was told as %+v", s)
			}
		case "catalog":
			// A level holds what the ones below it do.
			if len(s.Levels) != 3 || s.Levels[0].Changes || !s.Levels[1].Changes || !s.Levels[2].Changes {
				t.Fatalf("catalog was told as %+v", s)
			}
		}
	}
	// Never an address, a scope, a path, or a call (ORC-1023 point 10).
	for _, secret := range []string{"://", "Files.Read.All", "Mail.Send", "/v1.0/", "/mcp", "search", "acme_lookup", "api:", "_URL"} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("the hub was told %q: %s", secret, raw)
		}
	}
	// A hub that did not take the list is told again.
	fx.vantage.Down = true
	fx.d.announce(ctx)
	if fx.d.announced.Load() {
		t.Fatal("a list the hub did not take counts as told")
	}
}

// mail is a personal live template: tools over one person's own mail and
// calendar, which an admin switches on for the whole organization
// (ORC-0067). Its draft tool names its calls, so it cannot send.
const mailLive = `
name: mail
version: 3
owner: lead@example.com
runs: live
covers: personal
identity: agent-mail
tools: { read: use, draft: use, calendar: use, free-time: use, invite: use }
risks: { strangers: true, private: true, acts: true }
waits_for: [invite]
`

// mailShelf holds the mail template's tools.
const mailShelf = `
- { id: read, authority: person, product: PRODUCT, description: Reads and searches your mail., serve: { url: READ_URL }, levels: [{ name: use, scopes: [Mail.Read], paths: [/v1.0/me/messages, /v1.0/me/mailFolders] }] }
- id: draft
  authority: person
  product: PRODUCT
  undo: true
  description: Writes a draft in your mailbox. It cannot send.
  serve: { url: DRAFT_URL }
  levels:
  - name: use
    scopes: [Mail.ReadWrite]
    paths: [/v1.0/me/messages]
    changes: true
    calls: [POST /v1.0/me/messages, PATCH /v1.0/me/messages/*, POST /v1.0/me/messages/*/createReply]
- { id: calendar, authority: person, product: PRODUCT, description: Reads your calendar., serve: { url: CALENDAR_URL }, levels: [{ name: use, scopes: [Calendars.Read], paths: [/v1.0/me/calendarView, /v1.0/me/events] }] }
- { id: free-time, authority: person, product: PRODUCT, description: Finds a time that is free., serve: { url: FREE_URL }, levels: [{ name: use, scopes: [Calendars.Read], paths: [/v1.0/me/findMeetingTimes], calls: [POST /v1.0/me/findMeetingTimes] }] }
- { id: invite, authority: person, product: PRODUCT, description: Invites people to a meeting., serve: { url: INVITE_URL }, levels: [{ name: use, scopes: [Calendars.ReadWrite], paths: [/v1.0/me/events], changes: true, sends_out: true, calls: [POST /v1.0/me/events] }] }
`

// setFixture is the live fixture with the mail template beside desk: a
// person's whole set is their personal tools and each workspace template
// that covers them.
func setFixture(t *testing.T) (*fixture, *product) {
	t.Helper()
	fx, p := liveFixture(t)
	tmpl := programtest.Template(t, mailLive, strings.ReplaceAll(mailShelf, "PRODUCT", fx.d.prog.Agents[0].Tool("files").Product))
	fx.d.prog.Agents = append(fx.d.prog.Agents, tmpl)
	return fx, p
}

// hubSet is the live session the hub holds for a person with the mail
// template beside desk, and hub tools that add no risk of their own.
func hubSet(id, person string) vantage.Live {
	l := hubLive(id, person)
	l.Hub.Risks = vantage.LiveRisks{}
	l.Grants = append(l.Grants, vantage.LiveGrant{Template: "mail"})
	return l
}

func toolIDs(out *LiveOpened) string {
	var ids []string
	for _, tool := range out.Tools {
		ids = append(ids, tool.ID)
	}
	return strings.Join(ids, " ")
}

const mailTools = "mail.read mail.draft mail.calendar mail.free-time mail.invite"

func TestAnAdminSwitchesAPersonalTemplateOnForTheWholeOrganizationAndOffAgain(t *testing.T) {
	fx, _ := setFixture(t)
	skipped := func(id, person, want string) {
		t.Helper()
		out := fx.opened(hubSet(id, person))
		var why string
		for _, s := range out.Skipped {
			if s.Template == "mail" {
				why = s.Why
			}
		}
		if !strings.Contains(why, want) || strings.Contains(toolIDs(out), "mail.") {
			t.Fatalf("%s: skipped %+v, tools %s, want %q", id, out.Skipped, toolIDs(out), want)
		}
	}
	// Nobody switched it on: the hub's word that the session holds it is not enough.
	skipped("live-none", "user@example.com", "has not switched mail on")
	// The switch names a version: one the admin did not switch on waits for them.
	fx.vantage.PutSwitch(vantage.Switch{Template: "mail", Version: 2, On: true, By: "admin@example.com"})
	skipped("live-old", "user@example.com", "names version 2 of mail, and says version 3 runs")
	// On, it is every person's consent: nobody is asked one by one, and no
	// install names anybody.
	fx.vantage.PutSwitch(vantage.Switch{Template: "mail", Version: 3, On: true, By: "admin@example.com"}, "guest@example.net")
	for _, person := range []string{"user@example.com", "other@example.com", "stranger@example.com"} {
		out := fx.opened(hubSet("live-on-"+strings.Split(person, "@")[0], person))
		if !strings.Contains(toolIDs(out), mailTools) {
			t.Fatalf("%s: tools %s, skipped %+v", person, toolIDs(out), out.Skipped)
		}
	}
	skipped("live-guest", "guest@example.net", "not one of the organization")
	// A newer version waits at the hub, and the one switched on serves
	// meanwhile from the copy Graft kept, in a session open already too.
	open := fx.opened(hubSet("live-before", "user@example.com"))
	mail := fx.d.prog.Template("mail")
	if err := fx.d.keepVersion(context.Background(), mail); err != nil {
		t.Fatal(err)
	}
	was, all := vantage.Served{Name: "mail", Version: 3, Mark: hub.Mark(mail)}, mail.Tools
	mail.Version, mail.Tools = 4, mail.Tools[:1]
	fx.vantage.PutSwitch(vantage.Switch{Template: "mail", Version: 3, On: true, Serves: &was})
	if out := fx.opened(hubSet("live-kept", "user@example.com")); !strings.Contains(toolIDs(out), mailTools) {
		t.Fatalf("the version switched on: tools %s, skipped %+v", toolIDs(out), out.Skipped)
	}
	if ls, err := fx.d.LiveBySecret(context.Background(), open.Secret); err != nil || len(fx.d.LiveTools(context.Background(), ls).Tools) != len(open.Tools) {
		t.Fatalf("the open session lost its version: %v", err)
	}
	was.Mark = "gone"
	skipped("live-unkept", "user@example.com", "keeps no copy")
	mail.Version, mail.Tools = 3, all
	// An admin who holds the person's agent back in it leaves the session
	// what the limit lets through.
	fx.vantage.PutSwitch(vantage.Switch{Template: "mail", Version: 3, On: true})
	back := hubSet("live-back", "user@example.com")
	back.Apps = map[string]string{"mail": "read"}
	if got := toolIDs(fx.opened(back)); !strings.HasSuffix(got, "mail.read mail.calendar mail.free-time") {
		t.Fatalf("mail held at read: %s", got)
	}
	// The switch gives it, whatever install the hub named beside it.
	named := hubSet("live-named", "user@example.com")
	named.Grants[1] = vantage.LiveGrant{Template: "mail", Install: "ins_9", Workspace: "sales"}
	out := fx.opened(named)
	ls, err := fx.d.LiveBySecret(context.Background(), out.Secret)
	if err != nil || !ls.Holds("mail") || ls.Grants[1].Install != "" || ls.Grants[1].Version != 3 || ls.Grants[0].Install != "ins_live" {
		t.Fatalf("the session's grants: %+v %v", ls, err)
	}
	// A hub that does not answer is no refusal: the hub sends the open again.
	fx.vantage.Down = true
	if _, err := fx.d.OpenLive(context.Background(), "live-named", "user@example.com"); err == nil || refusedLive(err, "") {
		t.Fatalf("a switch that could not be read: %v", err)
	}
	fx.vantage.Down = false
	// Off again, the same way.
	fx.vantage.PutSwitch(vantage.Switch{Template: "mail", Version: 3, By: "admin@example.com"})
	skipped("live-off", "user@example.com", "switched off for the organization")
}

func TestALiveSessionHoldsThePersonsWholeSetPersonalAndWorkspace(t *testing.T) {
	fx, _ := setFixture(t)
	fx.vantage.PutSwitch(vantage.Switch{Template: "mail", Version: 3, On: true})
	// A person an install covers holds the workspace template's tools and
	// their personal ones, as one set.
	out := fx.opened(hubSet("live-1", "user@example.com"))
	if got := toolIDs(out); got != "desk.files desk.send desk.lookup "+mailTools || len(out.Skipped) != 0 {
		t.Fatalf("the whole set: %s, skipped %+v", got, out.Skipped)
	}
	// The set is checked as one: mail reads text from strangers, so desk's
	// send waits beside mail's invite, though neither template alone holds it.
	var waits []string
	for _, tool := range out.Tools {
		if tool.Waits {
			waits = append(waits, tool.ID)
		}
	}
	if !out.AllRisks || strings.Join(waits, " ") != "desk.send mail.invite" {
		t.Fatalf("the set's check: all %v, waits %v", out.AllRisks, waits)
	}
	// A person no install covers still holds their personal tools.
	out = fx.opened(hubSet("live-2", "stranger@example.com"))
	if got := toolIDs(out); got != mailTools || len(out.Skipped) != 1 || out.Skipped[0].Template != "desk" {
		t.Fatalf("a person with no workspace template: %s, skipped %+v", got, out.Skipped)
	}
}

func TestAMailToolDraftsAndCannotSendAndAnInviteWaitsForThePersonsSend(t *testing.T) {
	fx, p := setFixture(t)
	ctx := context.Background()
	fx.vantage.PutSwitch(vantage.Switch{Template: "mail", Version: 3, On: true})
	fx.consents("user@example.com")
	out := fx.opened(hubSet("live-1", "user@example.com"))
	sent := 0
	call := func(tool, method, at string, body map[string]any, state, want string) *ToolResult {
		t.Helper()
		inputs := map[string]any{"path": at, "method": method}
		if body != nil {
			inputs["body"] = body
		}
		res := fx.calls(out.Secret, tool, inputs)
		if res.State == "succeeded" {
			sent++
		}
		if res.State != state || !strings.Contains(res.Text, want) || len(p.calls) != sent {
			t.Fatalf("%s %s %s: %+v, want %s %q; the product took %d calls, want %d", tool, method, at, res, state, want, len(p.calls), sent)
		}
		if state == "succeeded" && !strings.HasPrefix(p.calls[sent-1], method+" "+at) {
			t.Fatalf("%s: the product took %s", tool, p.calls[sent-1])
		}
		return res
	}
	note := map[string]any{"subject": "The plan", "body": map[string]any{"content": "Here it is."}}

	// Mail: it reads and searches, and reads only.
	if res := fx.calls(out.Secret, "mail.read", map[string]any{"path": "/v1.0/me/messages", "query": map[string]any{"$search": "plan"}}); res.State != "succeeded" || !strings.Contains(p.calls[0], "search=plan") {
		t.Fatalf("a search: %+v %v", res, p.calls)
	}
	sent++
	call("mail.read", "GET", "/v1.0/me/mailFolders/inbox/messages", nil, "succeeded", "")
	call("mail.read", "POST", "/v1.0/me/messages", note, "refused", "reads only")

	// A draft: written, changed, and a reply begun; never sent.
	call("mail.draft", "POST", "/v1.0/me/messages", note, "succeeded", "")
	call("mail.draft", "PATCH", "/v1.0/me/messages/AAA", note, "succeeded", "")
	call("mail.draft", "POST", "/v1.0/me/messages/AAA/createReply", nil, "succeeded", "")
	call("mail.draft", "GET", "/v1.0/me/messages/AAA", nil, "succeeded", "")
	for _, c := range [][2]string{
		{"POST", "/v1.0/me/messages/AAA/send"},
		{"POST", "/v1.0/me/messages/AAA/reply"},
		{"POST", "/v1.0/me/messages/AAA/forward"},
		{"POST", "/v1.0/me/messages/AAA/createReply/send"},
		{"PATCH", "/v1.0/me/messages/AAA%2Fsend"},
		{"DELETE", "/v1.0/me/messages/AAA"},
	} {
		call("mail.draft", c[0], c[1], note, "refused", "makes only these calls past a read")
	}
	call("mail.draft", "POST", "/v1.0/me/sendMail", note, "refused", "reaches only")

	// The calendar: read, and a free time found by a call that changes nothing.
	call("mail.calendar", "GET", "/v1.0/me/calendarView", nil, "succeeded", "")
	call("mail.calendar", "POST", "/v1.0/me/events", note, "refused", "reads only")
	call("mail.free-time", "POST", "/v1.0/me/findMeetingTimes", map[string]any{"meetingDuration": "PT30M"}, "succeeded", "")
	call("mail.free-time", "POST", "/v1.0/me/events", note, "refused", "reaches only")

	// An invite reaches other people, so it waits for the person's Send.
	invite := map[string]any{"subject": "The plan", "attendees": []any{map[string]any{"emailAddress": map[string]any{"address": "customer@example.com"}}}}
	held := call("mail.invite", "POST", "/v1.0/me/events", invite, "waiting", "")
	if held.Act == "" {
		t.Fatal("the invite waits under no act")
	}
	if err := fx.d.SendLiveAct(ctx, "live-1", held.Act); err != nil {
		t.Fatal(err)
	}
	call("mail.invite", "POST", "/v1.0/me/events", invite, "succeeded", "")
	if !strings.Contains(p.bodies[len(p.bodies)-1], "customer@example.com") {
		t.Errorf("the invite the person sent: %s", p.bodies[len(p.bodies)-1])
	}
	call("mail.invite", "POST", "/v1.0/me/events", invite, "waiting", "")
}

// How a version's test went reaches the hub before the next template's test
// starts: told only after the whole pass, a new version waits on every
// other template's tests to serve.
func TestHowATemplatesTestWentIsToldBeforeTheNextOnesTest(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	own := strings.Replace(briefWriter, "image: registry.example.com/agents/brief-writer:1.0.0\n", "", 1)
	first := programtest.Template(t, own, writerShelf)
	second := programtest.Template(t, strings.Replace(own, "name: brief-writer", "name: note-writer", 1), writerShelf)
	fx.d.prog.Agents = []*program.Template{first, second}
	fx.d.KeepTemplates(ctx)
	var told []string
	for _, l := range fx.vantage.Announced() {
		told = append(told, l.Templates[0].Tested+" | "+l.Templates[1].Tested)
	}
	// The stand-in runtime answers nothing, so each test ends as failed.
	if len(told) != 3 || !strings.HasPrefix(told[1], "failed") || !strings.HasSuffix(told[1], "| not yet run") || strings.HasSuffix(told[2], "| not yet run") {
		t.Fatalf("the hub was told %q", told)
	}
}
