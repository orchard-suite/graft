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

// personPass is a pass for a person, for one of a template's tools: kept
// until shortly before it ends, else traded for the person's sealed grant,
// which is sealed again when the provider renewed it. The grant is the
// person's one pass through the sign-in provider; what lets this template
// use it is the caller's own authority: an install that names the person,
// the item they handed over (GRF-5010), or a live session the hub opened
// for them (ORC-0063). A grant that no longer stands is forgotten, and the
// person passes through the provider again.
func (d *Desk) personPass(ctx context.Context, person string, t *program.Template, tool *program.TemplateTool) (signin.Pass, error) {
	if d.signin == nil || d.sealer == nil {
		return signin.Pass{}, ErrNoSignIn
	}
	key := passKey{strings.ToLower(person), t.Name, tool.ID}
	d.mu.Lock()
	p, ok := d.passes[key]
	d.mu.Unlock()
	if ok && d.now().Add(passEarly).Before(p.Until) {
		return p, nil
	}
	sealed, err := d.store.Grant(ctx, person)
	if err != nil {
		return signin.Pass{}, err
	}
	if sealed == nil {
		return signin.Pass{}, consentNeeded
	}
	plain, err := seal.Open(ctx, d.sealer, *sealed)
	if errors.Is(err, seal.ErrOtherKey) {
		d.log.Warn("a grant sealed under another key; the person passes through the provider again", "template", t.Name)
		_ = d.store.DropGrant(ctx, person)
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
		_ = d.store.DropGrant(ctx, person)
		return signin.Pass{}, consentNeeded
	}
	if err != nil {
		return signin.Pass{}, err
	}
	if renewed.Refresh != g.Refresh {
		if err := d.keepGrant(ctx, person, renewed); err != nil {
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

// callAsPerson calls one of a template's tools that acts as the person,
// for a run. A person who has not consented is asked on the item, and the
// call answers that it waits.
func (d *Desk) callAsPerson(ctx context.Context, r *store.Request, t *program.Template, tool *program.TemplateTool, inputs map[string]any) (*ToolResult, string, error) {
	res, why, err := d.callProduct(ctx, r.Person, t, tool, inputs, func(req *http.Request) {
		if r.Job != nil && r.Job.Run != "" {
			// The pass says who; these say which run of which install calls.
			req.Header.Set(vantage.RunHeader, r.Job.Run)
			req.Header.Set(vantage.RunKindHeader, "routine:"+r.Job.Install)
		}
	})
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
	return res, why, err
}

// callProduct calls one of a template's tools as a person: with a pass for
// them, at a path the tool reaches, with a method it may use. stamp adds
// what says which run calls. A person Graft holds no grant for answers
// consentNeeded, for the caller to say what happens next.
func (d *Desk) callProduct(ctx context.Context, person string, t *program.Template, tool *program.TemplateTool, inputs map[string]any, stamp func(*http.Request)) (*ToolResult, string, error) {
	method, at, query, sent, why := toolCall(tool, inputs)
	if why != "" {
		return &ToolResult{State: "refused", Text: why}, why, nil
	}
	// A file the call sends is the person's own, going to their own store,
	// so it is not swept for secrets as a job's file to the hub is.
	file, why := filesOf(inputs, sent)
	if why != "" {
		return &ToolResult{State: "refused", Text: why}, why, nil
	}
	target := strings.TrimRight(tool.Product, "/") + at
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	pass, err := d.personPass(ctx, person, t, tool)
	if errors.Is(err, ErrNoSignIn) {
		return &ToolResult{State: "refused", Text: err.Error()}, err.Error(), nil
	}
	if errors.Is(err, signin.ErrNotGranted) {
		d.log.Warn("the agent identity is not granted its tool's scopes", "template", t.Name, "tool", tool.ID, "error", err)
		why := fmt.Sprintf("The organization has not granted %s's agent identity the scopes %s needs on %s. An admin grants them; the person need do nothing.", t.Name, tool.ID, tool.Product)
		return &ToolResult{State: "refused", Text: why}, "the agent identity is not granted its scopes", nil
	}
	if err != nil {
		return nil, "", err
	}
	// send makes one request to the product as the person.
	send := func(req *http.Request) (*http.Response, error) {
		req.Header.Set("Authorization", "Bearer "+pass.Token)
		stamp(req)
		return d.products.Do(req)
	}
	if change, err := file.labelChange(ctx, target, send); err != nil {
		return nil, "", err
	} else if change != "" {
		return &ToolResult{State: "refused", Text: change}, change, nil
	}
	var body io.Reader
	var mcp http.Header
	if file.sent != nil {
		body = bytes.NewReader(file.sent.data)
	} else if sent != nil {
		sent, mcp = mcpRequest(sent, func() string {
			if mcpMethod(sent) == "initialize" {
				return mcpVersion
			}
			// Each server is asked once which version it speaks.
			return d.mcpVersionOf(ctx, target, send)
		})
		body = bytes.NewReader(sent)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Accept", "application/json")
	switch {
	case file.sent != nil:
		req.Header.Set("Content-Type", file.sent.kind)
	case body != nil:
		req.Header.Set("Content-Type", "application/json")
	}
	if file.save {
		req.Header.Set("Accept", "*/*")
	}
	file.stampSave(req)
	if mcp != nil {
		// An MCP server answers in JSON or as an event stream; the headers
		// say what the body says, whatever the agent sent.
		req.Header.Set("Accept", "application/json, text/event-stream")
		for k, v := range mcp {
			req.Header[k] = v
		}
	}
	resp, err := send(req)
	if err != nil {
		return &ToolResult{State: "failed", Text: "the product did not answer: " + firstLine(err.Error())}, "", nil
	}
	defer resp.Body.Close()
	if mcp != nil && resp.StatusCode == http.StatusBadRequest {
		// A server that refused the call may no longer speak the version
		// it named: the next call asks it again.
		d.forgetMCPVersion(target)
	}
	limit := int64(maxAnswer)
	if file.save {
		limit = maxWorkFile
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	cut := int64(len(raw)) > limit
	if cut {
		raw = raw[:limit]
	}
	status := fmt.Sprintf("%d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	res := &ToolResult{State: "succeeded", Text: status + "\n" + string(raw), Truncated: cut}
	if file.save && resp.StatusCode < 300 {
		answerFile(res, resp.StatusCode, resp.Header.Get("Content-Type"), raw, cut)
	}
	if tag := resp.Header.Get("ETag"); tag != "" && res.State == "succeeded" {
		// The version stamp a save over this file sends back.
		res.Text = strings.Replace(res.Text, "\n", "\nstamp: "+tag+"\n", 1)
	}
	if why, ok := refusedFile(resp.StatusCode); ok && file.sent != nil {
		res.State, res.Text = "refused", status+": "+why
		return res, why, nil
	}
	if resp.StatusCode >= 300 {
		res.State = "failed"
	}
	return res, "", nil
}

// toolCall is the call a tool's inputs ask for, held to what the tool
// reaches: one of its paths, and a method that reads unless the tool
// changes something. A tool that names its calls makes only those past a
// read. why says what is refused.
func toolCall(tool *program.TemplateTool, inputs map[string]any) (method, at string, query url.Values, body []byte, why string) {
	method = strings.ToUpper(strings.TrimSpace(fmt.Sprint(valueOr(inputs["method"], "GET"))))
	switch method {
	case http.MethodGet, http.MethodHead:
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		if !tool.Changes && len(tool.Calls) == 0 {
			return "", "", nil, nil, fmt.Sprintf("%s reads only: %s changes something", tool.ID, method)
		}
	default:
		return "", "", nil, nil, fmt.Sprintf("%s is not a method %s takes", method, tool.ID)
	}
	p, _ := inputs["path"].(string)
	if strings.TrimSpace(p) == "" && len(tool.Paths) == 1 {
		// A tool that reaches one path is called there when the agent
		// names none.
		p = tool.Paths[0]
	}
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
	if read := method == http.MethodGet || method == http.MethodHead; !read && len(tool.Calls) > 0 && !tool.NamesCall(method, clean) {
		return "", "", nil, nil, fmt.Sprintf("%s makes only these calls past a read: %s", tool.ID, strings.Join(tool.Calls, ", "))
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
		if why := queryShape(q); why != "" {
			return nil, why
		}
		parsed, err := url.ParseQuery(q)
		if err != nil {
			return nil, queryRefusal
		}
		values = parsed
	default:
		return nil, "query is name=value pairs joined by &"
	}
	return values, ""
}

const queryRefusal = "query is name=value pairs joined by &, each value URL-encoded"

// queryShape refuses query text that is not name=value pairs, such as
// JSON, which the product would read as one name with no value. Where the
// text is a flat JSON object, it shows the same query as pairs.
func queryShape(q string) string {
	text := strings.TrimSpace(q)
	bad := strings.HasPrefix(text, "{") || strings.HasPrefix(text, "[")
	for _, pair := range strings.Split(q, "&") {
		bad = bad || (pair != "" && !strings.Contains(pair, "="))
	}
	if !bad {
		return ""
	}
	var flat map[string]any
	if json.Unmarshal([]byte(text), &flat) != nil || len(flat) == 0 {
		return queryRefusal
	}
	values := url.Values{}
	for k, v := range flat {
		switch v.(type) {
		case map[string]any, []any, nil:
			return queryRefusal
		}
		values.Set(k, fmt.Sprint(v))
	}
	return "query is name=value pairs joined by &; send " + values.Encode()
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

// Ask is a pass through the sign-in provider as the hub or an item asks
// it (GRF-5013).
type Ask struct {
	// Person is who the pass is for, when the asker names them: the
	// provider's sign-in must be them. Empty takes whoever signs in.
	Person string
	// Template is the template the pass was asked from, or empty. One
	// grant serves every template (GRF-5010), so it only names the ask.
	Template string
	// Back is where to send the person after, on an origin the estate
	// lets Graft send people to; empty answers on Graft's own page.
	Back string
	// Silent asks the provider to show nothing, and to answer at once
	// when it needs the person.
	Silent bool
}

// ConsentURL starts a person's pass through the sign-in provider, and
// answers where to send them. Where the estate's admin consented for
// Graft's sign-in, the provider shows no prompt. The hub sends a person's
// page here, silently, on their first visit while Graft holds no grant
// for them (GRF-5013).
func (d *Desk) ConsentURL(ctx context.Context, a Ask) (string, error) {
	agent := ""
	if a.Template != "" {
		t := d.prog.Template(a.Template)
		if t == nil || !t.PersonTools() {
			return "", fmt.Errorf("%w: no template %s acts as a person", ErrNoTool, a.Template)
		}
		agent = t.Identity
	}
	if a.Back != "" && !d.mayReturn(a.Back) {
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
	if err := d.store.AskConsent(ctx, state, store.Consent{Person: a.Person, Template: a.Template, Back: a.Back}); err != nil {
		return "", err
	}
	return d.signin.ConsentURL(signin.Consent{Template: a.Template, Agent: agent, Person: a.Person, State: state, Redirect: d.consentRedirect(), Silent: a.Silent})
}

// Holds says whether Graft holds a person's grant, so the hub knows to send
// their next visit through the pass (GRF-5013). A grant the provider took
// back is dropped when a pass meets it, so it is not held.
func (d *Desk) Holds(ctx context.Context, person string) (bool, error) {
	g, err := d.store.Grant(ctx, person)
	return g != nil, err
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

// ErrConsentRefused is a pass Graft cannot take: one it did not ask, one
// too old, or one signed in as someone other than who it was for.
var ErrConsentRefused = errors.New("this pass was not asked, or it is too old")

// Consent is a pass through the provider as it ended: the template it was
// asked for, and where to send the person back, or empty.
type Consent struct {
	Template, Back string
}

// Declined takes the provider's answer that the person did not pass: it
// forgets what was asked, and answers where to send them back.
func (d *Desk) Declined(ctx context.Context, state string) Consent {
	asked, err := d.store.TakeConsent(ctx, state, consentWithin)
	if err != nil {
		return Consent{}
	}
	return Consent{Template: asked.Template, Back: asked.Back}
}

// Consented takes the sign-in provider's answer to a pass. The grant is
// filed under the person the provider signed in, never under anyone the
// request claims, and only when that is who the pass was asked for, if it
// named anyone (GRF-5013). Graft seals the grant and keeps it, and each of
// the person's runs that waited for it goes on.
func (d *Desk) Consented(ctx context.Context, state, code string) (Consent, error) {
	asked, err := d.store.TakeConsent(ctx, state, consentWithin)
	if errors.Is(err, store.ErrNotFound) {
		return Consent{}, ErrConsentRefused
	}
	if err != nil {
		return Consent{}, err
	}
	done := Consent{Template: asked.Template, Back: asked.Back}
	if d.signin == nil || d.sealer == nil {
		return done, ErrNoSignIn
	}
	agent := ""
	if t := d.prog.Template(asked.Template); t != nil {
		agent = t.Identity
	}
	g, err := d.signin.Redeem(ctx, signin.Consent{Template: asked.Template, Agent: agent, Person: asked.Person, State: state, Redirect: d.consentRedirect()}, code)
	if err != nil {
		return done, err
	}
	if g.Person == "" || (asked.Person != "" && !strings.EqualFold(g.Person, asked.Person)) {
		d.log.Warn("pass refused: signed in at the provider as someone other than who it was for", "template", asked.Template)
		return done, fmt.Errorf("%w: the sign-in was someone other than who the pass was for", ErrConsentRefused)
	}
	person := strings.ToLower(g.Person)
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
	d.log.Info("a person passed through the sign-in provider", "template", asked.Template, "provider", d.signin.Name(), "back", done.Back != "")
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
