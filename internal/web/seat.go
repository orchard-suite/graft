package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"

	"github.com/coder/websocket"

	"github.com/orchard-suite/graft/internal/desk"
	"github.com/orchard-suite/graft/internal/runtime/claude"
)

// A Sprout seat's turn is one WebSocket on the events port (ORC-0071),
// opened by the hub's Agent SDK in place of starting Claude Code itself.
// The first message is the launch as JSON: the version, the folder, the
// arguments, the environment, and the files. Then each binary message
// from the hub is the process's input, and {"end":true} ends that input;
// each binary message to the hub is the process's output. The last
// message to the hub is {"exit":<code>}, or {"error":<why>,"refused":<bool>}
// for a turn Graft did not run. The hub closing the socket stops the turn.

// seatLaunchLimit is the most one message may carry: the launch holds the
// transcript and the plugins' files.
const seatLaunchLimit = 64 << 20

// seatEnd is the hub's message that ends the process's input.
type seatEnd struct {
	End bool `json:"end"`
}

// seatResult is the turn's last message to the hub.
type seatResult struct {
	Exit    *int   `json:"exit,omitempty"`
	Error   string `json:"error,omitempty"`
	Refused bool   `json:"refused,omitempty"`
}

func (s *Server) seatProcess(w http.ResponseWriter, r *http.Request) {
	seat := r.PathValue("seat")
	// The hub signs in with its token, not a cookie: no page can open this.
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		s.log.WarnContext(r.Context(), "seat pipe not opened", "seat", seat, "error", err)
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(seatLaunchLimit)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	finish := func(res seatResult) {
		b, _ := json.Marshal(res)
		_ = conn.Write(context.WithoutCancel(ctx), websocket.MessageText, b)
		_ = conn.Close(websocket.StatusNormalClosure, "")
	}
	kind, data, err := conn.Read(ctx)
	var l claude.Launch
	if err != nil || kind != websocket.MessageText || json.Unmarshal(data, &l) != nil {
		finish(seatResult{Error: "the first message is the launch, as JSON", Refused: true})
		return
	}
	in, feed := io.Pipe()
	go func() {
		// The hub's messages feed the process until it ends its input; a
		// closed socket stops the turn.
		for {
			kind, data, err := conn.Read(ctx)
			if err != nil {
				_ = feed.CloseWithError(err)
				cancel()
				return
			}
			if kind == websocket.MessageText {
				var end seatEnd
				if json.Unmarshal(data, &end) == nil && end.End {
					_ = feed.Close()
				}
				continue
			}
			if _, err := feed.Write(data); err != nil {
				continue
			}
		}
	}()
	code, err := s.desk.RunSeat(ctx, seat, l, in, &seatOut{ctx: ctx, conn: conn})
	_ = in.Close()
	var refused desk.ErrLiveRefused
	switch {
	case errors.As(err, &refused):
		s.log.InfoContext(r.Context(), "seat turn refused", "seat", seat, "why", string(refused))
		finish(seatResult{Error: string(refused), Refused: true})
	case err != nil && ctx.Err() != nil:
		// The hub closed the pipe: its person stopped the turn, or the hub went.
		s.log.InfoContext(r.Context(), "seat turn stopped", "seat", seat)
	case err != nil:
		s.log.ErrorContext(r.Context(), "seat turn failed", "seat", seat, "error", err)
		finish(seatResult{Error: "Graft could not run the turn"})
	default:
		finish(seatResult{Exit: &code})
	}
}

// seatOut sends the process's output to the hub, one message a write.
type seatOut struct {
	ctx  context.Context
	conn *websocket.Conn
	mu   sync.Mutex
}

func (o *seatOut) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := o.conn.Write(o.ctx, websocket.MessageBinary, p); err != nil {
		return 0, err
	}
	return len(p), nil
}
