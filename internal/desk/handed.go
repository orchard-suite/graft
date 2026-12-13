package desk

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/orchard-suite/graft/internal/annals"
	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/store"
	"github.com/orchard-suite/graft/internal/sweep"
)

// Handoff is an item handed to Graft's agent, or to one of its templates'
// agents, as Graft heard of it (GRF-5008, GRF-5009): the item, its work
// kind, who handed it over, and the change on the hub's feed that did. The
// items' sweep finds one on the hub's change feed. Once the estate's broker
// carries the hub's events, its subscriber hears `vantage.item.delegated`
// naming one of Graft's agents and calls Take the same way; Take is the one
// seam both reach.
type Handoff struct {
	Item     string
	Kind     string
	By       string
	Position int64
	// Template is the agent template whose agent it was handed to; empty
	// for Graft's own agent.
	Template string
}

// Take opens a request from an item handed over. The item is the ticket:
// Graft files no second one. Its words are the item's title, body, notes,
// and links, swept for secrets before any model reads them; capture, the
// quarantine on intake, and the screen are for words from outside, and an
// item is already the estate's work. Who handed it over is who the request
// is for. Taking the same handoff twice opens one request.
//
// Handed to Graft's own agent, or to a template of the change discipline,
// the request changes the repository the program file maps the kind to:
// its lane comes from the state the item stands in, never from who moved
// it (GRF-5008). The item is its plan: it enters at build, with the item's
// words as its brief and its "done when" lines as the criteria its prover
// proves, and nothing after the hand waits for a person. An item with no
// "done when" line is not taken, and the item says why (GRF-5011).
// Handed to a template of the work discipline, it is a work run whose
// contract is the item's "done when" lines (GRF-5009). A template takes an
// item only of a kind it is offered on, only from someone it lets hand it
// work, and only while its version serves them.
func (d *Desk) Take(ctx context.Context, h Handoff) error {
	tr := d.trackerOf(h.Template)
	var t *program.Template
	if h.Template != "" {
		if t = d.prog.Template(h.Template); t == nil {
			return nil
		}
		if !t.Offers(h.Kind) {
			return tr.Note(ctx, h.Item, fmt.Sprintf("%s is not offered on items of %s, so it left this one.", t.Name, h.Kind))
		}
	}
	var items *program.Items
	if t == nil || t.Discipline == program.DisciplineChange {
		if items = d.prog.ItemsOf(h.Kind); items == nil {
			return nil
		}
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
	text, err := tr.Read(ctx, h.Item)
	if err != nil {
		return fmt.Errorf("read the item handed over: %w", err)
	}
	by := h.By
	if by == "" && strings.Contains(text.Owner, "@") {
		by = text.Owner
	}
	if by == "" {
		return fmt.Errorf("item %s was handed over by nobody Graft can name", h.Item)
	}
	if t != nil {
		why, err := d.mayHand(ctx, t, by)
		if err != nil {
			return err
		}
		if why != "" {
			d.log.Info("item not taken by a template", "item", h.Item, "template", t.Name, "why", why)
			return tr.Note(ctx, h.Item, fmt.Sprintf("%s did not take this item: %s.", t.Name, why))
		}
	}
	lane := ""
	if items != nil {
		if lane = items.Lanes[text.State]; lane == "" {
			var took []string
			for state := range items.Lanes {
				took = append(took, "`"+state+"`")
			}
			slices.Sort(took)
			d.log.Info("item handed over in a state no lane is mapped to; not taken", "item", h.Item, "state", text.State)
			return tr.Note(ctx, h.Item, fmt.Sprintf("Graft takes an item of %s handed to it only in %s. This one is in `%s`, so Graft left it. Move it, then hand it over again.",
				h.Kind, strings.Join(took, ", "), text.State))
		}
	}
	var lines []string
	if items != nil {
		_, body := sweep.Scan(text.Body)
		for _, l := range doneWhenLines(body) {
			lines = append(lines, l.Text)
		}
		if len(lines) == 0 {
			d.log.Info("item handed over with no done when line; not taken", "item", h.Item)
			return tr.Note(ctx, h.Item, "Graft builds an item handed to it from its **Done when** lines, and a prover proves each one before anything lands. This item has none, so Graft left it. Add a `## Done when` list of what must be true when it is done, then hand it over again.")
		}
	}
	kinds, clean := sweep.Scan(handedWords(text.Title, text.Body, text.Notes, text.Links))
	r := &store.Request{ID: store.NewID(), Person: by, App: program.ItemApp, Doc: store.Doc{
		Environment: program.NonProduction, Lane: lane, Text: clip(clean, 16000), Title: clip(text.Title, 200), Secrets: kinds,
		Ticket: &store.Ticket{Item: h.Item, URL: tr.URL(h.Item)}, Seen: text.Version,
		Handed: &store.Handed{Kind: h.Kind, State: text.State, By: by, Position: h.Position, Criteria: lines}}}
	state := store.StateBuilding
	if t != nil {
		r.Template = &store.TemplateRef{Name: t.Name, Version: t.Version, Discipline: t.Discipline}
	}
	switch {
	case items == nil:
		// A work run: its contract is the item's "done when" lines.
		_, body := sweep.Scan(text.Body)
		_, title := sweep.Scan(text.Title)
		r.Work = &store.Work{Lines: doneWhen(title, body)}
		state = store.StateWorking
	default:
		// A change: the item is its plan, and it goes straight to build.
		r.Repo = items.Repository
	}
	if err := d.store.Create(ctx, r); err != nil {
		return err
	}
	r.State = state
	if err := d.store.Save(ctx, r); err != nil {
		return err
	}
	d.log.Info("item taken", "request", r.ID, "item", h.Item, "template", h.Template, "lane", lane, "state", text.State, "enters", state)
	d.record(ctx, r, "taken from item "+h.Item+" in "+text.State+", handed over by "+by, annals.Step{Verb: "request.received",
		Labels: map[string]string{"from": "item", "item_state": text.State, "enters": state, "template": h.Template}})
	if len(kinds) > 0 {
		// The words go on with the secret cut out; the item is told which
		// kind, never the secret.
		d.log.Warn("an item handed over held what looked like a secret; cut out", "request", r.ID, "item", h.Item, "secrets", strings.Join(kinds, ","))
		if err := tr.Note(ctx, h.Item, fmt.Sprintf("This item's words looked like they held a secret (%s). Graft cut it out before any agent read them. Change that secret, and take it off the item.",
			strings.Join(kinds, ", "))); err != nil {
			d.log.Warn("item not told of its secret", "item", h.Item, "error", err)
		}
	}
	return nil
}

// mayHand says why the person may not hand the template work, or nothing
// when they may: the hub shows them its entry, its handed_by lets them in,
// as the hub judges it now, and its version serves them.
func (d *Desk) mayHand(ctx context.Context, t *program.Template, person string) (string, error) {
	// The catalog shows a template to a person only once it is vetted and
	// released to them (ORY-2005).
	sees, err := d.hub.Sees(ctx, person, program.TemplateEntity(t.Name))
	if err != nil {
		return "", err
	}
	if !sees {
		return "the catalog does not offer it to you yet: a new template, or a new version of one, waits until a person who vets it releases it", nil
	}
	ok, err := d.hub.Admits(ctx, person, t.HandedBy)
	if err != nil {
		return "", err
	}
	if !ok {
		return "only the people its template names may hand it work", nil
	}
	return d.serves(ctx, t, person)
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

// doneWhenHead is the line that opens an item's "done when" list: a
// heading, a bold line, or a plain line, with or without its colon.
var doneWhenHead = regexp.MustCompile(`(?i)^\s*(#+\s*|\*\*)?\s*done (when|looks like)\b`)

// listLine is one line of a Markdown list, and its text.
var listLine = regexp.MustCompile(`^\s*(?:[-*+]|\d+[.)])\s+(?:\[[ xX]\]\s+)?(.+)$`)

// doneWhen are a work run's contract: the item's "done when" lines, or
// its title alone where it has none.
func doneWhen(title, body string) []store.Line {
	if out := doneWhenLines(body); len(out) > 0 {
		return out
	}
	return []store.Line{{Text: clip("What the item asks: "+strings.TrimSpace(title), 500)}}
}

// doneWhenLines are the list under an item's "done when" heading, or none.
func doneWhenLines(body string) []store.Line {
	var out []store.Line
	in := false
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case doneWhenHead.MatchString(line):
			in = true
			// A line that says it all at once: "Done when: X".
			if _, rest, ok := strings.Cut(line, ":"); ok {
				if rest = strings.TrimSpace(strings.Trim(rest, "* ")); rest != "" {
					out = append(out, store.Line{Text: clip(rest, 500)})
				}
			}
		case !in:
		case listLine.MatchString(line):
			out = append(out, store.Line{Text: clip(strings.TrimSpace(listLine.FindStringSubmatch(line)[1]), 500)})
		case trimmed == "" && len(out) == 0:
		case trimmed == "", strings.HasPrefix(trimmed, "#"):
			in = false
		}
		if len(out) == 20 {
			break
		}
	}
	return out
}
