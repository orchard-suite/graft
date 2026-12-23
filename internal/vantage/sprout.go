package vantage

import (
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

// A conversation on the shared host that the hub's chat draws holds
// Sprout's own tools, which the hub serves (ORC-0063 point 11): what it
// shows its person mid-turn, and for an admin the secret ask. Graft's gate
// hands each message of the conversation's MCP client to the hub under
// Graft's own token. The files a person sends with a message are the
// hub's too, and Graft fetches each into the conversation's sandbox before
// the message goes in; a picture a tool hands the agent Graft keeps at the
// hub before the event that names it. The line never carries a file's
// bytes: each goes by its path at the hub.

// File is a file as the line names it: its name, type, size, and path
// under the hub's API.
type File struct {
	Name string `json:"name"`
	Type string `json:"type"`
	Size int64  `json:"size"`
	Path string `json:"path"`
}

// SproutMCP hands one MCP message of a conversation's Sprout tools to the
// hub, `POST /sprout/shared/{id}/mcp`, and answers the hub's reply: empty
// for a notice.
func (c *Client) SproutMCP(ctx context.Context, id string, message []byte) ([]byte, error) {
	path := "/sprout/shared/" + url.PathEscape(id) + "/mcp"
	req, err := c.request(ctx, http.MethodPost, path, bytes.NewReader(message), "")
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	return c.send(req, path, 8<<20)
}

// ErrNoFile is a file the hub does not hold on that conversation.
var ErrNoFile = errors.New("vantage: no such file on that conversation")

// File reads one file a person sent on a conversation back, at its path
// under the hub's API as the send named it. The caller closes what it
// answers.
func (c *Client) File(ctx context.Context, path string) (io.ReadCloser, error) {
	req, err := c.request(ctx, http.MethodGet, path, nil, "")
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "*/*")
	res, err := (&http.Client{Transport: c.http.Transport}).Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode == http.StatusNotFound {
		res.Body.Close()
		return nil, ErrNoFile
	}
	if res.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 500))
		res.Body.Close()
		return nil, &Error{Method: req.Method, Path: path, Status: res.StatusCode, Body: strings.TrimSpace(string(raw))}
	}
	return res.Body, nil
}

// PutPicture keeps a picture a tool handed a conversation's agent at the
// hub, `POST /sprout/shared/{id}/pictures`, and answers it as an event
// names it.
func (c *Client) PutPicture(ctx context.Context, id, typ string, b []byte) (File, error) {
	path := "/sprout/shared/" + url.PathEscape(id) + "/pictures"
	req, err := c.request(ctx, http.MethodPost, path, bytes.NewReader(b), "")
	if err != nil {
		return File{}, err
	}
	req.Header.Set("Content-Type", typ)
	raw, err := c.send(req, path, 1<<20)
	if err != nil {
		return File{}, err
	}
	var f File
	if err := json.Unmarshal(raw, &f); err != nil || f.Path == "" {
		return File{}, fmt.Errorf("vantage: the hub kept the picture and named no path: %s", strings.TrimSpace(string(raw)))
	}
	return f, nil
}

// PutFile keeps a file on the fake at its path.
func (f *Fake) PutFile(path string, b []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.files == nil {
		f.files = map[string][]byte{}
	}
	f.files[path] = b
}

func (f *Fake) File(_ context.Context, path string) (io.ReadCloser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Down {
		return nil, errDown
	}
	b, ok := f.files[path]
	if !ok {
		return nil, ErrNoFile
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

// SproutMCP answers each message on the fake with an empty result, and
// keeps it, by conversation.
func (f *Fake) SproutMCP(_ context.Context, id string, message []byte) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Down {
		return nil, errDown
	}
	if f.sprout == nil {
		f.sprout = map[string][]string{}
	}
	f.sprout[id] = append(f.sprout[id], string(message))
	return []byte(`{"jsonrpc":"2.0","id":1,"result":{}}`), nil
}

// PutPicture keeps a picture on the fake, as the hub would name it.
func (f *Fake) PutPicture(_ context.Context, id, typ string, b []byte) (File, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Down {
		return File{}, errDown
	}
	if f.files == nil {
		f.files = map[string][]byte{}
	}
	at := "/sprout/shared/" + url.PathEscape(id) + "/attachments/" + fmt.Sprintf("p%d.png", len(f.files)+1)
	f.files[at] = b
	return File{Name: "picture.png", Type: typ, Size: int64(len(b)), Path: at}, nil
}

// SproutCalls are the MCP messages the fake took for a conversation.
func (f *Fake) SproutCalls(id string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.sprout[id]...)
}
