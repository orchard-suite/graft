package web

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/orchard-suite/graft/internal/auth"
	"github.com/orchard-suite/graft/internal/desk"
	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/store"
)

// fakeLive is the desk's live sessions, as the ports see them: the hub
// holds live-1 for user@example.com, and its send waits for the person.
type fakeLive struct {
	// open are the open sessions, by secret; acts the acts that wait, and
	// whether each was sent.
	open  map[string]*store.LiveSession
	acts  map[string]bool
	calls []string
	// down says the hub does not answer the read-back.
	down bool
}

func (f *fakeDesk) LiveSender(sender string) bool { return sender == "vantage" }

func (f *fakeDesk) OpenLive(_ context.Context, session, person string) (*desk.LiveOpened, error) {
	switch {
	case f.live.down:
		return nil, errors.New("read the live session back: the hub did not answer")
	case session != "live-1" || person != "user@example.com":
		return nil, desk.ErrLiveRefused("the hub holds no live session " + session)
	}
	if f.live.open == nil {
		f.live.open, f.live.acts = map[string]*store.LiveSession{}, map[string]bool{}
	}
	ls := &store.LiveSession{ID: session, Person: person}
	f.live.open["live-secret"] = ls
	return &desk.LiveOpened{Session: session, Secret: "live-secret", Until: time.Now().Add(time.Hour), Grant: true,
		Tools: f.LiveTools(context.Background(), ls).Tools, Skipped: []desk.LiveSkipped{}, AllRisks: true, HubWaits: []string{"vantage_publish"}}, nil
}

func (f *fakeDesk) EndLive(_ context.Context, session string) (bool, error) {
	for secret, ls := range f.live.open {
		if ls.ID == session {
			delete(f.live.open, secret)
			return true, nil
		}
	}
	return false, nil
}

func (f *fakeDesk) liveAct(session, act string) error {
	if _, held := f.live.acts[act]; !held || session != "live-1" {
		return desk.ErrLiveRefused("no such act waits for this session's person")
	}
	return nil
}

func (f *fakeDesk) SendLiveAct(_ context.Context, session, act string) error {
	if err := f.liveAct(session, act); err != nil {
		return err
	}
	f.live.acts[act] = true
	return nil
}

func (f *fakeDesk) CancelLiveAct(_ context.Context, session, act string) error {
	if err := f.liveAct(session, act); err != nil {
		return err
	}
	delete(f.live.acts, act)
	return nil
}

func (f *fakeDesk) LiveBySecret(_ context.Context, secret string) (*store.LiveSession, error) {
	if ls := f.live.open[secret]; ls != nil {
		return ls, nil
	}
	return nil, desk.ErrNoLive
}

func (f *fakeDesk) LiveTools(context.Context, *store.LiveSession) desk.ToolList {
	return desk.ToolList{Default: program.NonProduction, Tools: []desk.ToolInfo{{ID: "desk.files", Tier: "person"}, {ID: "desk.send", Tier: "person", Waits: true}}}
}

func (f *fakeDesk) StreamLive(_ context.Context, _ *store.LiveSession, _ string, _ desk.FileAsk) (*desk.FileAnswer, error) {
	return nil, desk.ErrNoTool
}

func (f *fakeDesk) CallLive(_ context.Context, ls *store.LiveSession, id string, _ map[string]any) (*desk.ToolResult, error) {
	f.live.calls = append(f.live.calls, ls.ID+" "+id)
	switch {
	case id == "desk.files":
		return &desk.ToolResult{State: "succeeded", Text: "plan.docx"}, nil
	case id == "desk.send" && f.live.acts["act-1"]:
		delete(f.live.acts, "act-1")
		return &desk.ToolResult{State: "succeeded", Text: "sent"}, nil
	case id == "desk.send":
		f.live.acts["act-1"] = false
		return &desk.ToolResult{State: "waiting", Text: "This act waits for the person.", Act: "act-1"}, nil
	}
	return nil, desk.ErrNoTool
}

// liveEvents is the site's events port with two senders: the broker, and
// the hub, which the estate names as the one that opens live sessions.
func (s *site) liveEvents() http.Handler {
	s.t.Helper()
	dir := s.t.TempDir()
	for sender, token := range map[string]string{"broker": "broker-token", "vantage": "hub-token"} {
		if err := os.WriteFile(filepath.Join(dir, sender), []byte(token), 0o600); err != nil {
			s.t.Fatal(err)
		}
	}
	log := discard
	if s.log != nil {
		log = s.log
	}
	return New(s.st, s.desk, nil, log, "test", "https://graft.example.com").Events(auth.Apps(dir, discard))
}

func TestOnlyTheHubOpensALiveSessionOnTheEventsPortAndItsSecretOpensTheGate(t *testing.T) {
	s := newSite(t)
	h := s.liveEvents()
	hub := map[string]string{"Authorization": "Bearer hub-token"}
	open := `{"session":"live-1","person":"user@example.com"}`
	var refused map[string]string
	if code := s.call(h, "POST", "/v1/live", open, nil, nil); code != http.StatusUnauthorized {
		t.Fatalf("no token: %d", code)
	}
	// Another sender's token is good on the port, and opens no session.
	for _, c := range [][2]string{{"POST", "/v1/live"}, {"DELETE", "/v1/live/live-1"}, {"POST", "/v1/live/live-1/acts/act-1/send"}, {"DELETE", "/v1/live/live-1/acts/act-1"}} {
		if code := s.call(h, c[0], c[1], open, map[string]string{"Authorization": "Bearer broker-token"}, &refused); code != http.StatusForbidden || !strings.Contains(refused["error"], "opens no live sessions") {
			t.Fatalf("the broker's token, %s %s: %d %v", c[0], c[1], code, refused)
		}
	}
	if code := s.call(h, "POST", "/v1/live", `{"session":"live-9","person":"user@example.com"}`, hub, &refused); code != http.StatusForbidden || !strings.Contains(refused["error"], "holds no live session live-9") {
		t.Fatalf("a session the hub does not hold: %d %v", code, refused)
	}
	s.desk.live.down = true
	if code := s.call(h, "POST", "/v1/live", open, hub, &refused); code != http.StatusServiceUnavailable || !strings.Contains(refused["error"], "send it again") {
		t.Fatalf("a read-back that failed: %d %v", code, refused)
	}
	s.desk.live.down = false
	var opened desk.LiveOpened
	if code := s.call(h, "POST", "/v1/live", open, hub, &opened); code != http.StatusCreated || opened.Secret != "live-secret" || !opened.Grant || !opened.AllRisks ||
		len(opened.Tools) != 2 || !opened.Tools[1].Waits || opened.HubWaits[0] != "vantage_publish" {
		t.Fatalf("opened: %d %+v", code, opened)
	}

	// The secret is the one thing the gate's port trusts for the session.
	secret := map[string]string{"Authorization": "Bearer " + opened.Secret}
	var list desk.ToolList
	if code := s.call(s.handle, "GET", "/tools", "", secret, &list); code != http.StatusOK || len(list.Tools) != 2 || list.Tools[0].ID != "desk.files" {
		t.Fatalf("the session's tools: %d %+v", code, list)
	}
	if code := s.call(s.handle, "GET", "/tools", "", hub, nil); code != http.StatusUnauthorized {
		t.Fatalf("the hub's events token on the gate: %d", code)
	}
	var res desk.ToolResult
	if code := s.call(s.handle, "POST", "/tools/desk.files/call", `{"inputs":{"path":"/v1.0/me/drive/root"}}`, secret, &res); code != http.StatusOK || res.State != "succeeded" || res.Text != "plan.docx" {
		t.Fatalf("a call: %d %+v", code, res)
	}
	if code := s.call(s.handle, "POST", "/tools/desk.nope/call", `{}`, secret, nil); code != http.StatusNotFound {
		t.Fatalf("a tool the session does not hold: %d", code)
	}
	// A live session holds no model.
	if code := s.call(s.handle, "POST", "/model/v1/messages", `{}`, secret, nil); code == http.StatusOK {
		t.Fatalf("the model's door opened to a live session's secret: %d", code)
	}

	// An act that waits is held until the hub says the person clicked Send.
	if code := s.call(s.handle, "POST", "/tools/desk.send/call", `{"inputs":{"path":"/v1.0/me/sendMail"}}`, secret, &res); code != http.StatusOK || res.State != "waiting" || res.Act != "act-1" {
		t.Fatalf("the act: %d %+v", code, res)
	}
	if code := s.call(h, "POST", "/v1/live/live-1/acts/act-9/send", "", hub, &refused); code != http.StatusForbidden || !strings.Contains(refused["error"], "no such act") {
		t.Fatalf("an act nobody holds: %d %v", code, refused)
	}
	var sent map[string]string
	if code := s.call(h, "POST", "/v1/live/live-1/acts/act-1/send", "", hub, &sent); code != http.StatusOK || sent["state"] != "sent" {
		t.Fatalf("send: %d %v", code, sent)
	}
	if code := s.call(s.handle, "POST", "/tools/desk.send/call", `{"inputs":{"path":"/v1.0/me/sendMail"}}`, secret, &res); code != http.StatusOK || res.State != "succeeded" {
		t.Fatalf("the act after Send: %d %+v", code, res)
	}
	_ = s.call(s.handle, "POST", "/tools/desk.send/call", `{"inputs":{"path":"/v1.0/me/sendMail"}}`, secret, &res)
	if code := s.call(h, "DELETE", "/v1/live/live-1/acts/act-1", "", hub, &sent); code != http.StatusOK || sent["state"] != "cancelled" {
		t.Fatalf("cancel: %d %v", code, sent)
	}

	// The hub says the person left, and the secret stops working.
	var ended map[string]bool
	if code := s.call(h, "DELETE", "/v1/live/live-1", "", hub, &ended); code != http.StatusOK || !ended["ended"] {
		t.Fatalf("end: %d %v", code, ended)
	}
	if code := s.call(s.handle, "GET", "/tools", "", secret, nil); code != http.StatusUnauthorized {
		t.Fatalf("the secret after the end: %d", code)
	}
	if code := s.call(h, "DELETE", "/v1/live/live-1", "", hub, &ended); code != http.StatusOK || ended["ended"] {
		t.Fatalf("ended twice: %d %v", code, ended)
	}
	if got := strings.Join(s.desk.live.calls, ", "); got != "live-1 desk.files, live-1 desk.nope, live-1 desk.send, live-1 desk.send, live-1 desk.send" {
		t.Errorf("the desk was called: %s", got)
	}
}

func TestASecretThatServesNothingIsRefusedAtTheHandle(t *testing.T) {
	s := newSite(t)
	var refused map[string]string
	if code := s.call(s.handle, "GET", "/tools", "", map[string]string{"Authorization": "Bearer nobody"}, &refused); code != http.StatusUnauthorized || !strings.Contains(refused["error"], "no live session") {
		t.Fatalf("a secret that serves nothing: %d %v", code, refused)
	}
}

// The web fake holds no served act: the desk's tests prove the hold.
func (f *fakeDesk) ActWaits(context.Context, string, string, string) (bool, error) { return false, nil }

func (f *fakeDesk) HoldServed(context.Context, string, string, map[string]any) (string, error) {
	return "", desk.ErrNoHandle
}

func (f *fakeDesk) SendHeld(context.Context, string, string, string, map[string]any) (*desk.ToolResult, error) {
	return nil, desk.ErrLiveRefused("no such act waits for this person")
}

func (f *fakeDesk) CancelHeld(context.Context, string, string, string) error {
	return desk.ErrLiveRefused("no such act waits for this person")
}
