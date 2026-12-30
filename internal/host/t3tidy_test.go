package host

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// A hand-out that rested long enough for T3 Code to compact it holds a run
// the list leaves out. The stand-in keeps T3 Code's two guards: a settle
// names the true last run, or the time the thread last changed. It turns
// the first settle down, as when a message crosses it.
func TestT3CodeClosesAThreadItCompactedAndTriesARefusedOneAgain(t *testing.T) {
	const listed = `{"id":"t1","status":"completed","latestRunId":"run5","latestRunCompletedAt":"2026-01-02T10:00:00Z","updatedAt":"%s"}`
	const compacted, touched = "2026-01-02T11:00:00Z", "2026-01-02T12:00:00Z"
	settled := make(chan string, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		say := func(format string, more ...any) {
			_ = conn.Write(r.Context(), websocket.MessageText, []byte(fmt.Sprintf(format, more...)))
		}
		updated, list := compacted, ""
		for {
			_, b, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			var ask struct {
				Tag     string `json:"tag"`
				ID      string `json:"id"`
				Payload struct {
					Type     string `json:"type"`
					Run      string `json:"expectedLatestRunId"`
					Snapshot string `json:"snapshotAt"`
				} `json:"payload"`
			}
			_ = json.Unmarshal(b, &ask)
			switch ask.Tag {
			case "orchestration.subscribeShell":
				list = ask.ID
				say(`{"_tag":"Chunk","requestId":"%s","values":[{"kind":"snapshot","snapshot":{"threads":[`+listed+`]}}]}`, list, updated)
			case "orchestration.dispatchCommand":
				c := ask.Payload
				holds := c.Type == "thread.settle" && c.Run == "run6" || c.Type == "thread.auto-settle" && c.Snapshot == updated
				if holds && updated == touched {
					say(`{"_tag":"Exit","requestId":"%s","exit":{"_tag":"Success","value":{}}}`, ask.ID)
					settled <- c.Snapshot
					continue
				}
				say(`{"_tag":"Exit","requestId":"%s","exit":{"_tag":"Failure","cause":[]}}`, ask.ID)
				if updated != touched {
					updated = touched
					say(`{"_tag":"Chunk","requestId":"%s","values":[{"kind":"thread-updated","thread":`+listed+`}]}`, list, updated)
				}
			}
		}
	}))
	defer srv.Close()
	l, err := dialT3(srv.URL, "a session")
	if err != nil {
		t.Fatal(err)
	}
	defer l.cancel()
	go (&T3Code{}).tidy(l, func(string) bool { return true }, func(map[string]Titled) {})
	select {
	case <-settled:
	case <-time.After(10 * time.Second):
		t.Fatal("a thread T3 Code compacted while it rested stayed in the list")
	}
}
