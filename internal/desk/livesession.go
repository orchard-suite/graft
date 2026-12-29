package desk

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/orchard-suite/graft/internal/annals"
	"github.com/orchard-suite/graft/internal/hub"
	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/store"
	"github.com/orchard-suite/graft/internal/vantage"
)

// A live session serves a person who is there, in the hub's own agent
// (ORC-0063): no sandbox, no agent of Graft's, and no evidence kept. The
// hub says a session opened. Graft takes that as a hint: it reads the
// session back from the hub with its own token, reads back each install
// the session names, and answers a secret. The hub's agent calls the
// session's tools on the gate with that secret, and each call is made as
// the person, the way a sandbox's is (GRF-2009). The session ends when the
// hub says its person left, or at its end, and the secret stops working.

const (
	// liveLives is how long a live session's secret works when the hub
	// never says its person left; liveTurnLives the same for the one turn a
	// person scheduled (ORC-0066).
	liveLives     = 12 * time.Hour
	liveTurnLives = time.Hour
)

// ErrNoLive is a secret that names no live session open now.
var ErrNoLive = errors.New("no live session is open under this secret")

// ErrLiveRefused is something asked of a live session that Graft does not
// do: the hub does not stand behind it as it says. Its text says why.
type ErrLiveRefused string

func (e ErrLiveRefused) Error() string { return string(e) }

// LiveOpened is what Graft answers the hub when a live session opens.
type LiveOpened struct {
	Session string `json:"session"`
	// Secret is what the hub's agent calls the gate with. Graft keeps only
	// its hash, so it is answered once.
	Secret string    `json:"secret"`
	Until  time.Time `json:"until"`
	// Grant says Graft holds the person's grant. Without one, a tool that
	// acts as the person is refused until the hub sends them through the
	// sign-in provider (GRF-5013).
	Grant bool `json:"grant"`
	// Tools are the session's tools, each named `<template>.<tool>`; a
	// tool a person's packs name is named by the template live.packs_as
	// names, whose identity it acts through (GRF-2017).
	Tools []ToolInfo `json:"tools"`
	// HubTools are the session's tools whose answer is the hub's alone,
	// named the same way: the hub calls them, and offers them to no agent.
	HubTools []string `json:"hub_tools"`
	// Skipped are the templates the hub named that the session does not
	// hold, each with why. The rest of the session stands.
	Skipped []LiveSkipped `json:"skipped"`
	// AllRisks says the whole set reads text from strangers, reaches
	// private data, and can act, so every tool that sends out waits for the
	// person's Send. HubWaits are the hub's own tools that do (ORC-0068).
	AllRisks bool     `json:"all_risks"`
	HubWaits []string `json:"hub_waits"`
	// MaxFile is the largest file, in bytes, the session's tools stream
	// each way (`/tools/{id}/file`).
	MaxFile int64 `json:"max_file"`
}

// LiveSkipped is one template a live session does not hold, and why.
type LiveSkipped struct {
	Template string `json:"template"`
	Why      string `json:"why"`
}

// LiveSender says sender is the one that may open, end, and answer the
// acts of live sessions on the events port: an open answers a secret, so
// only the hub may ask for one.
func (d *Desk) LiveSender(sender string) bool {
	return sender != "" && sender == d.cfg.LiveSender
}

// OpenLive opens the live session the hub says it started for person. The
// hub's word is a hint: the session is read back from the hub, and each
// template it names is held only while the install behind it names the
// person, is on, and serves a copy Graft runs or keeps. A template
// Graft cannot hold is skipped, with why. The three risks are checked on
// the whole set, the hub's own tools included (ORC-0068).
func (d *Desk) OpenLive(ctx context.Context, session, person string) (*LiveOpened, error) {
	person = strings.ToLower(strings.TrimSpace(person))
	switch {
	case !runIDPattern.MatchString(session):
		return nil, ErrLiveRefused("session is the hub's id for the live session")
	case !strings.Contains(person, "@"):
		return nil, ErrLiveRefused("person names who the session acts for, by sign-in address")
	}
	got, err := d.vantage.Live(ctx, session)
	if errors.Is(err, vantage.ErrNoLive) {
		return nil, ErrLiveRefused("the hub holds no live session " + session)
	}
	if err != nil {
		return nil, fmt.Errorf("read the live session back: %w", err)
	}
	switch {
	case !got.Open:
		return nil, ErrLiveRefused("the hub says live session " + session + " is over")
	case !strings.EqualFold(got.Person, person):
		return nil, ErrLiveRefused("the hub's live session " + session + " acts for someone else")
	}
	now := d.now().UTC()
	ls := store.LiveSession{ID: session, Person: person, Scheduled: got.Scheduled, Apps: got.Apps, Opened: now, Until: now.Add(liveLives)}
	if ls.Scheduled {
		ls.Until = now.Add(liveTurnLives)
	}
	out := &LiveOpened{Session: session, Until: ls.Until, Tools: []ToolInfo{}, HubTools: []string{}, Skipped: []LiveSkipped{}, HubWaits: []string{}, MaxFile: MaxFile}
	risks := program.Risks{Strangers: got.Hub.Risks.Strangers, Private: got.Hub.Risks.Private, Acts: got.Hub.Risks.Acts}
	for _, g := range got.Grants {
		if ls.Holds(g.Template) {
			continue
		}
		t, why, err := d.liveGrant(ctx, person, g)
		if err != nil {
			return nil, err
		}
		if why != "" {
			out.Skipped = append(out.Skipped, LiveSkipped{Template: g.Template, Why: why})
			continue
		}
		kept := store.LiveGrant{Template: t.Name, Version: t.Version, Mark: hub.Mark(t), Install: g.Install, Workspace: g.Workspace}
		if t.LivePersonal() {
			// The switch gives it, whatever install the hub named.
			kept.Install, kept.Workspace = "", ""
		}
		ls.Grants = append(ls.Grants, kept)
		risks.Strangers, risks.Private, risks.Acts = risks.Strangers || t.Risks.Strangers, risks.Private || t.Risks.Private, risks.Acts || t.Risks.Acts
	}
	if pt := d.openPacks(ctx, &ls); pt != nil {
		risks.Strangers, risks.Private = risks.Strangers || pt.Risks.Strangers, risks.Private || pt.Risks.Private
		for _, tool := range pt.Tools {
			risks.Acts = risks.Acts || tool.Changes || tool.SendsOut
		}
	}
	ls.AllRisks = risks.All()
	out.AllRisks = ls.AllRisks
	out.Tools = d.LiveTools(ctx, &ls).Tools
	out.HubTools = d.liveHubTools(ctx, &ls)
	if ls.AllRisks {
		for _, tool := range got.Hub.Tools {
			if tool.SendsOut {
				out.HubWaits = append(out.HubWaits, tool.ID)
			}
		}
	}
	if out.Grant, err = d.Holds(ctx, person); err != nil {
		return nil, err
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	out.Secret = hex.EncodeToString(b)
	if err := d.store.OpenLive(ctx, ls, HashSecret(out.Secret)); err != nil {
		return nil, err
	}
	d.log.Info("live session opened", "session", session, "templates", len(ls.Grants), "packTools", len(ls.Packs), "skipped", len(out.Skipped), "scheduled", ls.Scheduled, "allRisks", ls.AllRisks, "grant", out.Grant)
	d.annals.PostLive(ctx, session, person, d.liveStep(), annals.Step{Verb: "live.opened", Labels: map[string]string{
		"templates": liveTemplates(&ls), "pack_tools": strconv.Itoa(len(ls.Packs)), "scheduled": strconv.FormatBool(ls.Scheduled), "all_risks": strconv.FormatBool(ls.AllRisks)}})
	return out, nil
}

// openPacks puts on a live session the shelf tools its person's packs
// name, as Toolshed answers for their sessions, and is the template they
// are held on, or nil where it holds none (GRF-2017). The pack is the
// person's grant, so no switch or install stands behind it. A pack only
// adds: a tool a template of the session holds stays the template's. A
// Toolshed with no answer, now or kept, leaves the session its
// templates' tools alone, and never stops it opening.
func (d *Desk) openPacks(ctx context.Context, ls *store.LiveSession) *program.Template {
	if d.packs == nil {
		return nil
	}
	p, stale, err := d.packs.For(ctx, ls.Person)
	if err != nil {
		d.log.Warn("a live session opens with its templates' tools alone: Toolshed did not answer", "session", ls.ID, "error", err)
		return nil
	}
	shelf, _, _ := p.Loads()
	held := make([]program.Held, 0, len(shelf))
	for _, s := range shelf {
		if g := d.liveHolder(ctx, ls, s.Tool); g != "" {
			d.log.Info("a pack's shelf tool is its live template's already", "session", ls.ID, "tool", s.Tool, "template", g)
			continue
		}
		held = append(held, program.Held{Tool: s.Tool, Level: s.Level})
	}
	held, off := d.prog.HoldBack(held, ls.Apps)
	pt, more := d.prog.LivePacks(held)
	off = append(off, more...)
	for _, why := range off {
		d.log.Warn("a pack's shelf tool is left off a live session", "session", ls.ID, "why", why)
	}
	if pt == nil {
		return nil
	}
	for _, tool := range pt.Tools {
		ls.Packs = append(ls.Packs, store.LivePack{Tool: tool.ID, Level: tool.Level})
	}
	d.log.Info("live session holds its person's pack tools", "session", ls.ID, "as", pt.Name, "tools", len(ls.Packs), "packs", strings.Join(p.Names(), ","), "stale", stale)
	return pt
}

// liveHolder is the live template of the session that holds the tool,
// or nothing.
func (d *Desk) liveHolder(ctx context.Context, ls *store.LiveSession, tool string) string {
	for i := range ls.Grants {
		if t := d.liveCopy(ctx, &ls.Grants[i]); t != nil && t.Tool(tool) != nil {
			return t.Name
		}
	}
	return ""
}

// livePacks is the template a live session's pack tools are held on, as
// the shelf and live.packs_as stand now, or nil where it holds none.
func (d *Desk) livePacks(ls *store.LiveSession) *program.Template {
	if len(ls.Packs) == 0 {
		return nil
	}
	held := make([]program.Held, 0, len(ls.Packs))
	for _, p := range ls.Packs {
		held = append(held, program.Held{Tool: p.Tool, Level: p.Level})
	}
	pt, _ := d.prog.LivePacks(held)
	return pt
}

// liveCopy is the copy of a template a live session opened on: the one
// Graft runs, or the one it kept of the version the hub named, which
// serves while a newer one waits there (ORC-2008). Nil when Graft holds no
// such copy.
func (d *Desk) liveCopy(ctx context.Context, g *store.LiveGrant) *program.Template {
	t := d.prog.Template(g.Template)
	switch {
	case t == nil:
		return nil
	case t.Version == g.Version && (g.Mark == "" || g.Mark == hub.Mark(t)):
		if !t.Live() {
			return nil
		}
		return t
	case g.Mark == "":
		return nil
	}
	key := fmt.Sprintf("%s@%d#%s", g.Template, g.Version, g.Mark)
	if old, ok := d.liveKept.Load(key); ok {
		return old.(*program.Template)
	}
	old, err := d.keptCopy(ctx, g.Template, g.Version, g.Mark)
	if err != nil {
		d.log.Warn("the kept copy of a live template was not read", "template", g.Template, "version", g.Version, "error", err)
		return nil
	}
	if old == nil || !old.Live() {
		return nil
	}
	d.liveKept.Store(key, old)
	return old
}

// liveHeld is the copy of a template a live session opened on, with its
// tools held within what the hub's admins let its person's agent do.
func (d *Desk) liveHeld(ctx context.Context, ls *store.LiveSession, g *store.LiveGrant) *program.Template {
	t := d.liveCopy(ctx, g)
	if t == nil {
		return nil
	}
	t, _ = d.prog.HeldBack(t, ls.Apps)
	return t
}

// liveGrant is the copy of a template the hub named for a live session's
// person, or why the session does not hold it: the template runs live, the
// consent behind it is read back from the hub, and the copy the hub says
// runs is one Graft runs or keeps (ORC-2008). A workspace template's
// consent is the install that names the person; a personal template's is
// the organization's switch (ORC-0067).
func (d *Desk) liveGrant(ctx context.Context, person string, g vantage.LiveGrant) (*program.Template, string, error) {
	t := d.prog.Template(g.Template)
	switch {
	case t == nil:
		return nil, fmt.Sprintf("%s is not a template of %s", g.Template, d.prog.Name), nil
	case !t.Live():
		return nil, t.Name + " does not run live", nil
	case t.LivePersonal():
		return d.liveSwitch(ctx, person, t)
	case g.Install == "":
		return nil, "no install gives " + t.Name + " to the person", nil
	}
	in, err := d.vantage.Install(ctx, g.Install, person)
	if errors.Is(err, vantage.ErrNoInstall) {
		return nil, "the hub holds no install " + g.Install, nil
	}
	if err != nil {
		return nil, "", fmt.Errorf("read the install back: %w", err)
	}
	why := ""
	switch {
	case in.Template != t.Name:
		why = fmt.Sprintf("install %s is of %s, not %s", in.ID, in.Template, t.Name)
	case in.Workspace != g.Workspace:
		why = fmt.Sprintf("install %s is in %s, not %s", in.ID, in.Workspace, g.Workspace)
	case in.Mode != vantage.ModeLive:
		why = fmt.Sprintf("install %s is a %s job, not a live template", in.ID, in.Mode)
	case !in.On:
		why = t.Name + " is off in " + in.Workspace
	case in.Person == nil:
		why = fmt.Sprintf("install %s does not name the person", in.ID)
	case !in.Person.On:
		why = t.Name + " is off for the person"
	}
	if why != "" {
		return nil, why, nil
	}
	return d.liveServes(ctx, t, in.Serves, g.Version)
}

// liveSwitch is the copy of a personal template the organization's switch
// gives a person, or why it gives none: the switch is on, and the person
// is one it covers. The switch is every person's consent, so no person is
// asked one by one. A new version waits for the admin to switch it on, and
// the one switched on serves meanwhile.
func (d *Desk) liveSwitch(ctx context.Context, person string, t *program.Template) (*program.Template, string, error) {
	sw, err := d.vantage.Switch(ctx, t.Name, person)
	if errors.Is(err, vantage.ErrNoSwitch) {
		return nil, "the organization has not switched " + t.Name + " on", nil
	}
	if err != nil {
		return nil, "", fmt.Errorf("read the organization's switch back: %w", err)
	}
	switch {
	case !sw.On:
		return nil, t.Name + " is switched off for the organization", nil
	case !sw.Covers:
		return nil, "the person is not one of the organization that switched " + t.Name + " on", nil
	}
	return d.liveServes(ctx, t, sw.Serves, sw.Version)
}

// liveServes is the copy of a live template the hub says runs, at the
// version its consent names; 0 takes the one the hub says runs.
func (d *Desk) liveServes(ctx context.Context, t *program.Template, s *vantage.Served, version int) (*program.Template, string, error) {
	run, why, err := d.named(ctx, t, s)
	switch {
	case err != nil || why != "":
		return nil, why, err
	case !run.Live():
		return nil, fmt.Sprintf("version %d of %s did not run live", run.Version, t.Name), nil
	case version != 0 && version != run.Version:
		return nil, fmt.Sprintf("the hub names version %d of %s, and says version %d runs", version, t.Name, run.Version), nil
	}
	return run, "", nil
}

// liveTemplates are the templates a live session holds, as one label.
func liveTemplates(ls *store.LiveSession) string {
	keys := make([]string, 0, len(ls.Grants))
	for _, g := range ls.Grants {
		keys = append(keys, fmt.Sprintf("%s@%d", g.Template, g.Version))
	}
	return strings.Join(keys, ",")
}

// liveStep tells a live session's steps apart in Annals.
func (d *Desk) liveStep() string {
	return strconv.FormatInt(d.now().UnixNano(), 36) + store.NewID()[:6]
}

// LiveBySecret is the live session a secret serves, while it is open.
func (d *Desk) LiveBySecret(ctx context.Context, secret string) (*store.LiveSession, error) {
	if secret == "" {
		return nil, ErrNoLive
	}
	ls, err := d.store.LiveByHash(ctx, HashSecret(secret))
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrNoLive
	}
	return ls, err
}

// liveWaits says an act of the tool waits for the person's Send in this
// session: its template names it in waits_for, or the session's whole set
// has all three risks and the tool sends out (ORC-0068).
func liveWaits(ls *store.LiveSession, t *program.Template, tool *program.TemplateTool) bool {
	return t.ActWaits(tool) || (ls.AllRisks && tool.SendsOut)
}

// LiveTools lists a live session's tools: every tool of each template it
// holds, named `<template>.<tool>`, but one whose answer is the hub's
// alone, which the hub calls by name and no agent is offered; and each
// tool its person's packs name, named by the template whose identity it
// acts through (GRF-2017).
func (d *Desk) LiveTools(ctx context.Context, ls *store.LiveSession) ToolList {
	list := ToolList{Default: program.NonProduction, Tools: []ToolInfo{}}
	for i := range ls.Grants {
		t := d.liveHeld(ctx, ls, &ls.Grants[i])
		if t == nil {
			continue
		}
		for _, info := range templateTools(t).Tools {
			tool := t.Tool(info.ID)
			info.ID, info.Title, info.Waits = t.Name+"."+tool.ID, t.Name+"."+tool.ID, liveWaits(ls, t, tool)
			list.Tools = append(list.Tools, info)
		}
	}
	if pt := d.livePacks(ls); pt != nil {
		for _, info := range templateTools(pt).Tools {
			tool := pt.Tool(info.ID)
			info.ID, info.Title, info.Waits = pt.Name+"."+tool.ID, pt.Name+"."+tool.ID, liveWaits(ls, pt, tool)
			list.Tools = append(list.Tools, info)
		}
	}
	return list
}

// liveHubTools names a live session's tools whose answer is the hub's
// alone, `<template>.<tool>`, which LiveTools leaves out.
func (d *Desk) liveHubTools(ctx context.Context, ls *store.LiveSession) []string {
	ids := []string{}
	for i := range ls.Grants {
		t := d.liveHeld(ctx, ls, &ls.Grants[i])
		if t == nil {
			continue
		}
		for _, tool := range t.Tools {
			if tool.HubOnly {
				ids = append(ids, t.Name+"."+tool.ID)
			}
		}
	}
	return ids
}

// EndLive ends a live session: the hub says its person left, or its
// scheduled turn ended. It says whether the session was open.
func (d *Desk) EndLive(ctx context.Context, session string) (bool, error) {
	ls, err := d.store.Live(ctx, session)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return false, err
	}
	was, err := d.store.EndLive(ctx, session)
	if err != nil || !was || ls == nil {
		return was, err
	}
	d.log.Info("live session ended", "session", session, "scheduled", ls.Scheduled)
	d.annals.PostLive(ctx, session, ls.Person, d.liveStep(), annals.Step{Verb: "live.closed"})
	return true, nil
}

// runIDPattern is a run id as the hub gives one.
var runIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,199}$`)
