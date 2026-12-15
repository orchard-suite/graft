package desk

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/store"
	"github.com/orchard-suite/graft/internal/vantage"
)

// A run on an item is reported there as it goes (VAN-3065): its start, each
// step, and its end, in the suite's one run shape (ORC-4007). The item keeps
// them in place of a note a run, and a person watches the run step by step,
// writes to it, and retries, refines, or withdraws one that failed. A forge
// issue still takes one comment a run, edited in place (GRF-6003).

// runtimeName is the runtime Graft reports its runs as.
const runtimeName = "graft"

// runID names a run on the hub: its request and its number.
func runID(request string, n int) string { return request + "." + strconv.Itoa(n) }

// reportLive puts on the item what it does not hold yet of the run: its
// start, each step since, and its end once the run has one. Each event is
// keyed by the run and its place, so an event sent again, after a restart
// or a refusal, lands once. The caller holds the run's lock. It says
// whether the item holds the run as it is.
func (d *Desk) reportLive(ctx context.Context, lv *live) bool {
	key := lv.ticket.Item
	tr := d.trackerOf(lv.template)
	id := runID(lv.request, lv.run.N)
	if lv.run.On == "" {
		// The hub takes a run's events only while it is the item's newest:
		// an earlier run's end goes first, or it never can.
		if r, err := d.store.Get(ctx, lv.request); err != nil || !d.catchUp(ctx, r, lv.run.N) {
			return false
		}
		if err := tr.Report(ctx, key, id+":started", d.startOf(lv)); err != nil {
			d.log.Warn("run's start not reported on its item", "request", lv.request, "run", lv.run.N, "item", key, "error", err)
			return false
		}
		lv.run.On = key
		lv.run.Note = &store.RunNote{URL: lv.ticket.URL}
		d.log.Info("run reported on its item", "request", lv.request, "run", lv.run.N, "kind", lv.run.Kind, "item", key)
	}
	for lv.run.Stepped < len(lv.run.Steps) {
		i := lv.run.Stepped
		if err := tr.Report(ctx, key, id+":step:"+strconv.Itoa(i), stepOf(id, lv.run.Steps[i])); refused(err) {
			d.log.Error("run's step refused by the hub, and passed over", "request", lv.request, "run", lv.run.N, "step", i, "error", err)
		} else if err != nil {
			d.log.Warn("run's step not reported on its item", "request", lv.request, "run", lv.run.N, "step", i, "error", err)
			return false
		}
		lv.run.Stepped++
	}
	if lv.end != nil && !lv.run.Reported {
		if err := fitEnd(ctx, tr, key, id, lv.end); err != nil {
			d.log.Warn("run's whole account not kept on its item", "request", lv.request, "run", lv.run.N, "error", err)
			return false
		}
		switch err := tr.Report(ctx, key, id+":ended", *lv.end); {
		case refused(err):
			d.log.Error("run's end refused by the hub, and passed over", "request", lv.request, "run", lv.run.N, "error", err)
		case err != nil:
			d.log.Warn("run's end not reported on its item", "request", lv.request, "run", lv.run.N, "error", err)
			return false
		default:
			d.log.Info("run's end reported on its item", "request", lv.request, "run", lv.run.N, "outcome", lv.end.Outcome)
		}
		lv.run.Reported = true
	}
	return true
}

// refused says the hub turned an event down for its shape, or for a run
// that is no longer the item's newest: sent again as it is, it is turned
// down again, so it must not hold back the run's later events.
func refused(err error) bool {
	var e *vantage.Error
	return errors.As(err, &e) && (e.Status == http.StatusBadRequest || e.Status == http.StatusConflict || e.Status == http.StatusUnprocessableEntity)
}

// owedFor is how far back Graft looks for a run whose end never reached
// its item.
const owedFor = 7 * 24 * time.Hour

// CatchUpRuns sends each item the end of a run that ended without it: the
// hub was down as it ended, or Graft stopped. Without it the item shows the
// run working for ever.
func (d *Desk) CatchUpRuns(ctx context.Context) {
	ids, err := d.store.RunsOwed(ctx, d.now().Add(-owedFor))
	if err != nil {
		d.log.Warn("runs owed to their items not read", "error", err)
		return
	}
	for _, id := range ids {
		if r, err := d.store.Get(ctx, id); err != nil {
			d.log.Warn("request of a run owed to its item not read", "request", id, "error", err)
		} else {
			d.catchUp(ctx, r, math.MaxInt)
		}
	}
}

// catchUp sends the item of each ended run numbered under before what it
// lacks of it, oldest first, and says whether every one is there now.
func (d *Desk) catchUp(ctx context.Context, r *store.Request, before int) bool {
	runs, err := d.store.Runs(ctx, r.ID)
	if err != nil {
		d.log.Warn("runs owed to their item not read", "request", r.ID, "error", err)
		return false
	}
	for _, run := range runs {
		if run.N >= before || !run.Owed() {
			continue
		}
		lv := &live{request: r.ID, repo: r.Repo, template: templateOf(r), lane: r.Lane, run: run, ticket: &store.Ticket{Item: run.On}}
		d.runEnd(r, lv)
		lv.mu.Lock()
		ok := d.reportLive(ctx, lv)
		d.keepRun(ctx, lv)
		lv.mu.Unlock()
		if !ok {
			return false
		}
	}
	return true
}

// fitEnd keeps a run's end within what the hub takes: a summary longer than
// the hub's runs carry goes on the item as a file, and the summary keeps its
// start and names the file. The end is changed in place, so a report sent
// again does not keep the file twice.
func fitEnd(ctx context.Context, tr vantage.Tracker, key, id string, e *vantage.RunEvent) error {
	if len(e.Summary) <= vantage.RunTextMax {
		return nil
	}
	name := strings.NewReplacer(":", "-", ".", "-").Replace(id) + "-account.md"
	address, err := tr.Attach(ctx, key, name, "text/markdown", []byte(e.Summary), vantage.Picture{})
	if err != nil {
		return err
	}
	more := fmt.Sprintf("\n\nThe whole account is the file `%s` on this item.", name)
	e.Summary = clip(e.Summary, vantage.RunTextMax-len(more)) + more
	if file, ok := vantage.FileID(address); ok && len(e.Files) < 20 {
		e.Files = append(e.Files, file)
	}
	return nil
}

// startOf is a run's start: Graft's runtime, the agent that works it, its
// stage, lane, and plan round, and what started it. A landing and a release
// follow from a build; every other run follows a person's act.
func (d *Desk) startOf(lv *live) vantage.RunEvent {
	agent := lv.template
	if agent == "" {
		agent = runtimeName
	}
	trigger := "person"
	if lv.run.Kind == store.RunLand || lv.run.Kind == store.RunRelease {
		trigger = "event"
	}
	return vantage.RunEvent{Event: vantage.RunStarted, Run: runID(lv.request, lv.run.N), Runtime: runtimeName, Agent: agent,
		Stage: lv.run.Kind, Lane: lv.lane, Round: lv.run.Round, Trigger: trigger}
}

// stepOf is one of a run's steps on the item: its first line, how it
// stands, and where to see it. A test or a pipeline with no result yet
// still runs; one the agent says stops it failed.
func stepOf(run string, s store.Step) vantage.RunEvent {
	status := vantage.StepDone
	switch {
	case s.OK != nil && !*s.OK, s.Kind == store.StepStuck:
		status = vantage.StepFailed
	case s.OK == nil && (s.Kind == store.StepTest || s.Kind == store.StepPipeline):
		status = vantage.StepStarted
	}
	text := clip(line(s.Text), stepMax)
	if s.By == store.ByAgent {
		text = clip("agent: "+line(s.Text), stepMax)
	}
	if text == "" {
		text = s.Kind
	}
	e := vantage.RunEvent{Event: vantage.RunStepped, Run: run, Step: text, Status: status}
	if s.URL != "" {
		e.Links = []string{clip(s.URL, stepMax)}
	}
	return e
}

// runEnd sets the run's end, to be reported with its next write: how it
// ended, whether trying again can help, what it made and proved, and, only
// where the program shows cost on the ticket, what it spent (GRF-6004).
func (d *Desk) runEnd(r *store.Request, lv *live) {
	lv.mu.Lock()
	defer lv.mu.Unlock()
	run := &lv.run
	e := vantage.RunEvent{Event: vantage.RunEnded, Run: runID(lv.request, run.N), Outcome: vantage.OutcomeDone,
		Seconds: run.Ended.Sub(run.Started).Seconds()}
	if run.Outcome == store.RunFailed {
		e.Outcome = vantage.OutcomeFailed
		if f := run.Failure; f != nil && strings.HasPrefix(f.Key, "limits.budget.") {
			e.Outcome = vantage.OutcomeBudget
		}
		// A failed stage stalls, keeping everything it had, for a person to
		// try again (GRF-6001).
		retry := r.Stall != nil
		e.Retry = &retry
	}
	e.Summary = endSummary(run, r, d.prog.Ticket.Cost)
	passed, failed := 0, 0
	for _, s := range run.Steps {
		switch {
		case s.Kind == store.StepCommit && s.SHA != "":
			commit := shortSHA(s.SHA) + " " + line(s.Text)
			if run.Kind == store.RunLand || run.Kind == store.RunRelease {
				commit = d.forge.CommitURL(lv.repo, s.SHA)
			}
			e.Commits = append(e.Commits, clip(commit, stepMax))
		case s.Kind == store.StepPipeline && s.URL != "":
			if !contains(e.Pipelines, s.URL) {
				e.Pipelines = append(e.Pipelines, clip(s.URL, stepMax))
			}
		case s.Kind == store.StepTest && s.OK != nil && *s.OK:
			passed++
		case s.Kind == store.StepTest && s.OK != nil:
			failed++
		}
	}
	if passed+failed > 0 {
		e.Tests = &vantage.Tests{Passed: passed, Failed: failed}
	}
	if r.Commit != "" && (run.Kind == store.RunLand || run.Kind == store.RunRelease) && len(e.Commits) == 0 {
		e.Commits = []string{d.forge.CommitURL(lv.repo, r.Commit)}
	}
	if r.PR != nil && run.Kind == store.RunLand {
		e.Pulls = []string{r.PR.URL}
	}
	shots := map[string]string{}
	for _, s := range run.Shots {
		if id, ok := vantage.FileID(s.URL); ok {
			shots[s.Name] = id
			e.Files = append(e.Files, id)
		}
	}
	e.Evidence = evidenceOf(run, r, shots)
	for _, f := range run.Files {
		if id, ok := vantage.FileID(f.URL); ok {
			e.Files = append(e.Files, id)
			if f.Name == run.Page {
				e.Report = id
			}
		}
	}
	if t := run.Agents; d.prog.Ticket.Cost && t != nil && t.Prompts > 0 {
		e.Cost = &vantage.Cost{Amount: t.USD, Currency: "USD", Tokens: t.Tokens}
	}
	lv.end = &e
}

// evidenceOf is what proves each line the run answers to: a build's
// criteria, by their screenshots, their test, or an approver's waiver; a
// work run's "done when" lines, by what its agent brought.
func evidenceOf(run *store.Run, r *store.Request, shots map[string]string) []vantage.Evidence {
	var out []vantage.Evidence
	for i, c := range run.Criteria {
		ev := vantage.Evidence{Line: clip(c, 500), Proof: []string{}}
		for _, p := range run.Proofs {
			if p.Criterion != i+1 {
				continue
			}
			for _, name := range p.Shots {
				if id, ok := shots[name]; ok {
					ev.Proof = append(ev.Proof, id)
				}
			}
			if p.Test != "" {
				ev.Proof = append(ev.Proof, clip("test: "+p.Test, stepMax))
			}
		}
		if w := waiverOf(run, i+1); w != nil {
			ev.Proof = append(ev.Proof, clip(fmt.Sprintf("waived by %s: %s", w.By, w.Why), stepMax))
		}
		out = append(out, ev)
	}
	if w := r.Work; run.Kind == store.RunWork && w != nil {
		for _, l := range w.Lines {
			ev := vantage.Evidence{Line: clip(l.Text, 500), Proof: []string{}}
			if e := l.Evidence; e != nil {
				proof := e.Kind + ": " + e.Ref
				switch {
				case e.Kind == program.ProofYes:
					proof = "the person's yes"
				case e.URL != "":
					proof = e.URL
					if id, ok := vantage.FileID(e.URL); ok {
						proof = id
					}
				}
				ev.Proof = append(ev.Proof, clip(proof, stepMax))
			}
			out = append(out, ev)
		}
	}
	if len(out) > 50 {
		out = out[:50]
	}
	return out
}

// endSummary is what a run's end says in words, most needed first: why it
// stopped, where, what it tried, and what its agent said; how to go on;
// what was left off the record and why; what its screenshots show; how it
// ended; and its agent prompts and turns, with dollars only where the
// program shows cost (GRF-6003, GRF-6004).
func endSummary(run *store.Run, r *store.Request, cost bool) string {
	var b strings.Builder
	if f := run.Failure; f != nil {
		fmt.Fprintf(&b, "Why it stopped: %s.\n", plain(sentence(f.Cause)))
		if f.Where != "" {
			fmt.Fprintf(&b, "Where: %s\n", plain(f.Where))
		}
		for _, t := range f.Tried {
			fmt.Fprintf(&b, "Tried: %s\n", plain(t))
		}
		for _, s := range f.Stuck {
			fmt.Fprintf(&b, "Its agent said: %s\n", plain(s))
		}
		if f.Next != "" {
			fmt.Fprintf(&b, "Next time it would: %s\n", plain(f.Next))
		}
		b.WriteString("\n")
	}
	say := []string{run.Closing}
	if run.Failure == nil {
		// A failed run's summary is its cause, said first.
		say = append(say, run.Summary)
	}
	for _, s := range say {
		if s = strings.TrimSpace(s); s != "" {
			b.WriteString(s + "\n\n")
		}
	}
	if w := r.Work; run.Kind == store.RunWork && w != nil {
		if w.Summary != "" {
			b.WriteString(plain(w.Summary) + "\n\n")
		}
		for _, l := range w.Left {
			fmt.Fprintf(&b, "Left: %s\n", plain(l))
		}
	}
	if run.NoShots != "" {
		fmt.Fprintf(&b, "No screenshots: %s\n", plain(run.NoShots))
	}
	if w := waiverOf(run, store.WaiveShots); w != nil {
		fmt.Fprintf(&b, "Screenshots waived by %s: %s\n", w.By, plain(w.Why))
	}
	if run.Data != "" {
		fmt.Fprintf(&b, "The screenshots show %s\n", plain(run.Data))
	}
	for _, l := range run.Left {
		fmt.Fprintf(&b, "Left off: %s\n", plain(l))
	}
	if t := run.Agents; t != nil && t.Prompts > 0 {
		fmt.Fprintf(&b, "%s, %s", count(t.Prompts, "agent prompt"), count(t.Turns, "turn"))
		if cost {
			fmt.Fprintf(&b, ", $%.2f spent", t.USD)
			if run.Budget > 0 {
				fmt.Fprintf(&b, ", budget $%.2f an agent prompt", run.Budget)
			}
		}
		b.WriteString(".\n")
	}
	return strings.TrimSpace(b.String())
}

// openingSteps are what a run on an item says first: the round it revises
// and what it answers, or the attempt it tries again, as who asked, and
// why that one stopped.
func openingSteps(run *store.Run, v runView, at time.Time) []store.Step {
	var out []store.Step
	if run.Kind == store.RunRevise {
		text := fmt.Sprintf("Revises round %d.", run.Round-1)
		if len(run.Answers) > 0 {
			text += " It answers: " + strings.Join(run.Answers, "; ")
		}
		out = append(out, store.Step{At: at, By: store.ByGraft, Kind: store.StepDid, Text: text})
	}
	if run.Retries > 0 || run.RetriedBy != "" {
		text := "Tries again what failed"
		if run.Retries > 0 {
			text = fmt.Sprintf("Tries again run %d", run.Retries)
		}
		if run.RetriedBy != "" {
			text += fmt.Sprintf(", as %s asked on %s", run.RetriedBy, run.Via)
		}
		text += "."
		if v.Before != nil {
			text += fmt.Sprintf(" It stopped: %s. This attempt was told why, and what it tried.", sentence(v.Before.Cause))
		}
		out = append(out, store.Step{At: at, By: store.ByGraft, Kind: store.StepDid, Text: text})
	}
	return out
}
