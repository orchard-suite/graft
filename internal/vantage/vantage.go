// Package vantage is the crossing to where an estate's work is tracked
// (GRF-5007). A request's ticket is an item in a Vantage hub: Graft files
// it, writes its rounds, stalls, and answer as notes, claims it while it
// works it, moves it through its kind's states, and asks on it when it
// needs a person. Graft reads what people said on its items from the hub's
// change feed, by a sweep; the hub never calls Graft.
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
	"strings"
	"time"
)

// NoteMax is the longest note the hub takes; a longer text goes as a file.
const NoteMax = 4000

// Tracker is a Vantage hub, as Graft uses it. An item is named by its key,
// such as WORK-12.
type Tracker interface {
	// File makes the item for a request in kind, by Graft's own key ref,
	// so filing twice makes one item.
	File(ctx context.Context, kind, ref, title, body string) (Item, error)
	// Describe writes the item's body again.
	Describe(ctx context.Context, key, body string) error
	// Note writes a note on the item.
	Note(ctx context.Context, key, text string) error
	// Attach keeps a file on the item and answers where a person opens it.
	Attach(ctx context.Context, key, name, contentType string, data []byte) (string, error)
	// Download reads a file kept on the item: at most max bytes of it.
	Download(ctx context.Context, key, id string, max int64) ([]byte, error)
	// Claim takes the item for minutes, or renews Graft's claim on it.
	Claim(ctx context.Context, key string, minutes int) error
	// Release lets the item go.
	Release(ctx context.Context, key string) error
	// Ask moves the item to the state where it waits for a person, with
	// the question.
	Ask(ctx context.Context, key, question string) error
	// Move moves the item to state to, with a note.
	Move(ctx context.Context, key, to, note string) error
	// State is the state the item is in, and its version: the position of
	// its last change.
	State(ctx context.Context, key string) (string, int64, error)
	// Kind is a kind's lifecycle.
	Kind(ctx context.Context, prefix string) (Kind, error)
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

// Item is an item Graft filed.
type Item struct {
	Key string
	URL string
}

// Kind is a kind's lifecycle: its states and the moves drawn between them.
type Kind struct {
	Prefix string  `json:"prefix"`
	States []State `json:"states"`
	Moves  []Move  `json:"moves"`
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

// graftRoles are the roles Graft holds on an item it filed and claims: it
// writes the workspace, asked for the item, and holds it.
var graftRoles = map[string]bool{"author": true, "asker": true, "holder": true}

// mine says Graft may make the move: an agent may, and Graft holds a role
// it names.
func (m Move) mine() bool {
	if m.People || m.Approval {
		return false
	}
	if len(m.Who) == 0 {
		return true
	}
	for _, w := range m.Who {
		if graftRoles[w] {
			return true
		}
	}
	return false
}

// Path is the shortest run of moves Graft may make from state from to a
// state that fits want, or nil when there is none, or from already fits.
func (k Kind) Path(from string, want func(State) bool) []Move {
	if s := k.StateOf(from); s != nil && want(*s) {
		return nil
	}
	type step struct {
		at   string
		path []Move
	}
	seen := map[string]bool{from: true}
	queue := []step{{at: from}}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, m := range k.Moves {
			if m.From != cur.at || seen[m.To] || !m.mine() {
				continue
			}
			path := append(append([]Move{}, cur.path...), m)
			if s := k.StateOf(m.To); s != nil && want(*s) {
				return path
			}
			seen[m.To] = true
			queue = append(queue, step{at: m.To, path: path})
		}
	}
	return nil
}

// Change is one thing that happened on an item, as the hub's feed says
// it. Actor is the sign-in of the person who did it; Agent names the agent
// that did it for them, and ActorKind is person, agent, or app.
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

// Data is what Graft reads of a change: a note's text, a move's note, a
// file, or whom an item was handed to. To differs in shape from one change
// type to the next (a move's is a state, a delegation's an object), so it
// is read by Delegated.
type Data struct {
	Text     string          `json:"text,omitempty"`
	Note     string          `json:"note,omitempty"`
	Question bool            `json:"question,omitempty"`
	FileID   string          `json:"fileId,omitempty"`
	Name     string          `json:"name,omitempty"`
	To       json.RawMessage `json:"to,omitempty"`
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

func (c *Client) File(ctx context.Context, kind, ref, title, body string) (Item, error) {
	var out struct {
		Key string `json:"key"`
	}
	in := map[string]any{"kind": kind, "ref": ref, "title": title, "body": body}
	if err := c.do(ctx, http.MethodPut, "/items", in, "graft:file:"+ref, &out); err != nil {
		return Item{}, err
	}
	if out.Key == "" {
		return Item{}, errors.New("vantage: the hub filed the item and named no key")
	}
	return Item{Key: out.Key, URL: c.URL(out.Key)}, nil
}

func (c *Client) Describe(ctx context.Context, key, body string) error {
	return c.do(ctx, http.MethodPut, "/items", map[string]any{"item": key, "body": body}, once(), nil)
}

func (c *Client) Note(ctx context.Context, key, text string) error {
	return c.do(ctx, http.MethodPost, itemPath(key, "notes"), map[string]any{"text": text}, once(), nil)
}

func (c *Client) Attach(ctx context.Context, key, name, contentType string, data []byte) (string, error) {
	_, before, err := c.State(ctx, key)
	if err != nil {
		return "", err
	}
	path := itemPath(key, "files") + "?name=" + url.QueryEscape(name)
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

func (c *Client) Ask(ctx context.Context, key, question string) error {
	return c.do(ctx, http.MethodPost, itemPath(key, "move"), map[string]any{"ask": question}, once(), nil)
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
