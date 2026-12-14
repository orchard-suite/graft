package web

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/orchard-suite/graft/internal/desk"
	"github.com/orchard-suite/graft/internal/store"
)

func TestARunsConversationIsReadByStaffAndTheAskerAndNoOneElse(t *testing.T) {
	s := newSite(t)
	ctx := context.Background()
	r := &store.Request{Person: "user@example.com", Repo: "acme/web", App: "acme-web", Doc: store.Doc{Text: "the orders page is blank", Lane: "user"}}
	if err := s.st.Create(ctx, r); err != nil {
		t.Fatal(err)
	}
	w := s.st.RunEventWriter(ctx, r.ID, "build", false)
	at := time.Date(2026, 12, 14, 18, 0, 0, 0, time.UTC)
	w.Keep(at, []byte(`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash","input":{"command":"go test ./..."}}]}}`))
	w.Keep(at.Add(time.Second), []byte(`{"type":"user","message":{"content":[{"type":"tool_result","content":"ok"}]}}`))
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	s.desk.working = map[string]desk.Signs{r.ID: {Began: at, Last: at.Add(time.Second), Events: 2, Waiting: "Bash"}}

	for _, who := range []string{"dev@example.com", "user@example.com"} {
		var c Conversation
		if code := s.call(s.session, "GET", "/api/requests/"+r.ID+"/conversation", "", as(who), &c); code != http.StatusOK {
			t.Fatalf("%s: %d", who, code)
		}
		if len(c.Events) != 2 || !strings.Contains(string(c.Events[0].Event), "go test ./...") || c.Working == nil || c.Working.Waiting != "Bash" {
			t.Errorf("%s read %+v", who, c)
		}
		var after Conversation
		s.call(s.session, "GET", "/api/requests/"+r.ID+"/conversation?after="+strconv.FormatInt(c.Events[0].ID, 10), "", as(who), &after)
		if len(after.Events) != 1 || after.Events[0].ID != c.Events[1].ID {
			t.Errorf("%s read on after the first: %+v", who, after.Events)
		}
	}
	if code := s.call(s.session, "GET", "/api/requests/"+r.ID+"/conversation", "", as("stranger@example.com"), nil); code != http.StatusNotFound {
		t.Errorf("a stranger: %d", code)
	}
}

func TestAFencedRunsConversationIsReadOnlyByItsPerson(t *testing.T) {
	s := newSite(t)
	ctx := context.Background()
	r := &store.Request{Person: "user@example.com", Repo: "acme/web", App: "acme-web", Doc: store.Doc{Text: "a job", Lane: "user"}}
	if err := s.st.Create(ctx, r); err != nil {
		t.Fatal(err)
	}
	w := s.st.RunEventWriter(ctx, r.ID, "job", true)
	w.Keep(time.Now(), []byte(`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Read","input":"[12 bytes kept with its person]"}]}}`))
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	for who, want := range map[string]int{"user@example.com": 1, "dev@example.com": 0} {
		var c Conversation
		if code := s.call(s.session, "GET", "/api/requests/"+r.ID+"/conversation", "", as(who), &c); code != http.StatusOK || len(c.Events) != want {
			t.Errorf("%s: %d, %d events, want %d", who, code, len(c.Events), want)
		}
	}
}

func TestAReaderStopsOneRunOrGivesItMoreTimeAndAStrangerCannot(t *testing.T) {
	s := newSite(t)
	ctx := context.Background()
	r := &store.Request{Person: "user@example.com", Repo: "acme/web", App: "acme-web", Doc: store.Doc{Text: "the orders page is blank", Lane: "user"}}
	if err := s.st.Create(ctx, r); err != nil {
		t.Fatal(err)
	}
	began := time.Date(2026, 12, 14, 18, 0, 0, 0, time.UTC)
	s.desk.working = map[string]desk.Signs{r.ID: {Began: began, Until: began.Add(2 * time.Hour)}}

	var got struct{ Until time.Time }
	if code := s.call(s.session, "POST", "/api/requests/"+r.ID+"/run/extend", `{"minutes":30}`, as("user@example.com"), &got); code != http.StatusOK || !got.Until.Equal(began.Add(150*time.Minute)) {
		t.Errorf("more time: %d %v", code, got.Until)
	}
	if code := s.call(s.session, "POST", "/api/requests/"+r.ID+"/run/extend", `{"minutes":600}`, as("dev@example.com"), nil); code != http.StatusBadRequest {
		t.Errorf("past the ceiling: %d", code)
	}
	if code := s.call(s.session, "POST", "/api/requests/"+r.ID+"/run/stop", `{"reason":""}`, as("dev@example.com"), nil); code != http.StatusBadRequest {
		t.Errorf("a stop with no reason: %d", code)
	}
	if code := s.call(s.session, "POST", "/api/requests/"+r.ID+"/run/stop", `{"reason":"it builds the wrong page"}`, as("dev@example.com"), nil); code != http.StatusNoContent {
		t.Errorf("stop: %d", code)
	}
	for _, path := range []string{"/run/stop", "/run/extend"} {
		if code := s.call(s.session, "POST", "/api/requests/"+r.ID+path, `{"reason":"mine now","minutes":5}`, as("stranger@example.com"), nil); code != http.StatusNotFound {
			t.Errorf("a stranger %s: %d", path, code)
		}
	}
	want := []string{"extend " + r.ID + " by user@example.com: 30m0s", "stop " + r.ID + " by dev@example.com: it builds the wrong page"}
	if strings.Join(s.desk.steered, "\n") != strings.Join(want, "\n") {
		t.Errorf("steered %q, want %q", s.desk.steered, want)
	}
	delete(s.desk.working, r.ID)
	if code := s.call(s.session, "POST", "/api/requests/"+r.ID+"/run/stop", `{"reason":"again"}`, as("dev@example.com"), nil); code != http.StatusConflict {
		t.Errorf("a stop with no run working: %d", code)
	}
}
