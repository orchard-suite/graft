package desk

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/orchard-suite/platformkit/v3/orrery"

	"github.com/orchard-suite/graft/internal/annals"
	"github.com/orchard-suite/graft/internal/hub"
	"github.com/orchard-suite/graft/internal/store"
)

// What the person who asked is told of a request that ended without a
// decision to go ahead (GRF-2008).
const (
	fixedWithdrawn = "You withdrew this request, so nothing more is done with it."
	fixedExpired   = "This stopped, and nobody answered within the time set, so it has ended. It can still be tried again from its ticket."
)

// pollStalled reads a request that waits for a retry: the retry run its
// agent asked, the lane's wait, and, when the sweep is due, its forge
// issue, where a person may have written a command. An item is read by the
// items' sweep (SweepItems).
func (d *Desk) pollStalled(ctx context.Context, r *store.Request) error {
	release, herr := d.lockRequest(ctx, r.ID)
	if herr != nil {
		return herr
	}
	defer release()
	r, err := d.store.Get(ctx, r.ID)
	if err != nil || r.State != store.StateStalled || r.Stall == nil {
		return err
	}
	if r.Stall.Ask != nil {
		run, err := d.hub.Run(ctx, r.Stall.Ask.Run)
		if err != nil {
			return fmt.Errorf("read the retry run: %w", err)
		}
		if run.State != orrery.RunAwaiting {
			return d.askDecided(ctx, r, run)
		}
	}
	lane, err := d.lane(r)
	if err != nil {
		return err
	}
	since := r.Stall.At
	if r.Stall.Ask != nil {
		since = r.Stall.Ask.At
	}
	if wait := lane.RetryWait(); d.now().Sub(since) >= wait {
		return d.expireStall(ctx, r, waitWords(wait))
	}
	d.mu.Lock()
	due := item(r) == "" && d.now().Sub(d.listened[r.ID]) >= listenEvery
	d.mu.Unlock()
	if !due {
		return nil
	}
	return d.listen(ctx, r)
}

// askDecided takes what a person made of the retry run an agent asked.
// Approved by someone who may retry the request, the stage runs again from
// what was kept; any other end ends the request declined.
func (d *Desk) askDecided(ctx context.Context, r *store.Request, run *hub.PlanRun) error {
	ask := r.Stall.Ask
	switch run.State {
	case orrery.RunQueued, orrery.RunRunning:
		ok := false
		if run.DecidedBy != "" {
			var err error
			if ok, err = d.mayRetry(ctx, r, run.DecidedBy); err != nil {
				return err
			}
		}
		if !ok {
			// Approved by nobody, or by someone who may not retry it: the run ends, and the request waits for a person.
			d.log.Warn("retry run approved by someone who may not retry the request; refused", "request", r.ID, "run", run.ID)
			if err := d.hub.Report(ctx, run.ID, orrery.ActionReport{State: orrery.RunFailed, Summary: "Graft refused this decision: only the person who asked, or one of the approvers, lets it try again.", Link: d.requestURL(r)}); err != nil {
				return fmt.Errorf("end the refused retry run: %w", err)
			}
			r.Stall.Ask = nil
			d.note(ctx, r, r.State, "the retry run's decision was refused: nobody who may retry the request approved it")
			return d.save(ctx, r)
		}
		if err := d.hub.Report(ctx, run.ID, orrery.ActionReport{State: orrery.RunSucceeded, Summary: "Graft tries again.", Link: d.requestURL(r)}); err != nil {
			return fmt.Errorf("end the approved retry run: %w", err)
		}
		d.log.Info("retry run approved; the stage runs again", "request", r.ID, "run", run.ID, "ask", ask.N)
		d.record(ctx, r, fmt.Sprintf("%s approved retry %d in the hub", run.DecidedBy, ask.N)+noted(run.Note), annals.Step{Verb: "request.retry_decided", Labels: map[string]string{"decision": "approved", "ask": fmt.Sprint(ask.N)}})
		return d.rerun(ctx, r, r.Stall, run.DecidedBy, "the hub", io.Discard)
	default:
		r.Stall.Ask = nil
		why := "the retry run ended " + run.State
		if run.State == orrery.RunDeclined {
			why = fmt.Sprintf("%s declined retry %d", run.DecidedBy, ask.N) + noted(run.Note)
		}
		d.log.Info("retry run not approved; the request ends declined", "request", r.ID, "run", run.ID, "state", run.State)
		d.comment(ctx, r, io.Discard, fmt.Sprintf("**This request has ended.** %s, so Graft does not try again.", sentence(why)))
		d.note(ctx, r, r.State, why)
		d.end(ctx, r, store.StateDeclined, declinedWith(run.Note), annals.Step{Verb: "request.declined", Outcome: annals.Refused,
			Reason: "its retry run ended " + run.State, Labels: map[string]string{"ask": fmt.Sprint(ask.N)}})
		return nil
	}
}

// expireStall ends a stall, or a retry run, that nobody answered within its
// lane's wait: declined, its waiting run withdrawn, and the ticket says why
// and how to ask again. A person may still retry it.
func (d *Desk) expireStall(ctx context.Context, r *store.Request, wait string) error {
	if err := d.endAsk(ctx, r, "nobody answered it in time"); err != nil {
		return err
	}
	r.Stall.Expired = true
	d.log.Info("stall nobody answered; the request ends declined", "request", r.ID, "lane", r.Lane, "wait", wait)
	d.comment(ctx, r, io.Discard, fmt.Sprintf("**Nobody answered within %s, so this request has ended.** It stopped while %s: %s.\n\nTo ask again, the person who asked or one of the plan's approvers comments `%s` here%s.",
		wait, stageWords[r.Stall.Stage], sentence(r.Stall.Cause), RetryCommand, d.onThePage(r)))
	d.end(ctx, r, store.StateDeclined, fixedExpired, annals.Step{Verb: "request.expired", Outcome: annals.Refused, Reason: "nobody answered the stall within " + wait})
	return nil
}

// onThePage says where on Graft's page a person acts on the request, for
// the end of a sentence.
func (d *Desk) onThePage(r *store.Request) string {
	if u := d.requestURL(r); u != "" {
		return fmt.Sprintf(", or presses **Retry** on [the request in Graft](%s)", u)
	}
	return ""
}

// endAsk withdraws the retry run an agent asked, while it still waits in
// the hub, and forgets it.
func (d *Desk) endAsk(ctx context.Context, r *store.Request, why string) error {
	if r.Stall == nil || r.Stall.Ask == nil {
		return nil
	}
	if err := d.withdrawRun(ctx, r.Stall.Ask.Run, why); err != nil {
		return err
	}
	r.Stall.Ask = nil
	return nil
}

// withdrawRun withdraws a run that still waits in the hub. A run that no
// longer waits is left as it is.
func (d *Desk) withdrawRun(ctx context.Context, id, why string) error {
	run, err := d.hub.Run(ctx, id)
	if err != nil {
		return fmt.Errorf("read run %s: %w", id, err)
	}
	if run.State != orrery.RunAwaiting {
		d.log.Debug("run not withdrawn: it no longer waits", "run", id, "state", run.State)
		return nil
	}
	if err := d.hub.Withdraw(ctx, id, why); err != nil {
		return fmt.Errorf("withdraw run %s: %w", id, err)
	}
	d.log.Info("run withdrawn in the hub", "run", id)
	return nil
}

// withdrawable says the person who asked may withdraw the request now: it
// waits for someone or for its turn, and its change does not wait for
// review.
func withdrawable(r *store.Request) error {
	switch {
	case store.Ended(r.State):
		return ErrNothingToWithdraw
	case r.State == store.StateHolding, r.State == store.StateQueued, r.State == store.StateAwaitingPlan, r.State == store.StateStalled:
		return nil
	}
	return ErrBusy
}

// MayWithdraw says the person may withdraw the request now: for the page to
// offer it.
func (d *Desk) MayWithdraw(r *store.Request, person string) bool {
	return strings.EqualFold(person, r.Person) && withdrawable(r) == nil
}

// Withdraw ends a request for the person who asked, declined (GRF-2008).
func (d *Desk) Withdraw(ctx context.Context, id, by, via string) (*store.Request, error) {
	release, herr := d.lockRequest(ctx, id)
	if herr != nil {
		return nil, herr
	}
	defer release()
	r, err := d.store.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := d.withdraw(ctx, r, by, via, io.Discard); err != nil {
		return nil, err
	}
	return r, nil
}

// withdraw checks who asks, withdraws every run of the request that waits
// in the hub, says so on the ticket, and ends the request declined. A plan
// run that was approved and stays live ends failed with the request.
func (d *Desk) withdraw(ctx context.Context, r *store.Request, by, via string, log io.Writer) error {
	if !strings.EqualFold(by, r.Person) {
		d.log.Info("withdraw refused: not the person who asked", "request", r.ID)
		return ErrMayNotWithdraw
	}
	if err := withdrawable(r); err != nil {
		d.log.Info("withdraw refused", "request", r.ID, "state", r.State, "why", err.Error())
		return err
	}
	const why = "the person who asked withdrew the request"
	if err := d.endAsk(ctx, r, why); err != nil {
		return err
	}
	if r.Run != "" {
		run, err := d.hub.Run(ctx, r.Run)
		if err != nil {
			return fmt.Errorf("read the plan's run: %w", err)
		}
		if run.State == orrery.RunAwaiting {
			if err := d.hub.Withdraw(ctx, r.Run, why); err != nil {
				return fmt.Errorf("withdraw the plan's run: %w", err)
			}
			d.log.Info("plan run withdrawn in the hub", "request", r.ID, "run", r.Run)
			r.Run = ""
		}
	}
	d.log.Info("request withdrawn by the person who asked", "request", r.ID, "from", r.State, "via", via)
	d.comment(ctx, r, log, fmt.Sprintf("**%s withdrew this request.** It ends declined, and nothing more is built. Any run of it that waited in the hub is withdrawn. To ask again, send a new request.", by))
	d.note(ctx, r, r.State, fmt.Sprintf("withdrawn by %s, on %s", by, via))
	d.end(ctx, r, store.StateDeclined, fixedWithdrawn, annals.Step{Verb: "request.withdrawn", Outcome: annals.Refused, Reason: "the person who asked withdrew it", Labels: map[string]string{"via": via}})
	return nil
}
