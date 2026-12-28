package desk

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	kit "github.com/orchard-suite/platformkit/v3/annals"

	"github.com/orchard-suite/graft/internal/annals"
	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/signin"
	"github.com/orchard-suite/graft/internal/store"
)

// A large file crosses the gate as a stream (VAN-5028): the hub sends or
// takes a file's own bytes, under the same reach, pass, stamp, and label
// rules as a file in a call's inputs. No part of Graft holds the file in
// memory.

// MaxFile is the largest file a live session's stream carries either way.
const MaxFile = 250 << 20

// fileSaves is how many streamed saves are kept on disk at once; another
// waits its turn.
const fileSaves = 4

var saving = make(chan struct{}, fileSaves)

// FileAsk is one file the hub sends or takes through a live session's
// tool.
type FileAsk struct {
	Method string
	// Path is where to call, and Query its query, as in a call's inputs.
	Path, Query string
	// Range asks a read for a part of the file, as HTTP writes it.
	Range string
	// Stamp is the version a save writes over; empty makes a new file.
	Stamp string
	// Type is a sent file's content type, and Body its bytes.
	Type string
	Body io.Reader
}

// FileAnswer is what the ask came to: the gate's own word when Said is
// set, else the product's answer, whose body the caller closes.
type FileAnswer struct {
	Said   *ToolResult
	Status int
	Header http.Header
	Body   io.ReadCloser
}

// answerHeaders are the product's headers the hub reads.
var answerHeaders = []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges", "ETag", "Retry-After"}

// StreamLive sends or takes a file through one tool of a live session that
// acts as its person.
func (d *Desk) StreamLive(ctx context.Context, ls *store.LiveSession, id string, ask FileAsk) (*FileAnswer, error) {
	g, t, tool := d.liveTool(ls, id)
	if tool == nil {
		return nil, fmt.Errorf("%w: %s", ErrNoTool, id)
	}
	step := annals.Step{Verb: "live.tool_called", Items: []kit.Item{{System: "graft", Kind: "tool", ID: t.Name + "/" + tool.ID, Access: tool.Authority}},
		Labels: map[string]string{"tool": tool.ID, "template": t.Key(), "authority": tool.Authority, "install": g.Install, "workspace": g.Workspace, "scheduled": strconv.FormatBool(ls.Scheduled), "stream": "true"}}
	post := func(outcome, reason string) {
		step.Outcome, step.Reason = outcome, reason
		d.annals.PostLive(ctx, ls.ID, ls.Person, d.liveStep(), step)
	}
	refuse := func(why string) (*FileAnswer, error) {
		post(annals.Refused, why)
		return &FileAnswer{Said: &ToolResult{State: "refused", Text: why}}, nil
	}
	switch {
	case t.Version != g.Version:
		return refuse(fmt.Sprintf("%s changed since this session opened. The hub opens the session again to take its new version.", t.Name))
	case tool.Authority != program.AsPerson:
		return refuse(tool.ID + " does not act as the person, so it carries no file")
	case liveWaits(ls, t, tool):
		return refuse(tool.ID + " waits for the person's Send, so it carries no file as a stream")
	}
	inputs := map[string]any{"method": ask.Method, "path": ask.Path, "query": ask.Query}
	method, at, query, _, why := toolCall(tool, inputs)
	if why != "" {
		return refuse(why)
	}
	if ask.Range != "" && !strings.HasPrefix(ask.Range, "bytes=") {
		return refuse("range names bytes, such as bytes=0-1023")
	}
	pass, err := d.personPass(ctx, ls.Person, t, tool)
	switch {
	case errors.Is(err, consentNeeded):
		post(annals.Refused, "the person holds no grant")
		return &FileAnswer{Said: &ToolResult{State: "refused", Text: "Graft holds no grant to act for this person yet. They pass through the sign-in provider once, from the hub, and this tool works after.", Consent: true}}, nil
	case errors.Is(err, ErrNoSignIn):
		return refuse(err.Error())
	case errors.Is(err, signin.ErrNotGranted):
		d.log.Warn("the agent identity is not granted its tool's scopes", "template", t.Name, "tool", tool.ID, "error", err)
		return refuse(fmt.Sprintf("The organization has not granted %s's agent identity the scopes %s needs on %s. An admin grants them; the person need do nothing.", t.Name, tool.ID, tool.Product))
	case err != nil:
		return nil, err
	}
	send := func(req *http.Request) (*http.Response, error) {
		req.Header.Set("Authorization", "Bearer "+pass.Token)
		return d.clientFor(transportFor(tool)).Do(req)
	}
	resp, why, err := fileCall(ctx, target(tool, at, query), method, ask, send, func(status int, took time.Duration, err error) {
		LogCall(ctx, d.log, tool.ID, method, status, took, err)
	})
	switch {
	case err != nil:
		post(annals.Failed, "the product did not answer")
		return &FileAnswer{Said: &ToolResult{State: "failed", Text: "the product did not answer: " + firstLine(err.Error())}}, nil
	case why != "":
		return refuse(why)
	}
	out := &FileAnswer{Status: resp.StatusCode, Header: http.Header{}, Body: resp.Body}
	for _, h := range answerHeaders {
		if v := resp.Header.Get(h); v != "" {
			out.Header.Set(h, v)
		}
	}
	if resp.StatusCode >= 300 {
		post(annals.Failed, "the product answered with a failure")
	} else {
		post(annals.OK, "")
	}
	return out, nil
}

// target is where a tool's call goes: its product, the path, and a query.
func target(tool *program.TemplateTool, at string, query url.Values) string {
	to := strings.TrimRight(tool.Product, "/") + at
	if len(query) > 0 {
		to += "?" + query.Encode()
	}
	return to
}

// fileCall makes the product's call. A save's bytes are kept on disk
// first, where the label rule reads them. why is a save it refused.
func fileCall(ctx context.Context, to, method string, ask FileAsk, send func(*http.Request) (*http.Response, error), logged func(int, time.Duration, error)) (resp *http.Response, why string, err error) {
	var body io.Reader
	size := int64(0)
	if method != http.MethodGet && method != http.MethodHead {
		select {
		case saving <- struct{}{}:
			defer func() { <-saving }()
		case <-ctx.Done():
			return nil, "", ctx.Err()
		}
		f, n, err := spool(ask.Body)
		if errors.Is(err, errTooLarge) {
			return nil, err.Error(), nil
		}
		if err != nil {
			return nil, "", err
		}
		defer unspool(f)
		if n == 0 {
			return nil, "the file is empty or could not be read", nil
		}
		if ask.Stamp != "" {
			if change, err := labelChange(ctx, f, n, to, send); err != nil || change != "" {
				return nil, change, err
			}
		}
		// The request reads the disk's copy and must not close it.
		body, size = io.NewSectionReader(f, 0, n), n
	}
	req, err := http.NewRequestWithContext(ctx, method, to, body)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Accept", "*/*")
	if body != nil {
		req.ContentLength = size
		kind := ask.Type
		if kind == "" {
			kind = "application/octet-stream"
		}
		req.Header.Set("Content-Type", kind)
		personFile{sent: &sentFile{}, stamp: ask.Stamp}.stampSave(req)
	} else if ask.Range != "" {
		req.Header.Set("Range", ask.Range)
	}
	start := time.Now()
	resp, err = send(req)
	status := 0
	if resp != nil {
		status = resp.StatusCode
	}
	logged(status, time.Since(start), err)
	return resp, "", err
}
