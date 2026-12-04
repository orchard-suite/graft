package desk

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
	"path"
	"strings"
	"time"

	"github.com/orchard-suite/graft/internal/annals"
	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/seal"
	"github.com/orchard-suite/graft/internal/signin"
	"github.com/orchard-suite/graft/internal/store"
	"github.com/orchard-suite/graft/internal/vantage"
)

// The gate gives each tool call its authority (GRF-2009). It is the
// handle, grown: it runs in the runner, and no credential of any kind is
// in a sandbox. A tool that acts as the person gets a pass the estate's
// sign-in provider trades for the person's consent, which names the
// template's agent and the person, for one product, for minutes; the gate
// makes the call with it and hands back the answer. Reach is the smallest
// of three: what the person may do (the pass is theirs), what the template
// allows (its scopes, its paths, and its methods), and the item the run is
// working (the handle names one run, live only while it works).

// consentWithin is how long a consent asked waits for its answer.
const consentWithin = 30 * time.Minute

// passEarly is how long before its end a pass is no longer used.
const passEarly = 2 * time.Minute

// maxAnswer is the most of a product's answer the gate hands back.
const maxAnswer = 256 << 10

// ErrNoSignIn is a Graft with no sign-in provider or no seal set.
var ErrNoSignIn = errors.New("this Graft has no sign-in provider and seal set, so no tool acts as a person")

type passKey struct{ person, template, tool string }

// consentNeeded is a pass that waits for the person's consent.
var consentNeeded = errors.New("consent needed")

// personPass is a pass for the person a run is for, for one of its
// template's tools: kept until shortly before it ends, else traded for
// the person's sealed grant, which is sealed again when the provider
// renewed it. The grant is the person's one pass through the sign-in
// provider; what lets this template use it is the run's own authority, an
// install that names the person or the item they handed over (GRF-5010).
// A grant that no longer stands is forgotten, and the person passes
// through the provider again.
func (d *Desk) personPass(ctx context.Context, r *store.Request, t *program.Template, tool *program.TemplateTool) (signin.Pass, error) {
	if d.signin == nil || d.sealer == nil {
		return signin.Pass{}, ErrNoSignIn
	}
	key := passKey{strings.ToLower(r.Person), t.Name, tool.ID}
	d.mu.Lock()
	p, ok := d.passes[key]
	d.mu.Unlock()
	if ok && d.now().Add(passEarly).Before(p.Until) {
		return p, nil
	}
	sealed, err := d.store.Grant(ctx, r.Person)
	if err != nil {
		return signin.Pass{}, err
	}
	if sealed == nil {
		return signin.Pass{}, consentNeeded
	}
	plain, err := seal.Open(ctx, d.sealer, *sealed)
	if errors.Is(err, seal.ErrOtherKey) {
		d.log.Warn("a grant sealed under another key; the person passes through the provider again", "template", t.Name)
		_ = d.store.DropGrant(ctx, r.Person)
		return signin.Pass{}, consentNeeded
	}
	if err != nil {
		return signin.Pass{}, err
	}
	var g signin.Grant
	if err := json.Unmarshal(plain, &g); err != nil {
		return signin.Pass{}, err
	}
	p, renewed, err := d.signin.Pass(ctx, g, t.Identity, tool.Product, tool.Scopes)
	if errors.Is(err, signin.ErrConsent) {
		_ = d.store.DropGrant(ctx, r.Person)
		return signin.Pass{}, consentNeeded
	}
	if err != nil {
		return signin.Pass{}, err
	}
	if renewed.Refresh != g.Refresh {
		if err := d.keepGrant(ctx, r.Person, renewed); err != nil {
			d.log.Warn("renewed grant not kept", "template", t.Name, "error", err)
		}
	}
	d.mu.Lock()
	for k, kept := range d.passes {
		// A pass past its end is never used again.
		if !d.now().Before(kept.Until) {
			delete(d.passes, k)
		}
	}
	d.passes[key] = p
	d.mu.Unlock()
	return p, nil
}

// keepGrant seals a grant and keeps it.
func (d *Desk) keepGrant(ctx context.Context, person string, g signin.Grant) error {
	plain, err := json.Marshal(g)
	if err != nil {
		return err
	}
	sealed, err := seal.Seal(ctx, d.sealer, plain)
	if err != nil {
		return err
	}
	return d.store.PutGrant(ctx, person, sealed)
}

// callAsPerson calls one of a template's tools that acts as the person:
// with a pass for them, at a path the tool reaches, with a method it may
// use. A person who has not consented is asked on the item, and the call
// answers that it waits.
func (d *Desk) callAsPerson(ctx context.Context, r *store.Request, t *program.Template, tool *program.TemplateTool, inputs map[string]any) (*ToolResult, string, error) {
	method, at, query, sent, why := toolCall(tool, inputs)
	if why != "" {
		return &ToolResult{State: "refused", Text: why}, why, nil
	}
	target := strings.TrimRight(tool.Product, "/") + at
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	var body io.Reader
	var mcp http.Header
	if sent != nil {
		sent, mcp = mcpRequest(sent)
		body = bytes.NewReader(sent)
	}
	pass, err := d.personPass(ctx, r, t, tool)
	if errors.Is(err, consentNeeded) && r.Job != nil {
		// A job has nobody to ask: the person passes through the sign-in
		// provider when they turn the job on, from the hub (GRF-5010).
		why := fmt.Sprintf("%s has no grant for Graft to act for them: it is taken when they turn the job on, and theirs no longer stands. They turn the job off and on again.", r.Person)
		return &ToolResult{State: "refused", Text: why}, "the person holds no grant", nil
	}
	if errors.Is(err, consentNeeded) {
		if err := d.store.SetConsent(ctx, r.ID, true); err != nil {
			return nil, "", err
		}
		why := fmt.Sprintf("%s has not let %s act for them yet. Graft asks them on the item when this run ends; stop here and say so in what is left.", r.Person, t.Name)
		return &ToolResult{State: "waiting", Text: why}, "the person has not consented", nil
	}
	if errors.Is(err, ErrNoSignIn) {
		return &ToolResult{State: "refused", Text: err.Error()}, err.Error(), nil
	}
	if err != nil {
		return nil, "", err
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Authorization", "Bearer "+pass.Token)
	req.Header.Set("Accept", "application/json")
	if r.Job != nil && r.Job.Run != "" {
		// The pass says who; these say which run of which install calls.
		req.Header.Set(vantage.RunHeader, r.Job.Run)
		req.Header.Set(vantage.RunKindHeader, "routine:"+r.Job.Install)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if mcp != nil {
		// An MCP server answers in JSON or as an event stream; the headers
		// say what the body says, whatever the agent sent (MCP 2026-07-28).
		req.Header.Set("Accept", "application/json, text/event-stream")
		for k, v := range mcp {
			req.Header[k] = v
		}
	}
	resp, err := d.products.Do(req)
	if err != nil {
		return &ToolResult{State: "failed", Text: "the product did not answer: " + firstLine(err.Error())}, "", nil
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	res := &ToolResult{State: "succeeded", Text: fmt.Sprintf("%d %s\n%s", resp.StatusCode, http.StatusText(resp.StatusCode), raw)}
	if len(raw) > maxAnswer {
		res.Text, res.Truncated = fmt.Sprintf("%d %s\n%s", resp.StatusCode, http.StatusText(resp.StatusCode), raw[:maxAnswer]), true
	}
	if resp.StatusCode >= 300 {
		res.State = "failed"
	}
	return res, "", nil
}

// toolCall is the call a tool's inputs ask for, held to what the tool
// reaches: one of its paths, and a method that reads unless the tool
// changes something. why says what is refused.
func toolCall(tool *program.TemplateTool, inputs map[string]any) (method, at string, query url.Values, body []byte, why string) {
	method = strings.ToUpper(strings.TrimSpace(fmt.Sprint(valueOr(inputs["method"], "GET"))))
	switch method {
	case http.MethodGet, http.MethodHead:
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		if !tool.Changes {
			return "", "", nil, nil, fmt.Sprintf("%s reads only: %s changes something", tool.ID, method)
		}
	default:
		return "", "", nil, nil, fmt.Sprintf("%s is not a method %s takes", method, tool.ID)
	}
	p, _ := inputs["path"].(string)
	clean := path.Clean("/" + strings.TrimSpace(p))
	if p == "" || strings.Contains(p, "..") || strings.ContainsAny(p, "?#") {
		return "", "", nil, nil, "path names where to call, with no query in it"
	}
	if strings.HasSuffix(p, "/") && clean != "/" {
		clean += "/"
	}
	reached := false
	for _, prefix := range tool.Paths {
		reached = reached || strings.HasPrefix(clean, prefix) || clean+"/" == prefix
	}
	if !reached {
		return "", "", nil, nil, fmt.Sprintf("%s reaches only %s", tool.ID, strings.Join(tool.Paths, ", "))
	}
	query, why = queryOf(inputs["query"])
	if why != "" {
		return "", "", nil, nil, why
	}
	if b, ok := inputs["body"]; ok && b != nil && b != "" {
		body, why = bodyOf(b)
		if why != "" {
			return "", "", nil, nil, why
		}
	}
	return method, clean, query, body, ""
}

// queryOf is a call's query: a map from a tool's JSON inputs, or the text
// `a=b&c=d` that `graft tool call <id> query=...` passes.
func queryOf(q any) (url.Values, string) {
	values := url.Values{}
	switch q := q.(type) {
	case nil:
	case map[string]any:
		for k, v := range q {
			values.Set(k, fmt.Sprint(v))
		}
	case string:
		parsed, err := url.ParseQuery(q)
		if err != nil {
			return nil, "query is name=value pairs joined by &, each value URL-encoded"
		}
		values = parsed
	default:
		return nil, "query is name=value pairs joined by &"
	}
	return values, ""
}

// bodyOf is a call's JSON body: a value from a tool's JSON inputs, or the
// JSON text that `graft tool call <id> body=...` passes, sent as it is.
func bodyOf(b any) ([]byte, string) {
	if text, ok := b.(string); ok {
		if !json.Valid([]byte(text)) {
			return nil, "body is JSON, such as body='{\"value\": 40}'"
		}
		return []byte(text), ""
	}
	raw, err := json.Marshal(b)
	if err != nil {
		return nil, "body is not JSON"
	}
	return raw, ""
}

func valueOr(v any, def string) any {
	if v == nil || v == "" {
		return def
	}
	return v
}

// ConsentURL starts a person's pass through the sign-in provider for a
// template whose tools act as them, and answers where to send them. Where
// the estate's admin consented for Graft's sign-in, the provider shows no
// prompt (GRF-5010). back is where to send them after, on an origin the
// estate lets Graft send people to; empty answers on Graft's own page. A
// hub sends a person here when they turn a personal job on.
func (d *Desk) ConsentURL(ctx context.Context, person, template, back string) (string, error) {
	t := d.prog.Template(template)
	if t == nil || !t.PersonTools() {
		return "", fmt.Errorf("%w: no template %s acts as a person", ErrNoTool, template)
	}
	if back != "" && !d.mayReturn(back) {
		return "", ErrNoReturn
	}
	if d.signin == nil || d.sealer == nil {
		return "", ErrNoSignIn
	}
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	state := hex.EncodeToString(b)
	if err := d.store.AskConsent(ctx, state, store.Consent{Person: person, Template: t.Name, Back: back}); err != nil {
		return "", err
	}
	return d.signin.ConsentURL(signin.Consent{Template: t.Name, Agent: t.Identity, Person: person, State: state, Redirect: d.consentRedirect()})
}

func (d *Desk) consentRedirect() string { return d.cfg.PublicURL + "/api/consent/callback" }

// ErrNoReturn is a place to send a person back to on an origin the estate
// does not let Graft send people to.
var ErrNoReturn = errors.New("Graft sends a person back only to an origin GRAFT_CONSENT_RETURN names")

// mayReturn says back is an https address, or the estate's own origin, on
// an origin the estate lets Graft send people back to.
func (d *Desk) mayReturn(back string) bool {
	u, err := url.Parse(back)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return false
	}
	origin := u.Scheme + "://" + u.Host
	for _, o := range d.cfg.ConsentReturn {
		if strings.EqualFold(o, origin) {
			return true
		}
	}
	return false
}

// ErrConsentRefused is a consent answer Graft cannot take: one it did not
// ask, one too old, or one for someone other than who is signed in.
var ErrConsentRefused = errors.New("this consent was not asked of you, or it is too old: start it again from the item")

// Consent is a pass through the provider as it ended: the template it was
// asked for, and where to send the person back, or empty.
type Consent struct {
	Template, Back string
}

// Declined takes the provider's answer that the person did not pass: it
// forgets what was asked, and answers where to send them back.
func (d *Desk) Declined(ctx context.Context, person, state string) Consent {
	asked, err := d.store.TakeConsent(ctx, state, consentWithin)
	if err != nil || !strings.EqualFold(asked.Person, person) {
		return Consent{}
	}
	return Consent{Template: asked.Template, Back: asked.Back}
}

// Consented takes the sign-in provider's answer to a consent: the person
// who answers must be who it was asked of, and who signed in at the
// provider. Graft seals the grant and keeps it, and each of the person's
// runs that waited for it goes on.
func (d *Desk) Consented(ctx context.Context, person, state, code string) (Consent, error) {
	asked, err := d.store.TakeConsent(ctx, state, consentWithin)
	if errors.Is(err, store.ErrNotFound) || (err == nil && !strings.EqualFold(asked.Person, person)) {
		return Consent{}, ErrConsentRefused
	}
	if err != nil {
		return Consent{}, err
	}
	done := Consent{Template: asked.Template, Back: asked.Back}
	t := d.prog.Template(asked.Template)
	if t == nil || d.signin == nil || d.sealer == nil {
		return done, ErrNoSignIn
	}
	g, err := d.signin.Redeem(ctx, signin.Consent{Template: t.Name, Agent: t.Identity, Person: person, State: state, Redirect: d.consentRedirect()}, code)
	if err != nil {
		return done, err
	}
	if !strings.EqualFold(g.Person, person) {
		d.log.Warn("consent refused: signed in at the provider as someone else", "template", t.Name)
		return done, fmt.Errorf("%w: you signed in at the provider as someone other than who you are here", ErrConsentRefused)
	}
	if err := d.keepGrant(ctx, person, g); err != nil {
		return done, err
	}
	d.mu.Lock()
	for k := range d.passes {
		if k.person == strings.ToLower(person) {
			delete(d.passes, k)
		}
	}
	d.mu.Unlock()
	d.log.Info("a person passed through the sign-in provider", "template", t.Name, "provider", d.signin.Name(), "back", done.Back != "")
	open, err := d.store.List(ctx, store.Filter{Person: person, States: []string{store.StateAwaitingAcceptance}})
	if err != nil {
		return done, err
	}
	for _, r := range open {
		// One grant serves every template the person handed an item to.
		if r.Template == nil || r.Work == nil || !r.Work.Consent {
			continue
		}
		r.Work.Consent = false
		r.State = store.StateWorking
		if err := d.saveIf(ctx, r, store.StateAwaitingAcceptance); err != nil {
			return done, err
		}
		d.record(ctx, r, "the person consented; the run goes on", annals.Step{Verb: "request.consented", Labels: map[string]string{"template": r.Template.Name}})
	}
	return done, nil
}
