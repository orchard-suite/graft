package vantage

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// The shared host (ORC-0077 point 4): Graft runs every person's
// conversation of a hub in a sandbox of its own. It holds one line to the
// hub for all of them, the same two requests a person's machine holds:
// the hub's commands come down one request that stays open, as
// server-sent events, and what the conversations' runners say goes up in
// requests of its own. Before it opens a sandbox for a conversation it
// reads the conversation back, so the line never decides who it runs for
// or what it may spend.

// Shared is a conversation on the shared host as the hub answers it now.
type Shared struct {
	ID string `json:"id"`
	// Person is who it runs for, by sign-in address.
	Person string `json:"person"`
	// PersonName is their name, for what their conversation writes under it,
	// such as a commit; empty for a job.
	PersonName string `json:"person_name,omitempty"`
	// Open says it still runs on the shared host: its person neither
	// deleted it nor moved it.
	Open bool `json:"open"`
	// BudgetUSD is what its person may still spend on the model, in US
	// dollars; 0 is none left.
	BudgetUSD float64 `json:"budget_usd"`
	// Job is the run of an install this conversation is, where the hub fired
	// one (ORC-0077 point 1); nil for a person's own conversation. Its
	// BudgetUSD is then what the install may still spend.
	Job *SharedJob `json:"job,omitempty"`
	// Template is which copy of the conversation's template runs, or why
	// its person may not use it.
	Template *Served `json:"template,omitempty"`
	// Model is the model a person's own conversation runs on, as the hub
	// orders it (ORC-0080 point 6); empty is its template's own.
	Model string `json:"model,omitempty"`
	// Effort is how hard the model thinks, where its person picked it
	// before the chat's first message; empty is the model's own.
	Effort string `json:"effort,omitempty"`
	// Sprout says the hub's chat holds Sprout's own tools for it, at
	// `/sprout/shared/{id}/mcp`: what it shows its person, and for an
	// admin the secret ask. False for a job, which no chat draws.
	Sprout bool `json:"sprout,omitempty"`
	// Web is the web as the estate turned it on for Sprout: the gate
	// fetches a page only while it is on, and only on a site its lists let
	// through. Nil for a job, whose template says.
	Web *Web `json:"web,omitempty"`
	// Apps are the apps an admin of the hub holds its person's agent back
	// in, each by its name with the most it may do there: none, read, or
	// change (VAN-5021). Its session holds each tool within them.
	Apps map[string]string `json:"apps,omitempty"`
	// Chat is what the hub's chat that draws the conversation's words is,
	// and its role there, for its agent to hear after its template's words
	// (ORC-0080 point 7); empty for a job, which no chat draws.
	Chat string `json:"chat,omitempty"`
	// Builder is the builder the conversation is, by the name the estate's
	// shed declares, whose packs it holds in place of its person's; empty for
	// any other.
	Builder string `json:"builder,omitempty"`
	// Stack is every instruction it reads as its session opens (ORC-0080
	// point 7): its person's, or a builder's or a job's own, which hold none
	// of a person's words.
	Stack *SharedStack `json:"stack,omitempty"`
	// Skills are those its person's spaces wrote in the hub, at the
	// versions the conversation began with; none for a job.
	Skills []SpaceSkill `json:"skills,omitempty"`
}

// SpaceSkill is a skill a space wrote: the plugin it loads in, its own
// name, and its SKILL.md.
type SpaceSkill struct {
	Plugin string `json:"plugin"`
	Name   string `json:"name"`
	Text   string `json:"text"`
}

// Web is the estate's web for Sprout: on or off, and the sites allowed,
// where any are, and blocked, each with its subdomains.
type Web struct {
	On    bool     `json:"on"`
	Allow []string `json:"allow"`
	Block []string `json:"block"`
}

// SharedStack is a conversation's stack of instructions: the whole text, a
// version that moves when any part does, and each part's layer, name,
// and version.
type SharedStack struct {
	Text    string      `json:"text"`
	Version string      `json:"version"`
	Parts   []StackPart `json:"parts"`
}

// StackPart is one layer of a stack: the organization, a persona, a
// department or a team, a space, an area, or the person.
type StackPart struct {
	Layer   string `json:"layer"`
	Name    string `json:"name"`
	Version string `json:"version"`
}

// Layers is each part as layer:name@version, comma separated.
func (s *SharedStack) Layers() string {
	out := make([]string, 0, len(s.Parts))
	for _, p := range s.Parts {
		out = append(out, p.Layer+":"+p.Name+"@"+p.Version)
	}
	return strings.Join(out, ",")
}

// SharedJob is the install a job conversation runs for: its id, the run id
// the hub gave the fire, the workspace it works in, its mode (personal or
// workspace), how it may act, and who turned it on.
type SharedJob struct {
	Install   string `json:"install"`
	Run       string `json:"run"`
	Workspace string `json:"workspace"`
	Mode      string `json:"mode"`
	Acts      string `json:"acts,omitempty"`
	By        string `json:"by,omitempty"`
}

// ErrNoShared is a conversation the hub does not hold, or does not show
// Graft.
var ErrNoShared = errors.New("vantage: no such conversation on the shared host")

// sharedMax is the most a conversation read back holds, with every skill
// its person's spaces wrote.
const sharedMax = 64 << 20

// Shared reads a conversation on the shared host back from the hub:
// `GET /sprout/shared/{id}`.
func (c *Client) Shared(ctx context.Context, id string) (Shared, error) {
	return c.shared(ctx, "/sprout/shared/"+url.PathEscape(id))
}

// Opening reads a conversation back as its session opens with what the hub
// answers, so the hub knows which layers its agent holds from the start and
// brings only another place's as the work goes there.
func (c *Client) Opening(ctx context.Context, id string) (Shared, error) {
	return c.shared(ctx, "/sprout/shared/"+url.PathEscape(id)+"?opening=1")
}

func (c *Client) shared(ctx context.Context, path string) (Shared, error) {
	req, err := c.request(ctx, http.MethodGet, path, nil, "")
	if err != nil {
		return Shared{}, err
	}
	raw, err := c.send(req, path, sharedMax)
	var e *Error
	if errors.As(err, &e) && e.Status == http.StatusNotFound {
		return Shared{}, ErrNoShared
	}
	if err != nil {
		return Shared{}, err
	}
	var out Shared
	if err := json.Unmarshal(raw, &out); err != nil {
		return Shared{}, fmt.Errorf("vantage: %s %s: %w", http.MethodGet, path, err)
	}
	return out, nil
}

// ErrNoKept is a conversation whose files the hub does not keep.
var ErrNoKept = errors.New("vantage: no files kept for that conversation")

// KeepFiles keeps a quiet conversation's files: `PUT
// /sprout/shared/{id}/files`, streamed, with no time limit but ctx's.
func (c *Client) KeepFiles(ctx context.Context, id string, pack io.Reader) error {
	path := "/sprout/shared/" + url.PathEscape(id) + "/files"
	req, err := c.request(ctx, http.MethodPut, path, pack, "")
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/zstd")
	_, err = (&Client{base: c.base, token: c.token, http: &http.Client{Transport: c.http.Transport}}).send(req, path, 1<<20)
	return err
}

// KeptFiles reads a conversation's kept files back: `GET
// /sprout/shared/{id}/files`. The caller closes what it answers.
func (c *Client) KeptFiles(ctx context.Context, id string) (io.ReadCloser, error) {
	path := "/sprout/shared/" + url.PathEscape(id) + "/files"
	req, err := c.request(ctx, http.MethodGet, path, nil, "")
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/zstd")
	res, err := (&http.Client{Transport: c.http.Transport}).Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode == http.StatusNotFound {
		res.Body.Close()
		return nil, ErrNoKept
	}
	if res.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 500))
		res.Body.Close()
		return nil, &Error{Method: req.Method, Path: path, Status: res.StatusCode, Body: strings.TrimSpace(string(raw))}
	}
	return res.Body, nil
}

// Commands opens the shared host's line down: each command the hub sends,
// one host contract frame each, until ctx ends or the line drops. A
// command the host has not answered comes again each time it opens.
func (c *Client) Commands(ctx context.Context, each func(frame string)) error {
	req, err := c.request(ctx, http.MethodGet, "/shared-host/frames", nil, "")
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	// The line stays open for as long as the hub keeps it: no time limit.
	res, err := (&http.Client{Transport: c.http.Transport}).Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 500))
		return &Error{Method: req.Method, Path: "/shared-host/frames", Status: res.StatusCode, Body: strings.TrimSpace(string(raw))}
	}
	lines := bufio.NewScanner(res.Body)
	lines.Buffer(make([]byte, 64<<10), 8<<20)
	var data strings.Builder
	for lines.Scan() {
		line := lines.Text()
		switch {
		case line == "":
			if data.Len() > 0 {
				each(data.String())
				data.Reset()
			}
		case strings.HasPrefix(line, "data:"):
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
	}
	if err := lines.Err(); err != nil {
		return err
	}
	return io.ErrUnexpectedEOF
}

// Say sends what the shared host said up its line, one frame to a line, in
// the order it was said, and answers what the hub said it takes beyond
// the contract's own frames (ORC-0077, "How the contract grows"). No
// lines is a beat: the host is here.
func (c *Client) Say(ctx context.Context, lines []string) ([]string, error) {
	if lines == nil {
		lines = []string{}
	}
	var out struct {
		Takes []string `json:"takes"`
	}
	err := c.do(ctx, http.MethodPost, "/shared-host/frames", map[string][]string{"lines": lines}, "", &out)
	return out.Takes, err
}

func (f *Fake) Shared(_ context.Context, id string) (Shared, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Down {
		return Shared{}, errDown
	}
	s, ok := f.shared[id]
	if !ok {
		return Shared{}, ErrNoShared
	}
	s.Template = f.runs(s.Template, f.on[id])
	return s, nil
}

// Opening answers as Shared does.
func (f *Fake) Opening(ctx context.Context, id string) (Shared, error) { return f.Shared(ctx, id) }

// KeepFiles keeps a conversation's files on the fake.
func (f *Fake) KeepFiles(_ context.Context, id string, pack io.Reader) error {
	b, err := io.ReadAll(pack)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Down {
		return errDown
	}
	if f.kept == nil {
		f.kept = map[string][]byte{}
	}
	f.kept[id] = b
	return nil
}

func (f *Fake) KeptFiles(_ context.Context, id string) (io.ReadCloser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Down {
		return nil, errDown
	}
	b, ok := f.kept[id]
	if !ok {
		return nil, ErrNoKept
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}
