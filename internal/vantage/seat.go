package vantage

import (
	"context"
	"errors"
	"net/http"
	"net/url"
)

// A seat is one person's Sprout conversation (ORC-0071). The hub keeps
// everything Sprout is: the conversation, its tools, its instructions,
// and its transcript. For each turn the hub's Agent SDK starts Claude Code
// in Graft, and Graft reads the seat back here with its own token before
// it runs anything, so whoever opened the pipe never decides who a turn
// acts for or what it may spend.

// Seat is a Sprout seat as the hub answers it now.
type Seat struct {
	ID string `json:"id"`
	// Person is who the seat acts for, by sign-in address.
	Person string `json:"person"`
	// Conversation is the hub's id for the conversation the seat runs a
	// turn of: its sandbox is kept across its turns (ORC-0077). Empty from
	// a hub that does not say.
	Conversation string `json:"conversation,omitempty"`
	// Running says a turn of the seat runs now: the hub took a message
	// and has not ended the turn.
	Running bool `json:"running"`
	// BudgetUSD is the most the turn may spend on the model, in US
	// dollars, as the hub's own limits leave it; 0 is none left.
	BudgetUSD float64 `json:"budget_usd"`
	// Steps is the most steps the turn may take, when the person sent it
	// to the background on a budget (ORC-0071 point 6); 0 when they did not.
	Steps int `json:"steps,omitempty"`
}

// ErrNoSeat is a seat the hub does not hold, or does not show Graft.
var ErrNoSeat = errors.New("vantage: no such seat")

// Seat reads a seat back from the hub: `GET /sprout/seats/{id}`.
func (c *Client) Seat(ctx context.Context, id string) (Seat, error) {
	var out Seat
	err := c.do(ctx, http.MethodGet, "/sprout/seats/"+url.PathEscape(id), nil, "", &out)
	var e *Error
	if errors.As(err, &e) && e.Status == http.StatusNotFound {
		return Seat{}, ErrNoSeat
	}
	return out, err
}

// PutSeat keeps a seat on the fake.
func (f *Fake) PutSeat(s Seat) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.seats == nil {
		f.seats = map[string]Seat{}
	}
	f.seats[s.ID] = s
}

func (f *Fake) Seat(_ context.Context, id string) (Seat, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Down {
		return Seat{}, errDown
	}
	s, ok := f.seats[id]
	if !ok {
		return Seat{}, ErrNoSeat
	}
	return s, nil
}
