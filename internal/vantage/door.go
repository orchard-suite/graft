package vantage

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// A workspace job's agent works the hub's items as itself (GRF-5012). Its
// token is an automation token an admin makes with `workspace: installs`:
// it reaches each workspace its template is installed in. Only the gate
// holds it. Every call names the install the run works for in
// InstallHeader, and the hub narrows the token to that install's
// workspace alone; before a run, Graft checks the hub does.

// InstallHeader names the install a call works for. The hub narrows a
// template agent's installs token to that install's workspace.
const InstallHeader = "X-Vantage-Install"

// RunHeader names the hub's run a call belongs to, and RunKindHeader says
// it is a background run of an install (`routine:<install>`). Every call a
// job's run makes carries both, as its person or as its template's agent,
// so the hub holds the call to what the install lets its runs do and
// keeps what the run did as that run's (the acts on a person's Desk).
const (
	RunHeader     = "X-Vantage-Run"
	RunKindHeader = "X-Vantage-Run-Kind"
)

// Door is a template's own agent at the hub, for a workspace job's hub
// tools.
type Door interface {
	// Reaches lists the workspaces the agent reaches on a call for the
	// install: the hub answers the install's alone where it confines the
	// token.
	Reaches(ctx context.Context, install string) ([]string, error)
	// Call makes one call under /api/v1 for the install and hands back
	// the hub's answer, cut to max bytes. Only a failure to reach the hub
	// is an error; a refusal is an answer.
	Call(ctx context.Context, install string, c HubCall, max int64) (HubAnswer, error)
	// Lend is the hub's address and the headers a served call to it
	// carries for the install's run: the agent's token and the install.
	Lend(install, run string) Lent
}

// Lent is the hub's address, and the headers that give a served call the
// template agent's authority for one install's run.
type Lent struct {
	Base   string
	Header http.Header
}

// HubCall is one call to the hub's API: a method, a path under /api/v1,
// its query, and a body or none.
type HubCall struct {
	Method string
	Path   string
	Query  url.Values
	Body   []byte
	// Type is the body's content type; JSON when it names none.
	Type string
	// Accept is the content type asked for; JSON when it names none.
	Accept string
	// Run is the hub's run the call belongs to; none for a call outside a run.
	Run string
}

// HubAnswer is the hub's answer to a call: its status, its body and the
// body's content type, and whether the body was cut.
type HubAnswer struct {
	Status    int
	Body      []byte
	Type      string
	Truncated bool
}

// Agent is a template's own agent at the hub, signed in with its token.
type Agent struct {
	base, token string
	http        *http.Client
	id          string
}

// NewAgent returns the template agent at the hub at base, signed in with
// token.
func NewAgent(base, token string) *Agent {
	return &Agent{base: strings.TrimRight(base, "/"), token: token, http: &http.Client{Timeout: 60 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// Open checks the token signs in an agent.
func (a *Agent) Open(ctx context.Context) error {
	ans, err := a.Call(ctx, "", HubCall{Method: http.MethodGet, Path: "/me"}, 1<<20)
	if err != nil {
		return err
	}
	if ans.Status != http.StatusOK {
		return fmt.Errorf("vantage: GET /me: %d: %s", ans.Status, firstLine(string(ans.Body)))
	}
	var me struct {
		Agent *struct {
			ID string `json:"id"`
		} `json:"agent"`
	}
	if err := jsonOf(ans.Body, &me); err != nil {
		return err
	}
	if me.Agent == nil || me.Agent.ID == "" {
		return errors.New("vantage: the token signs in no agent; a job template's token is an automation token made with its agent and workspace: installs")
	}
	a.id = me.Agent.ID
	return nil
}

func (a *Agent) Lend(install, run string) Lent {
	h := http.Header{}
	h.Set("Authorization", "Bearer "+a.token)
	h.Set(InstallHeader, install)
	if run != "" {
		h.Set(RunHeader, run)
		h.Set(RunKindHeader, "routine:"+install)
	}
	return Lent{Base: a.base, Header: h}
}

func (a *Agent) Reaches(ctx context.Context, install string) ([]string, error) {
	ans, err := a.Call(ctx, install, HubCall{Method: http.MethodGet, Path: "/workspaces"}, 4<<20)
	if err != nil {
		return nil, err
	}
	if ans.Status != http.StatusOK {
		return nil, fmt.Errorf("vantage: GET /workspaces for install %s: %d: %s", install, ans.Status, firstLine(string(ans.Body)))
	}
	var out struct {
		Workspaces []struct {
			Slug string `json:"slug"`
		} `json:"workspaces"`
	}
	if err := jsonOf(ans.Body, &out); err != nil {
		return nil, err
	}
	slugs := make([]string, 0, len(out.Workspaces))
	for _, w := range out.Workspaces {
		slugs = append(slugs, w.Slug)
	}
	return slugs, nil
}

func (a *Agent) Call(ctx context.Context, install string, c HubCall, max int64) (HubAnswer, error) {
	target := a.base + "/api/v1" + c.Path
	if len(c.Query) > 0 {
		target += "?" + c.Query.Encode()
	}
	var body io.Reader
	if c.Body != nil {
		body = bytes.NewReader(c.Body)
	}
	req, err := http.NewRequestWithContext(ctx, c.Method, target, body)
	if err != nil {
		return HubAnswer{}, err
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	req.Header.Set("Accept", cmp.Or(c.Accept, "application/json"))
	if install != "" {
		req.Header.Set(InstallHeader, install)
	}
	if c.Run != "" && install != "" {
		req.Header.Set(RunHeader, c.Run)
		req.Header.Set(RunKindHeader, "routine:"+install)
	}
	if c.Body != nil {
		req.Header.Set("Content-Type", cmp.Or(c.Type, "application/json"))
	}
	if c.Method != http.MethodGet && c.Method != http.MethodHead {
		// The hub lands a write sent twice once.
		req.Header.Set("Idempotency-Key", once())
	}
	res, err := a.http.Do(req)
	if err != nil {
		return HubAnswer{}, fmt.Errorf("vantage: %s %s: %w", c.Method, c.Path, err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, max+1))
	if err != nil {
		return HubAnswer{}, err
	}
	ans := HubAnswer{Status: res.StatusCode, Body: raw, Type: res.Header.Get("Content-Type")}
	if int64(len(raw)) > max {
		ans.Body, ans.Truncated = raw[:max], true
	}
	return ans, nil
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}

func jsonOf(raw []byte, out any) error {
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("vantage: %w", err)
	}
	return nil
}
