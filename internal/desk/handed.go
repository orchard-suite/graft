package desk

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/orchard-suite/graft/internal/annals"
	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/store"
	"github.com/orchard-suite/graft/internal/sweep"
)

// Handoff is an item handed to Graft's agent, as Graft heard of it
// (GRF-5008): the item, its work kind, who handed it over, and the change
// on the hub's feed that did. The items' sweep finds one on the hub's
// change feed. Once the estate's broker carries the hub's events, its
// subscriber hears `vantage.item.delegated` naming Graft's agent and calls
// Take the same way; Take is the one seam both reach.
type Handoff struct {
	Item     string
	Kind     string
	By       string
	Position int64
}

// Take opens a request from an item handed to Graft's agent (GRF-5008).
// The item is the ticket: Graft files no second one. Its words are the
// item's title, body, notes, and links, swept for secrets before any model
// reads them; capture, the quarantine on intake, and the screen are for
// words from outside, and an item is already the estate's work. The lane
// comes from the state the item stands in, mapped for its kind in the
// program file, never from who moved it; who handed it over is who the
// request is for. An item whose last request on it holds an approved plan
// that never shipped enters at build; any other at investigate. Taking
// the same handoff twice opens one request.
func (d *Desk) Take(ctx context.Context, h Handoff) error {
	items := d.prog.ItemsOf(h.Kind)
	if items == nil {
		return nil
	}
	prev, err := d.store.ByItem(ctx, h.Item)
	switch {
	case errors.Is(err, store.ErrNotFound):
		prev = nil
	case err != nil:
		return err
	case prev.Handed != nil && prev.Handed.Position >= h.Position:
		return nil
	case !store.Ended(prev.State):
		d.log.Info("item handed over while its request is open; the request goes on", "item", h.Item, "request", prev.ID)
		return nil
	}
	text, err := d.vantage.Read(ctx, h.Item)
	if err != nil {
		return fmt.Errorf("read the item handed over: %w", err)
	}
	lane := items.Lanes[text.State]
	if lane == "" {
		var took []string
		for state := range items.Lanes {
			took = append(took, "`"+state+"`")
		}
		slices.Sort(took)
		d.log.Info("item handed over in a state no lane is mapped to; not taken", "item", h.Item, "state", text.State)
		return d.vantage.Note(ctx, h.Item, fmt.Sprintf("Graft takes an item of %s handed to it only in %s. This one is in `%s`, so Graft left it. Move it, then hand it over again.",
			h.Kind, strings.Join(took, ", "), text.State))
	}
	by := h.By
	if by == "" && strings.Contains(text.Owner, "@") {
		by = text.Owner
	}
	if by == "" {
		return fmt.Errorf("item %s was handed over by nobody Graft can name", h.Item)
	}
	words := handedWords(text.Title, text.Body, text.Notes, text.Links)
	kinds, clean := sweep.Scan(words)
	r := &store.Request{ID: store.NewID(), Person: by, Repo: items.Repository, App: program.ItemApp, Doc: store.Doc{
		Environment: program.NonProduction, Lane: lane, Text: clip(clean, 16000), Title: clip(text.Title, 200), Secrets: kinds,
		Ticket: &store.Ticket{Item: h.Item, URL: d.vantage.URL(h.Item)}, Seen: text.Version,
		Handed: &store.Handed{Kind: h.Kind, State: text.State, By: by, Position: h.Position}}}
	state := store.StateInvestigating
	if prev != nil && prev.Decision == store.DecisionApproved && prev.Plan != nil && prev.State != store.StateReleased {
		// The plan approved on this item under Graft's rules still stands:
		// what is left is to build it.
		r.Verdict, r.Plan, r.PlanRound, r.Thread, r.Earlier = prev.Verdict, prev.Plan, prev.PlanRound, prev.Thread, prev.Earlier
		r.Decision, r.DecidedBy, r.DecidedAt, r.DecisionNote = prev.Decision, prev.DecidedBy, prev.DecidedAt, prev.DecisionNote
		r.Sort = prev.Sort
		state = store.StateBuilding
	}
	if err := d.store.Create(ctx, r); err != nil {
		return err
	}
	r.State = state
	if err := d.store.Save(ctx, r); err != nil {
		return err
	}
	d.log.Info("item taken", "request", r.ID, "item", h.Item, "lane", lane, "state", text.State, "enters", state)
	d.record(ctx, r, "taken from item "+h.Item+" in "+text.State+", handed over by "+by, annals.Step{Verb: "request.received",
		Labels: map[string]string{"from": "item", "item_state": text.State, "enters": state}})
	if len(kinds) > 0 {
		// The words go on with the secret cut out; the item is told which
		// kind, never the secret.
		d.log.Warn("an item handed over held what looked like a secret; cut out", "request", r.ID, "item", h.Item, "secrets", strings.Join(kinds, ","))
		if err := d.vantage.Note(ctx, h.Item, fmt.Sprintf("This item's words looked like they held a secret (%s). Graft cut it out before any agent read them. Change that secret, and take it off the item.",
			strings.Join(kinds, ", "))); err != nil {
			d.log.Warn("item not told of its secret", "item", h.Item, "error", err)
		}
	}
	return nil
}

// handedWords are an item's words as one request's text.
func handedWords(title, body string, notes, links []string) string {
	var b strings.Builder
	b.WriteString(strings.TrimSpace(title))
	if body = strings.TrimSpace(body); body != "" {
		b.WriteString("\n\n" + body)
	}
	if len(notes) > 0 {
		b.WriteString("\n\nNotes on the item, oldest first:")
		for _, n := range notes {
			b.WriteString("\n\n" + strings.TrimSpace(n))
		}
	}
	if len(links) > 0 {
		b.WriteString("\n\nLinks:")
		for _, l := range links {
			b.WriteString("\n- " + l)
		}
	}
	return b.String()
}
