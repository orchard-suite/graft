// Package vantage is the crossing to the estate's Vantage hub. The hub
// owns every conversation (ORC-0077 point 2): Graft reads back what it
// hosts, a job's install, a live session, a Sprout seat, and the
// organization's switches, and keeps a conversation's files there. The
// hub never calls Graft for any of it.
//
// Graft signs in as its own agent with an automation token pinned to one
// workspace.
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
	"strings"
	"time"
)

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
