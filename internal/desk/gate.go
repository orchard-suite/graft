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
// renewed it. A grant that no longer stands is forgotten, and the person
// is asked to consent again.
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
	sealed, err := d.store.Grant(ctx, r.Person, t.Name)
	if err != nil {
		return signin.Pass{}, err
	}
	if sealed == nil {
		return signin.Pass{}, consentNeeded
	}
	plain, err := seal.Open(ctx, d.sealer, *sealed)
	if errors.Is(err, seal.ErrOtherKey) {
		d.log.Warn("a grant sealed under another key; the person consents again", "template", t.Name)
		_ = d.store.DropGrant(ctx, r.Person, t.Name)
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
		_ = d.store.DropGrant(ctx, r.Person, t.Name)
		return signin.Pass{}, consentNeeded
	}
	if err != nil {
		return signin.Pass{}, err
	}
	if renewed.Refresh != g.Refresh {
		if err := d.keepGrant(ctx, r.Person, t.Name, renewed); err != nil {
			d.log.Warn("renewed grant not kept", "template", t.Name, "error", err)
		}
	}
	d.mu.Lock()
	d.passes[key] = p
	d.mu.Unlock()
	return p, nil
}

// keepGrant seals a grant and keeps it.
func (d *Desk) keepGrant(ctx context.Context, person, template string, g signin.Grant) error {
	plain, err := json.Marshal(g)
	if err != nil {
		return err
	}
	sealed, err := seal.Seal(ctx, d.sealer, plain)
	if err != nil {
		return err
	}
	return d.store.PutGrant(ctx, person, template, sealed)
}

// callAsPerson calls one of a template's tools that acts as the person:
// with a pass for them, at a path the tool reaches, with a method it may
// use. A person who has not consented is asked on the item, and the call
// answers that it waits.
func (d *Desk) callAsPerson(ctx context.Context, r *store.Request, t *program.Template, tool *program.TemplateTool, inputs map[string]any) (*ToolResult, string, error) {
	method, target, body, why := d.productCall(tool, inputs)
	if why != "" {
		return &ToolResult{State: "refused", Text: why}, why, nil
	}
	pass, err := d.personPass(ctx, r, t, tool)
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
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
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

// productCall is the call a tool's inputs ask for, held to what the tool
// reaches: a path under its product and one of its paths, and a method
// that reads unless the tool changes something. why says what is refused.
func (d *Desk) productCall(tool *program.TemplateTool, inputs map[string]any) (method, target string, body io.Reader, why string) {
	method = strings.ToUpper(strings.TrimSpace(fmt.Sprint(valueOr(inputs["method"], "GET"))))
	switch method {
	case http.MethodGet, http.MethodHead:
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		if !tool.Changes {
			return "", "", nil, fmt.Sprintf("%s reads only: %s changes something", tool.ID, method)
		}
	default:
		return "", "", nil, fmt.Sprintf("%s is not a method %s takes", method, tool.ID)
	}
	p, _ := inputs["path"].(string)
	clean := path.Clean("/" + strings.TrimSpace(p))
	if p == "" || strings.Contains(p, "..") || strings.ContainsAny(p, "?#") {
		return "", "", nil, "path names where under the product to call, with no query in it"
	}
	if strings.HasSuffix(p, "/") && clean != "/" {
		clean += "/"
	}
	reached := false
	for _, prefix := range tool.Paths {
		reached = reached || strings.HasPrefix(clean, prefix) || clean+"/" == prefix
	}
	if !reached {
		return "", "", nil, fmt.Sprintf("%s reaches only %s", tool.ID, strings.Join(tool.Paths, ", "))
	}
	target = strings.TrimRight(tool.Product, "/") + clean
	if q, ok := inputs["query"].(map[string]any); ok && len(q) > 0 {
		values := url.Values{}
		for k, v := range q {
			values.Set(k, fmt.Sprint(v))
		}
		target += "?" + values.Encode()
	}
	if b, ok := inputs["body"]; ok && b != nil {
		raw, err := json.Marshal(b)
		if err != nil {
			return "", "", nil, "body is not JSON"
		}
		body = bytes.NewReader(raw)
	}
	return method, target, body, ""
}

func valueOr(v any, def string) any {
	if v == nil || v == "" {
		return def
	}
	return v
}

// ConsentURL starts a person's consent for a template whose tools act as
// them: it keeps what was asked and answers where they consent at the
// sign-in provider. They are asked once for each template.
func (d *Desk) ConsentURL(ctx context.Context, person, template string) (string, error) {
	t := d.prog.Template(template)
	if t == nil || !t.PersonTools() {
		return "", fmt.Errorf("%w: no template %s acts as a person", ErrNoTool, template)
	}
	if d.signin == nil || d.sealer == nil {
		return "", ErrNoSignIn
	}
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	state := hex.EncodeToString(b)
	if err := d.store.AskConsent(ctx, state, person, t.Name); err != nil {
		return "", err
	}
	return d.signin.ConsentURL(signin.Consent{Template: t.Name, Agent: t.Identity, Person: person, State: state, Redirect: d.consentRedirect()})
}

func (d *Desk) consentRedirect() string { return d.cfg.PublicURL + "/api/consent/callback" }

// ErrConsentRefused is a consent answer Graft cannot take: one it did not
// ask, one too old, or one for someone other than who is signed in.
var ErrConsentRefused = errors.New("this consent was not asked of you, or it is too old: start it again from the item")

// Consented takes the sign-in provider's answer to a consent: the person
// who answers must be who it was asked of, and who signed in at the
// provider. Graft seals the grant and keeps it, and each of the person's
// runs of the template that waited for it goes on.
func (d *Desk) Consented(ctx context.Context, person, state, code string) (string, error) {
	asked, template, err := d.store.TakeConsent(ctx, state, consentWithin)
	if errors.Is(err, store.ErrNotFound) || (err == nil && !strings.EqualFold(asked, person)) {
		return "", ErrConsentRefused
	}
	if err != nil {
		return "", err
	}
	t := d.prog.Template(template)
	if t == nil || d.signin == nil || d.sealer == nil {
		return "", ErrNoSignIn
	}
	g, err := d.signin.Redeem(ctx, signin.Consent{Template: t.Name, Agent: t.Identity, Person: person, State: state, Redirect: d.consentRedirect()}, code)
	if err != nil {
		return "", err
	}
	if !strings.EqualFold(g.Person, person) {
		d.log.Warn("consent refused: signed in at the provider as someone else", "template", t.Name)
		return "", fmt.Errorf("%w: you signed in at the provider as someone other than who you are here", ErrConsentRefused)
	}
	if err := d.keepGrant(ctx, person, t.Name, g); err != nil {
		return "", err
	}
	d.mu.Lock()
	for k := range d.passes {
		if k.person == strings.ToLower(person) && k.template == t.Name {
			delete(d.passes, k)
		}
	}
	d.mu.Unlock()
	d.log.Info("a person consented to a template", "template", t.Name, "provider", d.signin.Name())
	open, err := d.store.List(ctx, store.Filter{Person: person, States: []string{store.StateAwaitingAcceptance}})
	if err != nil {
		return t.Name, err
	}
	for _, r := range open {
		if templateOf(r) != t.Name || r.Work == nil || !r.Work.Consent {
			continue
		}
		r.Work.Consent = false
		r.State = store.StateWorking
		if err := d.saveIf(ctx, r, store.StateAwaitingAcceptance); err != nil {
			return t.Name, err
		}
		d.record(ctx, r, "the person consented; the run goes on", annals.Step{Verb: "request.consented", Labels: map[string]string{"template": t.Key()}})
	}
	return t.Name, nil
}
