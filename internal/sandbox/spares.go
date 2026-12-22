package sandbox

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/orchard-suite/graft/internal/desk"
	"github.com/orchard-suite/graft/internal/program"
)

// Spares are Sandboxes made ahead, exactly as a conversation's sandbox on
// one agent template, or on none, is made, that wait ready until a
// conversation on that template takes one (GRF-1008). A spare holds no
// token, no secret, and no session until it is taken: what is a person's
// or a session's reaches the sandbox through its workspace after. The
// marks that make it a spare are on the Sandbox, so whichever Graft leads
// reads them, and so are the marks that say how much each template is
// used.
const (
	// spareLabel marks a Sandbox that waits to be taken.
	spareLabel = "graft.sandbox.users.io/spare"
	// kindMark is what a spare was made as: one a start would no longer
	// make the same is ended and made again.
	kindMark = "graft/kind"
	// agentMark is the agent template a conversation's sandbox or a spare
	// is on, empty for none.
	agentMark = "graft/agent"
	// startedMark is when a conversation started on its sandbox, and
	// usedMark the last start on its template a spare knows of.
	startedMark = "graft/started"
	usedMark    = "graft/used"
)

// spareUse is how long a template keeps its floor of spares after a
// conversation last started on it: a template nobody uses keeps none.
const spareUse = 24 * time.Hour

// stageConversation is the stage of a conversation's sandbox: the one a
// spare is made for. A template's test starts from scratch.
const stageConversation = "conversation"

// kind is what one start's sandbox is made from. Two starts of one kind
// make the same Sandbox, so a spare of the kind is what the start would
// have made.
type kind struct {
	// agent is the agent template, empty for none, and template the
	// SandboxTemplate it starts from, as tpl reads now.
	agent, template string
	tpl             map[string]any
	image           string
	lives           time.Duration
	ceiling         program.Ceiling
	// mark sums all of it, with the template's version and Graft's own
	// image: a new version, image, ceiling, or SandboxTemplate is a new
	// kind.
	mark string
}

// kindOf reads what f's sandbox is made from.
func (a *AgentSandbox) kindOf(ctx context.Context, f desk.BoxFor) (kind, error) {
	template, image, lives, err := a.from(f)
	if err != nil {
		return kind{}, err
	}
	var tpl map[string]any
	path := "/apis/extensions.agents.x-k8s.io/v1beta1/namespaces/" + a.Namespace + "/sandboxtemplates/" + template
	if code, err := a.call(ctx, http.MethodGet, path, nil, &tpl); err != nil {
		return kind{}, lacks(code, fmt.Errorf("sandbox template %s in %s: %w", template, a.Namespace, err))
	}
	version := 0
	if t := a.Prog.Template(f.Template); t != nil {
		version = t.Version
	}
	raw, err := json.Marshal(struct {
		Agent    string          `json:"agent"`
		Version  int             `json:"version"`
		Template string          `json:"template"`
		Spec     any             `json:"spec"`
		Image    string          `json:"image"`
		Own      string          `json:"own"`
		Ceiling  program.Ceiling `json:"ceiling"`
	}{f.Template, version, template, tpl["spec"], image, a.Image, f.Ceiling})
	if err != nil {
		return kind{}, err
	}
	sum := sha256.Sum256(raw)
	return kind{agent: f.Template, template: template, tpl: tpl, image: image, lives: lives, ceiling: f.Ceiling, mark: hex.EncodeToString(sum[:16])}, nil
}

// keepsSpares says the estate asks for spares.
func (a *AgentSandbox) keepsSpares() bool { return a.Spares > 0 || a.SpareShare > 0 }

// spareFor says a start may take a spare: a conversation's, on an agent
// template or none. A template's test starts its own.
func (a *AgentSandbox) spareFor(f desk.BoxFor) bool {
	return a.keepsSpares() && f.Stage == stageConversation
}

// conversationOn is the start of a conversation on the agent template
// named, empty for none, as the desk asks for it; false for a template
// the program no longer has or one that runs live, which opens no
// sandbox.
func (a *AgentSandbox) conversationOn(agent string) (desk.BoxFor, bool) {
	if agent == "" {
		return desk.BoxFor{Stage: stageConversation, Ceiling: a.Prog.Ceiling(nil)}, true
	}
	t := a.Prog.Template(agent)
	if t == nil || t.Live() {
		return desk.BoxFor{}, false
	}
	return desk.BoxFor{Stage: stageConversation, Template: t.Name, Image: t.Image, Ceiling: a.Prog.Ceiling(t)}, true
}

// spareSelector picks this program's spares.
func (a *AgentSandbox) spareSelector() string {
	return "?labelSelector=" + url.QueryEscape(programLabel+"="+labelValue(a.Prog.Name)+","+spareLabel+"=true")
}

// listed is a Sandbox as the cluster lists it.
type listed struct {
	Metadata struct {
		Name              string            `json:"name"`
		ResourceVersion   string            `json:"resourceVersion"`
		CreationTimestamp time.Time         `json:"creationTimestamp"`
		Labels            map[string]string `json:"labels"`
		Annotations       map[string]string `json:"annotations"`
	} `json:"metadata"`
	standing
}

func (s listed) spare() bool { return s.Metadata.Labels[spareLabel] == "true" }

// at reads a time one of its marks holds; zero when it holds none.
func (s listed) at(mark string) time.Time {
	t, _ := time.Parse(time.RFC3339, s.Metadata.Annotations[mark])
	return t
}

func (a *AgentSandbox) list(ctx context.Context, selector string) ([]listed, error) {
	var list struct {
		Items []listed `json:"items"`
	}
	_, err := a.call(ctx, http.MethodGet, a.sandboxes()+selector, nil, &list)
	return list.Items, err
}

// use is how much one agent template is used: the conversations' sandboxes
// that stand on it now, and when one last started on it.
type use struct {
	held int
	last time.Time
}

// uses reads each template's use from the program's Sandboxes: a
// conversation's sandbox names its template and when it started, and a
// spare keeps the last start its template had when its conversations'
// sandboxes are gone.
func uses(all []listed) map[string]*use {
	out := map[string]*use{}
	of := func(agent string) *use {
		if out[agent] == nil {
			out[agent] = &use{}
		}
		return out[agent]
	}
	for _, s := range all {
		agent, named := s.Metadata.Annotations[agentMark]
		switch {
		case !named:
		case s.spare():
			u := of(agent)
			u.last = later(u.last, s.at(usedMark))
		case s.Metadata.Annotations["graft/stage"] == stageConversation:
			u := of(agent)
			u.held++
			started := s.at(startedMark)
			if started.IsZero() {
				started = s.Metadata.CreationTimestamp
			}
			u.last = later(u.last, started)
		}
	}
	return out
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// want is how many spares a template keeps: the estate's floor, or its
// share of the template's own sandboxes in use, rounded up, whichever is
// more. A spare the nodes have no room for waits to be placed, and that is
// what makes the cluster add a node before a start needs one; when use
// falls, the spares past the share end and the node empties (GRF-1008).
func (a *AgentSandbox) want(held int) int {
	if a.SpareShare <= 0 {
		return a.Spares
	}
	return max(a.Spares, (held*a.SpareShare+99)/100)
}

// keep is the spares of one kind a pass keeps.
type keep struct {
	kind
	want, kept int
	last       time.Time
}

// KeepSpares keeps the spares each agent template's use asks for, and the
// estate's own sandbox's: a template a conversation holds a sandbox of, or
// started on within spareUse, keeps its want; any other keeps none. It
// ends a spare made as a kind no start makes now, or one too many, and
// makes those missing. A spare is made and not waited for; the cluster
// starts its pod.
func (a *AgentSandbox) KeepSpares(ctx context.Context) {
	if !a.keepsSpares() || !a.keeping.TryLock() {
		return
	}
	defer a.keeping.Unlock()
	all, err := a.list(ctx, a.mine())
	if err != nil {
		a.Log.Warn("sandboxes not read; keeping spares on the next pass", "error", err)
		return
	}
	now := a.clock()()
	wanted := map[string]*keep{}
	// unread are the templates whose kind was not read: their spares
	// stand until a pass reads it.
	unread := map[string]bool{}
	for agent, u := range uses(all) {
		if u.held == 0 && now.Sub(u.last) >= spareUse {
			continue
		}
		f, ok := a.conversationOn(agent)
		if !ok {
			continue
		}
		k, err := a.kindOf(ctx, f)
		if err != nil {
			a.Log.Warn("spare sandboxes' template not read; keeping them on the next pass", "agent", agent, "error", err)
			unread[agent] = true
			continue
		}
		wanted[k.mark] = &keep{kind: k, want: a.want(u.held), last: u.last}
	}
	for _, s := range all {
		if !s.spare() {
			continue
		}
		w := wanted[s.Metadata.Annotations[kindMark]]
		if unread[s.Metadata.Annotations[agentMark]] && !s.is("Finished") {
			continue
		}
		if w == nil || w.kept == w.want || s.is("Finished") {
			if err := a.remove(ctx, s.Metadata.Name); err != nil {
				a.Log.Warn("spare sandbox not ended", "sandbox", s.Metadata.Name, "error", err)
			}
			continue
		}
		w.kept++
		if s.at(usedMark).Before(w.last) {
			a.markUsed(ctx, s, w.last)
		}
	}
	for _, w := range wanted {
		for ; w.kept < w.want; w.kept++ {
			if err := a.makeSpare(ctx, w); err != nil {
				a.Log.Warn("spare sandbox not made; making it on the next pass", "agent", w.agent, "error", err)
				break
			}
		}
	}
}

// markUsed keeps on a spare the last start on its template, so a Graft
// that leads after reads it. A spare taken meanwhile is left as it is.
func (a *AgentSandbox) markUsed(ctx context.Context, s listed, at time.Time) {
	change := map[string]any{"metadata": map[string]any{"resourceVersion": s.Metadata.ResourceVersion,
		"annotations": map[string]any{usedMark: at.UTC().Format(time.RFC3339)}}}
	if code, err := a.callAs(ctx, http.MethodPatch, a.sandboxes()+"/"+s.Metadata.Name, "application/merge-patch+json", change, nil); err != nil && code != http.StatusConflict && code != http.StatusNotFound {
		a.Log.Warn("spare sandbox's last use not kept; keeping it on the next pass", "sandbox", s.Metadata.Name, "error", err)
	}
}

// makeSpare makes one spare of w's kind.
func (a *AgentSandbox) makeSpare(ctx context.Context, w *keep) error {
	id, err := sandboxID()
	if err != nil {
		return err
	}
	sb, err := a.build(w.tpl, id, w.template, w.image, desk.BoxFor{Request: "spare", Stage: "spare", Template: w.agent, Ceiling: w.ceiling}, a.clock()().Add(w.lives))
	if err != nil {
		return err
	}
	meta := sb["metadata"].(map[string]any)
	meta["labels"].(map[string]any)[spareLabel] = "true"
	notes := meta["annotations"].(map[string]any)
	notes[kindMark] = w.mark
	delete(notes, startedMark)
	if !w.last.IsZero() {
		notes[usedMark] = w.last.UTC().Format(time.RFC3339)
	}
	_, err = a.call(ctx, http.MethodPost, a.sandboxes(), sb, nil)
	return err
}

// takeSpare makes a ready spare of k the start's own, or answers none. The
// change names the spare's version, so two starts never take the same one.
// Each take makes a spare in its place.
func (a *AgentSandbox) takeSpare(ctx context.Context, f desk.BoxFor, k kind) *desk.Box {
	have, err := a.list(ctx, a.spareSelector())
	if err != nil {
		a.Log.Warn("spare sandboxes not read; starting one", "error", err)
		return nil
	}
	for _, s := range have {
		if !s.is("Ready") || s.is("Finished") || s.Metadata.Annotations[kindMark] != k.mark {
			continue
		}
		ip, err := a.ipOf(ctx, s.standing)
		if err != nil {
			continue
		}
		id := s.Metadata.Name
		now := a.clock()()
		took := map[string]any{
			"metadata": map[string]any{"resourceVersion": s.Metadata.ResourceVersion, "labels": map[string]any{spareLabel: nil},
				"annotations": map[string]any{"graft/request": f.Request, "graft/stage": f.Stage, startedMark: now.UTC().Format(time.RFC3339)}},
			"spec": map[string]any{"shutdownTime": now.Add(k.lives).UTC().Format(time.RFC3339)},
		}
		if code, err := a.callAs(ctx, http.MethodPatch, a.sandboxes()+"/"+id, "application/merge-patch+json", took, nil); err != nil {
			if code != http.StatusConflict && code != http.StatusNotFound {
				a.Log.Warn("spare sandbox not taken", "sandbox", id, "error", err)
			}
			continue
		}
		go a.KeepSpares(context.WithoutCancel(ctx))
		token, err := newToken()
		if err != nil {
			_ = a.remove(context.WithoutCancel(ctx), id)
			return nil
		}
		box, err := a.box(ctx, id, ip, token)
		if err != nil {
			a.Log.Warn("spare sandbox's workspace did not take Graft's claim; starting one", "sandbox", id, "error", err)
			_ = a.remove(context.WithoutCancel(ctx), id)
			return nil
		}
		a.Log.Info("sandbox taken ready", "sandbox", id, "stage", f.Stage, "template", k.template, "agent", k.agent)
		return box
	}
	return nil
}

// clock is the time, or the test's.
func (a *AgentSandbox) clock() func() time.Time {
	if a.now != nil {
		return a.now
	}
	return time.Now
}

// sandboxID is a new Sandbox's name.
func sandboxID() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "graft-" + hex.EncodeToString(b), nil
}

// newToken is the token a sandbox's workspace takes from Graft.
func newToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", errors.New("no random token")
	}
	return hex.EncodeToString(b), nil
}
