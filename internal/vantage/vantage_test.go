package vantage

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// hub is a stand-in for a Vantage hub's REST API: it keeps each call it
// was sent, and answers as the hub does.
type hub struct {
	mu      sync.Mutex
	calls   []string
	queries []url.Values
	keys    []string
	feed    []Change
	// page, when set, is the feed's whole answer, as the hub writes it.
	page string
}

// attached is the query of the last file the hub was sent.
func (h *hub) attached() url.Values {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := len(h.calls) - 1; i >= 0; i-- {
		if strings.HasPrefix(h.calls[i], "POST /items/") && strings.Contains(h.calls[i], "/files ") {
			return h.queries[i]
		}
	}
	return url.Values{}
}

func (h *hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	if r.Header.Get("Authorization") != "Bearer vat_test" {
		http.Error(w, `{"error":"no token"}`, http.StatusUnauthorized)
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/api/v1")
	h.calls = append(h.calls, r.Method+" "+path+" "+string(body))
	h.queries = append(h.queries, r.URL.Query())
	if r.Method != http.MethodGet {
		h.keys = append(h.keys, r.Header.Get("Idempotency-Key"))
	}
	switch {
	case r.Method == http.MethodGet && path == "/workspaces":
		fmt.Fprint(w, `{"workspaces":[{"slug":"acme"}]}`)
	case r.Method == http.MethodGet && path == "/me":
		fmt.Fprint(w, `{"userId":"u1","agent":{"id":"agt_graft01","label":"Graft"}}`)
	case r.Method == http.MethodGet && path == "/items/WORK-9":
		fmt.Fprint(w, `{"card":{"title":"Orders page is blank","state":"doing","owner":"owner@example.com","version":55,`+
			`"related":{"links":[{"label":"Waits on","targets":[{"text":"WORK-3","title":"Fix the API","url":"https://vantage.example.com/w/acme/work/WORK-3"}]}]}},"body":"Nothing shows."}`)
	case r.Method == http.MethodGet && path == "/items/WORK-9/notes" && r.URL.Query().Get("before") == "":
		fmt.Fprint(w, `{"lines":["### 10:02 lead@example.com\n\nsecond","### 10:01 lead@example.com\n\nfirst"],"total":3,"next":40}`)
	case r.Method == http.MethodGet && path == "/items/WORK-9/notes":
		fmt.Fprint(w, `{"lines":["### 09:00 owner@example.com\n\nzeroth"],"total":3}`)
	case r.Method == http.MethodPut && path == "/items":
		fmt.Fprint(w, `{"status":"done","key":"WORK-7","line":"WORK-7 created"}`)
	case r.Method == http.MethodGet && path == "/items/WORK-7":
		fmt.Fprint(w, `{"card":{"state":"doing","version":41}}`)
	case r.Method == http.MethodPost && path == "/items/WORK-7/files":
		h.feed = append(h.feed, Change{Position: 42, Item: "WORK-7", Kind: "WORK", Type: "attached", Data: Data{FileID: "f1", Name: "r1-shot_1.png"}})
		fmt.Fprint(w, `{"status":"done","key":"WORK-7","line":"attached"}`)
	case r.Method == http.MethodGet && path == "/changes" && h.page != "":
		fmt.Fprint(w, h.page)
	case r.Method == http.MethodGet && path == "/changes":
		after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
		out, next := []Change{}, after
		for _, c := range h.feed {
			if c.Position > after {
				out, next = append(out, c), c.Position
			}
		}
		raw, _ := json.Marshal(out)
		fmt.Fprintf(w, `{"changes":%s,"next":%d}`, raw, next)
	case r.Method == http.MethodGet && path == "/kinds/WORK":
		fmt.Fprint(w, `{"kind":{"prefix":"WORK","states":[{"id":"open","class":"not-started"},{"id":"doing","class":"in-progress"},{"id":"waiting","class":"in-progress","waits":true},{"id":"done","class":"done"}],"moves":[{"from":"open","to":"doing"},{"from":"doing","to":"done","who":["holder"]}]},"counts":{}}`)
	case r.Method == http.MethodPost && path == "/items/WORK-7/move" && strings.Contains(string(body), `"to":"nowhere"`):
		http.Error(w, `{"error":"WORK-7 did not move"}`, http.StatusConflict)
	default:
		fmt.Fprint(w, `{"status":"done","key":"WORK-7","line":"ok"}`)
	}
}

func TestEachCallIsTheHubsVerbWithAKeySoAWriteSentTwiceLandsOnce(t *testing.T) {
	h := &hub{}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c := New(srv.URL+"/", "vat_test")
	ctx := context.Background()
	if err := c.Open(ctx); err != nil {
		t.Fatal(err)
	}
	it, err := c.File(ctx, "WORK", "r1", Filing{Title: "Orders", Body: "What was asked"})
	if err != nil || it.Key != "WORK-7" || it.URL != srv.URL+"/w/acme/work/WORK-7" {
		t.Fatalf("filed %+v %v", it, err)
	}
	for _, call := range []func() error{
		func() error { return c.Note(ctx, "WORK-7", "Round 1 is ready.") },
		func() error { return c.Claim(ctx, "WORK-7", 60) },
		func() error { return c.Move(ctx, "WORK-7", "doing", "Graft is investigating.") },
		func() error { return c.Ask(ctx, "WORK-7", "Decide round 1.", nil) },
		func() error { return c.Describe(ctx, "WORK-7", Filing{Body: "Round 2"}) },
		func() error { return c.Release(ctx, "WORK-7") },
	} {
		if err := call(); err != nil {
			t.Fatal(err)
		}
	}
	state, version, err := c.State(ctx, "WORK-7")
	if err != nil || state != "doing" || version != 41 {
		t.Errorf("state %q version %d %v", state, version, err)
	}
	want := []string{
		`GET /workspaces `,
		`GET /me `,
		`PUT /items {"body":"What was asked","kind":"WORK","ref":"r1","title":"Orders"}`,
		`POST /items/WORK-7/notes {"text":"Round 1 is ready."}`,
		`POST /items/WORK-7/hold {"claim":60}`,
		`POST /items/WORK-7/move {"note":"Graft is investigating.","to":"doing"}`,
		`POST /items/WORK-7/move {"ask":"Decide round 1."}`,
		`PUT /items {"body":"Round 2","item":"WORK-7"}`,
		`POST /items/WORK-7/release {}`,
		`GET /items/WORK-7 `,
	}
	if got := strings.Join(h.calls, "\n"); got != strings.Join(want, "\n") {
		t.Errorf("calls:\n%s\nwant:\n%s", got, strings.Join(want, "\n"))
	}
	if h.keys[0] != "graft:file:r1" {
		t.Errorf("filing is keyed by the request, so filing twice makes one item: %q", h.keys[0])
	}
	seen := map[string]bool{}
	for _, k := range h.keys {
		if k == "" || seen[k] {
			t.Errorf("a write without its own key: %q in %v", k, h.keys)
		}
		seen[k] = true
	}
	if err := c.Move(ctx, "WORK-7", "nowhere", ""); err == nil || !strings.Contains(err.Error(), "409") {
		t.Errorf("a refused move: %v", err)
	}
	if err := New(srv.URL, "wrong").Note(ctx, "WORK-7", "x"); err == nil || !strings.Contains(err.Error(), "401") {
		t.Errorf("a wrong token: %v", err)
	}
}

func TestAnAttachedFileIsLinkedByTheIdItsChangeCarries(t *testing.T) {
	h := &hub{feed: []Change{{Position: 41, Item: "WORK-7", Kind: "WORK", Type: "noted", Data: Data{Text: "earlier"}}}}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c := New(srv.URL, "vat_test")
	got, err := c.Attach(context.Background(), "WORK-7", "r1-shot#1.png", "image/png", []byte("\x89PNG"), Picture{})
	if err != nil || got != srv.URL+"/api/v1/items/WORK-7/files/f1" {
		t.Fatalf("attached at %q: %v", got, err)
	}
	if !strings.Contains(strings.Join(h.calls, "\n"), "POST /items/WORK-7/files \x89PNG") {
		t.Errorf("calls %q", h.calls)
	}
	if q := h.attached(); q.Has("screen") || q.Has("when") || q.Has("data") {
		t.Errorf("a file that is no picture says what it shows: %v", q)
	}
}

func TestAPictureSaysWhatItShows(t *testing.T) {
	h := &hub{}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c := New(srv.URL, "vat_test")
	if _, err := c.Attach(context.Background(), "WORK-7", "r1-orders-after.png", "image/png", []byte("\x89PNG"), Picture{Screen: "The orders page", When: "after", Data: "the fixture orders"}); err != nil {
		t.Fatal(err)
	}
	q := h.attached()
	if q.Get("name") != "r1-orders-after.png" || q.Get("screen") != "The orders page" || q.Get("when") != "after" || q.Get("data") != "the fixture orders" {
		t.Errorf("the attach asked %v", q)
	}
}

func TestTowardTriesTheHubsOpenMovesNearestFirst(t *testing.T) {
	k := WorkKind("WORK")
	done := func(s State) bool { return s.Class == Done }
	open := []Open{{To: "dropped"}, {To: "review", Needs: []string{"note"}}, {To: "done"}}
	tries, held := k.Toward("doing", done, open, false)
	if held != "" || len(tries) != 1 || tries[0].To != "done" {
		t.Errorf("from doing, only a move that gets nearer: %+v, held %q", tries, held)
	}
	if tries, _ := k.Toward("open", done, []Open{{To: "dropped"}, {To: "doing"}}, false); len(tries) != 1 || tries[0].To != "doing" {
		t.Errorf("from open: %+v", tries)
	}
	if tries, _ := k.Toward("review", done, []Open{{To: "done", Approval: true}}, false); tries != nil {
		t.Errorf("an approval before the plan is: %+v", tries)
	}
	if tries, _ := k.Toward("review", done, []Open{{To: "done", Approval: true}}, true); len(tries) != 1 {
		t.Errorf("an approval once the plan is: %+v", tries)
	}
	if tries, _ := k.Toward("open", done, []Open{{To: "done", People: true}}, true); tries != nil {
		t.Errorf("a move for people alone: %+v", tries)
	}
}

func TestTowardSaysWhatHoldsAnItemShort(t *testing.T) {
	k := Kind{Prefix: "AW", States: []State{{ID: "triage", Class: NotStarted}, {ID: "shaping", Class: NotStarted}, {ID: "ready", Class: NotStarted}, {ID: "building", Class: InProgress}, {ID: "shipping", Class: InProgress}, {ID: "done", Class: Done}},
		Moves: []Move{{From: "triage", To: "shaping", Who: []string{"owner"}}, {From: "shaping", To: "ready", Who: []string{"owner"}, Approval: true},
			{From: "ready", To: "building", Who: []string{"author"}}, {From: "building", To: "shipping", Who: []string{"holder"}}, {From: "shipping", To: "done", Who: []string{"proof"}}}}
	working := func(s State) bool { return s.Class == InProgress }
	if _, held := k.Toward("shaping", working, nil, false); held != HeldByApproval {
		t.Errorf("shaping before the plan is approved: held %q", held)
	}
	if _, held := k.Toward("shipping", func(s State) bool { return s.Class == Done }, nil, true); held != "proof" {
		t.Errorf("shipping: held %q", held)
	}
	if tries, held := k.Toward("triage", working, nil, true); tries != nil || held != "owner" {
		t.Errorf("triage with nothing open: %+v, held %q", tries, held)
	}
	if tries, held := k.Toward("done", working, nil, true); tries != nil || held != "" {
		t.Errorf("a state the kind draws no way out of: %+v, held %q", tries, held)
	}
}

func TestAPersonsNoteIsTheirsAndAnAgentsIsNot(t *testing.T) {
	for _, c := range []struct {
		change Change
		person bool
		said   string
	}{
		{Change{Type: "noted", Actor: "lead@example.com", ActorKind: "person", Data: Data{Text: "Keep it."}}, true, "Keep it."},
		{Change{Type: "noted", Actor: "lead@example.com", Agent: "Graft", ActorKind: "agent", Data: Data{Text: "Round 1."}}, false, "Round 1."},
		{Change{Type: "noted", Actor: "app:forms", ActorKind: "app", Data: Data{Text: "x"}}, false, "x"},
		{Change{Type: "moved", Actor: "lead@example.com", ActorKind: "person", Data: Data{Note: "Approved."}}, true, "Approved."},
		{Change{Type: "moved", Actor: "lead@example.com", Agent: "Graft", ActorKind: "agent", Data: Data{Note: "Decide.", Question: true}}, false, ""},
	} {
		if c.change.Person() != c.person || c.change.Said() != c.said {
			t.Errorf("%+v: person %v said %q", c.change, c.change.Person(), c.change.Said())
		}
	}
}

// A change of a type Graft does not read, such as a delegation whose `to`
// is an object, leaves the rest of the page readable.
func TestAPageWithADelegationStillReads(t *testing.T) {
	h := &hub{page: `{"changes":[` +
		`{"position":7,"item":"WORK-7","kind":"WORK","type":"delegated","data":{"to":{"by":"u1","userId":null,"agentId":null},"type":"delegated"}},` +
		`{"position":8,"item":"WORK-7","kind":"WORK","type":"noted","actor":"user@example.com","actorKind":"person","data":{"text":"/graft withdraw"}}` +
		`],"next":8}`}
	srv := httptest.NewServer(h)
	defer srv.Close()
	c := New(srv.URL, "vat_test")
	changes, next, err := c.Changes(context.Background(), 6, []string{"WORK"})
	if err != nil {
		t.Fatalf("Changes: %v", err)
	}
	if next != 8 || len(changes) != 2 || changes[1].Said() != "/graft withdraw" {
		t.Fatalf("got next %d, %+v", next, changes)
	}
}

func TestAnItemHandedToGraftsAgentIsReadWholeAndItsDelegationKnown(t *testing.T) {
	h := &hub{page: `{"changes":[` +
		`{"position":7,"item":"WORK-9","kind":"WORK","type":"delegated","actor":"lead@example.com","actorKind":"person","data":{"to":{"by":"u1","userId":"u1","agentId":"agt_graft01"}}},` +
		`{"position":8,"item":"WORK-9","kind":"WORK","type":"delegated","actor":"lead@example.com","actorKind":"person","data":{"to":{"by":"u1","userId":null,"agentId":null}}},` +
		`{"position":9,"item":"WORK-9","kind":"WORK","type":"moved","actor":"lead@example.com","actorKind":"person","data":{"from":"open","to":"doing"}}` +
		`],"next":9}`}
	srv := httptest.NewServer(h)
	defer srv.Close()
	c := New(srv.URL, "vat_test")
	ctx := context.Background()
	if err := c.Open(ctx); err != nil {
		t.Fatal(err)
	}
	if c.Agent() != "agt_graft01" {
		t.Fatalf("agent %q", c.Agent())
	}
	changes, _, err := c.Changes(ctx, 6, []string{"WORK"})
	if err != nil {
		t.Fatal(err)
	}
	if agent, ok := changes[0].Delegated(); !ok || agent != "agt_graft01" {
		t.Errorf("a delegation to Graft's agent: %q %v", agent, ok)
	}
	if _, ok := changes[1].Delegated(); ok {
		t.Error("a delegation to any agent named Graft's")
	}
	if _, ok := changes[2].Delegated(); ok {
		t.Error("a move read as a delegation")
	}
	text, err := c.Read(ctx, "WORK-9")
	if err != nil {
		t.Fatal(err)
	}
	if text.Title != "Orders page is blank" || text.Body != "Nothing shows." || text.State != "doing" || text.Version != 55 || text.Owner != "owner@example.com" {
		t.Errorf("read %+v", text)
	}
	if len(text.Notes) != 3 || !strings.HasSuffix(text.Notes[0], "zeroth") || !strings.HasSuffix(text.Notes[2], "second") {
		t.Errorf("notes, oldest first: %q", text.Notes)
	}
	if len(text.Links) != 1 || text.Links[0] != "Waits on: WORK-3 (Fix the API) https://vantage.example.com/w/acme/work/WORK-3" {
		t.Errorf("links %q", text.Links)
	}
}

func TestATokenThatSignsInNoAgentIsRefused(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/workspaces") {
			fmt.Fprint(w, `{"workspaces":[{"slug":"acme"}]}`)
			return
		}
		fmt.Fprint(w, `{"userId":"u1","agent":null}`)
	}))
	defer srv.Close()
	if err := New(srv.URL, "vat_test").Open(context.Background()); err == nil || !strings.Contains(err.Error(), "signs in no agent") {
		t.Fatalf("opened with a token that signs in no agent: %v", err)
	}
}

// A run is reported on its item one event at a time, at the hub's own
// verb, each keyed by its id so an event sent twice lands once; a question
// carries the answers it offers.
func TestARunIsReportedOnItsItemAndAQuestionOffersItsAnswers(t *testing.T) {
	h := &hub{}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c := New(srv.URL, "vat_test")
	ctx := context.Background()
	yes := true
	for _, call := range []func() error{
		func() error {
			return c.Report(ctx, "WORK-7", "r1.2:started", RunEvent{Event: RunStarted, Run: "r1.2", Runtime: "graft", Agent: "graft", Stage: "build", Lane: "developer", Round: 1, Trigger: "person"})
		},
		func() error {
			return c.Report(ctx, "WORK-7", "r1.2:step:0", RunEvent{Event: RunStepped, Run: "r1.2", Step: "Cloned main at abc1234.", Status: StepDone})
		},
		func() error {
			return c.Report(ctx, "WORK-7", "r1.2:ended", RunEvent{Event: RunEnded, Run: "r1.2", Outcome: OutcomeFailed, Retry: &yes, Tests: &Tests{Passed: 2, Failed: 1},
				Evidence: []Evidence{{Line: "The file holds two lines.", Proof: []string{"f1"}}}, Cost: &Cost{Amount: 0.4, Currency: "USD", Tokens: 1200}})
		},
		func() error { return c.Ask(ctx, "WORK-7", "Allow act 1?", []string{"Allow act 1", "Withdraw"}) },
	} {
		if err := call(); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{
		`POST /items/WORK-7/runs {"event":"started","run":"r1.2","runtime":"graft","agent":"graft","stage":"build","lane":"developer","round":1,"trigger":"person"}`,
		`POST /items/WORK-7/runs {"event":"stepped","run":"r1.2","step":"Cloned main at abc1234.","status":"done"}`,
		`POST /items/WORK-7/runs {"event":"ended","run":"r1.2","outcome":"failed","retry":true,"tests":{"passed":2,"failed":1},"evidence":[{"line":"The file holds two lines.","proof":["f1"]}],"cost":{"amount":0.4,"currency":"USD","tokens":1200}}`,
		`POST /items/WORK-7/move {"ask":"Allow act 1?","options":["Allow act 1","Withdraw"]}`,
	}
	if got := strings.Join(h.calls, "\n"); got != strings.Join(want, "\n") {
		t.Errorf("calls:\n%s\nwant:\n%s", got, strings.Join(want, "\n"))
	}
	if h.keys[0] != "graft:r1.2:started" || h.keys[1] != "graft:r1.2:step:0" || h.keys[2] != "graft:r1.2:ended" {
		t.Errorf("each event is keyed by its id: %v", h.keys)
	}
	if id, ok := FileID(c.FileURL("WORK-7", "f 1")); !ok || id != "f 1" {
		t.Errorf("a file's id from its address: %q %v", id, ok)
	}
	if _, ok := FileID("https://vantage.example.com/w/acme/work/WORK-7"); ok {
		t.Error("an item's page is no file")
	}
}

// The feed says whom a note was written to, the answer a person picked,
// and what a person did about a run, as the hub writes each; a run's own
// record, an object, reads as no act.
func TestTheFeedSaysWhomANoteIsToAndWhatAPersonPickedOrDid(t *testing.T) {
	h := &hub{page: `{"changes":[` +
		`{"position":1,"item":"WORK-7","kind":"WORK","type":"noted","actor":"lead@example.com","actorKind":"person","data":{"type":"noted","text":"Use the cache.","to":"r1.2"}},` +
		`{"position":2,"item":"WORK-7","kind":"WORK","type":"noted","actor":"lead@example.com","actorKind":"person","data":{"type":"noted","text":"Next time, smaller.","to":"next"}},` +
		`{"position":3,"item":"WORK-7","kind":"WORK","type":"noted","actor":"lead@example.com","actorKind":"person","data":{"type":"noted","text":"Plain."}},` +
		`{"position":4,"item":"WORK-7","kind":"WORK","type":"moved","actor":"lead@example.com","actorKind":"person","data":{"type":"moved","from":"waiting","to":"doing","class":"in-progress","note":"Allow act 1","answer":"Allow act 1"}},` +
		`{"position":5,"item":"WORK-7","kind":"WORK","type":"run-acted","actor":"lead@example.com","actorKind":"person","data":{"type":"run-acted","run":"r1.2","act":"refine"}},` +
		`{"position":6,"item":"WORK-7","kind":"WORK","type":"ran","actor":"Graft","agent":"Graft","actorKind":"agent","data":{"type":"ran","run":{"summary":"Done.","proof":["abc123"],"seconds":12}}}` +
		`],"next":6}`}
	srv := httptest.NewServer(h)
	defer srv.Close()
	changes, _, err := New(srv.URL, "vat_test").Changes(context.Background(), 0, []string{"WORK"})
	if err != nil || len(changes) != 6 {
		t.Fatalf("%d changes: %v", len(changes), err)
	}
	if changes[0].Addressee() != "r1.2" || changes[1].Addressee() != NextRound || changes[2].Addressee() != "" || changes[3].Addressee() != "" {
		t.Errorf("addressees: %q %q %q %q", changes[0].Addressee(), changes[1].Addressee(), changes[2].Addressee(), changes[3].Addressee())
	}
	if changes[3].Picked() != "Allow act 1" || changes[0].Picked() != "" {
		t.Errorf("picked: %q", changes[3].Picked())
	}
	if changes[4].Acted() != ActRefine || changes[4].ActedOn() != "r1.2" || changes[5].ActedOn() != "" || changes[3].Acted() != "" {
		t.Errorf("acted: %+v", changes[4])
	}
}

// A change Graft does not understand never stops the feed: a retracted
// note names its note by a number, a field may come in another shape, a
// change type may be new, and each reads as nothing Graft acts on while
// the changes beside it read as before.
func TestTheFeedReadsPastAChangeItDoesNotUnderstand(t *testing.T) {
	h := &hub{page: `{"changes":[` +
		`{"position":1,"item":"WORK-7","kind":"WORK","type":"note-retracted","actor":"lead@example.com","actorKind":"person","data":{"note": 1091238, "type": "note-retracted", "reason": "Posted to the wrong item."}},` +
		`{"position":2,"item":"WORK-7","kind":"WORK","type":"moved","actor":"lead@example.com","actorKind":"person","data":{"type":"moved","note":{"id":4},"question":"yes","answer":7}},` +
		`{"position":3,"item":"WORK-7","kind":"WORK","type":"reshaped","actor":["lead@example.com"],"actorKind":"person","data":"anything"},` +
		`"not a change",` +
		`{"position":5,"item":"WORK-7","kind":"WORK","type":"noted","actor":"lead@example.com","actorKind":"person","data":{"type":"noted","text":"Use the cache.","to":"r1.2"}}` +
		`],"next":5}`}
	srv := httptest.NewServer(h)
	defer srv.Close()
	changes, next, err := New(srv.URL, "vat_test").Changes(context.Background(), 0, []string{"WORK"})
	if err != nil || len(changes) != 5 || next != 5 {
		t.Fatalf("%d changes, next %d: %v", len(changes), next, err)
	}
	retracted := changes[0]
	if retracted.Type != "note-retracted" || retracted.Position != 1 || !retracted.Person() {
		t.Errorf("a retracted note keeps its envelope: %+v", retracted)
	}
	for i, c := range changes[:4] {
		if c.Said() != "" || c.Addressee() != "" || c.Picked() != "" || c.Acted() != "" {
			t.Errorf("change %d reads as something Graft acts on: %+v", i, c)
		}
	}
	if changes[2].Actor != "" || changes[2].Person() || changes[3].Position != 0 {
		t.Errorf("a field of another shape reads as absent: %+v %+v", changes[2], changes[3])
	}
	if changes[4].Said() != "Use the cache." || changes[4].Addressee() != "r1.2" {
		t.Errorf("the change after them reads as before: %+v", changes[4])
	}
}
