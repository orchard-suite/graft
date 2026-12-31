package sandbox

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/orchard-suite/graft/internal/desk"
	"github.com/orchard-suite/graft/internal/program"
)

// Spares are Sandboxes made ahead that wait ready until a conversation
// whose sandbox would be the same takes one (GRF-1008). A spare is keyed
// by its shape, what the sandbox is made of: its SandboxTemplate, image,
// and ceiling, and Graft's own image. Every agent template whose
// conversations make that shape shares its spares; who the sandbox is
// for is put on it when it is taken. A spare holds no token, no secret,
// no session, and no agent until then: what is a person's or a session's
// reaches the sandbox through its workspace after. When each template was
// last started on is kept in Graft's database, so no restart, outage, or
// spare that ends forgets a shape is in use.
const (
	// spareLabel marks a Sandbox that waits to be taken.
	spareLabel = "graft.sandbox.users.io/spare"
	// kindMark is the shape a spare was made as: one a start would no
	// longer make the same is ended and made again.
	kindMark = "graft/kind"
	// kinMark sums what a spare was made from but the SandboxTemplate's
	// own text. A spare of an earlier text of the SandboxTemplate is kin of
	// the one a start makes now: same image, same Graft, same ceiling.
	kinMark = "graft/kin"
	// agentMark is the agent template a conversation's sandbox is on,
	// empty for none. A spare names none until it is taken.
	agentMark = "graft/agent"
	// startedMark is when a conversation started on its sandbox.
	startedMark = "graft/started"
	// usedMark is the last start a spare of a release before shapes knew
	// of its template: read once, into the database, as such a spare ends.
	usedMark = "graft/used"
)

// spareUse is how long a shape keeps its floor of spares after a
// conversation last started on a template that makes it: a shape nobody
// uses keeps none.
const spareUse = 24 * time.Hour

// spareHandover is how long a spare of a shape this Graft does not make
// stands before it is ended: the next release's copy makes its own spares
// while the last one's still leads, and leads itself well within it.
const spareHandover = 15 * time.Minute

// stageConversation is the stage of a conversation's sandbox: the one a
// spare is made for. A template's test starts from scratch.
const stageConversation = "conversation"

// Uses keeps when a conversation last started on each agent template,
// empty for none, where every copy of Graft reads it.
type Uses interface {
	Used(ctx context.Context, agent string, at time.Time) error
	LastUses(ctx context.Context) (map[string]time.Time, error)
}

// shape is what one start's sandbox is made from. Two starts of one
// shape make the same pod, so a spare of the shape is what either start
// would have made.
type shape struct {
	// template is the SandboxTemplate it starts from, as tpl reads now.
	template string
	tpl      map[string]any
	image    string
	ceiling  program.Ceiling
	// lives is how long the start's sandbox may live: set when it is
	// taken, so it is no part of the shape.
	lives time.Duration
	// mark sums the shape, with Graft's own image: a new image, ceiling,
	// or SandboxTemplate is a new shape.
	mark string
	// kin sums the shape without the SandboxTemplate's text.
	kin string
}

// shapeOf reads what f's sandbox is made from.
func (a *AgentSandbox) shapeOf(ctx context.Context, f desk.BoxFor) (shape, error) {
	template, image, lives, err := a.from(f)
	if err != nil {
		return shape{}, err
	}
	var tpl map[string]any
	path := "/apis/extensions.agents.x-k8s.io/v1beta1/namespaces/" + a.Namespace + "/sandboxtemplates/" + template
	if code, err := a.call(ctx, http.MethodGet, path, nil, &tpl); err != nil {
		return shape{}, lacks(code, fmt.Errorf("sandbox template %s in %s: %w", template, a.Namespace, err))
	}
	sum := func(spec any) (string, error) {
		raw, err := json.Marshal(struct {
			Template string          `json:"template"`
			Spec     any             `json:"spec"`
			Image    string          `json:"image"`
			Own      string          `json:"own"`
			Ceiling  program.Ceiling `json:"ceiling"`
		}{template, spec, image, a.Image, f.Ceiling})
		if err != nil {
			return "", err
		}
		s := sha256.Sum256(raw)
		return hex.EncodeToString(s[:16]), nil
	}
	mark, err := sum(tpl["spec"])
	if err != nil {
		return shape{}, err
	}
	kin, err := sum(nil)
	if err != nil {
		return shape{}, err
	}
	return shape{template: template, tpl: tpl, image: image, lives: lives, ceiling: f.Ceiling, mark: mark, kin: kin}, nil
}

// keepsSpares says the estate asks for spares.
func (a *AgentSandbox) keepsSpares() bool { return a.Spares > 0 || a.SpareShare > 0 }

// spareFor says a start may take a spare: a conversation's, on an agent
// template or none. A template's test starts its own.
func (a *AgentSandbox) spareFor(f desk.BoxFor) bool {
	return a.keepsSpares() && f.Stage == stageConversation
}

// used keeps that a conversation started on agent now.
func (a *AgentSandbox) used(ctx context.Context, agent string) {
	if a.Uses == nil {
		return
	}
	if err := a.Uses.Used(context.WithoutCancel(ctx), agent, a.clock()()); err != nil {
		a.Log.Warn("a template's last use not kept; the next pass reads it from its sandbox", "agent", agent, "error", err)
	}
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
	Spec struct {
		PodTemplate struct {
			Spec podSpec `json:"spec"`
		} `json:"podTemplate"`
	} `json:"spec"`
	standing
}

func (s listed) spare() bool { return s.Metadata.Labels[spareLabel] == "true" }

// at reads a time one of its marks holds; zero when it holds none.
func (s listed) at(mark string) time.Time {
	t, _ := time.Parse(time.RFC3339, s.Metadata.Annotations[mark])
	return t
}

func (a *AgentSandbox) list(ctx context.Context, selector string) ([]listed, error) {
	q, err := url.ParseQuery(strings.TrimPrefix(selector, "?"))
	if err != nil {
		return nil, err
	}
	out, _, err := pages[listed](ctx, a.Cluster, a.sandboxes(), q)
	return out, err
}

// use is how much one agent template is used: the conversations' sandboxes
// that stand on it now, and when one last started on it.
type use struct {
	held int
	last time.Time
}

// standingUses reads each template's use from the program's Sandboxes: a
// conversation's sandbox names its template and when it started, and a
// spare a release before shapes made names its template's last start.
func standingUses(all []listed) map[string]*use {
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
			if last := s.at(usedMark); !last.IsZero() {
				u := of(agent)
				u.last = later(u.last, last)
			}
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

// uses is each template's use: its sandboxes in use now, and its last
// start as the database keeps it, or as a sandbox says where that is
// later, which the database then keeps. False when the database could not
// be read: a pass then ends no spare for want of use.
func (a *AgentSandbox) uses(ctx context.Context, all []listed) (map[string]*use, bool) {
	out := standingUses(all)
	if a.Uses == nil {
		return out, true
	}
	kept, err := a.Uses.LastUses(ctx)
	if err != nil {
		a.Log.Warn("templates' last use not read; ending no spare this pass", "error", err)
		return out, false
	}
	for agent, u := range out {
		if u.last.After(kept[agent]) {
			if err := a.Uses.Used(ctx, agent, u.last); err != nil {
				a.Log.Warn("a template's last use not kept; keeping it on the next pass", "agent", agent, "error", err)
			}
		}
	}
	for agent, last := range kept {
		if out[agent] == nil {
			out[agent] = &use{}
		}
		out[agent].last = later(out[agent].last, last)
	}
	return out, true
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// want is how many spares a shape keeps: the estate's floor, or its share
// of the shape's own sandboxes in use, rounded up, whichever is more. A
// spare the nodes have no room for waits to be placed, and that is what
// makes the cluster add a node before a start needs one; when use falls,
// the spares past the share end and the node empties (GRF-1008).
func (a *AgentSandbox) want(held int) int {
	if a.SpareShare <= 0 {
		return a.Spares
	}
	return max(a.Spares, (held*a.SpareShare+99)/100)
}

// keep is the spares of one shape a pass keeps.
type keep struct {
	shape
	// agents are the templates in use that make it, empty for none.
	agents           []string
	held, want, kept int
	// ready is how many of those kept wait ready now, and last how many
	// ready ones of the SandboxTemplate's earlier text stand in for the
	// rest.
	ready, last int
}

// inUse is each shape in use, by its mark: one a template a conversation
// holds a sandbox on makes, or one started on within spareUse. True says
// some use, or some use's shape, was not read.
func (a *AgentSandbox) inUse(ctx context.Context, all []listed) (map[string]*keep, bool) {
	now := a.clock()()
	wanted := map[string]*keep{}
	agents, read := a.uses(ctx, all)
	unread := !read
	for agent, u := range agents {
		if u.held == 0 && now.Sub(u.last) >= spareUse {
			continue
		}
		f, ok := a.conversationOn(agent)
		if !ok {
			continue
		}
		s, err := a.shapeOf(ctx, f)
		if err != nil {
			a.Log.Warn("spare sandboxes' template not read; keeping them on the next pass", "agent", agent, "error", err)
			unread = true
			continue
		}
		w := wanted[s.mark]
		if w == nil {
			w = &keep{shape: s}
			wanted[s.mark] = w
		}
		w.held += u.held
		w.lives = max(w.lives, s.lives)
		w.agents = append(w.agents, agent)
	}
	return wanted, unread
}

// KeepSpares keeps the spares each shape's use asks for: a shape that a
// template a conversation holds a sandbox on makes, or one started on
// within spareUse, keeps its want; any other keeps none. It makes those
// missing, and ends one too many. A spare is made and not waited for; the
// cluster starts its pod. A spare of a shape no start makes now ends once
// nothing needs it: its kin that stands in for one not ready yet stays
// until that one is, and one made a moment ago may be the next release's
// (WarmSpares), so it stays for spareHandover.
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
	// unread says some use's shape, or the use itself, was not read: a
	// spare of no shape this pass wants stands until a pass reads it.
	wanted, unread := a.inUse(ctx, all)
	if !unread || a.shapes.Load() == nil {
		a.foundShapes(wanted)
	}
	for _, w := range wanted {
		w.want = a.want(w.held)
	}
	end := func(s listed) {
		if err := a.remove(ctx, s.Metadata.Name); err != nil {
			a.Log.Warn("spare sandbox not ended", "sandbox", s.Metadata.Name, "error", err)
		}
	}
	// A ready one stays before one that still starts.
	slices.SortStableFunc(all, func(x, y listed) int { return first(x.is("Ready")) - first(y.is("Ready")) })
	var others []listed
	for _, s := range all {
		if !s.spare() {
			continue
		}
		w := wanted[s.Metadata.Annotations[kindMark]]
		switch {
		case s.is("Finished"), w != nil && w.kept == w.want:
			end(s)
		case w == nil:
			others = append(others, s)
		default:
			w.kept++
			if s.is("Ready") {
				w.ready++
			}
		}
	}
	for _, s := range others {
		switch {
		case unread, a.clock()().Sub(s.Metadata.CreationTimestamp) < spareHandover, standsIn(wanted, s):
		default:
			end(s)
		}
	}
	for _, w := range wanted {
		a.makeMissing(ctx, w)
	}
}

// first sorts what is true before what is not.
func first(is bool) int {
	if is {
		return 0
	}
	return 1
}

// standsIn says s waits ready in place of a spare a shape wants and does
// not have ready yet, and counts it there.
func standsIn(wanted map[string]*keep, s listed) bool {
	kin := s.Metadata.Annotations[kinMark]
	if kin == "" || !s.is("Ready") {
		return false
	}
	for _, w := range wanted {
		if w.kin == kin && w.ready+w.last < w.want {
			w.last++
			return true
		}
	}
	return false
}

// makeMissing makes the spares w wants past those it keeps.
func (a *AgentSandbox) makeMissing(ctx context.Context, w *keep) {
	for ; w.kept < w.want; w.kept++ {
		if err := a.makeSpare(ctx, w); err != nil {
			a.Log.Warn("spare sandbox not made; making it on the next pass", "template", w.template, "error", err)
			return
		}
	}
}

// WarmSpares makes the spares this Graft's own starts take and waits until
// each is ready, for a copy that does not lead yet: a release's new copy
// says it is ready after, so the copy it takes over from goes on until a
// start on the new one needs no pod start (GRF-1008). It ends no spare,
// since those it does not make are the leader's.
func (a *AgentSandbox) WarmSpares(ctx context.Context) error {
	if !a.keepsSpares() {
		return nil
	}
	why := errors.New("the spares were not read")
	for {
		short, err := a.warm(ctx)
		switch {
		case err == nil && short == 0:
			return nil
		case err == nil:
			why = fmt.Errorf("%d spare sandboxes are not ready yet", short)
		case ctx.Err() == nil:
			why = err
		}
		select {
		case <-ctx.Done():
			return why
		case <-time.After(cmp.Or(a.every, 2*time.Second)):
		}
	}
}

// warm makes the spares missing and answers how many wanted ones are not
// ready.
func (a *AgentSandbox) warm(ctx context.Context) (int, error) {
	a.keeping.Lock()
	defer a.keeping.Unlock()
	all, err := a.list(ctx, a.mine())
	if err != nil {
		return 0, err
	}
	wanted, unread := a.inUse(ctx, all)
	for _, s := range all {
		if w := wanted[s.Metadata.Annotations[kindMark]]; w != nil && s.spare() && !s.is("Finished") {
			w.kept++
			if s.is("Ready") {
				w.ready++
			}
		}
	}
	short := 0
	for _, w := range wanted {
		w.want = a.want(w.held)
		short += max(0, w.want-w.ready)
		a.makeMissing(ctx, w)
	}
	if unread {
		return short, errors.New("the shapes in use were not all read")
	}
	return short, nil
}

// makeSpare makes one spare of w's shape. It names no agent: it lives as
// long as the longest of the templates that make the shape.
func (a *AgentSandbox) makeSpare(ctx context.Context, w *keep) error {
	id, err := sandboxID()
	if err != nil {
		return err
	}
	sb, err := a.build(w.tpl, id, w.template, w.image, desk.BoxFor{Request: "spare", Stage: "spare", Ceiling: w.ceiling}, a.clock()().Add(w.lives))
	if err != nil {
		return err
	}
	meta := sb["metadata"].(map[string]any)
	meta["labels"].(map[string]any)[spareLabel] = "true"
	notes := meta["annotations"].(map[string]any)
	notes[kindMark], notes[kinMark] = w.mark, w.kin
	delete(notes, startedMark)
	delete(notes, agentMark)
	_, err = a.call(ctx, http.MethodPost, a.sandboxes(), sb, nil)
	return err
}

// takeSpare makes a ready spare of k the start's own, or, with none ready,
// one of its kin that still stands in for it, or answers none: it
// puts on it who it is for, its agent template, request, and stage, and a
// fresh shutdown time. The change names the spare's version, so two starts
// never take the same one. Each take makes a spare in its place.
func (a *AgentSandbox) takeSpare(ctx context.Context, f desk.BoxFor, k shape) *desk.Box {
	have, err := a.list(ctx, a.spareSelector())
	if err != nil {
		a.Log.Warn("spare sandboxes not read; starting one", "error", err)
		return nil
	}
	have = slices.DeleteFunc(have, func(s listed) bool {
		notes := s.Metadata.Annotations
		return !s.is("Ready") || s.is("Finished") || (notes[kindMark] != k.mark && notes[kinMark] != k.kin)
	})
	slices.SortStableFunc(have, func(x, y listed) int {
		return first(x.Metadata.Annotations[kindMark] == k.mark) - first(y.Metadata.Annotations[kindMark] == k.mark)
	})
	for _, s := range have {
		ip, err := a.ipOf(ctx, s.standing)
		if err != nil {
			continue
		}
		id := s.Metadata.Name
		now := a.clock()()
		took := map[string]any{
			"metadata": map[string]any{"resourceVersion": s.Metadata.ResourceVersion, "labels": map[string]any{spareLabel: nil},
				"annotations": map[string]any{"graft/request": f.Request, "graft/stage": f.Stage, agentMark: f.Template, startedMark: now.UTC().Format(time.RFC3339)}},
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
		a.Log.Info("sandbox taken ready", "sandbox", id, "stage", f.Stage, "template", k.template, "agent", f.Template)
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
