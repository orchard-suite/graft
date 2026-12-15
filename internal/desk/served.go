package desk

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/orchard-suite/graft/internal/annals"
	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/signin"
	"github.com/orchard-suite/graft/internal/store"
	"github.com/orchard-suite/graft/internal/vantage"
	kit "github.com/orchard-suite/platformkit/v3/annals"
)

// A template's tool may be served (GRF-2012): a plain client in the
// sandbox, such as a plugin's MCP server or a command line, reaches it at
// an address on the gate, as it would reach the product itself. It is the
// same grant as `graft tool call`: the same authority, paths, and calls,
// held by the gate. The client holds only the session's secret, or none
// where the gate knows the sandbox by its address; the gate adds the
// authority after the call has left the sandbox (GRF-2009). A served call
// streams both ways and keeps no evidence: Annals gets its shape.

// servePath is where on the handle port a served tool is.
const servePath = "/serve/"

// ServedURL is a served tool's address on the gate.
func ServedURL(handle, tool string) string {
	return strings.TrimRight(handle, "/") + servePath + tool
}

// servedEnv tells a run's agent where each tool its template serves is.
func (d *Desk) servedEnv(r *store.Request) map[string]string {
	if r.Template == nil {
		return nil
	}
	t := d.prog.Template(r.Template.Name)
	if t == nil {
		return nil
	}
	return d.servedOn(t, d.secret(r))
}

// servedOn tells an agent on template t where each tool it serves is, and
// hands a tool that wants one the session's secret.
func (d *Desk) servedOn(t *program.Template, secret string) map[string]string {
	env := map[string]string{}
	for _, tool := range t.Served() {
		env[tool.Serve.URL] = ServedURL(d.cfg.HandleURL, tool.ID)
		if tool.Serve.Token != "" {
			env[tool.Serve.Token] = secret
		}
	}
	if len(env) == 0 {
		return nil
	}
	return env
}

// ErrNotServed is a call to a tool the session's template does not serve.
var ErrNotServed = errors.New("the session's template serves no such tool")

// Refusal is a served call the gate refuses, in words the client shows.
type Refusal struct {
	Status int
	Why    string
}

func (f *Refusal) Error() string { return f.Why }

// Lent is where a served call goes and the authority it carries: the
// headers the gate sets on it, after taking out every one the client
// sent that could carry a credential.
type Lent struct {
	Target *url.URL
	Header http.Header
}

// Lend lends a served call its authority: the tool of the session's
// template, the call's method and path under the tool's address, and its
// raw query. The session is the one the call's secret or address names.
func (d *Desk) Lend(ctx context.Context, session, id, method, at, query string) (*Lent, error) {
	if conversation, ok := strings.CutPrefix(session, hostedSession); ok {
		return d.lendHosted(ctx, conversation, id, method, at, query)
	}
	r, err := d.store.Get(ctx, session)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrNoHandle
	}
	if err != nil {
		return nil, err
	}
	if r.State != store.StateInvestigating && r.State != store.StateBuilding && r.State != store.StateWorking {
		return nil, ErrNoHandle
	}
	if r.Template == nil {
		return nil, fmt.Errorf("%w: %s", ErrNotServed, id)
	}
	t := d.prog.Template(r.Template.Name)
	var tool *program.TemplateTool
	if t != nil {
		tool = t.Tool(id)
	}
	if tool == nil || tool.Serve == nil {
		return nil, fmt.Errorf("%w: %s", ErrNotServed, id)
	}
	step := annals.Step{Verb: "request.tool_called", Items: []kit.Item{{System: "graft", Kind: "tool", ID: t.Name + "/" + id, Access: tool.Authority}},
		Labels: map[string]string{"tool": id, "template": t.Key(), "authority": tool.Authority, "agent": t.Name, "item": item(r), "stage": r.State, "served": "true"}}
	lent, err := d.lend(ctx, r, t, tool, method, at, query)
	d.annals.Post(ctx, r, "served", judged(step, err))
	return lent, err
}

// judged is a served call's step with how the gate answered it.
func judged(step annals.Step, err error) annals.Step {
	var refused *Refusal
	switch {
	case errors.As(err, &refused):
		step.Outcome, step.Reason = annals.Refused, refused.Why
	case err != nil:
		step.Outcome, step.Reason = annals.Failed, "the gate could not lend the call its authority"
	}
	return step
}

// lend holds the call to the tool's grant and gives it the tool's
// authority: the person's pass, or the template's agent at the hub for a
// workspace job's install.
func (d *Desk) lend(ctx context.Context, r *store.Request, t *program.Template, tool *program.TemplateTool, method, at, query string) (*Lent, error) {
	base := strings.TrimRight(tool.Product, "/")
	if tool.Authority == program.AsHub {
		rest, ok := strings.CutPrefix(at, "/api/v1")
		if !ok || (rest != "" && !strings.HasPrefix(rest, "/")) {
			return nil, &Refusal{http.StatusForbidden, fmt.Sprintf("%s reaches only the hub's API, under /api/v1", tool.ID)}
		}
		at = rest
	}
	_, clean, _, _, why := toolCall(tool, map[string]any{"method": method, "path": at})
	if why != "" {
		return nil, &Refusal{http.StatusForbidden, why}
	}
	h := http.Header{}
	switch tool.Authority {
	case program.AsPerson:
		pass, err := d.personPass(ctx, r.Person, t, tool)
		switch {
		case errors.Is(err, ErrNoSignIn):
			return nil, &Refusal{http.StatusServiceUnavailable, err.Error()}
		case errors.Is(err, signin.ErrNotGranted):
			return nil, &Refusal{http.StatusForbidden, fmt.Sprintf("The organization has not granted %s's agent identity the scopes %s needs on %s.", t.Name, tool.ID, tool.Product)}
		case errors.Is(err, consentNeeded) && strings.HasPrefix(r.ID, hostedSession):
			return nil, &Refusal{http.StatusForbidden, fmt.Sprintf("%s has not let %s act for them yet. Give them this link to let it: %s/api/consent/%s", r.Person, t.Name, d.cfg.PublicURL, url.PathEscape(t.Name))}
		case errors.Is(err, consentNeeded):
			if r.Job == nil {
				if err := d.store.SetConsent(ctx, r.ID, true); err != nil {
					return nil, err
				}
			}
			return nil, &Refusal{http.StatusForbidden, fmt.Sprintf("%s has not let %s act for them yet. Graft asks them on the item when this run ends.", r.Person, t.Name)}
		case err != nil:
			return nil, err
		}
		h.Set("Authorization", "Bearer "+pass.Token)
		if r.Job != nil && r.Job.Run != "" {
			h.Set(vantage.RunHeader, r.Job.Run)
			h.Set(vantage.RunKindHeader, "routine:"+r.Job.Install)
		}
	case program.AsHub:
		door := d.doors[t.Name]
		if r.Job == nil || r.Job.Install == "" || door == nil {
			return nil, &Refusal{http.StatusForbidden, "only a workspace job's run calls the hub as its agent, with a token this Graft holds"}
		}
		lent := door.Lend(r.Job.Install, r.Job.Run)
		base, h = lent.Base+"/api/v1", lent.Header
	}
	target, err := url.Parse(base + clean)
	if err != nil {
		return nil, err
	}
	target.RawQuery = query
	return &Lent{Target: target, Header: h}, nil
}
