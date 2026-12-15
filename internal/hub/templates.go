package hub

import (
	"context"
	"fmt"
	"math"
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

// The blueprints are offered in the hub's own shape: an id, and fields of
// its types. The hub creates one it lacks, and adds to one it holds the
// fields that one lacks, however it was made, unless it is defined in git
// or by the hub itself.

// templateBlueprint is the template's blueprint. Its model and its image
// are relations to their entities in the blueprints the program file
// names for them (GRF-5009), which Graft never offers: the hub relates
// only to a blueprint it holds. Where the program names none, the template
// says it as text instead.
func (h *Hub) templateBlueprint() orrery.Blueprint {
	text := func(title, description string) map[string]any {
		return map[string]any{"type": "string", "title": title, "description": description}
	}
	bp := orrery.Blueprint{
		"id":          program.TemplateBlueprint,
		"title":       "Agent template",
		"description": "One kind of agent an estate runs through Graft: its version, who answers for it, how it runs, its model and image, its tools and how each gets its authority, and what its sandbox may reach. Who may hand it work is the access of its action; where a job runs is each install's, in the Vantage hub.",
		"icon":        "bot",
		"fields": map[string]any{
			"version":    map[string]any{"type": "number", "title": "Version", "description": "Raised by each change to the template's file; each new version waits to be vetted again where the hub holds this blueprint."},
			"owner":      map[string]any{"type": "user", "title": "Owner", "description": "Who answers for the template, by sign-in."},
			"discipline": text("Discipline", "change: the desk for a repository, with every gate. work: does the work, proves each line it is done when, and a person accepts it."),
			"runs": map[string]any{"type": "string", "title": "Runs", "enum": []string{program.RunsItem, program.RunsWorkspace, program.RunsPersonal, program.RunsLive},
				"description": "How it runs: item, handed an item by a person; workspace, a workspace job an install fires; personal, a personal job an install fires for each person it names; live, tools the hub's own agent calls for a person who is there, with no agent, image, or sandbox of its own."},
			"hosted":   map[string]any{"type": "boolean", "title": "Hosted", "description": "Whether a fired job of it runs as a conversation on the shared host: it has an agent, and every tool it has is served there. The hub sends any other fire to Graft's events port."},
			"covers":   text("Covers", "Whose tools a live template names: personal, one person's own things, which an admin switches on for the whole organization; workspace, a system a team uses, which an admin installs into a workspace."),
			"reach":    text("Reach", "The hosts its sandbox may reach besides Graft. None of them is given a credential."),
			"tools":    text("Tools", "Each tool, how it gets its authority (as the person, or a machine identity through the tool door), and whether its acts wait for a person."),
			"offered":  text("Offered on", "The work kinds whose items it may be handed."),
			"fits":     text("Fits", "The kinds of space a job may be installed in; none fits anywhere."),
			"settings": text("Settings", "What each person picks for a job, and the choices of each."),
			"work":     text("Work", "each: a job runs at every time its person picked. Empty: only when something changed."),
			"fence":    text("Fence", "own: a job's runs write only in its person's own space, which the hub that holds the install enforces. Empty: wherever its person may."),
			"tested":   text("Tests", "Whether this version's test tasks passed; until they do it serves only its first group. Says why when they could not start, and when its model has no entry or no price in the catalog."),
			"setup":    map[string]any{"type": "markdown", "title": "Setup", "description": "Every piece the estate gives this template, each with whether Graft found it and how to give it: its agent's token, the SandboxTemplate its sandbox starts from, its sandbox record's action, and its tools' tiers."},
			SandboxField: map[string]any{"type": "string", "title": "Sandbox", "overridable": false,
				"description": "The estate's SandboxTemplate its sandbox starts from, where Graft makes its sandboxes from one. Only Graft writes it."},
			SandboxImageField: map[string]any{"type": "string", "title": "Sandbox image", "overridable": false,
				"description": "The image its sandbox's engine starts from. Only Graft writes it."},
			"problem": text("Problem", "Why Graft set the template aside and runs none of it: its file did not load, it does not fit the program, or its agent could not sign in. Empty while it runs."),
		},
	}
	fields, relations := bp["fields"].(map[string]any), map[string]any{}
	if models := h.prog.Models.Blueprint; models != "" {
		relations["model"] = map[string]any{"target": models, "title": "Model", "inverseTitle": "Agent templates",
			"description": "The model its runs use. Its runs' model cost is read from the prices on that entry."}
	} else {
		fields["model"] = text("Model", "The model its runs use.")
	}
	if images := h.prog.Images.Blueprint; images != "" {
		relations["image"] = map[string]any{"target": images, "title": "Image", "inverseTitle": "Agent templates",
			"description": "The image its sandbox starts from, by its tag. A digest the template pins is its own."}
	} else {
		fields["image"] = text("Image", "The image its sandbox starts from.")
	}
	if len(relations) > 0 {
		bp["relations"] = relations
	}
	return bp
}

func runBlueprint() orrery.Blueprint {
	num := func(title, description string) map[string]any {
		return map[string]any{"type": "number", "title": title, "description": description}
	}
	link := func(title, description string) map[string]any {
		return map[string]any{"type": "url", "title": title, "description": description}
	}
	return orrery.Blueprint{
		"id":          RunBlueprint,
		"title":       "Agent run",
		"description": "One run of an agent template, on an item handed to it or fired by an install: its workspace, its install, who it is for, where it stands, what it was asked and proved, the model it ran, how long its sandbox ran, the tokens Graft's gate counted, and what it cost at list prices: each model's from its catalog entry, the sandbox's from the program.",
		"icon":        "play",
		"fields": map[string]any{
			"state":               map[string]any{"type": "string", "title": "State", "description": "Where the run stands in Graft."},
			"version":             num("Version", "The template's version the run took."),
			"requested_by":        map[string]any{"type": "user", "title": "For", "description": "Who handed the item over, or who the job runs for: a personal job's person, or who turned a workspace job on."},
			"workspace":           map[string]any{"type": "string", "title": "Workspace", "description": "The Vantage workspace the run works in: its item's, or its install's."},
			"install":             map[string]any{"type": "string", "title": "Install", "description": "The install that fired the run, by its id in the Vantage hub; empty for a run on an item."},
			"person":              map[string]any{"type": "user", "title": "Person", "description": "The person a personal job's run acts for; empty for a workspace job and a run on an item."},
			"run_id":              map[string]any{"type": "string", "title": "Run id", "description": "The run id the Vantage hub gave the fire, which names the run there."},
			"trigger":             map[string]any{"type": "string", "title": "Trigger", "description": "What fired the run, in the hub's words."},
			"model":               map[string]any{"type": "string", "title": "Model", "description": "The model the run used: its install's setting, else its template's."},
			"item":                link("Item", "The item the run works, in the hub that tracks it."),
			"url":                 link("Graft", "The run's request in Graft."),
			"requested_at":        map[string]any{"type": "datetime", "title": "Posted", "description": "When the item was handed over, or the job fired: when the run was asked for."},
			"started_at":          map[string]any{"type": "datetime", "title": "Started", "description": "When the run's first sandbox started."},
			"queued_seconds":      num("Time in queue", "Seconds from posted to started: how long the run waited for its first sandbox."),
			"updated_at":          map[string]any{"type": "datetime", "title": "Updated"},
			"ended_at":            map[string]any{"type": "datetime", "title": "Ended"},
			"tasks":               map[string]any{"type": "markdown", "title": "Tasks", "description": "Each line of the item the run was asked to do, and whether it was proven."},
			"summary":             map[string]any{"type": "markdown", "title": "Summary", "description": "How the run ended, in its agent's own words."},
			"log_url":             link("Log", "The run's log in Graft."),
			"refused":             map[string]any{"type": "markdown", "title": "Refused", "description": "Each tool call Graft or the hub refused the run, by its tool, with why."},
			"held":                map[string]any{"type": "string", "title": "Held", "description": "Why Graft holds the run back from starting, while it waits its turn: a cap of its template or a spent budget. Empty once it starts."},
			"output_url":          link("Output", "The newest file the run made, on its item."),
			"sandbox_run":         link("Orrery run", "The record of the run's newest sandbox: the run Graft wrote for it in this hub."),
			"peak_memory_mib":     num("Peak memory (MiB)", "The most memory any of the run's sandboxes used at once, in MiB, as Graft read it from the sandbox service. Empty where it read none."),
			"peak_cpu_cores":      num("Peak CPU (cores)", "The most CPU any of the run's sandboxes used at once, in cores, as Graft read it from the sandbox service. Empty where it read none."),
			"sandbox_seconds":     num("Sandbox time", "How long the run's sandboxes ran, in seconds: every span from a start or a resume to the suspend or end after it. Time suspended is not in it."),
			"cost_sandbox_usd":    costField("Cost: sandbox", "Sandbox time at the program's price per hour, in US dollars. Empty while the program gives the template's sandbox no price."),
			"cost_model_usd":      costField("Cost: model", "The tokens Graft's gate counted, at each model's prices on its catalog entry, in US dollars. Empty while a model has no entry or no price, its entry could not be read, or a call's usage could not be read."),
			"cost_usd":            costField("Cost", "The run's sandbox and model costs together, in US dollars, while both are known; empty otherwise. List prices, never the bill."),
			"cost_runtime_usd":    costField("Cost: runtime's word", "What the run's agents spent, in US dollars, as the agent runtime reported. Kept beside the gate's count, never added to it."),
			"tokens_input":        num("Tokens in", "Input tokens the gate counted, uncached."),
			"tokens_output":       num("Tokens out", "Output tokens the gate counted."),
			"tokens_cache_read":   num("Tokens: cache read", "Input tokens the gate counted read from the model's cache."),
			"tokens_cache_write":  num("Tokens: cache write", "Input tokens the gate counted written to the model's cache."),
			"model_calls":         num("Model calls", "Model calls the gate passed for the run."),
			"model_calls_unknown": num("Model calls: usage unknown", "Calls whose answer's usage could not be read. They add no tokens, and leave the model cost unknown."),
			"tokens_unseen":       map[string]any{"type": "boolean", "title": "Runtime saw more", "description": "The agent runtime reported more tokens than the gate counted: some of the run's model calls were not counted against it."},
			"agent_runs":          num("Agent runs", "How many agent runs it took."),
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
	if _, err := h.source.OfferBlueprints(ctx, []orrery.Blueprint{h.templateBlueprint(), runBlueprint()}); err != nil {
		return fmt.Errorf("offer %s and %s: %w", program.TemplateBlueprint, RunBlueprint, err)
	}
	h.mu.Lock()
	h.offeredTemplates = true
	h.mu.Unlock()
	return nil
}

// The template entry's fields that say what its sandbox starts from
// (GRF-6010). They are locked: only Graft's source writes them.
const (
	SandboxField      = "sandbox"
	SandboxImageField = "sandbox_image"
)

// Entry is what Graft says of a template on its entry besides the file:
// how its tests went and why, every piece of the estate's setup it needs
// (GRF-6010), and the estate's SandboxTemplate its sandbox starts from,
// where Graft makes its sandboxes from one (GRF-1007).
type Entry struct {
	Tested  string
	Setup   string
	Sandbox string
}

// PutTemplate writes a template as its catalog entry, and declares its
// action, whose access says who may hand it work and on which a tool call
// lent for its runs is judged. vet marks the write a change to vet again:
// a new template, or a new version of one.
func (h *Hub) PutTemplate(ctx context.Context, t *program.Template, e Entry, vet bool) error {
	if err := h.offerTemplates(ctx); err != nil {
		return err
	}
	id := h.prog.TemplateAction(t.Name)
	action := orrery.Action{
		"title":       fmt.Sprintf("Graft %s: hand work to %s", h.prog.Name, t.Name),
		"description": fmt.Sprintf("Who may ask this action may hand an item to the agent template %s, and a tool its runs or its live sessions call through the tool door is judged on it. Graft asks nothing of it itself; it reads its access.", t.Name),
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
	state := e.Tested
	if !t.Live() {
		state += h.missingLinks(ctx, t)
	}
	fields := map[string]any{"version": t.Version, "owner": t.Owner, "discipline": t.Discipline, "runs": t.Runs,
		"reach": strings.Join(reach, ", "), "tools": strings.Join(tools, "; "), "offered": strings.Join(t.Offered.Kinds, ", "), "tested": state,
		"fits": strings.Join(t.Fits, "; "), "settings": t.SettingsLine(), "work": t.Work, "fence": t.Fence, "covers": t.Covers, "setup": e.Setup, "hosted": t.Hosted()}
	if e.Sandbox != "" && !t.Live() {
		fields[SandboxField], fields[SandboxImageField] = e.Sandbox, t.Image
	}
	relations := map[string]any{}
	// A live template names no model and no image: it has no agent.
	if model := h.prog.ModelEntity(t.Model); model != "" && !t.Live() {
		relations["model"] = model
	} else if !t.Live() {
		fields["model"] = t.Model
	}
	if image := h.prog.ImageEntity(t.Image); image != "" && !t.Live() {
		relations["image"] = image
	} else if !t.Live() {
		fields["image"] = t.Image
	}
	body := map[string]any{"title": t.Name, "fields": fields}
	if len(relations) > 0 {
		body["relations"] = relations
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

// SetAside says on a template's entry why Graft set it aside: its file did
// not load, it does not fit the program, or its agent could not sign in.
// The entry keeps what it said of the version that last loaded; a
// template with no entry yet gets one that says only why, to be vetted.
func (h *Hub) SetAside(ctx context.Context, b program.Broken) error {
	if err := h.offerTemplates(ctx); err != nil {
		return err
	}
	fields := map[string]any{"problem": b.Why, "tested": "not run: set aside"}
	path := "/v1/ingest/entities/" + url.PathEscape(program.TemplateBlueprint) + "/" + url.PathEscape(b.Name)
	err := h.source.Call(ctx, http.MethodPatch, path, map[string]any{"fields": fields}, nil)
	if status(err) == http.StatusNotFound {
		err = h.source.Call(ctx, http.MethodPut, path, map[string]any{"title": b.Name, "fields": fields, "vet": true}, nil)
	}
	if err != nil {
		return fmt.Errorf("template %s set aside: %w", b.Name, err)
	}
	return nil
}

// Run is a run of an agent template as the catalog shows it.
type Run struct {
	ID, Template, State, Person, Item, URL string
	// Workspace is the workspace it works in; Install, JobPerson, RunID,
	// and Trigger are a job's install, its person, the hub's run id, and
	// what fired it (GRF-5010). Model is the model it ran.
	Workspace, Install, JobPerson, RunID, Trigger, Model string
	Version                                              int
	RequestedAt, UpdatedAt, EndedAt                      time.Time
	// Spend is what its agents spent, as the runtime reported (GRF-6004).
	Spend Spend
	// Tasks are the item's lines it was asked to do; Summary how it ended,
	// in its agent's words.
	Tasks   []Task
	Summary string
	// LogURL, OutputURL, and SandboxRun are where to look: its log, the
	// newest file it made, and the sandbox service's record of its sandbox.
	LogURL, OutputURL, SandboxRun string
	// Refused are its tool calls Graft or the hub refused, each its tool
	// and why.
	Refused []string
	// Meter is what Graft counted of it itself (GRF-6007).
	Meter Meter
	// Held is why Graft holds it back from starting, while it waits its
	// turn; empty once it starts.
	Held string
	// ObservedAt is when Graft read the run this entry shows. The hub keeps
	// a field a later reading wrote, so a write that retries late never
	// takes the entry back to an older state.
	ObservedAt time.Time
}

// Task is one line of the item a run was asked to do.
type Task struct {
	Text   string
	Proven bool
}

// Meter is what Graft counted of a run: the gate's model calls and their
// tokens, its sandbox's time, and their costs at list prices. A
// nil cost is unknown, never zero.
type Meter struct {
	Calls, UnknownCalls                  int64
	Input, Output, CacheRead, CacheWrite int64
	// RuntimeTokens are every token the runtime reported, to say whether it
	// saw more than the gate.
	RuntimeTokens int64
	// SandboxSeconds is nil while no sandbox of the run was counted.
	SandboxSeconds       *float64
	ModelUSD, SandboxUSD *float64
	// StartedAt is when its first sandbox started; zero before one did.
	StartedAt time.Time
	// PeakMemoryBytes and PeakCPUMillicores are the most any of its
	// sandboxes used, as Graft read them from the sandbox service; zero
	// where it read none.
	PeakMemoryBytes, PeakCPUMillicores int64
}

// PutRun writes a run of a template as its catalog entry. The entry is a
// view: a hub that refuses it loses nothing Graft needs.
func (h *Hub) PutRun(ctx context.Context, r Run) error {
	if err := h.offerTemplates(ctx); err != nil {
		return err
	}
	fields := map[string]any{"state": r.State, "version": r.Version}
	for k, v := range map[string]string{"requested_by": r.Person, "item": r.Item, "url": r.URL,
		"workspace": r.Workspace, "install": r.Install, "person": r.JobPerson, "run_id": r.RunID, "trigger": r.Trigger, "model": r.Model,
		"requested_at": stamp(r.RequestedAt), "updated_at": stamp(r.UpdatedAt), "ended_at": stamp(r.EndedAt), "started_at": stamp(r.Meter.StartedAt),
		"summary": r.Summary, "log_url": r.LogURL, "output_url": r.OutputURL, "sandbox_run": r.SandboxRun, "held": r.Held} {
		if v != "" {
			fields[k] = v
		}
	}
	if len(r.Tasks) > 0 {
		var b strings.Builder
		for _, t := range r.Tasks {
			mark := "not proven"
			if t.Proven {
				mark = "proven"
			}
			fmt.Fprintf(&b, "- %s: %s\n", mark, strings.Join(strings.Fields(t.Text), " "))
		}
		fields["tasks"] = b.String()
	}
	if len(r.Refused) > 0 {
		var b strings.Builder
		for _, line := range r.Refused {
			fmt.Fprintf(&b, "- %s\n", line)
		}
		fields["refused"] = b.String()
	}
	if r.Spend.AgentRuns > 0 {
		fields["cost_runtime_usd"], fields["agent_runs"] = cents(r.Spend.TotalUSD), r.Spend.AgentRuns
	}
	m := r.Meter
	gate := m.Input + m.Output + m.CacheRead + m.CacheWrite
	if m.Calls > 0 {
		fields["model_calls"], fields["model_calls_unknown"] = m.Calls, m.UnknownCalls
		fields["tokens_input"], fields["tokens_output"], fields["tokens_cache_read"], fields["tokens_cache_write"] = m.Input, m.Output, m.CacheRead, m.CacheWrite
	}
	if m.Calls > 0 || m.RuntimeTokens > 0 {
		fields["tokens_unseen"] = m.RuntimeTokens > gate
	}
	if m.SandboxSeconds != nil {
		fields["sandbox_seconds"] = math.Round(*m.SandboxSeconds)
	}
	if !m.StartedAt.IsZero() && !r.RequestedAt.IsZero() {
		fields["queued_seconds"] = math.Round(math.Max(0, m.StartedAt.Sub(r.RequestedAt).Seconds()))
	}
	if m.PeakMemoryBytes > 0 {
		fields["peak_memory_mib"] = math.Round(float64(m.PeakMemoryBytes)/(1<<20)*10) / 10
	}
	if m.PeakCPUMillicores > 0 {
		fields["peak_cpu_cores"] = math.Round(float64(m.PeakCPUMillicores)/10) / 100
	}
	if m.ModelUSD != nil {
		fields["cost_model_usd"] = cents(*m.ModelUSD)
	}
	if m.SandboxUSD != nil {
		fields["cost_sandbox_usd"] = cents(*m.SandboxUSD)
	}
	if m.ModelUSD != nil && m.SandboxUSD != nil {
		// The sum of the two as the record shows them, to the cent.
		fields["cost_usd"] = cents(cents(*m.ModelUSD) + cents(*m.SandboxUSD))
	}
	title := r.Template + " for " + r.Person
	if r.Install != "" && r.JobPerson == "" {
		title = r.Template + " in " + r.Workspace
	}
	var opts []orrery.WriteOption
	if !r.ObservedAt.IsZero() {
		opts = append(opts, orrery.ObservedAt(r.ObservedAt))
	}
	return h.source.Put(ctx, orrery.Entity{Blueprint: RunBlueprint, Key: h.prog.Name + "-" + r.ID, Title: title, Fields: fields,
		Relations: map[string]any{"template": program.TemplateEntity(r.Template)}}, opts...)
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
