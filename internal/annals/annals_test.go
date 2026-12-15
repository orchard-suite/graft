package annals

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	kit "github.com/orchard-suite/platformkit/v3/annals"
)

func TestALiveSessionsStepStandsAloneUnderItsPerson(t *testing.T) {
	var sent []kit.Event
	c := &Client{runtime: "ion", log: slog.New(slog.NewTextHandler(io.Discard, nil)), now: time.Now,
		post: func(_ context.Context, ev kit.Event) error { sent = append(sent, ev); return nil }}
	c.PostLive(context.Background(), "live-1", "a@example.com", "1", Step{Verb: "live.tool_called", Outcome: Refused, Reason: "the act waits for the person's Send",
		Items: []kit.Item{{System: "graft", Kind: "tool", ID: "desk/send", Access: "person"}}, Labels: map[string]string{"tool": "send"}})
	c.PostLive(context.Background(), "live-1", "a@example.com", "2", Step{Verb: "live.act_sent", Approval: &kit.Approval{Required: true, By: "a@example.com"}})
	if len(sent) != 2 {
		t.Fatalf("sent %d", len(sent))
	}
	first, second := sent[0], sent[1]
	if first.Actor.OnBehalfOf != "a@example.com" || first.Action.Target.Kind != "live_session" || first.Action.Target.ID != "live-1" || first.Cause != "" ||
		first.Action.Outcome != Refused || first.Labels["tool"] != "send" || first.Items[0].ID != "desk/send" {
		t.Errorf("first: %+v", first)
	}
	if second.Cause != "" || second.EventKey == first.EventKey || second.Authority == nil || second.Authority.Approval.By != "a@example.com" {
		t.Errorf("second: %+v", second)
	}
	for _, ev := range sent {
		if err := ev.Validate(source); err != nil {
			t.Errorf("%s does not meet the Annals contract: %v", ev.EventKey, err)
		}
	}
	var none *Client
	none.PostLive(context.Background(), "live-1", "a@example.com", "1", Step{Verb: "live.opened"})
}
