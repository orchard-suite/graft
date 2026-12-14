package desk

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/orchard-suite/graft/internal/store"
	"github.com/orchard-suite/graft/internal/vantage"
)

// commitMsgHook gives the builder's clone a commit-msg hook outside the
// repository, the way husky points git at its own, and returns where it is.
func commitMsgHook(t *testing.T, script string) string {
	t.Helper()
	hooks := t.TempDir()
	p := filepath.Join(hooks, "commit-msg")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	return hooks
}

func (fx *fixture) buildPrompt() string {
	fx.t.Helper()
	for _, p := range fx.rt.prompts {
		if key, _, _ := strings.Cut(p, "\n"); strings.HasSuffix(key, "-build") {
			return p
		}
	}
	fx.t.Fatal("the builder was never prompted")
	return ""
}

func TestEveryLandedCommitNamesTheItemAndKeepsItsSubject(t *testing.T) {
	fx := newFixture(t)
	fx.findings(defect(), fixPlan("a.txt", "tests/two.sh"))
	seen := filepath.Join(t.TempDir(), "seen")
	// The repository's own rule: a subject of 51 characters at most. The
	// hook keeps every message it passed.
	hooks := commitMsgHook(t, `subject=$(head -n 1 "$1")
[ ${#subject} -le 51 ] || { echo "subject over 51: $subject"; exit 1; }
cat "$1" >> `+seen+`
`)
	subject := "fix: show the second line on the orders page please"
	if len(subject) != 51 {
		t.Fatalf("the subject is %d characters, want 51", len(subject))
	}
	var authored string
	fx.rt.build = func(dir, _ string) error {
		run(t, dir, "git", "config", "core.hooksPath", hooks)
		write(t, dir, "a.txt", "one\ntwo\n")
		run(t, dir, "git", "add", "a.txt")
		run(t, dir, "git", "commit", "-q", "--date=1700000000 +0100", "-m", subject+"\n\nThe page reads the second line.")
		write(t, dir, "tests/two.sh", "grep -q two a.txt\n")
		run(t, dir, "git", "add", "-A")
		run(t, dir, "git", "commit", "-q", "-m", "fix: prove the second line\n\nWork: WORK-1")
		authored = run(t, dir, "git", "log", "-1", "--format=%an <%ae> %ad", "--date=raw", "HEAD~1")
		return nil
	}
	r := fx.work(fx.submit("developer", "the orders page is blank when I open it"))
	if r.State != store.StateReleased || r.Rounds != 1 {
		log, _ := fx.d.Log(context.Background(), r.ID)
		t.Fatalf("state %s after %d rounds, want released after one\n%s", r.State, r.Rounds, log)
	}
	if p := fx.buildPrompt(); !strings.Contains(p, "End every commit message with the trailer `Work: WORK-1`") || !strings.Contains(p, "Graft adds it under any message that lacks it") {
		t.Errorf("the builder is not told to name the item:\n%s", p)
	}

	// Newest first: the commit that named the ticket itself, then the one
	// Graft named it under.
	log := run(t, fx.remote, "git", "log", "--format=%s%x00%B%x00%an <%ae> %ad%x01", "--date=raw", "main~2..main")
	var got [][]string
	for _, e := range strings.Split(log, "\x01") {
		if e = strings.TrimLeft(e, "\n"); e != "" {
			got = append(got, strings.Split(e, "\x00"))
		}
	}
	if len(got) != 2 {
		t.Fatalf("main holds %d commits of the request, want 2:\n%q", len(got), log)
	}
	if got[0][1] != "fix: prove the second line\n\nWork: WORK-1\n" {
		t.Errorf("a commit that named the ticket was given another message: %q", got[0][1])
	}
	if got[1][0] != subject || len(got[1][0]) != 51 {
		t.Errorf("the subject changed: %q", got[1][0])
	}
	if got[1][1] != subject+"\n\nThe page reads the second line.\n\nWork: WORK-1\n" {
		t.Errorf("the ticket is not a trailer under the message: %q", got[1][1])
	}
	if got[1][2] != authored {
		t.Errorf("the author or the date changed: %q, was %q", got[1][2], authored)
	}
	kept, _ := os.ReadFile(seen)
	if !strings.Contains(string(kept), subject+"\n\nThe page reads the second line.\n\nWork: WORK-1\n") {
		t.Errorf("the repository's hook never judged the message Graft wrote:\n%s", kept)
	}
}

func TestAHookThatRefusesTheTrailerSendsTheBuilderToNameTheTicketItself(t *testing.T) {
	fx := newFixture(t)
	fx.findings(defect(), fixPlan("a.txt", "tests/two.sh"))
	hooks := commitMsgHook(t, `! grep -q '^Work:' "$1" || grep -q '^Reviewed-by:' "$1" || { echo "this repository takes a Work trailer only beside Reviewed-by"; exit 1; }
`)
	rounds := 0
	fx.rt.build = func(dir, prompt string) error {
		rounds++
		run(t, dir, "git", "config", "core.hooksPath", hooks)
		if rounds == 1 {
			write(t, dir, "a.txt", "one\ntwo\n")
			write(t, dir, "tests/two.sh", "grep -q two a.txt\n")
			run(t, dir, "git", "add", "-A")
			run(t, dir, "git", "commit", "-q", "-m", "fix: add the second line")
			return nil
		}
		if !strings.Contains(prompt, "this repository takes a Work trailer only beside Reviewed-by") || !strings.Contains(prompt, "Name the ticket as `Work: WORK-1` in that message yourself") {
			t.Errorf("the second round does not say why: %s", prompt)
		}
		run(t, dir, "git", "commit", "-q", "--amend", "-m", "fix: add the second line\n\nReviewed-by: a builder\nWork: WORK-1")
		return nil
	}
	r := fx.work(fx.submit("developer", "the orders page is blank when I open it"))
	if r.State != store.StateReleased || rounds != 2 {
		log, _ := fx.d.Log(context.Background(), r.ID)
		t.Fatalf("state %s after %d rounds\n%s", r.State, rounds, log)
	}
	if got := run(t, fx.remote, "git", "log", "-1", "--format=%B", "main"); got != "fix: add the second line\n\nReviewed-by: a builder\nWork: WORK-1" {
		t.Errorf("main holds %q", got)
	}
}

func TestTheRevertFindsTheRequestsCommitsByTheirItem(t *testing.T) {
	fx := newFixture(t)
	fx.findings(defect(), fixPlan("a.txt", "tests/two.sh"))
	fx.rt.build = func(dir, _ string) error {
		write(t, dir, "a.txt", "one\ntwo\n")
		write(t, dir, "tests/two.sh", "grep -q two a.txt\n")
		run(t, dir, "git", "add", "-A")
		run(t, dir, "git", "commit", "-q", "-m", "fix: add the second line")
		return nil
	}
	r := fx.work(fx.submit("developer", "the orders page is blank when I open it"))
	if r.State != store.StateReleased {
		t.Fatalf("state %s", r.State)
	}
	// Someone else lands after it; theirs names another item.
	other := filepath.Join(t.TempDir(), "other")
	run(t, "", "git", "clone", "-q", fx.remote, other)
	write(t, other, "b.txt", "theirs\n")
	run(t, other, "git", "add", "-A")
	run(t, other, "git", "commit", "-q", "-m", "feat: their change\n\nWork: WORK-9")
	run(t, other, "git", "push", "-q", "origin", "HEAD:main")

	if err := fx.d.revert(context.Background(), r, io.Discard); err != nil {
		t.Fatal(err)
	}
	dir := fx.d.repoDir(r)
	if got := run(t, dir, "git", "log", "-1", "--format=%B", "HEAD"); !strings.HasSuffix(got, "\n\nWork: WORK-1") || !strings.HasPrefix(got, "fix: take back graft request "+r.ID) {
		t.Errorf("the revert's message: %q", got)
	}
	if got := run(t, dir, "git", "show", "HEAD:a.txt"); got != "one" {
		t.Errorf("the request's change is still there: %q", got)
	}
	if got := run(t, dir, "git", "show", "HEAD:b.txt"); got != "theirs" {
		t.Errorf("someone else's change was taken back too: %q", got)
	}
}

// A request's ticket is an item in the work kind its repository's
// vantage.yaml names, filed before any change; the program file's kind
// serves a repository that names none. No forge issue is written
// (GRF-5007).
func TestARequestFilesItsItemInTheRepositorysWorkKindBeforeAnyChange(t *testing.T) {
	fx := newFixture(t)
	// main names its own work kind, over the program file's WORK.
	write(t, fx.seed, "vantage.yaml", "decisions: ACME\nwork: ship\n")
	run(t, fx.seed, "git", "add", "-A")
	run(t, fx.seed, "git", "commit", "-q", "-m", "chore: name the work kind\n\nWork: SHIP-0")
	run(t, fx.seed, "git", "push", "-q", "origin", "HEAD:main")
	kind := vantage.WorkKind("SHIP")
	kind.Labels = []vantage.Label{{Name: "size", Choices: []string{"small", "medium", "large"}}}
	fx.vantage = vantage.NewFake(kind)
	fx.d.vantage = fx.vantage
	plan := fixPlan("a.txt", "tests/two.sh")
	fx.findings(defect(), plan)
	var filed []*vantage.FakeItem
	fx.rt.build = func(dir, prompt string) error {
		// The item is there before the builder changes anything, and the
		// builder is told to name it.
		filed = fx.vantage.Items()
		if !strings.Contains(prompt, "`Work: SHIP-1`") {
			t.Errorf("the builder is not told its item:\n%s", prompt)
		}
		write(t, dir, "a.txt", "one\ntwo\n")
		write(t, dir, "tests/two.sh", "grep -q two a.txt\n")
		run(t, dir, "git", "add", "-A")
		run(t, dir, "git", "commit", "-q", "-m", "fix: add the second line\n\nWork: SHIP-1")
		return nil
	}
	r := fx.work(fx.submit("developer", "the orders page is blank when I open it"))
	if r.State != store.StateReleased {
		t.Fatalf("state %s", r.State)
	}
	if len(filed) != 1 || filed[0].Key != "SHIP-1" || filed[0].Ref != r.ID || r.Ticket.Item != "SHIP-1" || r.Ticket.Number != 0 {
		t.Fatalf("filed before the build %+v, ticket %+v", filed, r.Ticket)
	}
	if it := fx.vantage.Item("SHIP-1"); it.State != "done" || it.Claimed || it.Claims == 0 || !strings.Contains(it.Body, "https://graft.example.com/#"+r.ID) {
		t.Errorf("the item: state %s claimed %v claims %d body:\n%s", it.State, it.Claimed, it.Claims, it.Body)
	}
	// The item carries the plan (GRF-5018): its person owns it, the build
	// plan's acceptance is its Done when, its size is on the kind's scale,
	// and each line is ticked with what proved it once it is released.
	it := fx.vantage.Item("SHIP-1")
	if it.Owner != r.Person || it.Labels["size"] != "small" || !strings.Contains(it.Body, "## Done when\n\n- "+plan.Build.Acceptance[0]) {
		t.Errorf("the item's owner %q, labels %v, body:\n%s", it.Owner, it.Labels, it.Body)
	}
	if len(it.Ticks) != len(plan.Build.Acceptance) || it.Ticks[1] == (vantage.Proof{}) {
		t.Errorf("ticked %+v of %d lines", it.Ticks, len(plan.Build.Acceptance))
	}
	if len(fx.forge.issues) != 0 || len(fx.forge.comments) != 0 || len(fx.forge.closed) != 0 {
		t.Errorf("Graft wrote on the forge's tracker: %d issues, %d comments, %d closed", len(fx.forge.issues), len(fx.forge.comments), len(fx.forge.closed))
	}
	if got := run(t, fx.remote, "git", "log", "-1", "--format=%B", "main"); !strings.Contains(got, "Work: SHIP-1") {
		t.Errorf("main's commit: %q", got)
	}
}

// A request filed before its ticket was an item keeps its forge issue
// until it ends: its people answer there, Graft writes there, and nothing
// moves it to Vantage (GRF-5007).
func TestARequestFiledBeforeItemsKeepsItsForgeIssueUntilItEnds(t *testing.T) {
	fx, r := waitingFeature(t)
	ctx := context.Background()
	// As an older Graft left it: its ticket a forge issue, read to its last comment.
	issue, err := fx.forge.CreateIssue(ctx, "acme/api", "Orders", "round 1")
	if err != nil {
		t.Fatal(err)
	}
	r = fx.reread(r)
	r.Ticket, r.Seen = &store.Ticket{Number: issue.Number, URL: issue.URL}, 0
	if err := fx.st.Save(ctx, r); err != nil {
		t.Fatal(err)
	}
	items := len(fx.vantage.Items())
	fx.forge.emails = map[string]string{"lead": "lead@example.com"}
	fx.forge.say(issue.Number, "lead", "Keep the old line.")
	fx.d.SweepItems(ctx)
	r = fx.poll(r)
	if r.State != store.StateAwaitingPlan || r.PlanRound != 2 || r.Ticket.Number != issue.Number || r.Ticket.Item != "" {
		t.Fatalf("state %s round %d ticket %+v", r.State, r.PlanRound, r.Ticket)
	}
	if len(fx.vantage.Items()) != items {
		t.Errorf("an open request was moved to an item")
	}
	if said := strings.Join(fx.forge.comments, "\n"); !strings.Contains(said, "Round 2 of the plan is ready for a decision") {
		t.Errorf("round 2 is not said on the forge issue:\n%s", said)
	}
	if body := fx.forge.bodies[issue.Number]; !strings.HasPrefix(body, "**Round 2 of the plan.**") {
		t.Errorf("the issue is not round 2:\n%s", body)
	}
	if got := fx.d.ticketTrailer(r); got != "Refs: #1" {
		t.Errorf("its commits name it as %q", got)
	}
}
