package desk

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/orchard-suite/graft/internal/annals"
	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/runtime/claude"
	"github.com/orchard-suite/graft/internal/signin"
	"github.com/orchard-suite/graft/internal/store"
	"github.com/orchard-suite/graft/internal/vantage"
)

// A template's tool may be served (GRF-2012): a plain client in the
// sandbox, such as a plugin's MCP server or a command line, reaches it at
// an address on the gate, as it would reach the product itself. The gate
// holds it to the tool's grant: its authority, paths, and calls. The client holds only the session's secret, or none
// where the gate knows the sandbox by its address; the gate adds the
// authority after the call has left the sandbox (GRF-2009). A served call
// streams both ways and keeps no evidence: Annals gets its shape.

// servePath is where on the handle port a served tool is.
const servePath = "/serve/"

// ServedURL is a served tool's address on the gate.
func ServedURL(handle, tool string) string {
	return strings.TrimRight(handle, "/") + servePath + tool
}

// servedMCPPath is where on the handle port the gate runs a served tool's
// MCP server, for a tool whose product is not one.
const servedMCPPath = "/mcp/"

// servedOn tells an agent on template t where each tool it serves is: a
// plain client by its variables, which hand a tool that wants one the
// session's secret, a Kubernetes client by a context in its kubeconfig,
// the Azure command line by a cloud in its configuration, git by its
// settings (servedgit.go), and Claude Code by an MCP server of the tool's name, under that secret.
// A cluster's or a cloud's tool is no MCP server: kubectl or az is its
// client. No tool is
// told to the agent as text to call by hand.
func (d *Desk) servedOn(t *program.Template, secret string) Served {
	out := Served{Env: map[string]string{}, MCP: map[string]claude.MCPServer{}}
	var kube []KubeContext
	az := claude.AzureCLI{Identity: strings.TrimRight(d.cfg.HandleURL, "/") + identityPath, Gate: strings.TrimRight(d.cfg.HandleURL, "/")}
	for _, tool := range t.Served() {
		for i, v := range []string{tool.Serve.URL, tool.Serve.Token} {
			if v != "" {
				out.Env[v] = []string{ServedURL(d.cfg.HandleURL, tool.ID), secret}[i]
			}
		}
		if tool.Serve.Kubeconfig != "" {
			kube = append(kube, KubeContext{Name: tool.Serve.Kubeconfig, Server: ServedURL(d.cfg.HandleURL, tool.ID)})
			continue
		}
		if tool.Serve.Azure != "" {
			az.Serve(tool.Serve.Azure, tool.Serve.AzureEndpoint(), tool.CloudHost())
			if tool.Tenant != "" && !slices.Contains(az.Tenants, tool.Tenant) {
				az.Tenants = append(az.Tenants, tool.Tenant)
			}
			if tool.Serve.Endpoint == "" && tool.Tenant == "" {
				az.Cloud(tool.Serve.Azure).ResourceManager = ServedURL(HandleTLSURL(d.cfg.HandleURL), tool.ID)
			}
			continue
		}
		if tool.Authority == program.AsPublic {
			out.Deny = append(out.Deny, claudeWebFetch)
		}
		at := strings.TrimRight(d.cfg.HandleURL, "/") + servedMCPPath + tool.ID
		if tool.MCP {
			at = ServedURL(d.cfg.HandleURL, tool.ID) + tool.Paths[0]
		}
		out.MCP[tool.ID] = claude.MCPServer{URL: at, Headers: map[string]string{"Authorization": "Bearer " + secret}, TimeoutMs: tool.CallTimeout().Milliseconds()}
	}
	if len(kube) > 0 {
		out.Kubeconfig = kubeconfig(kube, secret)
	}
	if az.CA = d.handleCA(az.Hosts...); len(az.Clouds) > 0 && az.CA != "" {
		out.Azure = &az
	}
	if len(out.Env) == 0 {
		out.Env = nil
	}
	if len(out.MCP) == 0 {
		out.MCP = nil
	}
	return out
}

// claudeWebFetch is Claude Code's own fetch, which reaches the web from
// the sandbox: a sandbox has no route there, so where the gate serves the
// public web the agent is held to that tool.
const claudeWebFetch = "WebFetch"

// Served is how a session's sandbox reaches its template's served tools.
type Served struct {
	// Env are the variables a plain client reads.
	Env map[string]string
	// MCP are the tools Claude Code reaches as MCP servers, by name.
	MCP map[string]claude.MCPServer
	// Kubeconfig is the sandbox's kubeconfig, a context for each cluster
	// a tool serves; empty where none does.
	Kubeconfig string
	// Azure is the sandbox's Azure command line, a cloud for each a tool
	// serves; nil where none does, or where the handle answers no TLS.
	Azure *claude.AzureCLI
	// Deny are Claude Code's own tools the agent may not use, because a
	// served tool does their work through the gate.
	Deny []string
}

// ErrNotServed is a call to a tool the session's template does not serve.
var ErrNotServed = errors.New("the session's template serves no such tool")

// Refusal is a served call the gate refuses, in words the client shows.
type Refusal struct {
	Status int
	Why    string
}

func (f *Refusal) Error() string { return f.Why }

// CloudRefusal is a refusal of a call from a cloud's command line, which
// shows a person only an error in its cloud's own shape.
type CloudRefusal struct{ *Refusal }

func (c CloudRefusal) Unwrap() error { return c.Refusal }

// Lent is where a served call goes and the authority it carries: the
// headers the gate sets on it, after taking out every one the client
// sent that could carry a credential.
type Lent struct {
	// Tool is the tool the call is lent, as its logs name it.
	Tool   string
	Target *url.URL
	Header http.Header
	// Transport is how the call goes: nil for the default, or one that
	// trusts the tool's own authority (TemplateTool.CA).
	Transport http.RoundTripper
	// Answer reads and may change the product's answer before the sandbox
	// does; nil passes it on as it came.
	Answer func(*http.Response) error
	// Server says the product is an MCP server (Bridge).
	Server bool
}

// Lend lends a served call its authority: the tool of the session's
// template, the call's method and path under the tool's address, and its
// raw query. The session is the one the call's secret or address names.
func (d *Desk) Lend(ctx context.Context, session, id, method, at, query string) (*Lent, error) {
	if conversation, ok := strings.CutPrefix(session, hostedSession); ok {
		return d.lendHosted(ctx, conversation, id, method, at, query)
	}
	return nil, ErrNoHandle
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
func (d *Desk) lend(ctx context.Context, r *store.Run, t *program.Template, tool *program.TemplateTool, method, at, query string) (lent *Lent, err error) {
	defer func() {
		var refused *Refusal
		if tool.Serve != nil && tool.Serve.Azure != "" && errors.As(err, &refused) {
			err = CloudRefusal{refused}
		}
	}()
	if tool.Authority == program.AsPublic {
		return nil, &Refusal{http.StatusNotFound, fmt.Sprintf("%s reads the public web through its MCP server's fetch alone", tool.ID)}
	}
	base := strings.TrimRight(tool.Product, "/")
	if tool.Authority == program.AsHub {
		// The hub's API is all this tool reaches, so a path that leaves out
		// where the API sits names the same call.
		if rest, ok := strings.CutPrefix(at, "/api/v1"); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
			at = rest
		}
	}
	held := method
	switch _, service := servedGitCall(tool, method, at, query); {
	case service == uploadPack:
		// git fetches with a POST, which reads.
		held = http.MethodGet
	case service == receivePack && !tool.Changes:
		return nil, servedReadsOnly(tool)
	}
	_, clean, _, _, why := toolCall(tool, map[string]any{"method": held, "path": at})
	if why != "" {
		return nil, &Refusal{http.StatusForbidden, why}
	}
	rpc, _ := RPCOf(ctx)
	if tool.MCP {
		if why := serverRefusal(tool, method, rpc); why != "" {
			return nil, &Refusal{http.StatusForbidden, why}
		}
	}
	h := http.Header{}
	switch tool.Authority {
	case program.AsPerson:
		pass, err := d.personPass(ctx, r.Person, t, tool)
		switch {
		case errors.Is(err, ErrNoSignIn):
			return nil, &Refusal{http.StatusServiceUnavailable, err.Error()}
		case errors.Is(err, signin.ErrNotGranted):
			d.log.Warn("the agent identity is not granted its tool's scopes", "template", t.Name, "tool", tool.ID, "error", err)
			return nil, &Refusal{http.StatusForbidden, ungranted(r.Person, t, tool)}
		case errors.Is(err, consentNeeded):
			return nil, &Refusal{http.StatusForbidden, fmt.Sprintf("%s has not let %s act for them yet. Give them this link to let it: %s/api/consent/%s", r.Person, t.Name, d.cfg.PublicURL, url.PathEscape(t.Name))}
		case err != nil:
			return nil, err
		}
		h.Set("Authorization", "Bearer "+pass.Token)
		switch {
		case r.Job != nil && r.Job.Run != "":
			h.Set(vantage.RunHeader, r.Job.Run)
			h.Set(vantage.RunKindHeader, "routine:"+r.Job.Install)
		case d.atHub(base):
			// A person's own conversation is one run on the hub across all
			// its turns, so what it claims, and the wait it asks for, are
			// still its own when it resumes in a new process.
			h.Set(vantage.RunHeader, r.ID)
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
	out := &Lent{Tool: tool.ID, Target: target, Header: h, Transport: transportFor(tool)}
	if tool.MCP {
		out.Answer, out.Server = onlyHeld(tool, rpc), true
	}
	return out, nil
}

// atHub says whether a tool's address is on the Vantage hub Graft holds
// the shared host line of.
func (d *Desk) atHub(base string) bool {
	hub := strings.TrimRight(d.cfg.VantageURL, "/")
	return hub != "" && (base == hub || strings.HasPrefix(base, hub+"/"))
}
