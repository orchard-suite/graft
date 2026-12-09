package web

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/orchard-suite/graft/internal/desk"
	"github.com/orchard-suite/graft/internal/runtime/claude"
)

// RunSeat is the desk's seat: the hub holds seat-turn-1, whose process
// answers each line it reads.
func (f *fakeDesk) RunSeat(ctx context.Context, seat string, l claude.Launch, in io.Reader, out io.Writer) (int, error) {
	if seat == "seat-stop-1" {
		<-ctx.Done()
		return -1, ctx.Err()
	}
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

func TestAStopTheHubMakesEndsTheSeatAsStoppedNotFailed(t *testing.T) {
	s := newSite(t)
	logs := &lockedLog{}
	s.log = slog.New(slog.NewJSONHandler(logs, nil))
	srv := httptest.NewServer(s.liveEvents())
	t.Cleanup(srv.Close)
	c, _, err := dialSeat(t, srv.URL, "hub-token", "seat-stop-1")
	if err != nil {
		t.Fatal(err)
	}
	launch, _ := json.Marshal(claude.Launch{Home: desk.SeatHome("seat-stop-1")})
	if err := c.Write(context.Background(), websocket.MessageText, launch); err != nil {
		t.Fatal(err)
	}
	_ = c.Close(websocket.StatusNormalClosure, "stopped")
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(logs.String(), "seat turn stopped") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := logs.String(); !strings.Contains(got, "seat turn stopped") || strings.Contains(got, "seat turn failed") {
		t.Fatalf("a stop logged as:\n%s", got)
	}
}

// lockedLog is a log the server writes while the test reads it.
type lockedLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}
