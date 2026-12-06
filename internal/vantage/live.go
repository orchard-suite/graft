package vantage

import (
	"context"
	"errors"
	"net/http"
	"net/url"
)

// A live session is a person at work with the hub's own agent (ORC-0063).
// The hub holds it: who the person is, whether they are still there, and
// the set of live templates it gives them. The hub tells Graft a session
// opened; Graft takes that as a hint and reads the session back here with
// its own token before it gives out a secret, so whoever sent the hint
// never decides who a session acts for.

// Live is a live session as the hub answers it now.
type Live struct {
	ID string `json:"id"`
	// Person is who the session acts for, by sign-in address.
	Person string `json:"person"`
	// Open says the person is still there, or, for a scheduled turn, that
	// the turn still runs.
	Open bool `json:"open"`
	// Scheduled says the session serves one turn its person scheduled,
	// while they are away (ORC-0066).
	Scheduled bool `json:"scheduled"`
	// Grants are the live templates the session holds for the person: each
	// one an install covers them by, or the organization switched on.
	Grants []LiveGrant `json:"grants"`
	// Hub is what the hub declares of its own tools, which the session
	// holds beside the templates' (ORC-0068).
	Hub LiveHub `json:"hub"`
}

// LiveGrant is one live template the hub gives the person, and by what.
type LiveGrant struct {
	Template string `json:"template"`
	// Version is the version the consent names; 0 takes the version Graft
	// serves.
	Version int `json:"version"`
	// Install and Workspace name the install that covers the person, for a
	// workspace template. A personal template names neither: the
	// organization's switch gives it, and Graft reads that back (ORC-0067).
	Install   string `json:"install"`
	Workspace string `json:"workspace"`
}

// LiveHub is the hub's own tools as it declares them to the gate, the way
// a template does: its three risks, and each tool that sends something out.
type LiveHub struct {
	Risks LiveRisks     `json:"risks"`
	Tools []LiveHubTool `json:"tools"`
}

// LiveRisks are the three risks, as a template declares them.
type LiveRisks struct {
	Strangers bool `json:"strangers"`
	Private   bool `json:"private"`
	Acts      bool `json:"acts"`
}

// LiveHubTool is one of the hub's own tools.
type LiveHubTool struct {
	ID       string `json:"id"`
	SendsOut bool   `json:"sends_out"`
}

// ErrNoLive is a live session the hub does not hold, or does not show Graft.
var ErrNoLive = errors.New("vantage: no such live session")

// Live reads a live session back from the hub: `GET /live/{id}`.
func (c *Client) Live(ctx context.Context, id string) (Live, error) {
	var out Live
	err := c.do(ctx, http.MethodGet, "/live/"+url.PathEscape(id), nil, "", &out)
	var e *Error
	if errors.As(err, &e) && e.Status == http.StatusNotFound {
		return Live{}, ErrNoLive
	}
	return out, err
}

// PutLive keeps a live session on the fake.
func (f *Fake) PutLive(l Live) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.lives == nil {
		f.lives = map[string]Live{}
	}
	f.lives[l.ID] = l
}

func (f *Fake) Live(_ context.Context, id string) (Live, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Down {
		return Live{}, errDown
	}
	l, ok := f.lives[id]
	if !ok {
		return Live{}, ErrNoLive
	}
	return l, nil
}
