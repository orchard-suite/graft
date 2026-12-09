package web

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/orchard-suite/graft/internal/desk"
	"github.com/orchard-suite/graft/internal/runtime/claude"
)

// RunSeat is the desk's seat: the hub holds seat-turn-1, whose process
// answers each line it reads.
func (f *fakeDesk) RunSeat(_ context.Context, seat string, l claude.Launch, in io.Reader, out io.Writer) (int, error) {
	if seat != "seat-turn-1" || l.Home != desk.SeatHome(seat) {
		return -1, desk.ErrLiveRefused("the hub holds no seat " + seat)
	}
	words, _ := io.ReadAll(in)
	_, _ = io.WriteString(out, "got "+string(words))
	return 3, nil
}

func dialSeat(t *testing.T, url, token, seat string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return websocket.Dial(ctx, "ws"+strings.TrimPrefix(url, "http")+"/v1/seats/"+seat+"/process", &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + token}}})
}

// turn sends a launch and the input, and reads the output and the last message.
func turn(t *testing.T, c *websocket.Conn, home, input string) (string, seatResult) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	launch, _ := json.Marshal(claude.Launch{Home: home})
	if err := c.Write(ctx, websocket.MessageText, launch); err != nil {
		t.Fatal(err)
	}
	_ = c.Write(ctx, websocket.MessageBinary, []byte(input))
	_ = c.Write(ctx, websocket.MessageText, []byte(`{"end":true}`))
	var out strings.Builder
	for {
		kind, data, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("the pipe ended with no result: %v", err)
		}
		if kind == websocket.MessageBinary {
			out.Write(data)
			continue
		}
		var res seatResult
		if err := json.Unmarshal(data, &res); err != nil {
			t.Fatal(err)
		}
		return out.String(), res
	}
}

func TestOnlyTheHubOpensASeatsPipeAndItCarriesTheTurn(t *testing.T) {
	s := newSite(t)
	srv := httptest.NewServer(s.liveEvents())
	t.Cleanup(srv.Close)
	if _, resp, err := dialSeat(t, srv.URL, "broker-token", "seat-turn-1"); err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("the broker opened a seat's pipe: %v", err)
	}
	c, _, err := dialSeat(t, srv.URL, "hub-token", "seat-turn-1")
	if err != nil {
		t.Fatal(err)
	}
	out, res := turn(t, c, desk.SeatHome("seat-turn-1"), "hello")
	if out != "got hello" || res.Exit == nil || *res.Exit != 3 {
		t.Fatalf("the turn: %q %+v", out, res)
	}
	c, _, err = dialSeat(t, srv.URL, "hub-token", "seat-none-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, res := turn(t, c, desk.SeatHome("seat-none-1"), ""); !res.Refused || !strings.Contains(res.Error, "holds no seat") {
		t.Fatalf("a seat the hub does not hold: %+v", res)
	}
}
