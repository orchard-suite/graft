package vantage

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// The shared host (ORC-0077 point 4): Graft runs every person's
// conversation of a hub in a sandbox of its own. It holds one line to the
// hub for all of them, the same two requests a person's machine holds:
// the hub's commands come down one request that stays open, as
// server-sent events, and what the conversations' runners say goes up in
// requests of its own. Before it opens a sandbox for a conversation it
// reads the conversation back, so the line never decides who it runs for
// or what it may spend.

// Shared is a conversation on the shared host as the hub answers it now.
type Shared struct {
	ID string `json:"id"`
	// Person is who it runs for, by sign-in address.
	Person string `json:"person"`
	// Open says it still runs on the shared host: its person neither
	// deleted it nor moved it.
	Open bool `json:"open"`
	// BudgetUSD is what its person may still spend on the model, in US
	// dollars; 0 is none left.
	BudgetUSD float64 `json:"budget_usd"`
}

// ErrNoShared is a conversation the hub does not hold, or does not show
// Graft.
var ErrNoShared = errors.New("vantage: no such conversation on the shared host")

// Shared reads a conversation on the shared host back from the hub:
// `GET /sprout/shared/{id}`.
func (c *Client) Shared(ctx context.Context, id string) (Shared, error) {
	var out Shared
	err := c.do(ctx, http.MethodGet, "/sprout/shared/"+url.PathEscape(id), nil, "", &out)
	var e *Error
	if errors.As(err, &e) && e.Status == http.StatusNotFound {
		return Shared{}, ErrNoShared
	}
	return out, err
}

// Commands opens the shared host's line down: each command the hub sends,
// one host contract frame each, until ctx ends or the line drops. A
// command the host has not answered comes again each time it opens.
func (c *Client) Commands(ctx context.Context, each func(frame string)) error {
	req, err := c.request(ctx, http.MethodGet, "/shared-host/frames", nil, "")
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	// The line stays open for as long as the hub keeps it: no time limit.
	res, err := (&http.Client{Transport: c.http.Transport}).Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 500))
		return &Error{Method: req.Method, Path: "/shared-host/frames", Status: res.StatusCode, Body: strings.TrimSpace(string(raw))}
	}
	lines := bufio.NewScanner(res.Body)
	lines.Buffer(make([]byte, 64<<10), 8<<20)
	var data strings.Builder
	for lines.Scan() {
		line := lines.Text()
		switch {
		case line == "":
			if data.Len() > 0 {
				each(data.String())
				data.Reset()
			}
		case strings.HasPrefix(line, "data:"):
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
	}
	if err := lines.Err(); err != nil {
		return err
	}
	return io.ErrUnexpectedEOF
}

// Say sends what the shared host said up its line, one frame to a line, in
// the order it was said. No lines is a beat: the host is here.
func (c *Client) Say(ctx context.Context, lines []string) error {
	if lines == nil {
		lines = []string{}
	}
	return c.do(ctx, http.MethodPost, "/shared-host/frames", map[string][]string{"lines": lines}, "", nil)
}

// PutShared keeps a conversation on the shared host on the fake.
func (f *Fake) PutShared(s Shared) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.shared == nil {
		f.shared = map[string]Shared{}
	}
	f.shared[s.ID] = s
}

func (f *Fake) Shared(_ context.Context, id string) (Shared, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Down {
		return Shared{}, errDown
	}
	s, ok := f.shared[id]
	if !ok {
		return Shared{}, ErrNoShared
	}
	return s, nil
}
