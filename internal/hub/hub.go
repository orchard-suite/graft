// Package hub is Graft's side of the catalog hub: each agent template's
// entry, the record of each sandbox, each run's entry, and the tool door a
// live template's machine tool goes through. The program file names people
// as grants; the hub judges them on each person's own record. Graft holds
// no cloud key and decides no tier; it asks the hub.
//
// It uses two credentials. The source token declares Graft's own actions
// and writes its entities. The machine access token asks for runs, lends
// tool calls, reports, and reads where a person may ask.
package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/orchard-suite/platformkit/v3/orrery"

	"github.com/orchard-suite/graft/internal/program"
)

// admitTTL is how long an answer about whom a grant lets in is kept.
const admitTTL = time.Minute

type Hub struct {
	prog *program.Program
	// machine asks, lends, reports, and reads; source declares and writes.
	machine *orrery.Client
	source  *orrery.Client
	public  string
	log     *slog.Logger

	mu sync.Mutex
	// admits keeps Admits' answers, by address and grants.
	admits map[string]admitted
	// offeredTemplates says the template and run blueprints were offered.
	offeredTemplates bool
	// entries keeps the catalog entries a template links, as read, by
	// entity.
	entries map[string]entryRead
}

type admitted struct {
	at time.Time
	in bool
}

// New returns the hub at url. public is where a person opens the hub.
func New(prog *program.Program, url, machineToken, sourceToken, public string, log *slog.Logger) (*Hub, error) {
	if url == "" || machineToken == "" || sourceToken == "" {
		return nil, errors.New("hub: the address and both tokens are required")
	}
	machine := orrery.New(url, machineToken, orrery.WithLogger(log))
	source := orrery.New(url, sourceToken, orrery.WithLogger(log))
	return &Hub{prog: prog, machine: machine, source: source, public: strings.TrimRight(public, "/"), log: log, admits: map[string]admitted{}, entries: map[string]entryRead{}}, nil
}

// RunURL is the hub page of a run, or empty when Graft was not told
// where people open the hub.
func (h *Hub) RunURL(run string) string {
	if h.public == "" || run == "" {
		return ""
	}
	return h.public + "/actions/runs/" + run
}

// Alive tells the hub that Graft's source is up. The source writes an
// entry only when a template or a run moves, so without this a quiet day
// reads as a source that stopped.
func (h *Hub) Alive(ctx context.Context) error {
	return h.source.Heartbeat(ctx)
}

// orderedInputs are an action's inputs as a JSON object in the order given,
// which is the order the hub lays them out in.
type orderedInputs []struct {
	name string
	def  map[string]any
}

func (o orderedInputs) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, in := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		name, err := json.Marshal(in.name)
		if err != nil {
			return nil, err
		}
		def, err := json.Marshal(in.def)
		if err != nil {
			return nil, err
		}
		b.Write(name)
		b.WriteByte(':')
		b.Write(def)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// Status is the HTTP status the hub refused a call with, or 0.
func Status(err error) int {
	var api *orrery.APIError
	if errors.As(err, &api) {
		return api.Status
	}
	return 0
}

// runAsk is a run Graft asks as itself for a person.
type runAsk struct {
	orrery.RunRequest
	RequestedFor string `json:"requestedFor"`
}

// LetsIn asks the hub whether grants let one person in, as it judges them
// now.
func (h *Hub) LetsIn(ctx context.Context, address string, grants []program.Grant) (bool, error) {
	var out struct {
		LetsIn bool `json:"letsIn"`
	}
	if err := h.machine.Call(ctx, http.MethodPost, "/v1/access/lets-in", map[string]any{"address": address, "grants": grants}, &out); err != nil {
		return false, err
	}
	return out.LetsIn, nil
}

// Admits is LetsIn as the hub judged it within the last minute: who runs
// Graft's page, and who a template's version serves first.
func (h *Hub) Admits(ctx context.Context, address string, grants []program.Grant) (bool, error) {
	shape, err := json.Marshal(grants)
	if err != nil {
		return false, err
	}
	key := address + "\x00" + string(shape)
	h.mu.Lock()
	got, ok := h.admits[key]
	h.mu.Unlock()
	if ok && time.Since(got.at) <= admitTTL {
		return got.in, nil
	}
	in, err := h.LetsIn(ctx, address, grants)
	if err != nil {
		return false, err
	}
	h.mu.Lock()
	h.admits[key] = admitted{at: time.Now(), in: in}
	h.mu.Unlock()
	return in, nil
}

func (h *Hub) Report(ctx context.Context, id string, report orrery.ActionReport) error {
	return h.machine.ReportActionRun(ctx, id, report)
}

// Lend says whose call a tool call serves: the person, and the agent
// template's action they are judged on (GRF-5009). Agent in place of
// Person lends it to the template's own agent, which works for nobody:
// the call is Graft's own, named for the agent, with the tiers of the
// action while the action lets Graft's machine token in (GRF-2018).
type Lend struct {
	Person string
	Agent  string
	Action string
	Entity string
	// Run is a run that may carry more tiers.
	Run string
}

func (h *Hub) lend(l Lend) (orrery.EntityRef, *orrery.Lend, error) {
	ref, err := orrery.ParseRef(l.Entity)
	if err != nil {
		return ref, nil, err
	}
	return ref, &orrery.Lend{Person: l.Person, Agent: l.Agent, Action: l.Action, Entity: ref, Run: l.Run}, nil
}

// CallTool calls one hub action through the tool door, lent to the
// person or to the template's agent. The hub checks the tier on every
// call.
func (h *Hub) CallTool(ctx context.Context, action string, inputs map[string]any, l Lend) (*orrery.ToolAnswer, error) {
	ref, lend, err := h.lend(l)
	if err != nil {
		return nil, err
	}
	return h.machine.CallTool(ctx, action, orrery.ToolCall{Entity: &ref, Inputs: inputs, As: lend})
}

// Refused says the hub refused a tool call, and why in plain words: the
// tier is not held, or no runner serves the tool there.
func Refused(err error) string {
	switch Status(err) {
	case http.StatusForbidden:
		return "this person does not hold the tier this tool needs"
	case http.StatusConflict:
		return "no runner serves this tool here"
	case http.StatusNotFound:
		return "the hub does not know this tool or this person"
	}
	return ""
}

// Spend is a run's spend as its record shows it: the total, and how many
// agent runs it took. AgentRuns 0 shows none of it.
type Spend struct {
	TotalUSD  float64
	AgentRuns int
}

// costField is a number field of US dollars. Every cost field's name starts
// cost_, so one field class in the hub's access policy holds them all.
func costField(title, description string) map[string]any {
	return map[string]any{"type": "number", "title": title, "description": description, "format": map[string]any{"kind": "currency", "currency": "USD"}}
}

// stamp is a time as the catalog keeps a datetime, or empty for none.
func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// cents is dollars to the cent, as the record shows them. Graft's store
// keeps the runtime's own figure, to its fractions of a cent.
func cents(usd float64) float64 { return math.Round(usd*100) / 100 }
