package vantage

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
)

// An act a conversation on the shared host made that waits for its
// person's Send (GRF-2014). The gate holds the call and tells the hub
// exactly what it is; the hub keeps it and shows its person the card.

// Held is a served call the gate held: the act's id, the tool, what the
// tool says it does, and the call exactly as Send will make it.
type Held struct {
	Act         string         `json:"act"`
	Tool        string         `json:"tool"`
	Description string         `json:"description,omitempty"`
	Inputs      map[string]any `json:"inputs"`
}

// HeldRefused is an act the hub would not keep, with why, in words the
// agent reads.
type HeldRefused struct{ Why string }

func (e *HeldRefused) Error() string { return e.Why }

// HoldAct tells the hub a conversation's act waits for its person:
// `POST /sprout/shared/{id}/acts`. A conversation that holds too many, or
// that the hub no longer runs here, answers why as HeldRefused.
func (c *Client) HoldAct(ctx context.Context, id string, h Held) error {
	err := c.do(ctx, http.MethodPost, "/sprout/shared/"+url.PathEscape(id)+"/acts", h, "", nil)
	var e *Error
	if errors.As(err, &e) && e.Status >= 400 && e.Status < 500 {
		var said struct {
			Error string `json:"error"`
		}
		if json.Unmarshal([]byte(e.Body), &said) != nil || said.Error == "" {
			said.Error = e.Body
		}
		return &HeldRefused{Why: said.Error}
	}
	return err
}

// HoldAct keeps a held act on the fake.
func (f *Fake) HoldAct(_ context.Context, id string, h Held) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Down {
		return errDown
	}
	if f.held == nil {
		f.held = map[string][]Held{}
	}
	f.held[id] = append(f.held[id], h)
	return nil
}

// HeldActs are the acts the fake was told a conversation holds.
func (f *Fake) HeldActs(id string) []Held {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Held(nil), f.held[id]...)
}
