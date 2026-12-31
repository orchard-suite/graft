// Package toolshed reads what a person or a builder holds in a session from
// the estate's Toolshed: the packs its shed gives them, those the packs sit
// under included, each pack's tools, and the shelf tools it holds at a level
// (ORC-0080). The hub reads the layers of instructions from the same answer,
// so a session's tools and its layers come from the same packs.
package toolshed

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Packs is what a person or a builder holds on a session: each pack, and the shed's
// digest, which says which version of every pack it is.
type Packs struct {
	Person     string `json:"person"`
	ShedDigest string `json:"shedDigest"`
	Packs      []Pack `json:"packs"`
}

// Pack is one pack a person holds, by the ring that gives it them.
type Pack struct {
	Pack  string  `json:"pack"`
	Ring  string  `json:"ring"`
	Tools []Tool  `json:"tools"`
	Shelf []Shelf `json:"shelf"`
}

// Tool is a tool a pack hands out, as the shed admits it.
type Tool struct {
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	Harness     string `json:"harness"`
	Marketplace string `json:"marketplace"`
	Version     string `json:"version"`
}

// Shelf is a shelf tool a pack holds, at a level.
type Shelf struct {
	Tool  string `json:"tool"`
	Level string `json:"level"`
}

// Kinds of tool a session loads.
const (
	KindPlugin = "plugin"
	KindSkill  = "skill"
)

// Client reads a Toolshed's packs route with a viewer's service token. It
// keeps each person's and each builder's last answer, which it gives when Toolshed does not
// answer.
type Client struct {
	URL   string
	Token string
	HTTP  *http.Client

	mu   sync.Mutex
	last map[string]Packs
}

// New is a client for the Toolshed at base.
func New(base, token string) *Client {
	return &Client{URL: strings.TrimRight(base, "/"), Token: token, HTTP: &http.Client{Timeout: 10 * time.Second}, last: map[string]Packs{}}
}

// For is what person holds on a session. Where Toolshed does not answer,
// it is the last answer for them, and stale says so; with none, the error.
func (c *Client) For(ctx context.Context, person string) (p Packs, stale bool, err error) {
	return c.held(ctx, "/v1/people/"+url.PathEscape(strings.ToLower(person)))
}

// ForBuilder is what a builder the shed declares holds on a session: its
// entry's packs, and nothing of whoever started it. It answers as For does.
func (c *Client) ForBuilder(ctx context.Context, name string) (p Packs, stale bool, err error) {
	return c.held(ctx, "/v1/builders/"+url.PathEscape(name))
}

func (c *Client) held(ctx context.Context, who string) (p Packs, stale bool, err error) {
	p, err = c.read(ctx, who+"/packs?target=session")
	c.mu.Lock()
	defer c.mu.Unlock()
	if err == nil {
		c.last[who] = p
		return p, false, nil
	}
	if kept, ok := c.last[who]; ok {
		return kept, true, nil
	}
	return Packs{}, false, err
}

func (c *Client) read(ctx context.Context, path string) (Packs, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.URL+path, nil)
	if err != nil {
		return Packs{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	res, err := c.HTTP.Do(req)
	if err != nil {
		return Packs{}, fmt.Errorf("toolshed: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 512))
		return Packs{}, fmt.Errorf("toolshed: %s: %s", res.Status, strings.TrimSpace(string(b)))
	}
	var p Packs
	if err := json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&p); err != nil {
		return Packs{}, fmt.Errorf("toolshed: %w", err)
	}
	return p, nil
}

// Loads is what a session loads from the packs: the shelf tools by name
// and level, each plugin as name@marketplace, and each skill by name,
// for Claude Code alone.
func (p Packs) Loads() (shelf []Shelf, plugins, skills []string) {
	for _, pk := range p.Packs {
		shelf = append(shelf, pk.Shelf...)
		for _, t := range pk.Tools {
			if t.Harness != "" && t.Harness != "claude_code" {
				continue
			}
			switch t.Kind {
			case KindPlugin:
				plugins = append(plugins, t.Name+"@"+t.Marketplace)
			case KindSkill:
				skills = append(skills, t.Name)
			}
		}
	}
	return shelf, plugins, skills
}

// Names are the packs by name, for the record of what a session ran.
func (p Packs) Names() []string {
	out := make([]string, 0, len(p.Packs))
	for _, pk := range p.Packs {
		out = append(out, pk.Pack)
	}
	return out
}
