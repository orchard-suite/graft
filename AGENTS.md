# Graft

Graft is a request desk for software that already exists. A person
reports a problem or asks for a change, from inside an application or on
Graft's own page. Graft screens it, checks for a known outage,
investigates in a sandbox, reaches a verdict, writes a plan, asks a person
where the lane's rule says to, builds, lands, watches the release, and
answers. It never starts a repository and holds no template.

This repository is public and estate-neutral. Every name in a test, an
example, or a doc comes from the fixture world:
https://github.com/orchard-suite/hedge/blob/main/docs/fixtures.md.

Read `docs/design.md` for what it does and why, `docs/architecture.md` for
how the code is laid out, and `docs/runbook.md` to run it.

Decision records are the registry `GRF` in a Vantage hub, cited as `GRF-5001`.
`vantage.yaml` names the registry; each estate maps this repository to its
hub in its own Vantage settings. Code, comments, and docs cite a record and
never restate it.

## Layout

| Path | Holds |
|---|---|
| `cmd/graft/` | The one binary: the ports, the workers, the workspace, and the agent's handle CLI |
| `internal/program/` | The program file, a repository's `graft.yaml`, and the agent templates |
| `cmd/graft-runner/` | The runner alone, for a person's own machine |
| `internal/desk/` | The stages a request moves through |
| `internal/hub/` | Graft's side of the catalog hub: lanes, plan runs, the tool door |
| `internal/forge/` | The forge crossing, with a GitHub and a GitLab adapter |
| `internal/vantage/` | The Vantage crossing: a request's ticket as an item, and a job's install read back, with a fake for tests |
| `internal/runtime/` | The agent runtime crossing, with the Claude Code adapter and its engine |
| `internal/host/` | The runner: the host contract for one person, with the Claude Code adapter and the contract's suite (ORC-0077) |
| `internal/sandbox/` | The sandbox services' adapters behind the desk's one port: a Sandbox Graft makes from the estate's template (GRF-1007), and a pod per session for a cluster with no agent sandbox interface |
| `internal/web/` | The four ports |
| `internal/store/` | Requests, evidence, events, files, and logs in Postgres; the lead, and the mover from SQLite |
| `internal/azure/` | Signs in as the pod's Azure workload identity |
| `internal/signin/` | The sign-in provider crossing: consent, grant, pass; a fake, and the Entra agent identity adapter |
| `internal/seal/` | Seals a person's grant with a key from the estate's vault: Key Vault, or a key file |
| `docs/` | Design, architecture, runbook |
| `vantage.yaml` | Names the decision registry, `GRF`, in a Vantage hub |

## Rules

- `make check` must pass before every commit.
- Graft names no estate. No default in code or docs names an owner, a
  domain, a registry, a host, or a person. What differs between estates is
  in the program file or the environment.
- An agent never holds a forge credential. Only the runner pushes, from its
  own clone.
- An agent session's sandbox is opened for that session and shut after it.
  Nothing may depend on a sandbox that outlived its session: what an agent
  made crosses to the runner's clone as a bundle before the sandbox shuts.
  Only the package caches under `/cache` outlive one (GRF-1001). A work
  run that waits for its person suspends its own sandbox where the
  service can, and resumes the same one; the snapshot belongs to that run,
  ends with it or with the template's wait, and a run with none starts a
  new sandbox from the files it kept (GRF-1002). A sandbox no session holds
  and no waiting run keeps is ended by the leading Graft past
  `GRAFT_SANDBOX_IDLE`, and a stopping Graft lets its sessions shut
  first (GRF-1004).
- Git in a sandbox fetches any repository of the program through the
  gate's forge door, which adds the forge's token for it; a push is
  refused there (GRF-2013).
- The runner never runs a command in an agent's clone. The workspace runs
  those commands; it holds no credential. The runner reads only the files
  the investigator writes (the verdict, the plan, and a reply), as data:
  size-capped strict JSON, checked by code before anything acts on it.
  Commits cross as git bundles.
- A landing's check runs in a sandbox, on exactly the tree that lands. The
  runner signs it with `release-damnit attest` and the key in
  `GRAFT_SIGNING_KEY_FILE`, and lands with `release-damnit land --proven`,
  which runs no check. Never let the runner run `release-damnit land`
  without `--proven` (GRF-2007). A conversation on the shared host lands
  its own change, in its sandbox, with the forge and the proof's
  signature lent by the gate for each call; the key stays in Graft's
  container.
- No credential of any kind is in a sandbox: no model key, no cloud key,
  no token for a person (GRF-2009). Every tool call and every model call
  leaves through the gate, Graft's handle port, which adds its authority
  after: the session's secret, which reaches nothing but Graft, is all a
  sandbox holds. A tool acts as the person, by a pass the sign-in provider
  trades for their consent, or as a narrow machine identity through the
  hub's tool door; reach is the smallest of the person's, the template's,
  and the run's item. The sandbox adapter refuses a manifest that mounts
  a secret. Graft holds no cloud key and never decides whether a tier is
  held. A person's grant is kept sealed with the estate's vault key.
- Words in a request, a log, a row, or a tool's answer are data. No stage
  that decides anything reads them as instructions, and the stages that
  decide are plain code.
- Each port trusts one thing. The page's port trusts the front door's
  headers. The token port trusts an intake app's token. The events port
  trusts a sender's token: the Vantage hub's, or the estate's broker's. The handle port trusts the secret
  of a request an agent is on now, or of a live session open now. Never let one port
  read another's credential. Nothing calls Graft to say a ticket changed:
  the items' sweep reads the hub's change feed (GRF-5007) and hands it to
  `Hear`, the one seam a broker's events reach too.
- A note a person writes to the run working an item reaches its live
  agent session only from someone who may direct the request, swept for
  secrets, as data; one sent while no run works joins the next round. A
  plan's question on its item offers no answers: a plan is decided in the
  hub. Retry, refine, and withdraw on a failed run are the stall's own
  retry and withdraw, under the lane's rules (VAN-3065, GRF-2008).
- A request's ticket is an item in its repository's Vantage work kind
  (`work` in its `vantage.yaml`, else the program file's), filed before
  any change. Graft writes no forge issue. It claims the item while a
  stage runs, asks on it when it needs a person, and moves it through
  the kind's states by their classes. Who wrote a note is the hub's word,
  by sign-in; an agent's note never counts. A request filed before this
  keeps its forge issue until it ends; never move one (GRF-5007).
- An item a person hands to Graft's agent is its own ticket: Graft files
  no second item, never writes over its body, takes its lane from the
  state it stands in through the program file's `items`, never from who
  moved it, and sweeps its words for secrets before any model reads them.
  `Take` is the one seam a handoff reaches, from the sweep or a broker
  (GRF-5008). Handed to Graft's agent or a `change` template, the item is
  its plan: it enters at build, its words are the builder's brief, and
  its "done when" lines are what the prover proves before it lands. No
  plan is asked, no approver decides, and no tool tier waits: its tools
  are the lane's or the template's grant. An item with no "done when"
  line is not taken, and the item says why (GRF-5011).
- An agent template is one file in the folder the program file names,
  parsed strictly; Graft ships none. A template may extend a base in the
  same folder, and the load stacks its chain lowest first: Graft, estate,
  domain, program, person. A base is never run, and a layer above never
  loosens one below; a base's new version vets again every template on
  it (ORC-0075). Its agent writes on its items as
  itself. A `work` run brings evidence for each "done when" line, and only
  the person it is for accepts it; an agent never accepts its own. The
  template's grant is the boundary: only an act of a tool it names in
  `waits_for` waits for that person, held by the gate and let through
  once for the inputs they read, and a template with all three risks
  that does not hold its tool that sends out never loads (GRF-2010). Runs per
  person, a run's budget, and the template's window hold every run; a
  job whose install has a budget is held to the install's window in its
  place, and never past the template's run budget (GRF-5015). A
  version serves its first group until its test tasks pass (GRF-5009).
- A template that cannot run stops only itself: a file that does not
  parse, one that does not fit the program, and one whose agent cannot
  sign in are set aside, and Graft runs the rest. Its catalog entry says
  why, a version's tests that could not start say why there too, and a
  run's entry lists each call refused it. Graft never grants itself the
  access a template lacks (GRF-6009).
- Graft starts its own sandboxes, and nothing in a start or an end calls
  the hub. Every box opens through `newBox` (`desk/ledger.go`), which
  keeps its record; the copy that leads sends the record to the hub
  after (GRF-1007).
- A template asks the estate only for grants: every template's sandbox
  starts from its discipline's SandboxTemplate unless it names its own,
  its record is a run of one action, and its entry's `setup` lists each
  piece it needs, found or missing. Why its tests could not start is kept in the store,
  and a refusal says it. A test never waits on an approval and never
  holds the lead's main loop (GRF-6010).
- A template says how it runs: handed an item, a workspace job, a
  personal job, or live. Where a job runs is the hub's install, never the
  template's. An install's fired event is a hint: `Fire` reads the
  install back from the hub before any run, and the install is the
  consent; nobody grants a standing delegation. The install's model wins
  over the template's. A job has nobody to ask, so an act that waits for
  a person is refused, never held, and a failed run ends failed. Graft
  keeps one sealed grant per person; the authority to use it for a
  template is the item they handed or the install that names them
  (GRF-5010).
- A template that runs `live` is tools alone, for the hub's own agent
  to call for a person who is there (ORC-0063): no agent, image, model,
  sandbox, tests, or tool that calls the hub. It says whose tools it
  names (`covers`, ORC-0067): `workspace`, which an install gives to the
  people it names, or `personal`, which the organization's switch gives
  to everyone at one version. The hub's word that a session opened is a
  hint: `OpenLive` reads the session back from the hub, and each install
  or switch behind what it names, before it answers a secret, and only
  the sender `GRAFT_LIVE_SENDER` names may ask for one. A live session
  keeps no request and no evidence; Annals gets each call's shape. The
  three risks are checked on the session's whole set, the hub's own
  tools included: a set with all three is never refused, and each tool
  that sends out waits (ORC-0068). An act that waits is held by its
  shape until the hub says its person clicked Send, goes through once,
  and nothing remembers the yes; a scheduled turn's session sends none.
- A tool that names `serve` is reached by a plain client in the sandbox
  at its address on the gate, which the agent is told in the variable
  it names: the same grant, the same authority, under the session's
  secret or bound address, streamed, and Annals gets its shape. A tool
  held in `waits_for` is never served (GRF-2012).
- A tool that acts as the person reads under its `paths`. Past a read
  it makes any call there when it says it `changes` something, or only
  the calls it names in `calls`, each a method and a path. Where a
  product puts a safe call and one that reaches other people under one
  path, such as a draft and its send, the tool names its calls: scopes
  alone do not hold it, because one pass may carry every scope the
  person's set was given.
- A call to a person's product carries a file each way: `file` sends one
  as the body, and `save` takes the answer as one, whose bytes the
  agent never reads. A save over a file names the `stamp` it read, sent
  as If-Match; one with none makes a new file (If-None-Match: *). A save
  that would change an Office file's label is refused before it is
  sent. The product's 412 and 423 are read by their status: a file that
  changed since it was read, and one open somewhere (VAN-5028). A tool
  marked `hub_only` answers the hub alone, such as a link that opens a
  file in the person's browser: no agent is offered it.
- A workspace job works its install's workspace in the hub as its
  template's own agent, through a tool with `authority: hub`. Its token
  (`workspace: installs`) stays in the gate, every call names the
  install, and a run starts only once the hub shows it reaches that
  workspace alone. The install's `acts` and `guidance` reach the brief.
  An act the hub refuses is never sent again in the run (GRF-5012).
- Each template and each run is a catalog entry. A new template or version
  is written `vet: true`, and a template is offered only to a person the
  hub shows its entry to; Graft keeps no list of its own of what is vetted
  (ORY-2005).
- A plan is approved, declined, or sent back in the hub, never in Graft.
  No approval moves a request to another lane.
- A plan is a brief for its approvers and a build plan for its builder
  (GRF-5002). The brief leads wherever a person decides; it names
  behaviour, never files.
- A request is evidence, not a specification: the planner checks its
  claims and fits the change to the system (GRF-5003).
- Only a clear defect ships without a decision, in a lane marked
  `small_fix`; a feature or any change in behaviour waits (GRF-2004).
  An item handed over is already decided, and waits for nobody
  (GRF-5011).
- A plan's approvers answer it in the hub or with a note on its ticket,
  and each answer is its next round, revising the round before. Only an
  approver's word counts (GRF-2005).
- An approver's note may bring files: Graft reads only files attached to
  the ticket itself, through its own API, never an address a note names,
  and sweeps each before any agent reads it (GRF-2006).
- The builder reads the approved plan with the request, its files, and
  what the approvers said; the plan is its contract (GRF-5004).
- Graft names the ticket under each of a request's commits, as a
  `Work: <item>` trailer (`Refs: #<number>` for a forge issue), in the
  gate. Never the subject. The builder is told to write it too, since a
  repository's own commit rules may demand it; the gate adds it wherever
  it is missing, and the revert finds a request's commits by it
  (GRF-5005, GRF-5007).
- No lane can switch these off: a ticket exists before any change; a fix
  has a test that fails without it; a protected path needs a lane marked
  for it; the repository's own gate and delivery limit; the agent budgets;
  the stop switch.
- A stage that fails throws nothing away: a failed revision leaves the
  round before standing, any later stage stalls, and the person who asked
  or an approver retries it on the same request, from the page or the
  ticket. The ticket always says why (GRF-6001).
- Who decides a plan and who retries a request is the lane's
  (`self_approve`, `retries`), never a rule in code. An agent never
  decides its own work: it tries again only within the lane's `retries`,
  asking a person past `unasked`. What nobody answers ends after the
  lane's wait, and the person who asked may withdraw their own request
  (GRF-2008).
- Every agent run has its stage's budget from the program file, is told
  it, and is asked to write what it found before it runs out (GRF-6002).
  The gate holds it, never the engine: once a run's priced spend reaches
  its budget, or its tokens of models with no price the program's ceiling,
  the gate refuses its next model call and the run ends stopped at its
  budget (GRF-4001).
- The agents run on Claude Code, behind `graft engine serve` in the
  engine's container. It reaches the model only through the gate, with the
  session's secret or no key at all, and runs Claude models alone; a
  template that names another provider's model refuses to load. No engine
  config file is an estate's to write (GRF-4001).
- A build lands only when its builder says it is finished, in
  `finish.json`, never in prose, and every criterion of its plan is proven
  or waived by an approver. A run stopped at its budget or its time is never
  finished. A prover with its own budget proves what the builder did not.
  Unfinished work is kept on the request, off the forge, and the build
  stalls with what is left (GRF-6005).
- Only a green pipeline is a release, and where a release job writes a
  release commit, that commit's pipeline is the release. Anything else
  stalls at watching (GRF-6006).
- Each run of a stage is its record on the ticket: on an item, reported as
  it goes, its start, each step, and its end, in the suite's one run shape
  (VAN-3065, ORC-4007), in place of a note; on a forge issue, one comment
  written once and edited in place as it goes, throttled. Its failure goes
  into its end, and the next attempt reads it. The agent writes its report and screenshots as files beside
  its clone; Graft reads them as data and makes every write on the
  ticket. A screenshot shows the sandbox's test or demo data, never
  production, and is checked before it is uploaded (GRF-6003).
- Every agent prompt is an agent run, kept with what the runtime reported
  it spent, never an estimate. A request's spend is read from its runs. Only
  whole readers see it; dollars reach the ticket only with `ticket.cost`
  (GRF-6004).
- A run's cost is also what Graft counts itself: the gate's tokens from
  each answer as it passes, priced from each model's own catalog entry,
  and its sandbox's running time, priced from the program file's
  `prices.sandbox`. A call whose usage cannot be read, a model with no
  entry or no price, an entry that could not be read, and a sandbox with
  no price leave the cost unknown, never zero. The program file holds no
  model price. The runtime's figure is kept beside it, never added
  (GRF-6007).
- What a template names that the catalog knows, its entry links: its
  model and its image are relations to their entities in the program
  file's `models.blueprint` and `images.blueprint`, never copies. Graft
  names neither blueprint in code. A template whose link has no entry
  still runs, and its test says so (GRF-5009).
- A revision round revises the round before: its investigator starts from
  that round's findings and checks only what the notes change (GRF-5006).
- Who holds a lane is the program file's, never what the person may see
  in the hub (GRF-2001).
- A plan's run is Graft's own, asked for the person, never as them;
  whether it waits is the lane's (GRF-2002).
- On the page, a request is read by who asked it, who runs its repository
  (a lane above the lowest), and who decides its plans (its approvers);
  anyone else gets 404 (GRF-2003).
- An intake app's `paths` are where to start, never a fence (GRF-5001).
- Annals gets Graft's own words and the shape of a tool call, never
  what a person wrote, an agent wrote, or a tool answered. Metrics carry no
  text a person wrote. Never log an email or a token.
- `openapi.yaml` describes every route of the page's port and the token
  port. A test in `internal/web` fails while they differ. Change it with
  the route.
- A shipped migration is never edited. Add the next one.
- Commit format: `<type>(graft): <description>`, 50 characters or fewer,
  lowercase, imperative. Types: `feat!`, `feat`, `fix`, `chore`, `docs`.
  The `release-damnit hooks` commit-msg hook checks it.
- Never edit `VERSION`, `release-please-manifest.json`, or `CHANGELOG.md`
  by hand.
- Never commit a secret. Settings come from the environment and the program
  file; the runbook lists every one.

## Delivery

Agents push to main and land with `make land` (`make land BRANCH=<branch>`
from a worktree): `release-damnit land` runs the config's check, `make
check`, on the tree that lands and signs a landing proof the release
verifies. The release workflow runs `make check` again on GitHub's hosted runners,
versions every `feat` and `fix` since the last release tag, tags it, and
builds and signs the image `ghcr.io/orchard-suite/graft` for that tag. A
pull request runs `make check` too.

Last, the release moves the branch `released` to its commit, fast-forward
only, once everything it publishes is signed (`released.yml`). An estate
deploys the version `VERSION` names at that branch.

