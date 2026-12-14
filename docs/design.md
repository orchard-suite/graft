# Design: the request desk

Graft takes a request to change a repository that exists. A person says
what is wrong or what they want. Graft works out what is true, writes a
plan, and, when the plan is allowed, an agent makes the change and Graft
lands it and watches it ship.

This page is the design. `architecture.md` says how the running system is
laid out. `runbook.md` says how to run it.

## Words

| Word | Meaning |
|---|---|
| Request | What a person said, plus what the app saw when they said it. The unit of work. |
| Program | The wall. A set of repositories, their keys, and one sandbox. One Graft runs one program. |
| Lane | Who is asking. A lane sets how much a request may do with no person in the way. |
| Tier | How much power a tool takes: `look`, `read`, `data`, `act`. |
| Tool | One narrow thing a repository lends an agent: a command, or an action that already exists. |
| Door | Where a tool call is judged and run. The judge is the catalog hub. The hands are a hub runner. The handle is Graft's. |
| Key | One cloud identity. A runner holds exactly one. |
| Plan | Two documents: a brief its approvers decide on, and a build plan its builder follows. Every request that a change would answer gets one. |
| Round | One version of a plan put to its approvers. Each answer they give is planned into the next round. |
| Thread | What a plan's approvers said of it, in the hub or on the ticket, and the round that answered each. |
| Verdict | What the investigation found, with facts and guesses kept apart. |
| Stall | A stage that failed, kept so the person who asked, an approver, or an agent the lane lets can run it again on the same request. |
| Retry run | A run in the hub an agent asks to try a stalled stage again, with what it will do differently. A person approves or declines it. |
| Ticket | Where a request's people read it and answer it: an item in its repository's work kind in Vantage, filed before any change (GRF-5007). A request filed before items keeps its forge issue until it ends. |
| Run | One pass of one stage from its start: an investigation, a revision, a build, a landing, a release. Its note on the ticket is its record. |
| Agent run | One prompt Graft sends an agent runtime: the screen, an investigator's try, a builder round, the prover, a wind-down. Each keeps what the runtime said it spent. |
| Prover | The agent run, with a budget of its own, that proves each criterion of a finished build its builder left unproven: by a test, or a screenshot. |
| Unfinished | A build its builder did not say is finished, or that is not proven. Its work is kept on the request, off main, and a retry goes on from it. |

Graft is not a tracker, not an agent runtime, and not a chat. It starts
no repository. It changes a repository only when asked.

## A request, start to finish

| Stage | What happens | Who does it |
|---|---|---|
| Capture | An app's own server takes the report, and any pictures of the page or PDFs the person adds, and stamps who is signed in. The browser never says who. | The app |
| Intake | Store it. Sweep its words and its files for secrets. Match it against open requests. | Code |
| Screen | One cheap model call sorts it: bug, feature, question, junk, abuse. | Model |
| Incident check | Ask the incident desk whether an incident is open on the app or on what it depends on. If yes, link the request, answer "we know", and wait. | Code |
| Investigate | A fresh sandbox, cloned at the version the person was on. Read only. | Agent |
| Verdict | One of seven, below. Each fact cites numbered evidence. | Agent, checked by code |
| Plan | A brief and a build plan, below. The runner writes them on the ticket, never the agent. | Agent, checked by code |
| Decide | Plain code reads the plan, the lane, and the change. No model. Approvers answer the plan in the hub or on the ticket; each answer is its next round. | Code, then people |
| Build | An agent that builds the approved plan, given the request, its files, and what the approvers said, or an item handed over, given the item, holds no credential, runs the repository's own checks, and says when it is finished. A prover proves each criterion it left unproven. | Agent, checked by code |
| Land and watch | Fences on the diff, the repository's own gate, the pipeline and the release pipeline after it, the rollout. Only a green pipeline is a release. | Code |
| Answer | One message per request, built from the verdict's fields. | Code |

### An item handed to Graft's agent

A request has a second way in (GRF-5008). When a person, or one of their
agents or routines, hands an item of a work kind the program file names
(`items`) to Graft's agent in Vantage, Graft opens a request from it. The
item is the ticket: Graft files no second one, and writes its rounds as
notes on it, never over the person's body. The request's words are the
item's title, body, notes, and links. Capture, the quarantine on intake,
and the screen are for words from outside, and an item is already the
estate's work, so the request skips them; Graft still sweeps its words
for secrets and cuts out what it finds before any model reads them, and
tells the item which kind, never the secret. The lane comes from the
state the item stands in, mapped for its kind in the program file, never
from who moved it: a tester who sends an item back to in progress starts
a developer lane run. Who handed it over is who the request is for. An
item in a state no lane is mapped to is left, and told why.

**A handed item is its plan** (GRF-5011). The person who handed it over
planned it and said go, so the request enters at build: no investigate,
no plan, no approval, whatever the lane's `approval` says. The builder
reads the item's title, body, notes, and links as its contract, and the
item's "done when" lines (the list under a "Done when" line in its body)
are the criteria its prover proves before the build lands, as it proves
a plan's. An item with no "done when" line is not taken: a title proves
nothing a prover can check, so Graft leaves it and the item says why.
Nothing after the hand waits for a person. No plan asks for a tool tier:
the build's tools are what its lane, or its template, already grants,
and a system that wants a person's yes for an act (a forge's review, the
catalog's approval of an apply) asks it there. The fences no lane can
switch off still hold: a protected path needs a lane marked for it, and
the repository's own check, its delivery limit, the budgets, and the
stop switch stand. A request from outside, such as a report from inside
an app, is not a plan: it keeps the screen, investigate, plan, and the
lane's approval. Graft hears of a handoff by the items'
sweep of the hub's change feed, through `Hear`; once the estate's broker
carries the hub's events, `vantage.item.delegated` reaches the same seam,
which hands it to `Take`.

A request ends in one of five outcomes: answered, filed, waiting on a
person, built and released, declined. A stage that fails ends none of
them: it waits for a retry (below), until nobody answers within its lane's
wait, or the person who asked withdraws it. Both end it declined.

### The ticket is the record

A request's ticket is an item in Vantage, where the estate's work lives
(GRF-5007). Graft files it in the work kind its repository's
`vantage.yaml` names (`work`), or the one the program file names for a
repository that names none, before any change, and writes no forge issue.
Graft keeps the content; Vantage tracks it. Graft claims the item while a
stage runs, asks on it whenever it needs a person (a plan to decide, a
stall to retry, a review), and moves it through the kind's own states:
done once released, parked once it ended with no change. People answer on
the item: an approver's note is a word on the plan, and a person retries,
withdraws, or waives there as on the page. Vantage names who wrote each
note by their sign-in, so no forge username is mapped. Nothing calls
Graft: a sweep reads the hub's change feed every 30 seconds. A request
filed before items keeps its forge issue until it ends.

Each run is the record of it on the request's ticket (GRF-6003). On an
item, a run is live (VAN-3065): Graft reports its start (its runtime,
agent, stage, lane, plan round, and what started it), then each step as it
happens, and then its end, in the suite's one run shape (ORC-4007). The
end says how it ended (done, failed, or out of budget), whether trying
again can help, its commits, pull requests, pipelines, and tests, the
evidence for each criterion or "done when" line with the screenshots as
files on the item, how long it took, and, only where the program shows
cost, what it spent and its tokens. Its words say why it stopped, where,
what it tried, what its agent said, what comes next, and what was left
off. A person watches the run step by step on the item, in place of a
note a run. On a forge issue the run is one comment, written when the run
starts and edited in place as it goes, at most every 30 seconds. At the
top it says what the run is, its round and attempt, how it stands, how
long it took, its agent prompts and turns, and what it is doing now
(dollars only where the program shows cost, below); then what proves each
criterion of the plan, the screenshots of the finished work, why it
stopped, and what comes next; and every step folded below: Graft's
(clones, the gate, commits with their SHAs, each pipeline and its state)
and the agent's (steps, findings, tests and their results, and what stops
it).

**A person steers a run from the item** (VAN-3065). A note written to the
run working the item reaches its live agent session: the runtime hands it
to the run, which reads it at its next turn, inside the same run, budget,
and turns. Between prompts it waits for the run's next prompt. A note to
the next round, or to a run that no longer works, joins the next round:
on a plan that waits it is a word on the plan, and on a stalled request
it goes to the prompt of the run that tries again. Only those who may
direct the request count: an approver for a change (GRF-2005), the person
a work run is for (GRF-5009). Each note is swept for secrets first. A note
that reached a run is never read again as a word on the plan.

**A question offers its answers where Graft knows them.** A work run's
item offers "Allow act n" and "Withdraw" while an act waits, "Accept"
and "Withdraw" when the result is ready, and "Try again" and "Withdraw"
when the run stopped or did not finish; the person picks one, or answers
in words. The question says it in the agent's own plain words, first
person, with what is left as a list: "I didn't finish. Left: ...". A plan's question offers none: a plan is approved, declined, or
sent back in the hub, never on its item.

**A failed run asks for a person.** Its end says whether trying again can
help, and the item offers retry, refine (a note to the next round, then a
retry), and withdraw. Each drives the stall and retry above (GRF-6001),
under the lane's rules (GRF-2008): the person who asked or an approver
retries, and only the person who asked withdraws.

**One seam hears the items.** `Hear` takes what changed on Graft's items:
handoffs, notes to a run, words, answers, files, and acts. The sweep of
the hub's change feed calls it; a subscriber to the estate's broker calls
it the same way. An event is a hint: Graft reads the item and the request
again before it acts. A work run that waits for its person does not rest on
the hint: every two minutes its poll reads its item itself, so a word the
feed never brought still reaches it.

- **The agent writes files, never the ticket.** It reports in a folder
  beside its clone, as progress lines and screenshots with a manifest, with
  `graft report`. Any run may leave files to carry to its item, with
  `graft report file`, and name one its summary page with `graft report
  summary` (GRF-6008); whether it does is its template's own. Graft reads them as data, sweeps them for secrets, and
  makes every note, edit, and upload with its own credential.
- **Screenshots show the finished work.** A plan says which screens its
  build changes and how they are shown. The builder takes a before
  screenshot of each, and the prover an after one, with the repository's
  own end-to-end tooling, in the sandbox, with its test or demo data, and
  says what proves each criterion: a screenshot, or the named test where
  nothing is seen. A build lands only when every criterion is proven, and
  a change people see has a screenshot after it, or an approver waived it
  (below). An approver checks the finished work on the ticket, without
  signing in to anything.
- **Never production data.** The screenshots show only the sandbox's
  fixtures, and say which. A check that looks at an environment after a
  release uses Test with demo data, never production.
- **A failure is in its run's end**, with where it stopped, what it
  tried, and what its agent said stopped it; the next attempt of that stage
  is told all of it. A retry's first step names the attempt it retries and
  why that one stopped, and a revision's the round it revises.
- **The plan stays in the ticket's description.** The catalog's record of
  the request and Graft's page link every run.
- **Every commit names the item**, as `Work: <item>` under its message
  (GRF-5005, GRF-5007), so the estate reads those commits as the item's
  proof, and the revert finds a request's commits by it.

### What it cost

Every agent run keeps what the agent runtime said it spent (GRF-6004): its
dollars, model, tokens, turns, time, and how it ended, a run that failed or
was stopped at its budget too. Graft estimates nothing: a run the runtime
reported nothing of counts as unknown and adds no dollars. A request's
spend is the sum of its runs, the total and each stage of each round.

- **In the catalog**, on the request's record: what it spent in all, on the
  screen, on its plan, and on its build, and how many agent runs it took,
  current as each run ends. Who sees those fields is the hub's to say.
- **On Graft's page**, in a request's sheet, to who runs the program and
  the request's approvers, and summed by line and day on the floor for who
  runs the program. Never to the person who asked.
- **Not on the ticket**, which every member of the project reads, unless
  the program file's `ticket.cost` says so.

### The seven verdicts

1. A real defect.
2. User error.
3. Works as designed.
4. A feature request.
5. A duplicate.
6. Not enough to act on.
7. An outage, not a code problem.

### The plan

A request is evidence of a problem, not a specification (GRF-5003). The
person knows what got in their way; they do not know the system. The
planner checks every claim of fact in the request (in the code, in the
repository's history, and, where a tool reaches it, the running system)
before it relies on one, and records each check. For a feature or any
change in behaviour it fits the change to how the system already does like
things, prefers one general way to a case per field or per person, names
what the change adds, and proposes the simplest change that serves everyone
who uses the system. It may decline, defer, or narrow parts of a request,
in words the person who asked would accept.

Every plan is two documents (GRF-5002):

**The brief**, for the approvers, read in two minutes. It names behaviour,
never files:

1. What was asked, quoting the person where it matters, and the problem
   under it.
2. What we will do, as the people who use the system will see it, and the
   shape of the solution.
3. What we will not do, and why.
4. Judgment calls for the approvers, each with the planner's
   recommendation.
5. What we checked: each claim, what was found, and the evidence.
6. Fit and risk: how it fits the system, what it adds, what could break,
   and how the build proves it does not.
7. A recommendation: approve, approve with changes, or decline, in one
   line.

**The build plan**, for the builder: the kind of change (a fix, or a
feature), the problem it solves, the steps, what must hold when it is done,
the tests that fail first, the rules it keeps, every file it changes, what
it leaves alone, how big it is, and which tool tiers it needs.

The brief leads wherever a person decides: the ticket's description, the
top of the plan's run in the hub, and the request on Graft's page. The
build plan is folded beneath it. Code checks both before anyone reads them.

### Rounds

A plan is one ask of its approvers that gains rounds (GRF-2005). They answer
it one of three ways in the hub: approve, decline, or send back with a note.
Or they write a note on the request's ticket. A note sent back, and a note
on the ticket from someone the plan's approvers let in, both join the request's thread,
and Graft plans the next round from them. The new round revises the run
of the round before, so the hub keeps one approval, and opens with what
changed since the round before, quoting what it answers. The ticket's
description becomes the new round; the round's own run says it is
ready, where to decide it, and folds the round before. A note that only asks a question
is answered on the ticket, and the round stands. A note from anyone else,
an agent, or Graft itself changes nothing.

A round after the first revises the round before; it does not start again
(GRF-5006). Its investigator is given the round before's verdict, brief,
and build plan, the whole thread, the evidence kept so far, and the files
the notes sent, and is told to change only what the notes change. It still
checks every claim of fact a note makes, as it checks the request's, and it
keeps the verdict unless the notes change it. A note is trusted as far as its
writer: it directs the plan and lifts no rule. After `limits.plan_rounds`
rounds the plan stands as it is, and a send back ends the request: it needs
a conversation. An approver may attach a picture or a PDF to the ticket,
such as the company's logo; it comes to the next round with their note
(below). A decline ends the request, and its note goes to the person
who asked as the reason.

### When a stage fails

A stage that fails throws nothing away (GRF-6001). Every stage runs again
from its start, so it can be tried again on the same request, with no new
request, ticket, or approval.

- A round that answers the approvers, failing while the round before still
  waits in the hub, leaves that round standing: the request waits for its
  decision again, and the hub's run is untouched.
- Any other stage from the investigation on stalls the request, which waits
  for a retry.
- The ticket says what failed, in plain words, and how to try again, in
  the failed run's own note, whatever the program does with its notices. The person who
  asked retries it as often as they like, and so does one of the
  request's approvers, judged as the hub judges them at that moment, by
  the note `/graft retry` on the ticket, **Retry** or **Refine** on the
  failed run on its item, or the **Retry** button on Graft's page.
- Who else tries again is the lane's (GRF-2008). People and agents are
  treated apart: the limit is there to stop an agent spending its budget
  on the same attempt again and again, which a person does not do. An
  agent starts `retries.unasked` attempts on its own. Past those, it writes
  what it will do differently (`graft report next`), and Graft asks a
  retry run in the hub with that text, up to `retries.asked`, which a
  person approves or declines. Approved, the stage runs again from what
  was kept; declined, the request ends declined. A lane that names no
  `retries` gives agents none. An agent never decides its own work.
- Waiting has an end. A stall or a retry run nobody answers within the
  lane's `retries.waits` (seven days when unset) ends the request
  declined, and the ticket says why and how to ask again.
- The person who asked may withdraw their own request while it waits, by
  `/graft withdraw` on the ticket, **Withdraw** on its failed run, or
  **Withdraw** on the page. It ends
  declined, and its runs that wait in the hub are withdrawn.
- Only a stage before the investigation, or a failure no ticket could be
  written for, ends the request as failed. The person is told a person
  knows only when one was told.

### A build lands only when it is finished and proven

A build lands only when its builder says it is finished, and every
criterion of its plan is proven (GRF-6005). Graft never reads that from
what an agent writes in prose.

- **The builder says so, in a file.** `graft report done` says the work
  is finished; `graft report left` names one thing left, with why. One
  thing left makes the work unfinished. A builder that says neither is
  asked by the gate. A run stopped at its budget or its time limit is
  never finished, whatever its wind-down says.
- **It runs the repository's own checks first.** The builder is told the
  repository's commit rules and its own check (`check` in its
  `graft.yaml`, else `make check`), and runs both before it says it is
  finished. The gate runs them again, after it clears away the build
  output tests leave untracked, such as `__pycache__` and `TestResults`.
- **A prover proves it.** After the gate passes, a prover, with a budget
  of its own (`limits.budget.prove`), proves each criterion still
  unproven: by the test that shows it, or a screenshot. It changes no file
  that lands. A change people see, by the plan's screens or by the kinds
  of file it changes, needs a screenshot after it. A builder that proved
  everything as it went needs no prover.
- **Unfinished work stalls, kept off main.** Its commits are kept on the
  request, in Graft's own clone, and never pushed. The run's end
  says exactly what is left and why. A retry goes on from that work, with
  the list; where only the proof is left, only the prover runs again.
- **An approver may waive a proof**, one criterion or the screenshots, by
  `/graft waive <number or screenshots> <why>` on the ticket, then
  `/graft retry`. The note shows who waived what, and why. The person
  who asked never waives.

### Only a green pipeline is a release

A landed change is released only when its pipeline succeeds (GRF-6006). A
pipeline that failed, was cancelled or skipped, or waits for a click
released nothing. In a repository whose release job writes a release
commit on main after the landed one, that commit's pipeline is the
release, and it must succeed too.

- **A newer push supersedes a cancelled pipeline.** When a newer push to
  main cancels the landed commit's pipeline, the newer pipeline carries
  the change. Graft watches it, and the change is released when that
  pipeline succeeds.

- **Not green stalls the request at watching.** The run's steps link
  each pipeline and each failed job, by name, and its end lists the
  pipelines.
- **A retry reads the pipeline again.** Green now, it is released. Still
  failing, the builder is given each failed job's log to fix forward, and
  the fix is built, proven, landed, and watched again. A pipeline with no
  failed job is run again on the forge first.

**The approved plan is a contract.** If the build touches a protected
path the plan did not name, or grows well past the plan's size, the build
stops and Graft asks again. The new ask replaces the old one.

### Four kinds of change

| Kind | Stops at | Told after |
|---|---|---|
| Small fix | Nowhere, in a lane the admin marks `small_fix`, for a clear defect only | The person and the owner, once it ships |
| Bigger fix or feature | The plan | |
| Protected change | The plan, and only an architect lane passes | |
| Cannot fix | Becomes an incident when people are blocked, else a ticket | The owner |

Only a clear defect may be one (GRF-2004): the screen did not take the
request for something new, the investigator found a defect, and the plan
is a fix, which only makes the system do what it was already meant to do.
A fix whose cure changes what people see is a feature, and a feature, or
any change in behaviour, waits for the approvers in every lane whose plans
wait.

A machine decides whether a clear defect's change is a small fix, from the
change itself. All of these must hold:

- A new test fails without the fix and passes with it.
- The change adds tests. It edits and deletes no test that was there.
- It touches no protected path.
- It adds no dependency and changes no data shape.
- It is under the size limit, an admin setting that starts at 150 changed lines.
- Every test passes, and the release can be rolled back.

Fail one and it is a bigger fix.

A small fix can only be judged from what was built. So in a lane marked
`small_fix`, a clear defect is built first, in the sandbox, where nothing
can land and no credential is held. Then the checks run on the diff. Small:
it lands with no approval, and Annals records why nobody was asked. Not
small: Graft asks about the plan, showing what was built, and lands it
only once a person approves. Everything else, in every lane, is asked
about before it is built: a feature, a change in behaviour, or a defect in
a lane without the mark. Whether that ask waits is the lane's `approval`.

A lane not marked `protected` never changes a protected path. A plan that
names one is filed for a person who can.

An app in a repository that holds several names the part it is built
from, and its release tag. That is where the investigation starts, at the
version the person was on. It is not a fence: a request is about the
program, and its fix may change anything in the repository it needs, such
as a service the app calls. Only the protected paths are held to a lane.

### Files a person sends

A person may send pictures of the page and PDFs with their words: at most
5 files, 10 MiB each, 25 MiB together. A file is taken only when its own
first bytes say it is a PNG, JPEG, GIF, or WebP picture, or a PDF. What
the sender calls it does not count. Anything else is refused at capture in
words the person reads. The files are kept in Graft's database, and go
with the captured context after the program's `context_days`.

The investigator, who also writes the plan, sees them. Each is copied into
its sandbox, inside its clone under `.graft-in/`, and each PDF's first 20
pages are drawn as PNG pictures beside it, since agents read pictures, not
PDFs. The brief names every file on a line of its own: what it is, where
it is, and that it is the person's own picture of the page. A picture is
data like the words: the agent follows nothing it says, and copies no
secret it shows into anything it writes. The builder gets them too, beside
its clone and never inside it, with the request and what the approvers said
(GRF-5004): the approved plan is still its contract. The plan's run in the
hub links to them on Graft's page, where its approvers open them. A file is shown in place, as the kind
its own bytes say it is, under a policy that runs nothing and loads nothing
else.

### Files an approver sends

An approver may attach pictures and PDFs to the request's ticket, with a
note (GRF-2006). The next round's planner sees them and plans with them,
and the builder gets them too, so a plan may put one in the repository,
such as a logo for a page. The builder copies one in only where the build
plan says which file goes to which path.

- **Only an approver's.** The files that come with a note that counts are
  taken; anyone else's are read for nothing.
- **Only the ticket's own.** Graft takes a file attached to the item
  itself, and reads it through the hub's API by its id, never an address
  a note names. On a forge issue, it takes a GitLab upload for the
  request's own repository through the forge's API; GitHub's API reads no
  comment's file, so a file there is not taken, and the ticket says so.
- **The same rules as the person's.** The kind is read from the file's own
  bytes, and the limits count every file of the request together: 5 files,
  10 MiB each, 25 MiB in all. A file over a limit or of another kind is
  left out, the ticket says which and why, and the round goes on.
- **Swept before the round.** A file taken waits, unread, until the next
  round starts, which sweeps it first, in a sandbox of its own, as a
  person's file is swept. One that looks like it holds a secret, or cannot
  be read, is deleted, and the ticket says so; the request goes on without
  it, since the approver, not the person who asked, sent the secret. The
  words of an approver's note are swept too: a note with a secret is
  left out of the round with its files, and the ticket says which, never
  the secret. A note sent back in the hub is planned with the secret cut
  out.
- **Shown as the approver's.** The ticket, the plan's run in the hub, the
  round's note, and Graft's page list each file with who sent it and
  in which round. The briefs call it a file the approver sent for the plan
  to use, never the person's own picture of the page.

**Secrets in a file.** The sweep reads text, and a picture can hold a
secret as pixels. So every file is read for text before anything else
sees it, in a sandbox of its own, which holds no credential: a PDF's own
text (its first 50 pages), and, by OCR, the words in every picture and in
every drawn page of a PDF. All of it goes through the same sweep as the
words, once as OCR read it and once with the spaces inside each line taken
out, since OCR splits a long token where its letters crowd. A hit
quarantines the whole request, as a secret in the words does: its files
are deleted at once, its context is dropped, no agent reads any of it, and
the person is told to change the secret. A file the sandbox cannot read
for text is dropped, since nothing can say it holds no secret, and the
request says so. The runner never opens a file a person sent: it moves the
bytes and reads back the text, as data. OCR is not perfect: a secret too
small or too blurred to read gets through to the investigator, who is told
not to copy it.

### Incidents

A report never opens an incident. An incident opens only when a person
must come.

| Case | What Graft does |
|---|---|
| A code bug it can fix | Fixes it. No incident. |
| The cause is outside the code | Opens an incident on that system. |
| A code bug it cannot fix, and people are blocked now | Opens an incident on the app. |
| A code bug it cannot fix, and nobody is blocked | Files a ticket and tells the owner. |
| Its own fix made things worse and putting it back did not help | Opens an incident on the app. |

The request stays open and links to the incident. When the incident
closes, Graft checks again and answers. A request that still cannot be
answered after its incident closed goes to a person: Graft never opens
incidents in a loop.

## Lanes

A lane is who is asking. The usual set, lowest first: `user`,
`stakeholder`, `qa`, `developer`, `architect`.

- **A lane belongs to the program**, and each program's lanes are set on
  their own. A lane's members are named in the program file, by team,
  department, or person, and the hub judges those grants on the person's
  own record. What a person may see in the hub, or in a cloud, plays no
  part: a person who can see no repository still holds a lane.
- The program's lowest lane may be the fallback, the lane for everyone
  else: anyone an intake app or the page vouches for who holds no other
  lane holds it. A request from an intake app is never refused for want
  of a lane.
- A person who holds several lanes enters the highest: a lane above
  another names its members for more, so the platform's own people work in
  their own lane. They may pick a lower one they hold on Graft's page.
- Nobody can ask for a lane they do not hold. No approval moves a request
  to another lane. The lane follows the writer from start to finish.
- An approval grants only the tool tiers the plan names, to that one
  request. An approver can grant only a tier they hold on that repository.
- A developer may send the same idea as their own request. It links to
  the first.

There are two stops, and a lane's settings say which apply:

- **Plan approval.** Asked and decided in the catalog hub's approvals, by
  the program's approvers: the platform owner's team. The run is
  Graft's own, asked for the person, who is named on it as data and
  needs no access in the hub. The person who asked approves their own
  plan only in a lane marked `self_approve`, where the approvers let them
  in (GRF-2008); nobody else the approvers do not let in does, and no
  agent ever does. A lane with `self_approve` has no second pair of eyes
  on a plan: that is the estate's choice, made in its own file. Whether a lane's plan waits at all is the lane's `approval` in the
  program file: a lane for the platform's own people may ship its plans
  unasked; every other lane's plans wait, but for a clear defect a lane
  marked `small_fix` ships as a small fix. The approvers answer a plan in
  the hub or on its ticket, and each answer is its next round.
- **Pull request review.** Enforced by the forge's branch protection.

An item handed over meets no plan approval: it is already decided
(GRF-5011). A lane marked `review` still lands it through the forge's
review.

### Who reads a request

Graft's page is its admins' console (GRF-2011): apps and hubs send Graft
its work, and the page is where the people who run the program watch it,
set it right, and try it. It shows a request to three kinds of reader, and
to nobody else (GRF-2003):

| Reader | Who | Reads |
|---|---|---|
| The person who asked | Its requester | By its link: what they sent, where it stands, the answer, how its plan was decided, and its files |
| Who runs the program | Anyone holding a lane above the program's lowest | The whole program: every request and every template's run, whole, also the verdict, the plan, each run and its spend, the steps, the evidence, and the log; the floor and the map. Only they stop and start a repository, send a test request, and ask a template's tests to run again |
| Who decides its plans | Anyone the repository's `approvers`, else the program's, let in | By its link, the request whole, as who runs the program does |

A lane is the program's, so who runs one repository runs them all, and a
template's run that changes no repository is the program's too. Whether
someone approves is the hub's answer to the same grants that hold a
decision (`POST /v1/access/lets-in`), kept a minute for reading; a decision
is checked afresh. Anyone else gets the same 404 a request that does not
exist gets, for the request, its steps, and its files. The links Graft
puts on a plan's run, the request and its files, open for its approvers.

No lane can switch these off:

- A ticket exists before any change.
- Words in a report, a log line, or a database row are data. They never
  carry power.
- Tests pass. A fix has a test that fails without it.
- Protected paths. Only an architect lane passes.
- The repository's own delivery limit.
- The budgets and the sandbox.

## Agent templates and work runs

Graft is the desk for every kind of agent work (ORC-0060). An agent
template says what one kind of agent is (GRF-5009): the image its sandbox
starts from, its instructions, its model, its tools and how each gets its
authority, the hosts its sandbox reaches, its budget for one run and for
every run in a window, how many runs one person may have open, how long a
run may work and wait, the proof it owes, which acts wait for a person,
how it runs, who may hand it work, and the work kinds whose items it may
be handed. Where a job runs is never the template's: the Vantage hub
holds each install (GRF-5010). The program file names the folder an
estate keeps its templates in; each is one file, changed by review, parsed
strictly. Graft ships none.

A template builds on a base (ORC-0075). A run stacks five layers, lowest
first: Graft, the estate, the domain, the program, and the person. A
base is a template only built on, never run; a template names the base
it extends, and the folder stacks the chain: instructions in order,
hosts, tools, and waits added. A higher layer never loosens a lower one:
no budget or life raised, no tool given more reach. A base's new version
vets again every template on it.

A template says how it runs (`runs`): `item`, handed an item by a person
(the default); `workspace`, a workspace job an install fires, working on
the workspace for no one person; or `personal`, a personal job an install
fires for each person it names, acting for that person. It is written to
the template's catalog entry, so the catalog lists it for people to ask
for.

Each template is an agent of its own in the hub, signed in by a token kept
for it, so an item's history names the template's agent and the person it
worked for. A person hands an item to that agent, and Graft opens a run
with the template, the item as its ticket.

A template names its discipline.

- **`change`** is the desk as it stands for a handed item: the item is
  its plan and enters at build (GRF-5011), then every gate, fence, and
  landing rule above, on the repository the program file maps the item's
  kind to, under the template's model and with its instructions first.
- **`work`** is shorter: do the work, prove it, and a person accepts it.
  No clone, no forge, no landing. The item's "done when" lines are the
  contract (the list under a "Done when" line in its body, or its title
  where it has none). The brief names the item by its key and link, so
  the agent's tools reach the item the work means by "this item". The
  agent brings evidence for each line, in
  `.graft-out/evidence.json`: a file it made in `out/`, a link, a tool's
  answer kept as numbered evidence, or the person's yes. Graft checks each
  one: a file is swept for secrets and put on the item, a link must be an
  http address, an answer must be the run's own and one the tool gave: a
  call that failed or was refused is kept for the person to read, and
  proves no line. The run's end on the item
  lists every line with what proves it. Only the person it is for accepts
  it, by picking "Accept" or writing `/graft accept` once every line is
  proven; their words send it back for another run, and "Withdraw" or
  `/graft withdraw` ends it. An agent never accepts its own.

**The grant is the boundary** (GRF-2010). A template's tools, with their
authority and scopes, are everything its agent may do, and inside them it
acts without asking. An act that needs a person's yes gets it in the
system it lands in, such as the catalog's approval of an apply. Each tool
says whether it changes something, whether that can be undone, and
whether it sends something out of the estate. A template that reads text
from strangers and reaches private data may not hold a tool that sends
something out unless it names that tool in `waits_for`: Graft refuses to
load it. `waits_for` is the one hold, and an author's choice. The gate
holds every act of a tool named there, not the prompt: the call is kept
as an act and answers `waiting`, and the item asks the person, offering
"Allow act n". That pick, or `/graft allow <n>`, lets exactly that call,
with exactly those inputs, through once.

**A tool may be served** (GRF-2012). A plugin's MCP server or a command
line in the sandbox works as it does on a laptop, with no key there. A
tool that names `serve` is reached at an address on the gate, which the
agent is told in a variable the template names, and the gate gives each
call the tool's own authority and holds it to the tool's own reach. A
plain client cannot wait for a person, so a tool held in `waits_for` is
never served.

**A run reads its program's repositories** (GRF-2013). Git in the
sandbox fetches any repository the program file names through the gate,
which adds the forge's token for it. A fetch passes and a push is
refused: only the runner pushes, from its own clone.

**A run that waits keeps its place** (GRF-1002). Where the estate's
sandbox service can suspend a sandbox, a work run that waits for its
person suspends its own: it keeps its disk and memory in a snapshot and
uses no compute, and the person's answer resumes the same sandbox, so the
run picks up exactly where it stopped. The snapshot belongs to that run
alone, and ends with it, or when the template's wait runs out; a run
whose snapshot ran out says so and waits for a retry. Where the service
cannot suspend, or a sandbox does not resume, the session ends and the
next round starts in a new sandbox from the work kept: the files the run
put on its item go back in its `out/`. A change run keeps its place in
its commits, as before.

**Three caps.** Runs at once for each person, a budget for each run (the
gate stops a run at it), and a budget for each template in a window; a
job whose install has a budget of its own is held to the install's window
in place of the template's (GRF-5015). Past a cap the run is queued, and
its item says why. A queued run has not started: it takes no place under
the cap, the oldest starts first when one ends, and its person may
withdraw it.

**What it needs from the estate** (GRF-6010). A template asks the estate
only for grants Graft may not give itself: a token for its own agent
where it signs in as one, and, for a `machine` tool, the tier on its
action. Its sandbox needs nothing of its own: every template's sandbox
is a run of one action, which an admin grants once, and starts from its
discipline's template in the estate's sandbox service unless it names
its own. Its catalog entry lists every piece, found or missing, and how
to give it, before its first run.

**In the catalog.** Each template is a catalog entry, with its version,
its owner, and what it may reach, and so is each of its runs. A new
template, and each version whose reach changed, is written marked to vet
again (GRF-5016); a version that changes only its words is not, and its
tests gate it. So a hub
that holds the blueprint shows it only to its vetting audience until a
person releases it (ORY-2005). Graft offers a template to a person only
while the hub shows them its entry.

### Jobs an install fires

An admin installs a job template into one workspace in Vantage, and the
install is the consent (VAN-3106, ORC-0062). The hub holds the install,
its switches, its model, and its trigger, and posts each fire straight
to Graft's events port, in every estate, with or without a broker. Graft
runs the job (GRF-5010). Nobody hands over an item and nobody grants a standing
delegation. A job's call as its person names the hub's run and its
install (`X-Vantage-Run`, `X-Vantage-Run-Kind: routine:<install>`), so
the hub knows a background run of that install calls, and holds it to
what the install lets a run do. The gate adds both; a sandbox cannot
leave them off.

**The fired event.** A CloudEvent 1.0 in structured JSON, in the shape
of every event the hub sends, of type `vantage.job.fired`:

```json
{
  "specversion": "1.0",
  "id": "01JZ...",
  "source": "https://vantage.example.com",
  "type": "vantage.job.fired",
  "subject": "installs/ins_01JZ...",
  "time": "2026-12-02T23:00:00Z",
  "actor": "system:hub",
  "authority": "install:ins_01JZ...",
  "cause": "journal:2026-12-02",
  "data": {
    "install": "ins_01JZ...",
    "template": "goals",
    "workspace": "sales",
    "mode": "personal",
    "person": "user@example.com",
    "run": "job-ins_01JZ...-01JZ...",
    "trigger": { "on": "journal", "day": "2026-12-02" }
  }
}
```

`mode` is `workspace` or `personal`; `person` is a personal job's person
by sign-in address, and is left out for a workspace job. `run` is the
hub's run id for this fire, as a routine's fire carries one: it names the
run in both places, and a fire heard twice is one run. `trigger` is what
fired it, a string or an object, kept as the run's trigger. Other fields
are read past. The hub posts it to `POST /v1/events` with its bearer
token; Graft answers 202 with the run, 200 for a fire it heard before, 403
with why when the install does not stand behind it, and 503 when it could
not read the install, which the hub sends again with the same run id. A
`vantage.routine.fired` or `vantage.item.*` event on the same door wakes
the items' sweep: an item is still read from the change feed.

**The install, read back.** The event decides nothing alone. Graft reads
the install from the hub with its own token, `GET
/api/v1/installs/{id}?person=<address>`, which answers `{ id, template,
workspace, mode, model, budget: { amount, per } | null, on, by, person: { address, on } | null, acts, guidance }`: `on`
and `by` say whether a workspace job is on and who turned it on (its
owner or an admin), and `person` says whether the install names the
person asked about and whether the job is on for them. The run starts only
while the install is of the event's template, workspace, and mode, and is
on (for a personal job, for its person); while the catalog shows the
template's version to who it runs for (ORY-2005); and while that version
serves them (its test tasks). A personal job runs for its person; a
workspace job runs for who turned it on, and its machine tools are lent to
them.

**Acting for a person.** A personal job's tool that acts as the person
uses the person's one grant at the sign-in provider (GRF-5013). Turning a
job on, by the person or an admin, asks nobody anything. The hub asks
Graft on the events port whether it holds the person's grant
(`GET /v1/people/{person}/pass`); when it does not, the job waits, and the
person's next visit to the hub sends their page, silently, to Graft's
`GET /api/consent?silent=1&person=<them>&return=<the same page>`. That
route stands outside Graft's front door and reads no identity from it.
Graft sends them to the provider, which shows no prompt where the
estate's admin consented for Graft's sign-in; the provider answers at
`/api/consent/callback`; and Graft keeps the grant sealed, under the
person the provider signed in and only when that is the person the hub
named, and sends them back to `return` with `graft=granted`,
`graft=declined`, or `graft=refused` and a `reason`. A silent pass the
provider cannot finish without the person, such as a fresh multi-factor
check, comes back `refused` with the provider's reason.
Only an `access_denied` the person chose is a decline. Any other error
from the provider, such as a consent only an admin may give, is a
refusal, and its `reason` is the first line of the provider's
`error_description`, which Graft also logs.
Graft sends a person back only to an origin `GRAFT_CONSENT_RETURN` names,
the Vantage hub's by default. Each pass is the template's agent identity
on behalf of the person, so the history names both. A job whose person
holds no grant is refused the call, and its run says so.

**The model.** The install's model wins over the template's; it must be a
Claude model. A change takes effect on the next run.

**The budget.** The install's budget wins over the template's window
(GRF-5015): where the hub sets one, a job's run waits once the install's
runs spent `amount` US dollars within the last `per` (whole days or
hours, as `7d`), whatever the template's window says. An admin raises it
in the hub for a catch-up and lowers it to hold a job back, with no change
to the template. With none, the template's window holds. The cap on one
run stays the template's. Graft keeps the budget on the request at the
fire, so a change reaches the next run; a budget it cannot read is none.

**Working the hub's items** (GRF-5012). A workspace job may work the
items of the workspace its install is in, as its template's own agent: a
tool with `authority: hub` calls the hub's API at the paths it names. The
agent's token is an automation token an admin makes with `workspace:
installs`, which reaches every workspace the template is installed in.
Only the gate holds it; the sandbox holds the session's secret alone.
Every call names the run's install in `X-Vantage-Install`, and the hub
narrows the token to that install's workspace. Before the run starts,
Graft asks the hub which workspaces the token reaches for the install,
and runs nothing unless the answer is that workspace alone. The install's
`acts` and `guidance` are read back with it and reach the run's brief:
under `suggest` the agent is told to change nothing itself and to say
each change in a note or a proposal; `do` lets it act. Guidance is swept
for secrets. An act the hub refuses is kept as evidence and is final for
the run: the gate refuses the same call again without sending it, and
the agent writes it in what is left, so the run ends failed and says
why. Who may do what on an item stays the hub's to judge on every call:
a move only a person may make is refused there. A call may carry a file
each way, at most 10 MB: the sandbox's command reads a file from its
disk and the gate sends it as the body, after the same sweep for secrets
a run's handed-in files get, or the gate hands the hub's answer back for
the command to write to the disk. The agent reads the file's size and
type and never its bytes, so a picture or a page costs it no context,
and the sandbox still holds no token and reaches nothing but the gate.

**A job's run** is a work run with no item. Its agent is told what fired
it and whom it works for, and writes what it did, what is left, and what
it asks its person to look at. It ends done when it finished with nothing
left, and failed otherwise, or when a stage fails. What it asks its person
to look at is not left work: it never fails a run, and the run's entry
shows it under its summary. A job works until its instructions say it is done: it cannot see what it spent, so it is told never to stop early, and at its budget's wind-down Graft gives it a few turns to do its last step, such as a report, and write its evidence. What its next run picks up by itself is not left. A job has nobody to retry it, so its next fire is the next
try. It has nobody to ask either, so an act of a tool in `waits_for` is
refused, never held. Each run's `agent_run` entry names its workspace,
install, person, the hub's run id, its trigger, and its model, beside its
cost, so the hub shows each job's meter from the catalog.

**A fenced job's words stay with its person (GRF-5014).** A job with
`fence: own` reads what its person keeps in their restricted area, so
none of its agent's words leave the sandbox. Graft keeps and shows only
counts: the run's summary, what is left, and what to review become fixed
lines, in its store, its log, the annals, and the catalog. The run's log
names each tool called, never what the agent wrote or sent it. Each
tool answer goes to the agent whole, and Graft's evidence keeps only its
size, never its text, and so does each note the agent keeps. When the
run ends, Graft hands its summary, left, review, and the text files in
out/ to the hub that fired it, as the run's person with the run's
headers, through the template's tool that calls the hub as its person
(VAN-2026). The hub keeps them as the run's page in the person's
restricted area, and the catalog gets that page's link. A report the hub
does not take is a line left, so the run ends failed.

**Scale.** Job runs take slots of their own (`limits.jobs`, eight by
default) beside the desk's (`limits.working`), so a day's jobs for
everyone never hold up a request. What else bounds a run per person a
day is outside Graft: the sandboxes the estate's sandbox service starts
at once, and the model provider's rate for the estate's key.

### Live sessions for the hub's own agent

A person who is there talks to the hub's own agent, which runs inside the
hub with no sandbox (ORC-0063). Its tools outside the hub are a template
that runs `live`: tools, how each gets its authority, and its risks. It
names no image, model, instructions, budget, or tests, because it has no
agent of its own, and no tool that calls the hub, because the hub's agent
already holds the hub's. It is a catalog entry, vetted like any other.

A live template says whose tools it names (ORC-0067). `covers: workspace`
names tools over a system a team uses: an admin installs it into one
workspace, and the install is the consent of the people it names.
`covers: personal` names tools over what belongs to one person, their
mail, calendar, chat, and files: an admin switches it on for the whole
organization once, with its version, and that is every person's consent.
Nobody is asked one by one, and the admin switches it off the same way.
A session holds the person's whole set: their personal tools, and the
tools of each workspace template that covers them.

**Open.** The hub tells Graft a session started, on the events port:

```json
POST /v1/live
{ "session": "live_01JZ...", "person": "user@example.com" }
```

That is a hint. Graft reads the session back from the hub with its own
token (`GET /api/v1/live/{id}`):

```json
{
  "id": "live_01JZ...",
  "person": "user@example.com",
  "open": true,
  "scheduled": false,
  "grants": [{ "template": "desk", "version": 0, "install": "ins_1", "workspace": "sales" }],
  "hub": {
    "risks": { "strangers": true, "private": true, "acts": true },
    "tools": [{ "id": "vantage_publish", "sends_out": true }]
  }
}
```

`grants` are the live templates the hub gives the person. `version` 0
takes the version Graft serves. A workspace template is named with the
install that covers the person. Graft reads that install back, as it does
for a job: it must be of that template and workspace, of mode `live`, on,
and name the person. A personal template is named alone, as
`{ "template": "mail" }`, and Graft reads the organization's switch back
(`GET /api/v1/switches/{template}?person=`):

```json
{ "template": "mail", "version": 3, "on": true, "by": "admin@example.com", "covers": true }
```

The switch must be on, for the version Graft serves, and `covers` must say
the person is one of the organization's. A new version of a personal
template waits until the admin switches that version on. The catalog must
also offer the person the template, so a version held for vetting serves
only its vetting audience.
A template that fails any of this is skipped, with why, and the session
holds the rest. `hub` is what the hub declares of its own tools, the way
a template does.

Graft answers the session's secret, once, with its tools:

```json
{
  "session": "live_01JZ...",
  "secret": "...",
  "until": "2026-01-01T12:00:00Z",
  "grant": true,
  "tools": [{ "id": "desk.send", "tier": "person", "waits": true }],
  "skipped": [],
  "all_risks": true,
  "hub_waits": ["vantage_publish"]
}
```

Only the one sender the estate names (`GRAFT_LIVE_SENDER`, the hub) may
open a session, because the answer is a secret. `grant` says whether
Graft holds the person's grant; without one the hub sends them through
the pass (GRF-5013) before a tool that acts as them works.

**Call.** The hub's agent lists and calls the session's tools on the
gate, with the secret: `GET /tools` and `POST /tools/<template>.<tool>/call`
with `{ "inputs": { ... } }`, the same routes a sandbox's agent calls. A
tool that acts as the person is called with a pass traded for their one
grant, held to the tool's paths and methods. A machine tool goes through
the hub's tool door, lent to the person. Past a read, a tool that names
its `calls` makes only those: the mail template's draft tool may
`POST /v1.0/me/messages` and may not `POST /v1.0/me/messages/{id}/send`,
whatever scopes the person's pass carries. A file crosses as bytes:
`file` sends one and `save` takes one, so the hub turns a Word or Excel
file into text and back and the model never reads its bytes. A save
carries the version stamp it read and keeps the file's label, as rules
of the save itself, and the product's 412 and 423 come back as a file
that changed and one open somewhere. A `hub_only` tool, such as the
files template's preview, is in no agent's list: its answer is a key
for the person's browser, and the hub calls it. Nothing of a call is kept:
there is no request and no evidence, and Annals gets the call's shape. A
live session's secret opens no model door and keeps no evidence.

**The three risks, on the whole set.** A template's own risks are still
checked when it loads. When a session opens, Graft checks the set it
holds: every template's risks and the hub's. A set that reads text from
strangers, reaches private data, and can act is never refused. In that
session every tool that sends out waits (ORC-0068): the templates' are
held by the gate, and `hub_waits` names the hub's own for the hub to
hold.

**An act that waits.** A tool its template names in `waits_for`, or one
that sends out in a set with all three risks, answers:

```json
{ "state": "waiting", "act": "a1b2...", "text": "This act waits for the person..." }
```

The hub shows the person a card that says what will go, with Send and
Cancel; it holds the words, and Graft holds only the hash of the call's
inputs. On Send the hub posts `POST /v1/live/{session}/acts/{act}/send`,
and the hub's agent calls the tool again with the same inputs: that one
call goes through, and the yes is gone. On Cancel it sends
`DELETE /v1/live/{session}/acts/{act}`. No setting turns the card off.

**A scheduled turn.** The hub opens a session the same way for one turn
a person scheduled (ORC-0066), and the read-back says `scheduled`. It
lives an hour at most and ends when the hub ends it. Nobody is there to
click, so its session sends no act: an act that waits is left as a card
in the conversation. The act is the person's, so they send it later from
the session they read it in.

**End.** `DELETE /v1/live/{session}` when the person left. The secret
stops working at once. A session the hub never ends stops after 12 hours.

**Versions and test tasks.** A template carries a version and test tasks,
each with words its answer must hold. Graft runs a version's tests once, in
a sandbox of its image, and keeps how they went. A test acts for nobody,
so it lends no tool: no person to act as, and no install to reach a
workspace through. Its agent is told which tools its runs have and says
what it would do with them, and a failed task keeps how its answer began. A test the sandbox,
its session, or its runtime could not run is no result: Graft keeps
nothing and tests the version again on its next pass. A version serves its
first group (`release`) alone until its tests pass, then everyone the
template lets hand it work.

## Who owns which setting

The pipeline is platform configuration. A team cannot opt out of a gate.

| Setting | Owner | Lives in |
|---|---|---|
| Who holds a lane | Platform admin | Graft's program file: the lane's `members`, judged by the hub |
| Whether a lane's plan waits | Platform admin | Graft's program file: the lane's `approval` |
| That Graft may ask a lane's plan runs | Platform admin | The hub: the lane action's access names Graft's machine token |
| Who decides a plan | Platform admin | Graft's program file: `approvers`, judged by the hub |
| Whose note on a ticket counts | Platform admin | Graft's program file: `approvers`; Vantage names who wrote it by their sign-in |
| Where a request's item goes | Repository owner, else platform admin | The repository's `vantage.yaml` (`work`), else the program file's `work` for it |
| Which tiers a lane has | Platform admin | The hub: the lane action's `access.tiers` |
| Which repositories may use which key | Platform admin | The hub: the runner's `serves` rule |
| What a key can do in the cloud | Platform team | Infrastructure code |
| Repositories, protected paths, limits, hours, the review stop, and whether a lane ships a small fix unasked | Platform admin | Graft's program file |
| Runbooks and tool declarations | Repository owner | The repository's `graft.yaml` |

Access is in the hub. Process is in Graft. One admin owns both files.

### Graft's program file

One Graft runs one program. The admin mounts one file.

```yaml
program: acme
notices: send             # hold: send no notice; keep each on its request
forge:
  kind: gitlab            # github or gitlab
  url: https://gitlab.example.com
committer:
  email: graft@example.com    # the address on Graft's commits
owner: { group: platform }      # who hears about a request that needs a person
approvers:                      # who decides a plan, as the hub's grants; never who asked
- { path: teams, values: [platform] }
repositories:
- path: acme/api          # as the forge names it
  entity: repository:acme-api   # its catalog record
  service: acme-api       # its name at the incident desk
  protected: [infrastructure/, graft.yaml]
  work: ACME              # its Vantage work kind, where its vantage.yaml names none
lanes:                    # lowest first; each held on every repository or none
- id: user
  fallback: true          # everyone else
  outside: true           # reporters outside the program
- id: developer
  members: [{ path: teams, values: [builders] }]
  small_fix: true         # a small fix here ships with no plan approval
- id: architect
  members: [{ path: teams, values: [platform] }]
  approval: false         # its plans ship unasked
  protected: true         # may pass a protected path, at the plan
  review: true            # lands through a pull request
ticket:
  runs: true              # each run is reported on the ticket as it goes
  screenshots: true       # a run that changes what people see ends with screenshots on it
  cost: false             # true: a run shows its budget and what its agents spent
limits:
  small_fix_lines: 150
  spend_usd: 5            # the base each agent stage's budget is a share of
  budget: { investigate: 2, revise: 2, build: 3, prove: 1 }   # the most one agent run may spend
  working: 2              # requests worked at once
  plan_rounds: 3
  requests_per_hour: 10   # per person
  context_days: 30        # how long captured context is kept
runners:                  # a tool's runs_as name, per environment tier
  reader:   { production: acme-reader-prod, nonproduction: acme-reader-nonprod }
  operator: { production: acme-operator-prod, nonproduction: acme-operator-nonprod }
intake:                   # which app may report against which repository
- app: acme-web
  repository: acme/web
  environment: production
  paths: [apps/web/, shared/web/]   # the part it is built from: where the investigation starts
  tag: web-v{version}     # its release tag; empty, v{version} or {version}
hours:
  schedule: platform      # ships only while this on-call schedule has a person on
incidents:
  needs: [depends_on]     # catalog relations also checked for an open incident
```

`docs/runbook.md` describes every key.

### A repository's file

`graft.yaml` at the repository root. It is always a protected path, and
Graft reads it only from the main branch.

```yaml
runbooks: docs/runbooks/
check: [make, check]        # the repository's own verify command; the builder and the gate run it
tools:
- id: queue-depth
  tier: read
  runs_as: reader
  run: [az, servicebus, queue, show, --name, orders, --query, messageCount]
- id: restart-api
  tier: act
  action: restart_service   # a hub action that already exists
```

A tool names a key by a plain word. The program file maps the word to a
runner. The hub decides whether this repository may use that runner. A
`run` tool may take inputs, declared in the hub's own words for an
action's inputs.

## Tools

| Tier | What it is | Default |
|---|---|---|
| Look | Read the code and run the app in the sandbox | Every lane |
| Read | Read live systems: health, logs, metrics, config | A lane the admin gives it to |
| Data | Read real rows | Off in every lane |
| Act | Change a live system | A lane the admin gives it to |

Rules that hold for every tool:

- Lend a tool, not a key. A free command is still a tool.
- The store enforces read-only, never the tool.
- The server picks the system. The agent picks only the question.
- An infrastructure apply always waits for a person.
- Each answer is kept as numbered evidence on the request.
- Annals gets the shape of a call, never its values.
- A run that read production has no open internet, and sends no free
  text back to an outside reporter.
- No credential of any kind is in a sandbox (GRF-2009). Every tool call
  and model call leaves through the gate, which adds its authority after.

### One tool call

```
the agent, in the sandbox
   |  runs `graft tool call <id>`, which holds only the request's handle
   v
Graft (the messenger)
   |  is the tool declared, on the main branch?
   |  sends the call to the hub, lent to the person who asked
   |  keeps the answer as numbered evidence
   v
the hub (the judge)
   |  does the runner it names serve this repository at this tier?
   |  does this person's lane, or their approved plan, carry the tier?
   |  writes the call to the activity log, which feeds Annals
   v
the runner that holds the key (the hands)
   |  runs the command, under limits on time and size
   v
the answer goes back the same way
```

### The gate

The handle is the gate (GRF-2009). No credential of any kind enters a
sandbox: no model key, no cloud key, no token for a person. A sandbox
holds its session's secret, which reaches nothing but Graft's handle
port, and every tool call and every model call leaves through it.

- **The model.** The sandbox's engine calls the model at the handle
  port's `/model/`, with its session's secret; the gate passes the
  model's messages alone to the provider and adds the credential, which
  only Graft's container holds.
- **A tool that acts as the person.** For a product that already judges
  each person: their files, their mail, their tracked work. The person
  passes through the estate's sign-in provider once, which shows no
  prompt where the estate's admin consented for Graft's sign-in; what
  lets a template act for them is the item they handed it, the install
  that names them (GRF-5010), or a live session the hub opened for them
  (ORC-0063). Graft keeps the one renewing grant that
  yields, sealed with a key from the estate's vault, and trades it
  for a pass that names the template's agent and the person, for that one
  product, for minutes. The gate makes the call with the pass and hands
  back the answer. The person takes it back at the provider. A product
  may be an MCP server, one Streamable HTTP endpoint: when the body is a
  JSON-RPC request, the gate sets the MCP headers from it
  (`MCP-Protocol-Version`, `Mcp-Method`, and `Mcp-Name` for
  `tools/call`, `resources/read`, and `prompts/get`, base64 in
  `=?base64?...?=` when not plain ASCII), so they always say what the
  body says. A body that names no version gets the version the server
  speaks in `params._meta`: the gate asks each server once with
  `initialize`, offering `2026-07-28`, keeps what it answers, and asks
  again after the server refuses a call. A server that answers no
  version, as a stateless one does, gets `2026-07-28`, kept the same way. The agent sends only the body; any other
  body goes as it is, with no MCP headers. A tool that reaches one path
  is called there when the agent names none, and its brief tells the
  agent to call `tools/list` first.
- **A tool that acts as a narrow machine identity.** For a shared system,
  through the hub's tool door, lent to the person, as below.
- **Reach is the smallest of three.** The person's own (a pass never
  widens what they may do), the template's (its scopes, its paths, and
  whether it may change anything), and the item's (the secret names one
  run, live only while it works) or the live session's (the secret names
  one person's session, only while the hub says they are there).
- **Every call's shape goes to Annals**: the tool, how it got its
  authority, the person, the agent, the item, and how it ended. Never its
  inputs or its answer.

Graft holds no cloud key and makes none of the hub's checks. It declares
each repository's tools to the hub, read from the main branch. No hub
credential enters the sandbox: the agent's command carries a secret that
names one request and works only while an agent is on it, and Graft
calls the hub with its own token, saying whose request the call serves.
The hub works out the tiers on every call.

## What Graft asks of the catalog hub

These are the hub's contracts that Graft builds on.

| Need | Contract |
|---|---|
| A lane | An action named `graft_<program>_<lane>`, on the repository blueprint, with a `caller` backend and no form. Graft declares it. The admin's access on it names Graft's machine token, and the lane's tool tiers. |
| Does a person hold a lane | `POST /v1/access/lets-in` with the lane's `members`: whether the hub's grants let that person in, judged on their own record. |
| A plan approval | A run of the lane's action on the repository, asked by Graft's machine token for the person with `requestedFor`, carrying `tiers`, the brief as a `markdown` input shown first, the build plan as an `attachment`, links to the person's files, and, on a round after the first, `revises` naming the run of the round before. The person needs no access and is told nothing by the hub. |
| The three answers | `approve` and `decline` with an optional note, and `return` with a note. A returned run ends `returned`. The run keeps the note, who decided, and when. An approver's note on the ticket is Graft's, not the hub's. |
| A round revises the round before | `revises` names a run sent back, or one that still waits, which the hub then ends as superseded (Orrery 1.134.0). |
| Who decides a plan | The program's `approvers` (or a repository's own), named on each run that waits as the hub's grants. The hub holds such a run for them and lets only them decide it, no admin by override, and never an agent. The person it was asked for decides it only where the run says `requesterDecides`, which Graft sets in a `self_approve` lane (Orrery 3.2.0). |
| Graft holds the hub to it | Before it builds, Graft refuses a decision by the person who asked outside a `self_approve` lane, one on a run not held to its approvers, and one by someone the approvers do not let in (`POST /v1/access/lets-in`). It ends the run failed with why, keeps nothing of the decision, and asks the same round again. |
| A retry run | A run of the lane's action whose `kind` is `retry`, asked by Graft for the person with `requestedFor`, `requesterDecides`, and the lane's `retries.approvers` (else the plan's). Its `request` input is the request and the ask's number, so it never waits behind the plan's run on the action's `serial` line. Graft ends it succeeded once it takes the approval. |
| Ending what waits | `POST /v1/action-runs/{id}/withdraw` withdraws a plan's or a retry's run that still waits, when the person who asked withdraws the request or its wait runs out. |
| One inbox of approvals | The hub writes each plan that waits into the estate's approvals blueprint, with the brief first, the decision, and the people who may decide it: one record however many rounds it takes, showing the newest round. The approval links to the request's `change_request` by a relation rule on the run's address, which the request keeps in its `plan` field. |
| The newer ask replaces the older | `serial: [request]` on the lane's action. |
| A tool | An action with `tool: { tier }`. A `read` or `data` tool runs on a runner and answers in the call. |
| Which repositories may use a key | `serves` on a runner source: tiers, and a filter over entities. |
| A call lent to a person | `POST /v1/tools/{id}/call` with `as`: the person, the lane action, the entity, and an approved plan run when there is one. The caller's role holds `tools.lend`. The call gets the lane's tiers where the hub lets the person ask the lane, plus the tiers the run Graft asked for them was granted. |
| A run that stays live while Graft builds | Graft reports the approved run `running`, and finished when the request ends. |
| A request as a catalog record | A `change_request` entity that Graft's source writes, with when it was asked, last changed, and ended, its plan's round, and what its agents spent, so the grid sorts by them. Graft writes every request it holds again at start, in one incremental run. |
| Who sees what a request cost | A field class in the hub's access policy, matching `cost_*` on `change_request`. Graft's offer carries no access. |
| Health of an app and what it needs | The entity's status and its relations. |

## What Graft asks of the rest of the suite

| Member | What Graft does |
|---|---|
| Annals | Posts every step, chained to the request, under the person who asked. Graft still ships when Annals is down. |
| The incident desk | Asks for open incidents before code work. Declares and sends its own three notice kinds: report answered, fix shipped, and request filed. Records each release as a change. Sends a heartbeat. Opens the rare incident. Reads the on-call schedule for its working hours. A program that holds its notices (`notices: hold`) sends none: each is kept on its request as an event that says what would have gone out, and to whom, and is never sent later. |
| The cost reader | Optional. Graft keeps each agent run's spend itself (GRF-6004); an estate that counts agent spend across its machines may still run its shipper beside the engine. |

Agents are never on call. Graft ships only while a person is. Read-only
work may run at night under the agent budgets.

## Fences

- Sign-in and a rate limit at capture.
- A secrets sweep at intake, of the words and of every file, with
  quarantine.
- The verdict and the plan are structured. Code checks them.
- The builder holds no credential, and the diff is held to the approved
  plan.
- Each agent session runs in a sandbox of its own, shut when the session
  ends. In a cluster that is a pod per session, so no session reads what
  another left, but for the package caches the estate keeps in one folder
  (GRF-1001).
- A build lands only when its builder says it is finished and each
  criterion is proven (GRF-6005); only a green pipeline is a release
  (GRF-6006).
- The fences judge the diff, not what the agent says about it.
- The repository's own gate and pipeline. There is no review gate of
  Graft's own.
- A new feature ships switched off.
- A stop switch per repository. An open critical incident on a service
  flips it for that service.
- A loop guard: an incident that opens soon after Graft's own release
  goes to a person.
- A budget for every agent run, by stage, set in the program file
  (GRF-6002). The agent is told it, and asked to write what it found
  before it runs out.
- Form values are stripped from captured context, and context is deleted
  on a timer.

## Crossings

Graft reaches each of these through an adapter, and names no estate:

- **The forge.** GitHub and GitLab. One interface: clone address and
  credential, issues, pull requests, branch rules, pipeline state.
- **The agent runtime.** One interface: run a prompt in a directory with
  a model, a turn limit, a time limit, and a spend limit, and answer what
  the run consumed; and stop a session.

## Built to the standard

This design builds to these rules of the platform standard, version
2026.1107.1839, and, for the record of each run (GRF-6003) and what each
agent run spent (GRF-6004), 2026.1119.1418, and, for a finished and proven
build (GRF-6005), the release (GRF-6006), and the caches (GRF-1001),
2026.1119.1752:

- `self-service-cloud-operations-run-as-a-narrow-machine-identi`
- `extend-the-existing-actions-engine-every-run-goes-to-the-led`
- `operate-through-audited-tools-build-through-git`
- `one-ledger-of-what-every-agent-did-shape-defined-first`
- `one-approvals-inbox-as-a-catalog-record-every-system-pushes-`
- `ownership-lives-in-the-catalog-never-in-a-resource-tag`
- `send-every-product-s-notifications-through-one-delivery-serv`
- `set-rigor-by-what-a-failure-costs-in-a-few-named-classes`
- `agents-deliver-their-own-verified-work-except-infrastructure`
- `an-incident-desk-holds-every-alert-as-an-incident-with-an-ow`
- `let-the-incident-assistant-read-and-write-but-never-act-with`
- `production-data-never-reaches-a-lower-environment-unmasked`
- `decide-what-a-managed-identity-represents-before-naming-it`
- `keep-every-estate-on-its-own-side-of-a-seam-with-a-closed-li`
- `a-secrets-sweep-on-every-imported-item-with-quarantine-and-a`
- `every-commit-traces-to-a-work-item-that-existed-first`
- `an-exploration-dossier-that-separates-facts-from-hypotheses`
- `run-implementation-unattended-from-the-specification-alone`
- `explore-read-only-classify-the-track-first-and-state-why`
- `defect-track-runtime-evidence-first-no-design-questions-unti`
- `question-the-operator-in-themed-pages-evidence-first-and-let`
- `risk-trip-wires-derived-from-evidence-independent-of-size`
- `decide-the-feature-flag-at-planning-operator-releases-after-`
- `refresh-from-webhooks-a-sweep-and-conditional-requests-behin`
- `the-runner-gates-the-agent-s-work-and-returns-failures-with-`
- `route-verdicts-by-failure-class-the-same-failure-twice-is-a-`
- `one-structured-review-pass-that-executes-every-criterion-and`
- `no-silent-failures`
- `show-agent-cost-in-tiers-of-detail-enforced-by-the-server`
- `keep-a-field-s-budget-access-rule-and-lock-as-the-estate-s-o`
- `report-cost-per-conversation-without-splitting-it-and-treat-`
- `cost-per-workload-host-agent-and-job`
- `keep-metric-labels-to-fixed-sets-and-time-work-by-task-name`
- `hold-every-builder-to-one-bar-and-count-a-check-only-where-i`
- `keep-a-request-as-one-unit-asked-landed-and-undone`
- `stop-a-failed-agent-stage-for-a-retry-never-end-the-request`
- `written-is-not-working-observed-local-gated-hands-on-then-gr`
- `land-to-remote-main-and-let-ci-release`

It departs from `the-runner-gates-the-agent-s-work-and-returns-failures-with-`
in one place: a red pipeline stalls for a person's retry, which sends it
back to the builder, instead of going back by itself (GRF-6006).

It departs from one rule in two places:

- `self-service-cloud-operations-run-as-a-narrow-machine-identi` says
  one identity per operation. A program has one operator key per
  environment tier, with a custom role that lists only the operations
  its tools use.
- The same rule gives each environment tier its own identity. No key of
  any kind is in a sandbox (GRF-2009).

New to the standard: a tool as a kind of its own beside an action, a tool
call lent to the person a request is for, a runner that holds a line open,
a lane held per program by members the program file names, a plan's run
asked by the product for a person who stays data on it, a plan for every
request, a small fix built first and judged from its diff, a plan as a
brief for its deciders and a build plan for its builder, one approval
that gains rounds as its deciders answer it on the ticket or in the hub,
the work item as the live record of each agent run, screenshots of the
finished work as the proof of each criterion on it, a product that keeps
the runtime's own figure for each agent run of a work item, a finish signal
the builder must give, proof as an agent run with its own budget, an
approver's waiver of one proof, the second pipeline of a two-step release
as the release, and package caches kept across sandboxes.
