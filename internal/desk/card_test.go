package desk

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/vantage"
)

// told waits for the hub to have heard n facts of a call, as the gate
// tells them off the call's path.
func told(t *testing.T, fx *fixture, id, call string, n int) []vantage.Progress {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		got := fx.vantage.Progressed(id, call)
		if len(got) >= n || time.Now().After(deadline) {
			return got
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestACardedCallTellsTheHubItsCardAndEachStepAndTheAgentGetsTheAnswer(t *testing.T) {
	fx, p := servedFixture(t)
	fx.d.prog.Agents[0].Tool("files").Card = &program.Card{Label: "Files", Shows: "path", As: "text", Limit: "2m"}
	session := hostOn(fx, "c1", nil)
	ctx := WithRPC(context.Background(), RPC{Method: "tools/call", Name: ServedCall, Call: "toolu_1"})
	got, err := fx.d.CallServed(ctx, session, "files", map[string]any{"path": "/v1.0/me/drive/stream"})
	if err != nil || got.Error || got.Text != "200 OK\n"+`{"rows":[["salary",null]]}` {
		t.Fatalf("the agent read %+v %v", got, err)
	}
	if a := p.headers[len(p.headers)-1].Get("Accept"); !strings.Contains(a, "text/event-stream") {
		t.Fatalf("the product was not asked for its steps: %q", a)
	}
	facts := told(t, fx, "c1", "toolu_1", 3)
	if len(facts) != 3 || facts[0].Card == nil || facts[1].Step == nil || facts[2].Step == nil {
		t.Fatalf("the hub heard %+v", facts)
	}
	if c := facts[0].Card; c.Tool != "files" || c.Label != "Files" || c.Shows != "/v1.0/me/drive/stream" || c.Limit != 120000 || c.Cap <= c.Limit {
		t.Fatalf("the card read %+v", c)
	}
	if s := facts[1].Step; s.Message != "Guard: allowed" || s.Tone != "ok" || len(s.Masked) != 1 {
		t.Fatalf("the first step read %+v", s)
	}
	if s := facts[2].Step; s.Rows == nil || *s.Rows != 2 || s.Preview == nil || s.Preview.Rows[0][1] != nil {
		t.Fatalf("the second step read %+v", s)
	}
	// A preview with no rows yet still reads as a list: the hub refuses a step whose rows are null.
	if raw, _ := json.Marshal(bounded(vantage.Step{Message: "Read", Preview: &vantage.Preview{Columns: []string{"id"}}})); !strings.Contains(string(raw), `"rows":[]`) {
		t.Fatalf("an empty preview read %s", raw)
	}
	// A call the agent's runtime gave no id shows on no card, and its product is asked for no stream.
	if got, _ := fx.d.CallServed(WithRPC(context.Background(), RPC{Method: "tools/call", Name: ServedCall}), session, "files", map[string]any{"path": "/v1.0/me/drive/stream"}); got.Error || !strings.Contains(got.Text, "plan.docx") {
		t.Fatalf("an uncarded call read %+v", got)
	}
}

func TestAnMCPServersProgressReachesTheCardAndItsStreamPassesOnWhole(t *testing.T) {
	fx, _ := servedFixture(t)
	fx.d.prog.Agents[0].Tool("files").Card = &program.Card{Label: "Files"}
	session := hostOn(fx, "c1", nil)
	feed := fx.d.CardFeed(context.Background(), session, "files", "toolu_2", nil)
	stream := "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{\"progressToken\":1,\"progress\":1,\"total\":3,\"message\":\"Sent\",\"_meta\":{\"orchard/step\":{\"rows\":10}}}}\n\n" +
		"event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"content\":[]}}\n\n"
	body := MCPProgress(io.NopCloser(strings.NewReader(stream)), feed)
	passed, _ := io.ReadAll(body)
	_ = body.Close()
	if string(passed) != stream {
		t.Fatalf("the client read %q", passed)
	}
	facts := told(t, fx, "c1", "toolu_2", 2)
	if len(facts) != 2 || facts[1].Step == nil || facts[1].Step.Message != "Sent" || *facts[1].Step.Total != 3 || *facts[1].Step.Rows != 10 {
		t.Fatalf("the hub heard %+v", facts)
	}
}
