package desk

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/orchard-suite/graft/internal/store"
	"github.com/orchard-suite/graft/internal/vantage"
)

// Graft holds a request's item while it works it, and lets it go while the
// request waits on a person or has ended (GRF-5007). It moves the item
// through its kind's own states by their classes, so any work kind serves:
// in progress while a stage runs, waiting on a question while a person
// must act, done once released, and parked once it ended without a change.

// claimFor is how long a claim lasts; Graft renews it while a stage runs,
// every claimEvery.
const (
	claimFor   = 60
	claimEvery = 15 * time.Minute
)

// kindOf is a work kind's lifecycle, read from the hub once, through the
// agent that works the request's item.
func (d *Desk) kindOf(ctx context.Context, r *store.Request, prefix string) (vantage.Kind, error) {
	d.mu.Lock()
	k, ok := d.kinds[prefix]
	d.mu.Unlock()
	if ok {
		return k, nil
	}
	k, err := d.tracker(r).Kind(ctx, prefix)
	if err != nil {
		return vantage.Kind{}, err
	}
	d.mu.Lock()
	d.kinds[prefix] = k
	d.mu.Unlock()
	return k, nil
}

// item is the request's item, or empty for a request with none.
func item(r *store.Request) string {
	if r.Ticket == nil {
		return ""
	}
	return r.Ticket.Item
}

// working moves the request's item where work goes on, and claims it for
// the stage about to run. It moves first: an item that waits on a question
// has no work to claim until it is back at work. An item is a view of the
// request: what the hub refuses is logged and stops nothing.
func (d *Desk) working(ctx context.Context, r *store.Request, stage string) {
	key := item(r)
	if key == "" {
		return
	}
	ctx = context.WithoutCancel(ctx)
	if err := d.moveItem(ctx, r, working, "Graft is "+doing(stage)+"."); err != nil {
		d.log.Warn("item not moved to work", "request", r.ID, "item", key, "error", err)
	}
	d.claimItem(ctx, r, key)
	r.Ticket.Asked = ""
}

// claimItem claims the item for the agent that works it, or renews its claim.
func (d *Desk) claimItem(ctx context.Context, r *store.Request, key string) {
	if err := d.tracker(r).Claim(ctx, key, claimFor); err != nil {
		d.log.Warn("item not claimed", "request", r.ID, "item", key, "error", err)
		return
	}
	d.markClaimed(r.ID)
}

// renew keeps Graft's claim on an item while a stage runs long.
func (d *Desk) renew(ctx context.Context, r *store.Request, key string) {
	d.mu.Lock()
	due := d.now().Sub(d.claimed[r.ID]) >= claimEvery
	d.mu.Unlock()
	if !due || key == "" {
		return
	}
	d.claimItem(ctx, r, key)
}

func (d *Desk) markClaimed(id string) {
	d.mu.Lock()
	d.claimed[id] = d.now()
	d.mu.Unlock()
}

// settleItem leaves the request's item where the request now stands: asked on
// while it waits for a person, done once released, parked once it ended
// with no change, and let go of in each.
func (d *Desk) settleItem(ctx context.Context, r *store.Request) {
	key := item(r)
	if key == "" || store.Working(r.State) {
		return
	}
	ctx = context.WithoutCancel(ctx)
	asked := r.Ticket.Asked
	var err error
	switch r.State {
	case store.StateHolding:
		// An incident holds it; the incident desk has the people.
	case store.StateQueued:
		// It waits its turn; its ticket says why, and nobody is asked.
	case store.StateReleased, store.StateAnswered, store.StateAccepted:
		// Only the holder finishes an item; a claim that lapsed is taken again.
		d.claimItem(ctx, r, key)
		if r.State == store.StateReleased {
			d.tickItem(ctx, r, key)
		}
		err = d.moveItem(ctx, r, class(vantage.Done), d.endNote(r))
	case store.StateDeclined:
		if Retryable(r) != nil {
			// Nobody answered its stall, and a person may still retry it.
			err = d.askItem(ctx, r, d.question(r))
			break
		}
		err = d.moveItem(ctx, r, class(vantage.Parked), d.endNote(r))
	default:
		err = d.askItem(ctx, r, d.question(r))
	}
	if err != nil {
		d.log.Warn("item not settled", "request", r.ID, "item", key, "state", r.State, "error", err)
	}
	if err := d.tracker(r).Release(ctx, key); err != nil {
		d.log.Debug("item not released", "request", r.ID, "item", key, "error", err)
	}
	d.mu.Lock()
	delete(d.claimed, r.ID)
	d.mu.Unlock()
	if r.Ticket.Asked != asked {
		// Only what the item was asked changed; a request someone moved
		// meanwhile is theirs.
		switch err := d.store.SaveIf(ctx, r, r.State); {
		case err == nil:
			d.show(ctx, r)
		case !errors.Is(err, store.ErrConflict):
			d.log.Error("request not saved", "request", r.ID, "error", err)
		}
	}
}

// options are the answers the item's question offers, where the choices
// are known: a work run's act to allow, its result to accept, a run that
// stopped or did not finish to try again, and the run to withdraw (VAN-3065). Words still answer any question. A plan is
// decided in the hub, never on its item, so its question offers none.
func (d *Desk) options(r *store.Request) []string {
	w := r.Work
	if w == nil || store.Ended(r.State) || w.Consent {
		return nil
	}
	if r.State == store.StateStalled {
		return []string{pickRetry, pickWithdraw}
	}
	if r.State != store.StateAwaitingAcceptance {
		return nil
	}
	if acts := pendingActs(w); len(acts) > 0 {
		return []string{fmt.Sprintf(pickAllow, acts[0].N), pickWithdraw}
	}
	if acceptable(w) {
		return []string{pickAccept, pickWithdraw}
	}
	return []string{pickRetry, pickWithdraw}
}

// question is what the item asks a person while the request waits on one.
func (d *Desk) question(r *store.Request) string {
	if r.Work != nil && !store.Ended(r.State) {
		return d.workQuestion(r)
	}
	var b strings.Builder
	switch r.State {
	case store.StateAwaitingPlan:
		fmt.Fprintf(&b, "Round %d of the plan waits for its decision.", r.PlanRound)
		if r.RunURL != "" {
			fmt.Fprintf(&b, " Decide it in the hub: %s.", r.RunURL)
		}
		b.WriteString(" A note here from one of its approvers plans the next round.")
	case store.StateAwaitingReview:
		b.WriteString("The change waits for its review on the forge.")
		if r.PR != nil {
			fmt.Fprintf(&b, " Review it: %s.", r.PR.URL)
		}
	case store.StateStalled:
		what, cause := "working on it", ""
		if r.Stall != nil {
			what, cause = doing(r.Stall.Stage), ": "+sentence(r.Stall.Cause)
		}
		fmt.Fprintf(&b, "Graft stopped while %s%s. Retry, refine, or withdraw its run here, or note `%s` to try again, or `%s` to end the request.", what, cause, RetryCommand, WithdrawCommand)
	case store.StateDeclined:
		fmt.Fprintf(&b, "Nobody answered while Graft waited, so the request ended. Note `%s` here to try again.", RetryCommand)
	default:
		fmt.Fprintf(&b, "Graft ended this request as %s, and it needs a person.", r.State)
		if a := firstLine(r.Answer); a != "" {
			b.WriteString(" " + clip(a, 600))
		}
	}
	if u := d.requestURL(r); u != "" {
		fmt.Fprintf(&b, " The request in Graft: %s", u)
	}
	return b.String()
}

// endNote is the note an item ends with.
func (d *Desk) endNote(r *store.Request) string {
	switch r.State {
	case store.StateReleased:
		if r.Commit != "" {
			return "Released: " + d.forge.CommitURL(r.Repo, r.Commit)
		}
		return "Released."
	case store.StateDeclined:
		return "Graft ended this request declined."
	case store.StateAccepted:
		return "Accepted by " + r.Work.AcceptedBy + "."
	}
	return "Graft answered this request: " + clip(firstLine(r.Answer), 600)
}

// askItem asks on the item, once for each question: from where work goes
// on, into the state its kind waits in, with the answers it offers. An item
// that already waits takes a new question with none as a note.
func (d *Desk) askItem(ctx context.Context, r *store.Request, question string) error {
	key := r.Ticket.Item
	if r.Ticket.Asked == question {
		return nil
	}
	k, err := d.kindOf(ctx, r, prefixOf(key))
	if err != nil {
		return err
	}
	at, _, err := d.tracker(r).State(ctx, key)
	if err != nil {
		return err
	}
	options := d.options(r)
	if s := k.StateOf(at); s != nil && s.Waits && len(options) == 0 {
		err = d.tracker(r).Note(ctx, key, question)
	} else {
		if err := d.moveItem(ctx, r, working, "Graft needs a person."); err != nil {
			return err
		}
		err = d.tracker(r).Ask(ctx, key, question, options)
	}
	if err != nil {
		return err
	}
	r.Ticket.Asked = question
	return nil
}

// working fits a state where work goes on and nobody is asked.
func working(s vantage.State) bool { return s.Class == vantage.InProgress && !s.Waits }

// class fits a state of one class where nobody is asked: a kind may draw
// the state that waits on a question as parked.
func class(c string) func(vantage.State) bool {
	return func(s vantage.State) bool { return s.Class == c && !s.Waits }
}

// moveItem moves the item toward a state that fits want, each move with
// note, by the moves the hub opens to Graft at each step: it judges who
// may make each and what each needs. Graft carries a plan's approval to
// the item only once the plan may go ahead. Where the next move is not
// Graft's, such as the hub's proof or the plan's approval, the item stays
// where it got to and the log says who it waits on.
func (d *Desk) moveItem(ctx context.Context, r *store.Request, want func(vantage.State) bool, note string) error {
	key := r.Ticket.Item
	k, err := d.kindOf(ctx, r, prefixOf(key))
	if err != nil {
		return err
	}
	at, _, err := d.tracker(r).State(ctx, key)
	if err != nil {
		return err
	}
	for range k.States {
		if s := k.StateOf(at); s != nil && want(*s) {
			return nil
		}
		open, err := d.tracker(r).Moves(ctx, key)
		if err != nil {
			return err
		}
		tries, held := k.Toward(at, want, open, planCleared(r))
		if len(tries) == 0 {
			if held != "" {
				d.log.Info("item waits on its next move", "request", r.ID, "item", key, "state", at, "on", held)
				return nil
			}
			return fmt.Errorf("%s opens Graft no move from %s toward the state it wants (open: %s)", key, at, openTo(open))
		}
		var refused error
		for _, m := range tries {
			if refused = d.tracker(r).Move(ctx, key, m.To, note); refused == nil {
				at = m.To
				break
			}
		}
		if refused != nil {
			return refused
		}
	}
	return nil
}

// planCleared says the request's plan may go ahead: approved, or let
// through by the hub's rule, so its build has begun.
func planCleared(r *store.Request) bool {
	if r.Decision == store.DecisionApproved {
		return true
	}
	switch r.State {
	case store.StateBuilding, store.StateLanding, store.StateWatching, store.StateReleased:
		return true
	}
	return false
}

// openTo names the states the hub's open moves lead to.
func openTo(open []vantage.Open) string {
	if len(open) == 0 {
		return "none"
	}
	to := make([]string, len(open))
	for i, o := range open {
		to[i] = o.To
	}
	return strings.Join(to, ", ")
}

// prefixOf is the kind an item key is of.
func prefixOf(key string) string {
	p, _, _ := strings.Cut(key, "-")
	return p
}

// fileItem files the request's item in its repository's work kind, before
// any change: what was asked, the request in Graft, and the plan when
// there is one.
func (d *Desk) fileItem(ctx context.Context, r *store.Request, log io.Writer) error {
	repo, err := d.repo(r)
	if err != nil {
		return err
	}
	kind, err := d.workKind(ctx, repo)
	if err != nil {
		return err
	}
	// The person who asked answers for the item (GRF-5018); one the hub
	// cannot name as its owner leaves it to the hub's own default.
	f := vantage.Filing{Title: clip(d.title(r), 200), Body: d.ticketBody(ctx, r, r.PlanRound+1), Owner: r.Person, Labels: d.planLabels(ctx, r, kind)}
	it, err := d.vantage.File(ctx, kind, r.ID, f)
	var refused *vantage.Error
	if errors.As(err, &refused) && refused.Status/100 == 4 && f.Owner != "" {
		d.log.Warn("item filed with no owner: the hub refused the request's person", "request", r.ID, "person", r.Person, "error", err)
		f.Owner = ""
		it, err = d.vantage.File(ctx, kind, r.ID, f)
	}
	if err != nil {
		return fmt.Errorf("file the request's item in %s: %w", kind, err)
	}
	r.Ticket = &store.Ticket{Item: it.Key, URL: it.URL}
	// What people say on the item is read from after it was filed.
	if _, version, err := d.vantage.State(ctx, it.Key); err == nil {
		r.Seen = version
	} else {
		d.log.Warn("item's version not read; its notes are read from its start", "request", r.ID, "item", it.Key, "error", err)
	}
	fmt.Fprintf(log, "item %s\n", it.URL)
	return nil
}

// itemsMark names the items' sweep's mark on the hub's change feed.
const itemsMark = "vantage"

// SweepItems reads what changed on the program's work kinds since the
// sweep last read them, and hands it to Hear: each item handed to Graft's
// agent, each note a person wrote to a run working one, and each item a
// person wrote on, answered, attached a file to, or acted on a run of. The
// hub never calls Graft (GRF-5007). The mark moves only once every change
// it found was heard, so none is passed over.
func (d *Desk) SweepItems(ctx context.Context) {
	d.sweepFeed(ctx, itemsMark, "", d.vantage, d.workKinds(ctx))
	// Each template's agent reads the feed of the workspace its token is
	// pinned to, for the kinds the template is offered on (GRF-5009).
	for _, t := range d.prog.Agents {
		if tr, ok := d.agents[t.Name]; ok {
			d.sweepFeed(ctx, itemsMark+":"+t.Name, t.Name, tr, t.Offered.Kinds)
		}
	}
}

// sweepFeed reads one agent's feed after its mark and hands what it holds
// to Hear, the seam a broker's events reach too. The mark moves only once
// Hear acted on all of it.
func (d *Desk) sweepFeed(ctx context.Context, markName, template string, tr vantage.Tracker, kinds []string) {
	if len(kinds) == 0 {
		return
	}
	mark, err := d.store.Mark(ctx, markName)
	if err != nil {
		d.log.Error("items' mark not read", "mark", markName, "error", err)
		return
	}
	from := mark
	var all []vantage.Change
	for range 100 {
		changes, next, err := tr.Changes(ctx, mark, kinds)
		if err != nil {
			d.log.Warn("items' changes not read", "mark", markName, "error", err)
			return
		}
		all = append(all, changes...)
		if len(changes) == 0 || next <= mark {
			break
		}
		mark = next
	}
	if err := d.Hear(ctx, template, all); err != nil {
		return
	}
	if mark != from {
		if err := d.store.SetMark(ctx, markName, mark); err != nil {
			d.log.Error("items' mark not kept", "mark", markName, "error", err)
		}
	}
}

// workKinds are the work kinds of the program's repositories, and those it
// takes handed items from, each once.
func (d *Desk) workKinds(ctx context.Context) []string {
	seen := map[string]bool{}
	var out []string
	for _, it := range d.prog.Items {
		if !seen[it.Kind] {
			seen[it.Kind] = true
			out = append(out, it.Kind)
		}
	}
	for i := range d.prog.Repositories {
		kind, err := d.workKind(ctx, &d.prog.Repositories[i])
		if err != nil {
			d.log.Warn("work kind not read", "repo", d.prog.Repositories[i].Path, "error", err)
			continue
		}
		if !seen[kind] {
			seen[kind] = true
			out = append(out, kind)
		}
	}
	return out
}

// tickItem ticks each line of a released request's Done when with what its
// last build proved it by: the test, the screenshots, or an approver's
// waiver, else the commit that landed it (GRF-5018).
func (d *Desk) tickItem(ctx context.Context, r *store.Request, key string) {
	lines := heldCriteria(r)
	if len(lines) == 0 {
		return
	}
	runs, err := d.store.Runs(ctx, r.ID)
	if err != nil {
		d.log.Warn("item not ticked: its runs were not read", "request", r.ID, "item", key, "error", err)
		return
	}
	var build *store.Run
	for i := range runs {
		if runs[i].Kind == store.RunBuild {
			build = &runs[i]
		}
	}
	for n := 1; n <= len(lines); n++ {
		p := proofOf(build, r, n)
		if p == (vantage.Proof{}) {
			continue
		}
		if err := d.tracker(r).Tick(ctx, key, n, p); err != nil {
			d.log.Warn("item line not ticked", "request", r.ID, "item", key, "line", n, "error", err)
		}
	}
}

// proofOf is what proved line n of the request's Done when, or nothing.
func proofOf(build *store.Run, r *store.Request, n int) vantage.Proof {
	if build != nil {
		for _, p := range build.Proofs {
			switch {
			case p.Criterion != n:
			case p.Test != "":
				return vantage.Proof{Check: clip("test: "+p.Test, 500)}
			case len(p.Shots) > 0:
				return vantage.Proof{Check: clip("screenshots on the item: "+strings.Join(p.Shots, ", "), 500)}
			}
		}
		if w := waiverOf(build, n); w != nil {
			return vantage.Proof{Note: clip(fmt.Sprintf("waived by %s: %s", w.By, w.Why), 500)}
		}
	}
	if r.Commit != "" && r.Repo != "" {
		return vantage.Proof{Commit: r.Repo + "@" + r.Commit}
	}
	return vantage.Proof{}
}
