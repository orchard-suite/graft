package desk

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/store"
	"github.com/orchard-suite/graft/internal/vantage"
)

// A conversation on the shared host runs on the copy that leads, and its
// sandbox's calls reach the gate on whichever copy answers them. So the
// gate reads what it lends a conversation from the store, where the
// leader keeps it while the conversation's session runs, never from the
// leader's memory: any copy answers any call, and the gate keeps
// answering while the lead moves (GRF-1005).

// gateView is what the gate lends one conversation.
type gateView struct {
	id, person string
	// template is the agent template as its session holds it, with its
	// person's packs; nil for none.
	template *program.Template
	// job is the install's run it is; nil for a person's own.
	job *store.Job
	// web is the web it may read, nil for none of the hub's.
	web *store.Web
	// sprout says it holds Sprout's own tools.
	sprout bool
}

// webOf is the web the hub lets a person's conversation read; nil for a
// job's, whose template says.
func webOf(got vantage.Shared) *store.Web {
	if got.Web == nil || jobOf(got) != nil {
		return nil
	}
	return &store.Web{On: got.Web.On, Allow: got.Web.Allow, Block: got.Web.Block}
}

// keepGateView keeps what the gate lends h, whose session's secret hashes
// to session.
func (d *Desk) keepGateView(ctx context.Context, h *hosted, session string) error {
	d.mu.Lock()
	v := store.Hosted{ID: h.id, Session: session, Person: h.person, Job: h.job, Web: h.web, Sprout: h.sprout}
	t := h.template
	d.mu.Unlock()
	if t != nil {
		raw, err := json.Marshal(t)
		if err != nil {
			return err
		}
		v.Template = raw
	}
	return d.store.HostConversation(ctx, v)
}

// gateViewOf is what the gate lends the conversation open now; ErrNoHandle
// for one whose session does not run.
func (d *Desk) gateViewOf(ctx context.Context, conversation string) (*gateView, error) {
	h, err := d.store.HostedConversation(ctx, conversation)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrNoHandle
	}
	if err != nil {
		return nil, err
	}
	v := &gateView{id: h.ID, person: h.Person, job: h.Job, web: h.Web, sprout: h.Sprout}
	if h.Template != nil {
		v.template = &program.Template{}
		if err := json.Unmarshal(h.Template, v.template); err != nil {
			return nil, err
		}
	}
	return v, nil
}

// holdAddresses keeps the web addresses a conversation now holds, which
// its public tool may fetch (GRF-2015).
func (d *Desk) holdAddresses(ctx context.Context, conversation string, raw []string) {
	keys := make([]string, 0, len(raw))
	for _, a := range raw {
		if k, ok := addressKey(a); ok {
			keys = append(keys, k)
		}
	}
	if err := d.store.HoldAddresses(context.WithoutCancel(ctx), conversation, keys, ledgerSize); err != nil {
		d.log.Warn("web addresses a conversation holds not kept", "conversation", conversation, "error", err)
	}
}

// holdsAddress says a conversation holds a web address.
func (d *Desk) holdsAddress(ctx context.Context, conversation, raw string) bool {
	k, ok := addressKey(raw)
	if !ok {
		return false
	}
	held, err := d.store.HoldsAddress(ctx, conversation, k)
	if err != nil {
		d.log.Warn("web addresses a conversation holds not read", "conversation", conversation, "error", err)
	}
	return held
}
