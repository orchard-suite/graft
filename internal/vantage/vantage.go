// Package vantage is the crossing to where an estate's work is tracked
// (GRF-5007). A request's ticket is an item in a Vantage hub: Graft files
// it, writes its rounds, stalls, and answer as notes, reports each run on
// it as the run goes (VAN-3065), claims it while it works it, moves it
// through its kind's states, and asks on it when it needs a person, with
// the answers it offers. Graft reads what people said and did on its items
// from the hub's change feed, by a sweep; the hub never calls Graft. A
// job's install is read back from the hub before its run starts.
//
// Graft signs in as its own agent with an automation token pinned to one
// workspace, so every note it writes reads as Graft, and the hub names a
// person's note by their sign-in.
package vantage

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

// NoteMax is the longest note the hub takes; a longer text goes as a file.
const NoteMax = 4000

// RunTextMax is the longest summary a run's end may carry on the hub; a
// longer account goes on the item as a file.
const RunTextMax = 400

// StepTextMax is the longest step, link, or proof line a run's event may
// carry on the hub.
const StepTextMax = 300

// Tracker is a Vantage hub, as Graft uses it. An item is named by its key,
// such as WORK-12.
type Tracker interface {
	// File makes the item for a request in kind, by Graft's own key ref,
	// so filing twice makes one item.
	File(ctx context.Context, kind, ref string, f Filing) (Item, error)
	// Describe writes the item's body again, and the labels it names.
	Describe(ctx context.Context, key string, f Filing) error
	// Tick marks a line of the item's Done when met, by its place from 1,
	// with one piece of evidence.
	Tick(ctx context.Context, key string, criterion int, ev Proof) error
	// Note writes a note on the item.
	Note(ctx context.Context, key, text string) error
	// Attach keeps a file on the item and answers where a person opens it.
	// A picture says what it shows; any other file gives the zero Picture.
	Attach(ctx context.Context, key, name, contentType string, data []byte, pic Picture) (string, error)
	// Download reads a file kept on the item: at most max bytes of it.
	Download(ctx context.Context, key, id string, max int64) ([]byte, error)
	// Claim takes the item for minutes, or renews Graft's claim on it.
	Claim(ctx context.Context, key string, minutes int) error
	// Release lets the item go.
	Release(ctx context.Context, key string) error
	// Ask moves the item to the state where it waits for a person, with
	// the question, and the answers it offers a person to pick from: none,
	// or 2 to MaxOptions.
	Ask(ctx context.Context, key, question string, options []string) error
	// Report puts one event of a run on the item, as the run goes
	// (VAN-3065). id names the event, so sending it twice lands it once.
	Report(ctx context.Context, key, id string, e RunEvent) error
	// Move moves the item to state to, with a note.
	Move(ctx context.Context, key, to, note string) error
	// State is the state the item is in, and its version: the position of
	// its last change.
	State(ctx context.Context, key string) (string, int64, error)
	// Kind is a kind's lifecycle.
	Kind(ctx context.Context, prefix string) (Kind, error)
	// Moves are the moves the hub opens to Graft on the item now.
	Moves(ctx context.Context, key string) ([]Open, error)
	// Changes lists what changed on the kinds' items after position after,
	// oldest first, and the position to read on from.
	Changes(ctx context.Context, after int64, kinds []string) ([]Change, int64, error)
	// URL is the item's page.
	URL(key string) string
	// Agent is the id of the agent Graft's token signs in: the one an item
	// is handed to (GRF-5008).
	Agent() string
	// Read is what an item says: its title, body, state, notes, and links.
	Read(ctx context.Context, key string) (Text, error)
	// Workspace is the workspace the token is pinned to.
	Workspace() string
	// Install reads a job's install back from the hub, and whether it
	// names person and is on for them (GRF-5010).
	Install(ctx context.Context, id, person string) (Install, error)
	// Live reads a live session back from the hub: who it is for, whether
	// they are still there, and the set it holds (ORC-0063).
	Live(ctx context.Context, id string) (Live, error)
	// Switch reads the organization's switch for a personal live template
	// back from the hub, and whether it covers the person (ORC-0067).
	Switch(ctx context.Context, template, person string) (Switch, error)
	// Seat reads a Sprout seat back from the hub: who it acts for, and
	// whether a turn of it runs now (ORC-0071).
	Seat(ctx context.Context, id string) (Seat, error)
	// Shared reads a conversation on the shared host back from the hub:
	// who it runs for, and what its person may still spend (ORC-0077).
	Shared(ctx context.Context, id string) (Shared, error)
	// KeepFiles keeps a quiet conversation's files in the hub, one zstd
	// tar of its sandbox's work folder, and KeptFiles reads them back;
	// ErrNoKept where none were kept (ORC-0077 point 9).
	KeepFiles(ctx context.Context, id string, pack io.Reader) error
	KeptFiles(ctx context.Context, id string) (io.ReadCloser, error)
}

// MaxOptions is the most answers a question offers.
const MaxOptions = 8

// The events of a run on an item.
const (
	RunStarted = "started"
	RunStepped = "stepped"
	RunEnded   = "ended"
)

// How a step of a run stands.
const (
	StepStarted = "started"
	StepDone    = "done"
	StepFailed  = "failed"
	StepSkipped = "skipped"
)

// How a run ended. Failed and budget ask a person to retry, refine, or
// withdraw it.
const (
	OutcomeDone    = "done"
	OutcomeFailed  = "failed"
	OutcomeWaiting = "waiting"
	OutcomeAborted = "aborted"
	OutcomeBudget  = "budget"
)

// What a person does about a run that ended asking for them.
const (
	ActRetry    = "retry"
	ActRefine   = "refine"
	ActWithdraw = "withdraw"
)

// NextRound is a note's addressee when no run works the item: it waits for
// the next round.
const NextRound = "next"

// RunEvent is one event of a run on an item, in the suite's one run shape
// (ORC-4007): its start, a step, or its end. Each event sets only its own
// fields.
type RunEvent struct {
	Event string `json:"event"`
	Run   string `json:"run"`
	// The start: which runtime and agent, the stage, the lane, the round,
	// and what started it: person, event, or clock.
	Runtime string `json:"runtime,omitempty"`
	Agent   string `json:"agent,omitempty"`
	Stage   string `json:"stage,omitempty"`
	Lane    string `json:"lane,omitempty"`
	Round   int    `json:"round,omitempty"`
	Trigger string `json:"trigger,omitempty"`
	// A step: its name, how it stands, and where to see it.
	Step   string   `json:"step,omitempty"`
	Status string   `json:"status,omitempty"`
	Links  []string `json:"links,omitempty"`
	// The end: its outcome, whether trying again can help, what it made,
	// proved, and cost.
	Outcome   string     `json:"outcome,omitempty"`
	Retry     *bool      `json:"retry,omitempty"`
	Summary   string     `json:"summary,omitempty"`
	Commits   []string   `json:"commits,omitempty"`
	Pulls     []string   `json:"pulls,omitempty"`
	Pipelines []string   `json:"pipelines,omitempty"`
	Tests     *Tests     `json:"tests,omitempty"`
	Evidence  []Evidence `json:"evidence,omitempty"`
	// Files are ids of files on the item, such as screenshots.
	Files []string `json:"files,omitempty"`
	// Report is the one of Files that is the run's summary page (GRF-6008).
	Report  string  `json:"report,omitempty"`
	Seconds float64 `json:"seconds,omitempty"`
	Cost    *Cost   `json:"cost,omitempty"`
}

// Tests counts a run's tests.
type Tests struct {
	Passed int `json:"passed"`
	Failed int `json:"failed"`
}

// Evidence is what proves one "done when" line: links, item keys, or ids
// of files on the item.
type Evidence struct {
	Line  string   `json:"line"`
	Proof []string `json:"proof"`
}

// Cost is what a run spent.
type Cost struct {
	Amount   float64 `json:"amount"`
	Currency string  `json:"currency"`
	Tokens   int     `json:"tokens,omitempty"`
}

// Text is what an item says, as a person wrote it: its words, with the
// state it stands in and its version.
type Text struct {
	Title   string
	Body    string
	State   string
	Owner   string
	Version int64
	// Notes are its notes, oldest first, each led by who wrote it.
	Notes []string
	// Links are what it links to, one line each.
	Links []string
}

// Filing is what Graft writes on an item: its title (on filing alone),
// its body, its owner (on filing alone, a person's sign-in), and labels.
type Filing struct {
	Title, Body, Owner string
	Labels             map[string]string
}

// Proof is one piece of proof that a Done when line is met: the commit
// that met it as repository@sha, the check that showed it, or a note.
type Proof struct {
	Commit, Check, Note string
}

// Item is an item Graft filed.
type Item struct {
	Key string
	URL string
}

// Kind is a kind's lifecycle: its states and the moves drawn between
// them, and the labels its items take.
type Kind struct {
	Prefix string  `json:"prefix"`
	States []State `json:"states"`
	Moves  []Move  `json:"moves"`
	Labels []Label `json:"labels,omitempty"`
}

// Label is a label a kind's items take, and the values it allows when it
// is a choice.
type Label struct {
	Name    string   `json:"name"`
	Choices []string `json:"choices,omitempty"`
}

// Choices are the values label name allows, smallest first, or none.
func (k Kind) Choices(name string) []string {
	for _, l := range k.Labels {
		if l.Name == name {
			return l.Choices
		}
	}
	return nil
}

// State is one state of a kind. Class is not-started, in-progress, done,
// or parked; Waits says an item there waits for a person's answer.
type State struct {
	ID    string `json:"id"`
	Class string `json:"class"`
	Waits bool   `json:"waits,omitempty"`
}

// Classes of a state.
const (
	NotStarted = "not-started"
	InProgress = "in-progress"
	Done       = "done"
	Parked     = "parked"
)

// Move is one move a kind draws. Who are the roles that may make it;
// People says an agent never does; Approval says the item's asker never
// does.
type Move struct {
	From     string   `json:"from"`
	To       string   `json:"to"`
	Who      []string `json:"who,omitempty"`
	Needs    []string `json:"needs,omitempty"`
	People   bool     `json:"people,omitempty"`
	Approval bool     `json:"approval,omitempty"`
}

// StateOf is the state id names, or nil.
func (k Kind) StateOf(id string) *State {
	for i := range k.States {
		if k.States[i].ID == id {
			return &k.States[i]
		}
	}
	return nil
}

// Open is a move the hub opens to Graft on one item now, and what it
// still needs before it lands.
type Open struct {
	To       string   `json:"to"`
	Needs    []string `json:"needs,omitempty"`
	Approval bool     `json:"approval,omitempty"`
	People   bool     `json:"people,omitempty"`
}

// HeldByApproval says the way on is the plan's approval, which Graft
// carries to the item only once the plan may go ahead.
const HeldByApproval = "approval"

// Toward are the moves Graft may try from state at toward a state that
// fits want, of the moves the hub opens to it now, the one that leaves the
// least way to go first. The hub judges what each still needs when Graft
// makes it, so a refused one gives way to the next. It offers an approval
// only when approved. With none, held says who the way on waits for:
// HeldByApproval, or the roles of the kind's next move, such as proof or
// owner; it is empty when the kind draws no way at all.
func (k Kind) Toward(at string, want func(State) bool, open []Open, approved bool) (tries []Open, held string) {
	left := k.toGo(want)
	here, reach := left[at]
	if !reach {
		return nil, ""
	}
	for _, o := range open {
		if d, on := left[o.To]; on && d < here && !o.People && (approved || !o.Approval) {
			tries = append(tries, o)
		}
	}
	sort.SliceStable(tries, func(i, j int) bool { return left[tries[i].To] < left[tries[j].To] })
	if len(tries) > 0 {
		return tries, ""
	}
	for _, m := range k.Moves {
		if m.From != at || m.People || left[m.To] != here-1 {
			continue
		}
		if m.Approval && !approved {
			return nil, HeldByApproval
		}
		if held = strings.Join(m.Who, ", "); held == "" {
			held = "author"
		}
		return nil, held
	}
	return nil, ""
}

// toGo is how many moves each state is from a state that fits want, by any
// move a kind draws but one only a person makes.
func (k Kind) toGo(want func(State) bool) map[string]int {
	left := map[string]int{}
	var queue []string
	for _, s := range k.States {
		if want(s) {
			left[s.ID] = 0
			queue = append(queue, s.ID)
		}
	}
	for len(queue) > 0 {
		to := queue[0]
		queue = queue[1:]
		for _, m := range k.Moves {
			if _, seen := left[m.From]; m.To != to || m.People || seen {
				continue
			}
			left[m.From] = left[to] + 1
			queue = append(queue, m.From)
		}
	}
	return left
}

// Change is one thing that happened on an item, as the hub's feed says
// it. Kind is the kind's address in the hub (`acme/work`), never its
// prefix: Prefix reads that from the item's key. Actor is the sign-in of
// the person who did it; Agent names the agent that did it for them, and
// ActorKind is person, agent, or app.
type Change struct {
	Position  int64  `json:"position"`
	Item      string `json:"item"`
	Kind      string `json:"kind"`
	Type      string `json:"type"`
	At        string `json:"at"`
	Actor     string `json:"actor"`
	Agent     string `json:"agent,omitempty"`
	ActorKind string `json:"actorKind"`
	Data      Data   `json:"data"`
}

// Data is what Graft reads of a change: a note's text and whom it is
// addressed to, a move's note and the answer it picked, a file, whom an
// item was handed to, or what a person did about a run. To and Run differ in
// shape from one change type to the next (a note's To is a run, a move's a
// state, a delegation's an object; a person's act names its run by id, a
// run's record is an object), so they are read by Addressee, Delegated, and
// ActedOn.
type Data struct {
	Text     string          `json:"text,omitempty"`
	Note     string          `json:"note,omitempty"`
	Question bool            `json:"question,omitempty"`
	Answer   string          `json:"answer,omitempty"`
	FileID   string          `json:"fileId,omitempty"`
	Name     string          `json:"name,omitempty"`
	To       json.RawMessage `json:"to,omitempty"`
	Run      json.RawMessage `json:"run,omitempty"`
	Act      string          `json:"act,omitempty"`
}

// UnmarshalJSON reads a change loosely: the hub may add change types and
// fields, or send a field in a shape Graft does not expect, and none of that
// may stop the feed. A member of an unexpected type reads as absent, and a
// change that is not an object reads as nothing Graft acts on.
func (c *Change) UnmarshalJSON(b []byte) error {
	f := looseObject(b)
	*c = Change{Position: f.int("position"), Item: f.str("item"), Kind: f.str("kind"), Type: f.str("type"),
		At: f.str("at"), Actor: f.str("actor"), Agent: f.str("agent"), ActorKind: f.str("actorKind")}
	return c.Data.UnmarshalJSON(f["data"])
}

// UnmarshalJSON keeps only what Graft reads of a change's data, each in the
// shape Graft reads it; anything else in it reads as absent.
func (d *Data) UnmarshalJSON(b []byte) error {
	f := looseObject(b)
	*d = Data{Text: f.str("text"), Note: f.str("note"), Question: f.bool("question"), Answer: f.str("answer"),
		FileID: f.str("fileId"), Name: f.str("name"), To: f["to"], Run: f["run"], Act: f.str("act")}
	return nil
}

// loose is a JSON object read member by member, so a member of a type the
// reader does not expect reads as absent instead of failing the object.
type loose map[string]json.RawMessage

// looseObject reads b as an object; anything else reads as an empty one.
func looseObject(b []byte) loose {
	var f loose
	if json.Unmarshal(b, &f) != nil {
		return nil
	}
	return f
}

func (f loose) str(k string) string {
	var v string
	_ = json.Unmarshal(f[k], &v)
	return v
}

func (f loose) int(k string) int64 {
	var v int64
	_ = json.Unmarshal(f[k], &v)
	return v
}

func (f loose) bool(k string) bool {
	var v bool
	_ = json.Unmarshal(f[k], &v)
	return v
}

// Addressee is the run a note was written to, by its id, or NextRound; empty
// for a note to nobody and for any other change.
func (c Change) Addressee() string {
	if c.Type != "noted" || len(c.Data.To) == 0 || c.Data.To[0] != '"' {
		return ""
	}
	var to string
	if json.Unmarshal(c.Data.To, &to) != nil {
		return ""
	}
	return to
}

// Picked is the answer a person picked from a question's options, on the
// move that answered it; empty for any other change.
func (c Change) Picked() string {
	if c.Type != "moved" {
		return ""
	}
	return c.Data.Answer
}

// Acted is what a person did about a run that ended asking for them:
// ActRetry, ActRefine, or ActWithdraw; empty for any other change.
func (c Change) Acted() string {
	if c.Type != "run-acted" {
		return ""
	}
	return c.Data.Act
}

// ActedOn is the run a person acted on, by its id; empty for any other
// change.
func (c Change) ActedOn() string {
	if c.Type != "run-acted" {
		return ""
	}
	return runID(c.Data.Run)
}

// runID is a run named by its id; empty when it is named any other way.
func runID(raw json.RawMessage) string {
	var id string
	if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &id) != nil {
		return ""
	}
	return id
}

// Delegated is the agent a delegation handed the item to, by id; false
// for any other change, a delegation to any agent of the owner, or one
// taken back.
func (c Change) Delegated() (string, bool) {
	if c.Type != "delegated" || len(c.Data.To) == 0 || c.Data.To[0] != '{' {
		return "", false
	}
	var to struct {
		AgentID string `json:"agentId"`
	}
	if json.Unmarshal(c.Data.To, &to) != nil || to.AgentID == "" {
		return "", false
	}
	return to.AgentID, true
}

// Prefix is the item's kind as a program file and a template name it:
// the prefix of its key, VANW for VANW-12.
func (c Change) Prefix() string {
	if i := strings.LastIndexByte(c.Item, '-'); i > 0 {
		return c.Item[:i]
	}
	return ""
}

// Person says a person did it themselves: no agent and no app.
func (c Change) Person() bool { return c.ActorKind == "person" && c.Agent == "" && c.Actor != "" }

// Said is the words a change carries: a note, or the note a move came
// with. A move that asks a question carries the asker's words, not an
// answer.
func (c Change) Said() string {
	switch c.Type {
	case "noted":
		return c.Data.Text
	case "moved":
		if !c.Data.Question {
			return c.Data.Note
		}
	}
	return ""
}

// Error is a hub that answered with a failure status.
type Error struct {
	Method, Path string
	Status       int
	Body         string
}

func (e *Error) Error() string {
	return fmt.Sprintf("vantage: %s %s: %d: %s", e.Method, e.Path, e.Status, e.Body)
}

// Client is a Vantage hub's REST API.
type Client struct {
	base, token string
	http        *http.Client
	workspace   string
	agent       string
}

// New returns the hub at base, signed in with token. A token Graft holds
// is pinned to one workspace, whose name the hub tells it.
func New(base, token string) *Client {
	return &Client{base: strings.TrimRight(base, "/"), token: token, http: &http.Client{Timeout: 60 * time.Second}}
}

// Open reads which workspace the token is pinned to, for the items' pages.
func (c *Client) Open(ctx context.Context) error {
	var out struct {
		Workspaces []struct {
			Slug string `json:"slug"`
		} `json:"workspaces"`
	}
	if err := c.do(ctx, http.MethodGet, "/workspaces", nil, "", &out); err != nil {
		return err
	}
	if len(out.Workspaces) != 1 {
		return fmt.Errorf("vantage: the token reaches %d workspaces; Graft's token is an automation token pinned to the one its work kinds live in", len(out.Workspaces))
	}
	c.workspace = out.Workspaces[0].Slug
	var me struct {
		Agent *struct {
			ID string `json:"id"`
		} `json:"agent"`
	}
	if err := c.do(ctx, http.MethodGet, "/me", nil, "", &me); err != nil {
		return err
	}
	if me.Agent == nil || me.Agent.ID == "" {
		return errors.New("vantage: the token signs in no agent; Graft's token is an automation token made with agent: Graft")
	}
	c.agent = me.Agent.ID
	return nil
}

func (c *Client) Agent() string { return c.agent }

// Workspace is the workspace the token is pinned to.
func (c *Client) Workspace() string { return c.workspace }

func (c *Client) Read(ctx context.Context, key string) (Text, error) {
	var out struct {
		Card struct {
			Title   string `json:"title"`
			State   string `json:"state"`
			Owner   string `json:"owner"`
			Version int64  `json:"version"`
			Related struct {
				Links []struct {
					Label   string `json:"label"`
					Targets []struct {
						Text  string `json:"text"`
						URL   string `json:"url"`
						Title string `json:"title"`
					} `json:"targets"`
				} `json:"links"`
			} `json:"related"`
		} `json:"card"`
		Body string `json:"body"`
	}
	if err := c.do(ctx, http.MethodGet, "/items/"+url.PathEscape(key), nil, "", &out); err != nil {
		return Text{}, err
	}
	t := Text{Title: out.Card.Title, Body: out.Body, State: out.Card.State, Owner: out.Card.Owner, Version: out.Card.Version}
	for _, l := range out.Card.Related.Links {
		for _, target := range l.Targets {
			line := l.Label + ": " + target.Text
			if target.Title != "" {
				line += " (" + target.Title + ")"
			}
			if target.URL != "" {
				line += " " + target.URL
			}
			t.Links = append(t.Links, line)
		}
	}
	// The hub answers notes newest first, a page at a time.
	var notes []string
	before := ""
	for range 20 {
		var page struct {
			Lines []string `json:"lines"`
			Next  *int64   `json:"next"`
		}
		path := itemPath(key, "notes") + "?limit=100" + before
		if err := c.do(ctx, http.MethodGet, path, nil, "", &page); err != nil {
			return Text{}, err
		}
		notes = append(notes, page.Lines...)
		if page.Next == nil || len(page.Lines) == 0 {
			break
		}
		before = fmt.Sprintf("&before=%d", *page.Next)
	}
	for i := len(notes) - 1; i >= 0; i-- {
		t.Notes = append(t.Notes, notes[i])
	}
	return t, nil
}

func (c *Client) URL(key string) string {
	ws := c.workspace
	if ws == "" {
		// The hub sends an item's page to the workspace that holds it.
		ws = "work"
	}
	return c.base + "/w/" + url.PathEscape(ws) + "/work/" + url.PathEscape(key)
}

func (c *Client) File(ctx context.Context, kind, ref string, f Filing) (Item, error) {
	var out struct {
		Key string `json:"key"`
	}
	in := map[string]any{"kind": kind, "ref": ref, "title": f.Title, "body": f.Body}
	if f.Owner != "" {
		in["owner"] = f.Owner
	}
	if len(f.Labels) > 0 {
		in["labels"] = f.Labels
	}
	if err := c.do(ctx, http.MethodPut, "/items", in, "graft:file:"+ref, &out); err != nil {
		return Item{}, err
	}
	if out.Key == "" {
		return Item{}, errors.New("vantage: the hub filed the item and named no key")
	}
	return Item{Key: out.Key, URL: c.URL(out.Key)}, nil
}

func (c *Client) Describe(ctx context.Context, key string, f Filing) error {
	in := map[string]any{"item": key, "body": f.Body}
	if len(f.Labels) > 0 {
		in["labels"] = f.Labels
	}
	return c.do(ctx, http.MethodPut, "/items", in, once(), nil)
}

func (c *Client) Tick(ctx context.Context, key string, criterion int, ev Proof) error {
	in := map[string]any{"criterion": criterion}
	switch {
	case ev.Commit != "":
		in["commit"] = ev.Commit
	case ev.Check != "":
		in["check"] = ev.Check
	default:
		in["note"] = ev.Note
	}
	return c.do(ctx, http.MethodPost, itemPath(key, "ticks"), in, once(), nil)
}

func (c *Client) Note(ctx context.Context, key, text string) error {
	return c.do(ctx, http.MethodPost, itemPath(key, "notes"), map[string]any{"text": text}, once(), nil)
}

// Picture is what a picture on an item shows (VAN-3143): the screen, when
// it was taken (before or after the change), and the test or demo data on
// it. A showcase uses only the pictures that say so.
type Picture struct {
	Screen, When, Data string
}

func (p Picture) query() string {
	q := url.Values{}
	for k, v := range map[string]string{"screen": p.Screen, "when": p.When, "data": p.Data} {
		if v != "" {
			q.Set(k, v)
		}
	}
	if len(q) == 0 {
		return ""
	}
	return "&" + q.Encode()
}

func (c *Client) Attach(ctx context.Context, key, name, contentType string, data []byte, pic Picture) (string, error) {
	_, before, err := c.State(ctx, key)
	if err != nil {
		return "", err
	}
	path := itemPath(key, "files") + "?name=" + url.QueryEscape(name) + pic.query()
	req, err := c.request(ctx, http.MethodPost, path, bytes.NewReader(data), once())
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", contentType)
	if _, err := c.send(req, path, 1<<20); err != nil {
		return "", err
	}
	// The hub answers an attach with a line; the file's id is on the
	// change it made, which the feed reads from the item's version before.
	kind, _, _ := strings.Cut(key, "-")
	for after := before; ; {
		changes, next, err := c.Changes(ctx, after, []string{kind})
		if err != nil {
			return "", err
		}
		for _, ch := range changes {
			if ch.Item == key && ch.Type == "attached" && ch.Data.FileID != "" && ch.Data.Name == fileName(name) {
				return c.FileURL(key, ch.Data.FileID), nil
			}
		}
		if len(changes) == 0 || next <= after {
			return c.URL(key), nil
		}
		after = next
	}
}

// FileURL is where a person's browser reads a file on an item.
func (c *Client) FileURL(key, id string) string {
	return c.base + "/api/v1" + itemPath(key, "files/"+url.PathEscape(id))
}

// fileName is a file's name as the hub keeps it: each run of other
// characters one underscore, and at most 120 characters.
func fileName(name string) string {
	clean := unsafeName.ReplaceAllString(name, "_")
	if len(clean) > 120 {
		clean = clean[:120]
	}
	return clean
}

var unsafeName = regexp.MustCompile(`[^\w.\- ]+`)

func (c *Client) Download(ctx context.Context, key, id string, max int64) ([]byte, error) {
	path := itemPath(key, "files/"+url.PathEscape(id))
	req, err := c.request(ctx, http.MethodGet, path, nil, "")
	if err != nil {
		return nil, err
	}
	return c.send(req, path, max)
}

func (c *Client) Claim(ctx context.Context, key string, minutes int) error {
	return c.do(ctx, http.MethodPost, itemPath(key, "hold"), map[string]any{"claim": minutes}, once(), nil)
}

func (c *Client) Release(ctx context.Context, key string) error {
	return c.do(ctx, http.MethodPost, itemPath(key, "release"), map[string]any{}, once(), nil)
}

func (c *Client) Ask(ctx context.Context, key, question string, options []string) error {
	in := map[string]any{"ask": question}
	if len(options) > 0 {
		in["options"] = options
	}
	return c.do(ctx, http.MethodPost, itemPath(key, "move"), in, once(), nil)
}

func (c *Client) Report(ctx context.Context, key, id string, e RunEvent) error {
	return c.do(ctx, http.MethodPost, itemPath(key, "runs"), e, "graft:"+id, nil)
}

// FileID is the id of a file on an item, read from the address FileURL
// gives it; false for any other address.
func FileID(address string) (string, bool) {
	_, rest, ok := strings.Cut(address, "/api/v1/items/")
	if !ok {
		return "", false
	}
	_, id, ok := strings.Cut(rest, "/files/")
	if !ok || id == "" || strings.Contains(id, "/") {
		return "", false
	}
	id, err := url.PathUnescape(id)
	return id, err == nil
}

func (c *Client) Move(ctx context.Context, key, to, note string) error {
	in := map[string]any{"to": to}
	if note != "" {
		in["note"] = note
	}
	return c.do(ctx, http.MethodPost, itemPath(key, "move"), in, once(), nil)
}

func (c *Client) State(ctx context.Context, key string) (string, int64, error) {
	var out struct {
		Card struct {
			State   string `json:"state"`
			Version int64  `json:"version"`
		} `json:"card"`
	}
	if err := c.do(ctx, http.MethodGet, "/items/"+url.PathEscape(key)+"?fields=state,version", nil, "", &out); err != nil {
		return "", 0, err
	}
	return out.Card.State, out.Card.Version, nil
}

func (c *Client) Moves(ctx context.Context, key string) ([]Open, error) {
	var out struct {
		Moves []Open `json:"moves"`
	}
	if err := c.do(ctx, http.MethodGet, itemPath(key, "moves"), nil, "", &out); err != nil {
		return nil, err
	}
	return out.Moves, nil
}

func (c *Client) Kind(ctx context.Context, prefix string) (Kind, error) {
	var out struct {
		Kind Kind `json:"kind"`
	}
	if err := c.do(ctx, http.MethodGet, "/kinds/"+url.PathEscape(prefix), nil, "", &out); err != nil {
		return Kind{}, err
	}
	return out.Kind, nil
}

func (c *Client) Changes(ctx context.Context, after int64, kinds []string) ([]Change, int64, error) {
	q := url.Values{"after": {fmt.Sprint(after)}, "limit": {"200"}}
	if len(kinds) > 0 {
		q.Set("kinds", strings.Join(kinds, ","))
	}
	var out struct {
		Changes []Change `json:"changes"`
		Next    int64    `json:"next"`
	}
	if err := c.do(ctx, http.MethodGet, "/changes?"+q.Encode(), nil, "", &out); err != nil {
		return nil, after, err
	}
	return out.Changes, out.Next, nil
}

// itemPath is the path of one of an item's parts.
func itemPath(key, part string) string { return "/items/" + url.PathEscape(key) + "/" + part }

// once is a fresh Idempotency-Key: the hub lands a write sent twice once.
func once() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return "graft:" + hex.EncodeToString(b)
}

func (c *Client) do(ctx context.Context, method, path string, in any, key string, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := c.request(ctx, method, path, body, key)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	raw, err := c.send(req, path, 4<<20)
	if err != nil || out == nil {
		return err
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("vantage: %s %s: %w", method, path, err)
	}
	return nil
}

func (c *Client) request(ctx context.Context, method, path string, body io.Reader, key string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+"/api/v1"+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	return req, nil
}

func (c *Client) send(req *http.Request, path string, max int64) ([]byte, error) {
	res, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, max))
	if err != nil {
		return nil, err
	}
	if res.StatusCode >= 300 {
		msg := strings.TrimSpace(string(raw))
		if len(msg) > 500 {
			msg = msg[:500]
		}
		return nil, &Error{Method: req.Method, Path: path, Status: res.StatusCode, Body: msg}
	}
	return raw, nil
}
