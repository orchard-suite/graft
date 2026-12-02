package hub

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/orchard-suite/platformkit/v3/orrery"

	"github.com/orchard-suite/graft/internal/program"
)

// Each agent template is a catalog entry, and so is each run of one
// (ORC-0060, GRF-5009). A new template, and each new version, is written
// marked to vet again, so a hub that holds the template blueprint keeps it
// to its vetting audience until a person releases it (ORY-2005). Graft
// offers a template to a person only while the hub lets them see it.

// RunBlueprint is the catalog blueprint of a run of an agent template.
const RunBlueprint = "agent_run"

func templateBlueprint() orrery.Blueprint {
	text := func(title, description string) map[string]any {
		return map[string]any{"type": "string", "title": title, "description": description}
	}
	return orrery.Blueprint{
		"identifier":  program.TemplateBlueprint,
		"title":       "Agent template",
		"description": "One kind of agent an estate runs through Graft: its version, who answers for it, its model and image, its tools and how each gets its authority, and what its sandbox may reach. Who may hand it work is the access of its action.",
		"icon":        "bot",
		"schema": map[string]any{
			"version":    map[string]any{"type": "number", "title": "Version", "description": "Raised by each change to the template's file; each new version waits to be vetted again where the hub holds this blueprint."},
			"owner":      text("Owner", "Who answers for the template, by sign-in."),
			"discipline": text("Discipline", "change: the desk for a repository, with every gate. work: does the work, proves each line it is done when, and a person accepts it."),
			"model":      text("Model", "The model its runs use."),
			"image":      text("Image", "The image its sandbox starts from."),
			"reach":      text("Reach", "The hosts its sandbox may reach besides Graft. None of them is given a credential."),
			"tools":      text("Tools", "Each tool, how it gets its authority (as the person, or a machine identity through the tool door), and whether its acts wait for a person."),
			"offered":    text("Offered on", "The work kinds whose items it may be handed."),
			"tested":     text("Tests", "Whether this version's test tasks passed; until they do it serves only its first group."),
		},
	}
}

func runBlueprint() orrery.Blueprint {
	text := func(title, description string) map[string]any {
		return map[string]any{"type": "string", "title": title, "description": description}
	}
	return orrery.Blueprint{
		"identifier":  RunBlueprint,
		"title":       "Agent run",
		"description": "One run of an agent template on an item handed to it: who it is for, where it stands, and what its agents spent.",
		"icon":        "play",
		"schema": map[string]any{
			"state":        text("State", "Where the run stands in Graft."),
			"version":      map[string]any{"type": "number", "title": "Version", "description": "The template's version the run took."},
			"requested_by": text("For", "Who handed the item over, by sign-in."),
			"item":         text("Item", "The item the run works, in the hub that tracks it."),
			"url":          text("In Graft", "The run's request in Graft."),
			"requested_at": map[string]any{"type": "string", "format": "date-time", "title": "Handed over"},
			"updated_at":   map[string]any{"type": "string", "format": "date-time", "title": "Updated"},
			"ended_at":     map[string]any{"type": "string", "format": "date-time", "title": "Ended"},
			"cost_usd":     costField("Spent", "What the run's agents spent, in US dollars, as the runtime reported."),
			"agent_runs":   map[string]any{"type": "number", "title": "Agent runs", "description": "How many agent runs it took."},
		},
		"relations": map[string]any{"template": map[string]any{"target": program.TemplateBlueprint}},
	}
}

// offerTemplates brings the template and run blueprints to the hub, once.
func (h *Hub) offerTemplates(ctx context.Context) error {
	h.mu.Lock()
	offered := h.offeredTemplates
	h.mu.Unlock()
	if offered {
		return nil
	}
	if _, err := h.source.OfferBlueprints(ctx, []orrery.Blueprint{templateBlueprint(), runBlueprint()}); err != nil {
		return fmt.Errorf("offer %s and %s: %w", program.TemplateBlueprint, RunBlueprint, err)
	}
	h.mu.Lock()
	h.offeredTemplates = true
	h.mu.Unlock()
	return nil
}

// PutTemplate writes a template as its catalog entry, and declares its
// action, whose access says who may hand it work and on which a tool call
// lent for its runs is judged. vet marks the write a change to vet again:
// a new template, or a new version of one.
func (h *Hub) PutTemplate(ctx context.Context, t *program.Template, tested bool, vet bool) error {
	if err := h.offerTemplates(ctx); err != nil {
		return err
	}
	id := h.prog.TemplateAction(t.Name)
	action := orrery.Action{
		"title":       fmt.Sprintf("Graft %s: hand work to %s", h.prog.Name, t.Name),
		"description": fmt.Sprintf("Who may ask this action may hand an item to the agent template %s, and a tool its runs call through the tool door is judged on it. Graft asks nothing of it itself; it reads its access.", t.Name),
		"group":       "Graft",
		"blueprint":   []string{program.TemplateBlueprint},
		"form":        false,
		"backend":     map[string]any{"type": "caller", "timeout": "1h"},
	}
	if err := h.source.PutAction(ctx, id, action); err != nil {
		return fmt.Errorf("template action %s: %w", id, err)
	}
	var tools []string
	for _, tool := range t.Tools {
		line := tool.ID + ": " + tool.Authority
		if t.ActWaits(&tool) {
			line += ", every act waits for a person"
		}
		tools = append(tools, line)
	}
	reach := append([]string(nil), t.Reach...)
	sort.Strings(reach)
	state := "not yet passed"
	if tested {
		state = "passed"
	}
	body := map[string]any{
		"title": t.Name,
		"fields": map[string]any{"version": t.Version, "owner": t.Owner, "discipline": t.Discipline, "model": t.Model, "image": t.Image,
			"reach": strings.Join(reach, ", "), "tools": strings.Join(tools, "; "), "offered": strings.Join(t.Offered.Kinds, ", "), "tested": state},
	}
	if vet {
		body["vet"] = true
	}
	path := "/v1/ingest/entities/" + url.PathEscape(program.TemplateBlueprint) + "/" + url.PathEscape(t.Name)
	if err := h.source.Call(ctx, http.MethodPut, path, body, nil); err != nil {
		return fmt.Errorf("template %s: %w", t.Name, err)
	}
	return nil
}

// Run is a run of an agent template as the catalog shows it.
type Run struct {
	ID, Template, State, Person, Item, URL string
	Version                                int
	RequestedAt, UpdatedAt, EndedAt        time.Time
	Spend                                  Spend
}

// PutRun writes a run of a template as its catalog entry. The entry is a
// view: a hub that refuses it loses nothing Graft needs.
func (h *Hub) PutRun(ctx context.Context, r Run) error {
	if err := h.offerTemplates(ctx); err != nil {
		return err
	}
	fields := map[string]any{"state": r.State, "version": r.Version}
	for k, v := range map[string]string{"requested_by": r.Person, "item": r.Item, "url": r.URL,
		"requested_at": stamp(r.RequestedAt), "updated_at": stamp(r.UpdatedAt), "ended_at": stamp(r.EndedAt)} {
		if v != "" {
			fields[k] = v
		}
	}
	if r.Spend.AgentRuns > 0 {
		fields["cost_usd"], fields["agent_runs"] = cents(r.Spend.TotalUSD), r.Spend.AgentRuns
	}
	return h.source.Put(ctx, orrery.Entity{Blueprint: RunBlueprint, Key: h.prog.Name + "-" + r.ID, Title: r.Template + " for " + r.Person, Fields: fields,
		Relations: map[string]any{"template": program.TemplateEntity(r.Template)}})
}

// Sees asks the hub whether a person sees an entity as it would show it to
// them: its blueprint's rule, and no hold on it they are kept from
// (ORY-2005). A template held for vetting is seen by its vetting audience
// alone.
func (h *Hub) Sees(ctx context.Context, address, entity string) (bool, error) {
	var out struct {
		LetsIn bool `json:"letsIn"`
	}
	if err := h.machine.Call(ctx, http.MethodPost, "/v1/access/lets-in", map[string]any{"address": address, "entity": entity}, &out); err != nil {
		return false, err
	}
	return out.LetsIn, nil
}
