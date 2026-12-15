# Architecture

One Go binary, one Postgres database, one program file, one agent runtime. The
unit of work is a request. `docs/design.md` says what a request goes
through and why; this file says where that lives in the code.

```
an app's server ─token──▶ ┌──────────────────────────┐ ──▶ catalog hub
a person's page ─headers─▶│ graft (ports + workers)  │ ──▶ incident desk
the agent's CLI ─secret──▶│                          │ ──▶ Annals (audit)
the forge's hook ─secret─▶└──────────────────────────┘
                              │      │        │
                 git, REST    │      │        └─socket─▶ agents' engine (graft engine serve → claude)
                              ▼      ▼ bundles, gate            │
                           forge   graft workspace ──▶ <work>/run/repo
                              ▲
                 <repos>/requests/<id>  (the runner's clone)
```

## Parts

- `cmd/graft`: wiring. `serve` runs the four ports and the workers.
  `workspace` serves the agent's clones. `git-credential` answers git with
  the forge's credential. `tool` and `evidence` are the agent's handle.
- `cmd/graft-runner`, `internal/host`: the runner of the host contract,
  alone and as `graft runner` (below, The runner).
- `internal/program`: the program file, a repository's `graft.yaml`, and
  the agent templates in the folder the program file names
  (`template.go`), the catalog blueprints a template's model and image
  link to (`links.go`), and the price sheet (`prices.go`), parsed strictly. An unknown key is an error, so a typo cannot switch a
  fence off.
- `internal/config`: the environment. Where to listen, where to keep
  things, and the addresses and credentials of what Graft talks to.
- `internal/store`: everything Graft keeps, in Postgres (ORC-3002):
  requests, their numbered evidence, their events, their runs, their agent
  runs and what each spent (`spend.go`), what the gate counted of each
  request's model calls and its sandbox's starts and ends (`meter.go`),
  the files people sent and each
  request's log (`files.go`), each repository's stop switch and last
  release, and the tool actions declared. A request is a few columns to
  filter by and one JSONB document. Migrations run in order, counted in
  `schema_migrations`, under a lock so copies that start together migrate
  once. `lead.go` is the lead and the per-request lock across copies.
  `move.go` is the mover from an older Graft's SQLite file.
  `storetest` gives each test a database of its own.
- `internal/azure`: signs in as the pod's Azure workload identity, for
  the database's password.
- `internal/desk`: the stages. `desk.go` runs a request through them.
  `intake.go` sweeps, matches, screens, and checks for incidents.
  `investigate.go` runs the investigator and checks its verdict and plan.
  `plan.go` decides what a verdict leads to and asks the hub about a plan.
  `brief.go` writes a plan's brief and build plan as Markdown. `rounds.go`
  takes what the approvers say of a plan, in the hub or on the ticket, and
  asks its next round.
  `handed.go` opens a request from an item handed to Graft's agent or to
  a template's (`Take`, GRF-5008, GRF-5009). `work.go` runs a work run:
  its caps, its agent in a sandbox of the template's image, the evidence
  for each "done when" line, the acts that wait, and what the person says
  on the item. `templates.go` is who a template's version serves, its test
  tasks, and its tools through the handle.
  `stall.go` takes a stage that failed: a round that leaves the round
  before standing, a stall, or a failure, and the retry. `tickets.go` is
  the one place a ticket is written and read: a Vantage item, or the
  forge issue of a request filed before items. `item.go` files the item,
  claims it, asks on it with the answers it offers, moves it through its
  kind's states, and runs the items' sweep. `hear.go` is `Hear`, the one
  seam the sweep and a broker reach, and hands a person's note to the
  live run. `runs.go` keeps each run's record on the ticket, `live.go`
  reports it on an item as it goes, `render.go` writes a forge issue's
  comment, and `report.go` reads what the agent reported and takes its
  screenshots. `spend.go` runs every agent prompt and keeps what it spent.
  `build.go` runs the builder, the gate, and the fences. `finish.go` is
  what a build must be to land: the builder's word that it is finished,
  the prover, the proof each criterion needs, the work kept when it is
  not, the waiver, the build output the gate clears, and the browsers a
  repository's Playwright wants. `land.go` lands, opens a review, watches
  the pipeline and the release pipeline after it, and takes a change back
  out.
  `tools.go` is the agent's handle on the repository's tools. `serve.go`
  takes requests in and schedules the work.
- `internal/hub`: the catalog hub. Lanes, plan runs, tool declarations, the
  tool door, and the request as a catalog record.
- `internal/forge`: the forge crossing: clone address and credential,
  pull requests, whether the main branch makes a review a must, and a
  commit's pipeline; and, for a request filed before its ticket was an
  item, its issue and comments. `forge/github` and `forge/gitlab` are the
  adapters, both plain REST.
- `internal/vantage`: the Vantage crossing (GRF-5007): file an item,
  describe it, note, attach and read a file, claim and release, ask with
  options, move, report a run's events (VAN-3065), a kind's lifecycle,
  and what changed after a mark, with a note's addressee, a picked answer,
  and an act on a run. `Fake` is a hub in memory for tests.
- `internal/ghapp`: signs in to GitHub as a GitHub App and mints one short
  token per repository.
- `internal/runtime`: the agent runtime crossing: run a prompt in a
  directory under a model, a turn limit, and a time limit, and answer what
  the run consumed (`Usage`); hand words to the run a session works now
  (`Tell`); ask one question; stop a session. A run's spend limit is the
  gate's, not the runtime's (GRF-4001). `runtime/claude` is the adapter:
  the `Engine` runs Claude Code for each prompt behind the engine's socket
  (`Serve`), and Graft reaches it through the socket (`Client`), through a
  sandbox's workspace (`Remote`, which runs `graft engine run` there), or
  in its own process with no socket (`Local`).
- `internal/sweep`: finds secrets in what a person sent.
- `internal/attach`: the files a request keeps: those the person sends,
  and those its plan's approvers attach to its ticket, each marked with who
  sent it. Which kinds are taken, read from their bytes, and the limits on
  a request's files together (`Take`). The files themselves are kept in
  the database.
  `desk/attachments.go` sweeps them and shows them to the investigator and
  the builder.
- `internal/web`: the four ports. `reaches` and `readerOf` are the one
  place the page decides who reads a request (GRF-2003); a template's run
  that changes no repository is the program's, read by who runs it.
  `floor.go` is the admins' read of the whole program (GRF-2011): the
  window's requests by line, their spend from `agent_runs`, the spend of
  each hour by line and model, the live sessions opened, and the program
  file as loaded. The page's floor and map both draw from it; the map is
  laid out in the browser. `static/` is the page itself, plain files the
  binary embeds, with the Grafana Faro scripts it relays through
  `POST /api/telemetry`.
- `internal/auth`: who is calling. The page's port reads the front door's
  headers through the platform kit's `door`. The token port matches a
  bearer token against the intake token directory, and the events port
  against the events token directory.
- `internal/workspace`: the agent's side. A server over the work directory
  that runs the gate's commands and moves files, and the runner's client.
- `internal/annals`: each step of a request as an Annals event.
- `internal/telemetry`: the requests as OTLP gauges. The spend, gate, and
  sandbox counters are the desk's and the gate's, sent with the server's
  own telemetry.
- `internal/shell`: runs commands with output copied to the request's log.

## Where an agent runs

Every agent session runs in a sandbox: the screening call, one
investigation, or one build with its rounds. A sandbox is an engine, where
the agent's commands execute, and a workspace, where the runner's checks on
the agent's work execute. It is opened when the session starts and shut
when it ends. Nothing in it is needed afterward: the agent's commits cross
to the runner's clone as a bundle before it shuts, and a round sent back
later starts in a new sandbox from the work so far.

The desk asks one port for a sandbox (`desk.Sandboxes`), and names no
service: the estate brings the service its sandboxes come from, and an
adapter is each one (ORC-0060). `GRAFT_SANDBOX` picks one of three: a
Sandbox Graft makes from the estate's template where the cluster has the
agent sandbox interface, a pod per session where it has none, or the
shared kind. Graft starts every sandbox itself, and the catalog gets the
record after (GRF-1007).

- **`kubernetes`: a pod per session.** Graft makes a pod from a manifest
  the estate owns (`GRAFT_SANDBOX_POD_FILE`), named
  `graft-<request>-<stage>`, waits until it is ready, and deletes it when
  the session ends. It changes only the pod's name, its labels, and the
  workspace's token. The workspace listens on the pod's address and takes
  a bearer token made for that pod alone, which only Graft holds. Graft
  drives the agent through the workspace, so the runtime's CLI runs inside
  the pod, beside its engine. No session can read what another left, and
  ten requests are ten pods the cluster schedules. Graft itself is then
  one small pod: the ports and the workers.
- **`agent-sandbox`: a Sandbox Graft makes itself**
  (`sandbox.AgentSandbox`, GRF-1007). Graft reads the estate's
  SandboxTemplate in the sandbox namespace: `GRAFT_SANDBOX_TEMPLATE` for
  its own sessions, and for an agent template its own, or
  `<that name>-<discipline>` (GRF-6010). It copies the template's pod,
  puts the session's image on the engine's container, or on the
  workspace's where there is no engine, labels it, refuses one that
  holds a secret (GRF-2009), and makes one Sandbox with a shutdown time,
  so the cluster deletes one nobody ends. The runtime class (such as a
  micro virtual machine's) and every fence are the template's. A start
  the cluster refuses for the estate's setup answers `desk.Unready`,
  naming the piece it lacks. Graft waits for the Sandbox's `Ready`
  condition, reads the pod's address from its status, claims the
  workspace there with a token made for it alone (the workspace takes
  one claim, from Graft's first call), binds the address to the session,
  so the gate takes its engine's model calls from there, and drives the
  agent through the workspace. When the session ends, Graft deletes the
  Sandbox. No call to the hub is in the path.
- **The record** (GRF-1007, `desk/ledger.go`). Every box opens through
  `newBox`, which keeps a row in `sandbox_records` for a box that is a
  sandbox of its own: what it was for, who for, when it was asked for and
  ready, and, when it shuts, when and how it ended. A start that failed
  is a row too. On the copy that leads, `KeepRecords` runs every thirty
  seconds: it raises each standing sandbox's peaks from what the service
  reads now (`desk.Measures`, the cluster's pod metrics), and sends each
  row the hub has not heard the end of, as a run of the sandbox's action
  that Graft asks as itself, for the person, and reports into: `running`,
  then `succeeded` or `failed`, with the real times and the peaks as the
  run's outputs. The actions are `graft_<program>_sandbox` on the
  repositories' blueprint, `graft_<program>_sandbox_agents` on
  `agent_template`, and the scratch and warm ones, each with the `caller`
  backend (`hub.DeclareSandboxes`). A hub that does not answer leaves the
  rows for the next pass. An action that does not let Graft ask it, or
  holds its run for an approval, which Graft withdraws, is left ten
  minutes and marked for the template's `setup`. A row whose sandbox the
  cluster ended is ended by the stray pass, and a row goes a month after
  its sandbox ended.
- **Suspend and resume** (GRF-1002). A service that can suspend a sandbox
  and resume the same one implements `desk.Suspends` beside the port.
  No service does today: a work run that waits for its person ends its
  session, and the next round opens a new sandbox with the files the run
  kept (`stageKept`, from the store).
- **Strays** (GRF-1004). A service that can list the sandboxes Graft asked
  it for implements `desk.Strays`: the agent sandbox adapter lists the
  Sandboxes labelled with its program, and the pod adapter its pods
  labelled `graft.request`. When a Graft takes the lead, and every five minutes
  after, `EndStrays` (`strays.go`) ends each one that no session of its
  own holds (an open box, or a template's tests) and no request keeps
  (suspended by a waiting run, or a building request's round kept as
  going), once it has stood
  past `GRAFT_SANDBOX_IDLE`. A stopping Graft waits for its workers, so
  their sessions shut their sandboxes first, but a builder round's.
- **A release never stops a build** (GRF-1005, `letgo.go`). The engine
  runs a keyed prompt to its end with no caller connected, and keeps all
  it prints in the key's run log beside its socket; `graft engine attach`
  reads it on from any byte. As a builder round starts, Graft keeps on
  the request (`LetGo`) the sandbox, the session, and the bytes it has
  read, and moves that mark every 15 seconds as it reads (`KeepRead`). A
  round that ends clears it. A Graft that stops while the round works
  writes the exact mark and ends neither the sandbox nor the session; one
  that crashes, or hangs past its grace, leaves the last mark, and its
  successor reads at most those seconds twice. A stop that hangs logs
  every goroutine's stack. The next Graft's
  build finds the sandbox again (`desk.Rejoins`; the agent sandbox adapter
  reads the Sandbox and its address), gives it a session of its own, and reads the round on
  from that byte, so each line is kept once. A sandbox that is gone, or a
  request that moved to another stage, starts the stage again from the
  work kept.
- **Every run kept whole and watched** (GRF-6011, `runevents.go`,
  `watch.go`). The engine writes each event as an event line among what a
  run prints; the desk splits them from the log and keeps them in
  `run_events`, swept of secrets, a fenced run's as its shape only. Each
  event is the run's last sign of life. Each minute the leader reads the
  computer of every run working (`runtime.Loads`) and marks one quiet on
  its item; a person stops one run, or moves its time limit
  (`runtime.Extends`).
- **A run starts warm** (GRF-1006, `warm.go`). Where a repository names
  a warm build, the leader builds main's newest release in a sandbox of
  the warm template, the only one that writes the warm volume, and keeps
  its outputs as one archive per commit and toolchain, its compilers and
  the path runs' clones sit at (`warm_builds`). A
  run's seed unpacks the newest archive at or before its base and dates
  every tracked file older than the build, touching only what changed
  since, so the run rebuilds only that.
- **`shared`: one pod for everything.** The engine and the workspace are
  containers beside Graft. Each session has its own directory there,
  removed when the session ends. One agent could read another session's
  files while both run, so this fits an estate where everyone who may ask
  is trusted with everything any request reads.

Graft keeps its state in Postgres, so it runs as more than one copy
(ORC-3002). Every copy answers the four ports. Only the copy that holds
the lead, an advisory lock on one database connection, runs the
background work: the workers, the sweeps, the declarations, and the
heartbeats (`Store.Lead`). A copy that stops, or loses its connection,
lets the lead go, and another takes it within seconds. A request a person
and the sweep reach at once, on any copies, is held by a lock in the
database (`Store.Hold`). A restart or a new lead loses no request: a
builder round left going is picked up where it stands, and every other
stage runs again from its start. So a release rolls with a surge: the new
copy is ready before the old one lets go.

### The move from SQLite

A Graft before Postgres kept one SQLite file, the files people sent, and
each request's log under its data directory. At start, under the
migration lock, Graft looks for that file in `GRAFT_DATA_DIR`. It copies
the file's tables, the files, and the logs into the database in one
transaction, from a copy of the file, so SQLite's replay of its
write-ahead log never touches the original. It reads every row back and
compares it with the file's, records the move in `moves`, and commits.
The file, the files, and the logs are left as they were: going back is
the release before. A file at another schema than the last SQLite
release's is refused, and a database that already holds requests the file
never moved into is refused, so no request is lost between them. A table
added since the last SQLite release, such as `gate_usage` or
`sandbox_events`, has nothing in the file to move.

## Three containers, one image

In the `shared` kind the engine, the workspace, and the runner are three
containers of one pod. In the `kubernetes` kind the engine and the
workspace are the sandbox pod's containers, and the runner is Graft's own
pod. Either way they are the same image, Graft's engineering base
(`ghcr.io/orchard-suite/graft`), except the engine of a template that
names an image of its own: the lean runtime base
(`ghcr.io/orchard-suite/graft-runtime`), or an image an estate builds on
either (ORC-0075). One Dockerfile builds both bases: `runtime`, with the
binary, the engine, a browser, and document tools, and `engineering` on
it, with the toolchains.

- The engine container runs the agent runtime. The agents' shell commands
  execute there, with the toolchains the repositories need. It holds no
  forge credential and no credential of any kind (GRF-2009): it calls the
  model through the gate, Graft's handle port, with its session's secret.
- The workspace container runs `graft workspace` on the pod's loopback.
  Every command that reads an agent's clone runs there: the gate's git and
  the repository's check, the landing's check of the tree that lands, the
  proof that a new test fails without its fix,
  the install of the browsers the repository's Playwright wants, and the
  git that moves commits in and out. It holds no credential.
- The runner container runs `graft`: the ports and the workers. It holds
  the forge credential, the key that signs landing proofs, the hub's two
  tokens, and the tokens for the incident desk and Annals. It never runs
  a command in an agent's clone, nor any command the agent's commits
  hold.

The engine and the workspace share the work volume. The runner cannot see
it; its own clones are on a volume only it mounts, and its database is
Postgres.

Each request has two clones. The agent works in its own, in its sandbox at
`<work>/run/repo`, the path the warm build of its repository used, because
build tools keep a checkout's path in what they build. The shared sandbox,
which holds every request at once, puts each at `<work>/requests/<id>/repo`
instead. The runner clones, pushes, and lands from its
own, at `<repos>/requests/<id>`. Commits cross between the two as git
bundles. A bundle is data, so no hook, git config, or Makefile an agent
wrote ever runs beside the forge credential. The investigator and the
builder each get a fresh clone: the builder never works where the
investigator did.

The runner reads only the files the investigator writes: the verdict and
the plan, or, for a round that answers a question, the reply, from
`.graft-out/` in the investigator's clone, through the workspace. It
reads at most 64 KB of each as strict JSON, and code checks every field
before anything acts on it. A file that does not pass goes back to the
investigator once with the reason; a second failure fails the request.

The engine runs Claude Code where the agent's clone and tools are: in the
engine's container, never the runner's. With `GRAFT_ENGINE_SOCKET` set,
the runner only ever reaches it there, and a prompt with no engine at the
socket fails; it never starts one beside the credentials.

The engine (`runtime/claude/engine.go`) starts `claude -p` for each
prompt, stream-json both ways, in its own process group: the prompt is
its first message, and a note `Tell` hands it is the next, which Claude
Code reads at its next turn. Each message gets one result; when the last
is answered the engine closes Claude Code's input and it ends. A keyed
session's first prompt names its id (`--session-id`, a UUID the engine
makes and keeps by the key beside its socket), and each later one resumes
it (`--resume`). The environment carries the session's secret as
`ANTHROPIC_AUTH_TOKEN`, or, where there is none, an `apiKeyHelper` that
prints a key that is no credential, so Claude Code needs no login; and
`CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC`, so it calls the model for the
run alone. `Stop` and the time limit end the whole group.

## Four ports

Each port trusts one thing and reads no other port's credential.

| Port | Default | Serves | Trusts |
|---|---|---|---|
| Page | `:8080` | `/api/...` and the page | The front door's identity headers. Only the front door may reach it. A change must also carry the page's own `Origin` |
| Token | `:8081` | `/v1/...` | An intake app's bearer token, matched against the token directory. The app says who is signed in to it |
| Events | `:8083` | `POST /v1/events`, `/v1/live...`, `/v1/seats/{seat}/process` | A sender's bearer token, matched against the events token directory. An event decides nothing: a fired job's install is read back from the hub (below, Jobs). Only the sender `GRAFT_LIVE_SENDER` names, the hub, opens a live session, and that too is read back (below, Live sessions) |
| Handle | `127.0.0.1:8082` | `/tools`, `/tools/{id}/call`, `/evidence`, `/model/` | The secret of an agent session that runs now, or of a live session open now, which has its tools alone. With a pod per session it listens on the pod's address, and only sandbox pods, and the hub's pods where the estate runs live sessions, may reach it. In the shared kind, `/model/` also takes the pod's own loopback |

The page is the admins' console (GRF-2011). Someone who holds a lane
above the lowest reads the whole program: every request and every
template's run, with the verdict, the plan, each run and its spend, the
evidence, the steps, and the log. They stop and start a repository, send
a test request down its line, and ask a template's tests to run again;
the lead takes that ask on its next turn, one template at a time
(`Desk.TestAsked`). Anyone else reads one request they may read by its
link: the person who asked sees what they sent, the files, where it
stands, where its plan is decided and how it was, and the answer.

An intake app sees what it sent itself for the person it names, and
what that person sent on Graft's own page. It never sees what another app
sent. The address matches in any case.

## The gate

The handle port is the gate (GRF-2009, `desk/gate.go`, `web/model.go`).
Each sandbox session gets a secret of its own when its box opens
(`enterBox`): its hash is kept in `sessions` until the box shuts, so
every copy of Graft knows it. A pod per session gets it as the engine's
`ANTHROPIC_AUTH_TOKEN`, with `ANTHROPIC_BASE_URL` at the handle port's
`/model`; the agent's handle file carries the same secret for its tools.

- **The model's door.** `/model/v1/messages`, its token count, and
  `/v1/models` alone, for the secret of an agent session that runs now. The gate strips the
  caller's credentials and adds the model's, read from
  `GRAFT_MODEL_KEY_FILE` on each call, then streams the answer back. It
  reads each message's usage as the answer passes (`web/meter.go`), and
  the desk keeps it against the session's request (below, Spend).
- **A tool as the person.** `callAsPerson` holds the call to the tool's
  reach (`productCall`: a path under its product and one of its `paths`,
  and a method that reads unless the tool changes something), then gets a
  pass (`personPass`): kept until two minutes before it ends, else traded
  for the person's one grant (`person_grants`), which `seal` opens with
  the vault's key, and which is sealed again when the provider renews it.
  The grant is the person's pass through Graft's own sign-in; what lets a
  template use it is the run's authority, the item the person handed over
  or the install that names them (GRF-5010). A person passes once,
  at `/api/consent` on the page's port, outside its front door: the hub
  sends their page there silently on their first visit while Graft holds
  no grant for them, and asks first on the events port whether it does
  (`GET /v1/people/{person}/pass`) (GRF-5013). The provider answers at
  `/api/consent/callback`; Graft files the grant under who signed in at
  the provider, only when that is the person the hub named, and sends
  them back to `return` (an origin `GRAFT_CONSENT_RETURN` names) with
  `graft=granted`, `declined`, or `refused`. Their runs that waited go
  on. A job's run with no grant is refused the call, never held.
- **A served tool** (GRF-2012, `desk/served.go`, `web/served.go`). A
  template tool with `serve` is reached by a plain client in the
  sandbox, such as a plugin's MCP server, at `/serve/<tool>/<path>`, as
  it would reach the product at `<path>`. Each prompt's agent is told the
  address in the variable `serve.url` names, and the session's secret in
  `serve.token` where named (`servedEnv`). The gate takes the call under
  that secret or from the session's bound address, while the run works;
  `Lend` holds it to the tool's paths and calls and gives it the person's
  pass, or for a workspace job's hub tool the agent's token and its
  install (`vantage.Agent.Lend`). The gate takes out the client's
  `Authorization`, `X-Api-Key`, `Cookie`, and `Proxy-Authorization`, sets
  its own, streams the answer back, and drops the product's
  `Set-Cookie`. Annals gets each call's shape; it keeps no evidence.
- **The forge door** (GRF-2013, `desk/forgedoor.go`). Git in the
  sandbox reaches any repository of the program at
  `/forge/<repository>.git/`: each prompt's agent, and each conversation
  on the shared host, gets `GIT_CONFIG_COUNT` pairs that rewrite the
  forge's address to the door and send the session's secret as the
  gate's key (`forgeEnv`). The gate adds the forge's token for a
  repository the program file names (`forge.Basic`) to a call it lends.
  A run on the desk is lent a fetch alone, `info/refs` for
  `git-upload-pack` and `git-upload-pack`. A conversation whose template
  works under `discipline: change` is lent the push too, and lands its own
  change the way its repository says (ORC-0077 point 7); a conversation
  on any other template is lent nothing. A refusal of git's first call is
  answered as git's own `ERR` line, so the agent reads why.
- **The sign door** (`desk/signdoor.go`, `runtime/claude/signer.go`). A
  conversation that lands its own change signs release-damnit's landing
  proof with the deployment's key, which never enters a sandbox: git is
  set to sign with its public half (`user.signingkey key::...`), and the
  engine serves an SSH agent in the sandbox that holds only that half and
  sends each signature to `POST /sign` under the conversation's secret.
  The gate signs only ssh-keygen's signed data under the namespace
  `release-damnit-landing`, release-damnit's own, only for a conversation on a `change` template, and
  Annals gets each one.
- **The sign-in provider** is an adapter (`internal/signin`): the Entra
  agent identity adapter (`signin/entra`) trades consent with the
  blueprint and the sign-in client, each proving itself with the pod's
  projected service account token, and each pass by the agent
  on-behalf-of flow. `signin.Fake` is one in memory.
- **The seal** (`internal/seal`) encrypts each grant with a key of its
  own and wraps that key with the vault's: a Key Vault key that never
  leaves it (`wrapkey`, `unwrapkey`), or a key file.

## Jobs

A job is a run of a template an install fires (GRF-5010, ORC-0062),
`desk/jobs.go`. The events port hands a `vantage.job.fired` event to
`Fire`, the one seam for it. `Fire` reads the install back from the hub
(`vantage.Client.Install`, `GET /api/v1/installs/{id}?person=`) and starts
a run only while the hub says it is of this template and workspace and is
on, for a personal job for its person; the catalog shows its version to
who it runs for, and that version serves them. A fire's run id is unique
(`requests_job_run`), so a fire heard twice is one run. The request has no
ticket: its `Job` names the install, workspace, mode, person, who turned it
on, the hub's run id, the trigger, and the install's model, which
`modelOf` puts over the template's. `runWork` gives it `jobBrief`, and
`endJob` ends it done or failed where its agent left it; a stage that fails
ends it failed (`failJob`), never stalled. An act that waits for a person
is refused (`callTemplateTool`). Its `agent_run` entry names its
workspace, install, person, run id, trigger, and model (`showRun`).

The worker takes job runs in slots of their own, `limits.jobs`, beside
`limits.working` (`Tick`, `store.ReadyNow`, which reads ids alone), and
the start-up catalog write reads only requests of a repository, so a run
per person a day never slows the desk's own work.

## Live sessions

A live session serves a person who is there, in the hub's own agent
(ORC-0063), `desk/livesession.go` and `desk/liveacts.go`. It has no
sandbox, no agent of Graft's, and no request: `live_sessions` keeps the
hub's id for it, its secret's hash, its person, and the templates it
holds, and nothing of what was said.

- **Open.** The hub posts `POST /v1/live` on the events port, as the
  sender `GRAFT_LIVE_SENDER` names (`web/live.go`); any other sender is
  refused, since the answer is a secret. `OpenLive` reads the session
  back (`vantage.Client.Live`, `GET /api/v1/live/{id}`): it must be
  open and for that person. For each template the hub names,
  `liveGrant` reads the consent behind it back. A workspace template's
  is its install, read as `Fire` reads one
  (`GET /api/v1/installs/{id}?person=`): of this template and workspace,
  of mode `live`, on, and naming the person. A personal template's is
  the organization's switch (`liveSwitch`, `vantage.Client.Switch`,
  `GET /api/v1/switches/{template}?person=`, ORC-0067): on, at the
  version Graft serves, and covering the person. Either way the catalog
  must offer them the template (`jobServes`). A template that fails is
  skipped with why, and the rest stands, so a session holds the
  person's whole set: their personal tools and each workspace template
  that covers them. The answer is the secret, the tools as
  `<template>.<tool>`, what was skipped, and whether Graft holds the
  person's grant.
- **The set check.** `OpenLive` ors the three risks over every template
  it holds and what the hub declares of its own tools. A set with all
  three is kept, marked `AllRisks`: `liveWaits` then holds each tool that
  sends out, and the answer names the hub's own tools that wait
  (`hub_waits`) for the hub to hold (ORC-0068).
- **Call.** The hub's agent calls `GET /tools` and
  `POST /tools/{id}/call` on the handle port with the secret; `gated`
  finds a request's handle first, then a live session. `CallLive` makes
  a person tool's call through `callProduct`, the same reach and pass as
  a sandbox's, and a machine tool's through the hub's tool door, lent to
  the person on the template's action. `toolCall` holds a call to the
  tool's paths, and past a read to the calls it names
  (`program/calls.go`). It keeps nothing: Annals gets
  the call's shape (`annals.PostLive`, target `live_session`). With no
  grant, the call is refused and says so (`consent`), and the hub sends
  the person through the pass. A template whose version moved since the
  open is refused until the hub opens the session again.
- **An act that waits.** `CallLive` keeps it in `live_acts` by person,
  template, tool, and the hash of its inputs, never the inputs, and
  answers `waiting` with the act's id. The hub shows the card and posts
  `.../acts/{act}/send` or deletes the act. Sent, the next call of
  exactly that shape is taken out of `live_acts` and goes through: one
  yes, one call. An act belongs to its person, not to a session, so a
  card a scheduled turn left is sent from the session they read it in.
- **End.** The hub deletes the session when its person left or the
  scheduled turn ended. A session the hub never ends stops after 12
  hours, or 1 hour for a scheduled turn (`liveLives`, `liveTurnLives`).

## The runner

The runner speaks the host contract (ORC-0077 point 3): the one way a hub
talks to anything that runs an agent conversation, whoever's computer it
is. `internal/host` is the runner, `graft runner` starts it where the
whole of Graft is, and `cmd/graft-runner` is the runner alone, for a
person's own machine. The contract's own repository holds it in words and
the suite every host passes.

- **The wire.** One JSON frame to a line. The hub's commands (start,
  send, steer, interrupt, stream, resume, stop) come in on the runner's input;
  its replies and each conversation's numbered events go out on its
  output (`contract.go`). The runner opens no port and dials nothing:
  whatever started it carries the lines.
- **One person.** A runner is started for one person, by sign-in address,
  and refuses to open any other person's conversation (`Host.opens`).
- **A session a conversation.** Each open conversation holds one agent
  session, which lives across its turns (`host.go`). One turn runs at a
  time: a send while one runs is refused as busy, and the hub keeps the
  line of waiting messages. A steer hands the turn under way one more
  message of its person's, which the agent reads between its steps
  (ORC-0077 point 12); a session whose agent cannot steer refuses it as
  `cannot`, one whose turn ended first as `no-turn`, and each steer is
  told as `steered`, taken or not, before its turn ends (the runner tells
  any the agent did not as not taken). An interrupt stops the turn and leaves the
  session open; a turn that does not stop within `Halt` is ended with its
  session. A session no turn ran in for `--idle` is ended, and the hub
  resumes it for the next message. When the runner's input ends, every
  session ends with it.
- **What it keeps.** Each conversation's session id, on disk under
  `--state` (`kept.go`), so a resume works in a new process of the runner
  and one of a session it never held is refused. It keeps a
  conversation's newest events in memory to send again after a dropped
  line. It keeps no words.
- **The agent.** `Agent` is the seam (`host.go`). `ClaudeCode`
  (`claudecode.go`) runs each session as one Claude Code process with no
  screen, as the person who started the runner, with their own sign-ins
  and settings, in the folder `--dir` names; it asks no permission, since
  on a person's own machine the person is the fence and in a sandbox the
  sandbox is. A message goes in as stream-json, and what the agent does
  is read back as the contract's events (`translate.go`). A turn begins
  where Claude Code says the hub's message back. What the agent does with
  no turn under way, as when work it left running ends and wakes it, is a
  turn of its own, with an id that starts `own_`. A steer is written with
  `priority: next`, as Claude Code takes a message typed while it works:
  it says when it takes one up or lets one go, and a result a steer cut
  off, or one that came while a steer still waited, does not end the
  turn. `T3Code` (`t3code.go`)
  runs each session as a thread of T3 Code, the agent app its person uses
  on the machine (ORC-0077 point 5), named as the hub named the
  conversation, so its person finds it among their own and may type into
  it there. The runner keeps no process for it: it holds one socket to T3
  Code's server on the machine (`t3line.go`), signed in with a session
  the `t3` command mints, sends each message, steer, and interrupt as T3 Code's
  own commands, and reads the thread's live events back as the
  contract's (`t3read.go`). A run the hub did not send, such as one its
  person typed at the app or one that work left running began, is a turn
  of the agent's own. A socket that closes is opened again, and each
  thread is read on from the place it had reached. `--agent auto`, the
  default, takes T3 Code where it is on the machine, else Claude Code.
  `Scripted` (`scripted.go`) is the agent the contract's suite runs
  against with no model.
- **The suite.** `internal/host/testdata/host-suite.mjs` is the contract's
  suite as one file, built from the contract's source by `make host-suite`;
  `suite_test.go` runs it with node against the runner as a command, so
  `make check` holds the runner to the contract.

## The shared host

With `GRAFT_SHARED_HOST=true`, Graft is its hub's shared host
(ORC-0077 point 4): the host every person's conversation runs on when
no machine of theirs does. The leader holds one line to the hub, as the
hub's own runtime: the hub's commands come down `GET
/api/v1/shared-host/frames`, as server-sent events, and what the
conversations say goes up `POST` to the same path, with a beat every 15
seconds (`vantage/shared.go`). Its hello names no person, and goes once
as the leader starts, so the hub takes every conversation it thought
was open here as gone.

- **One sandbox per conversation.** A start or a resume opens the
  conversation's own sandbox, on the estate's own sandbox image, through
  `startConversation`, the path every run opens through
  (`desk/shared.go`). Graft first reads the conversation back
  (`GET /api/v1/sprout/shared/{id}`): it opens one only for the person
  the hub names, while the hub still runs it here, with budget left. The
  sandbox gets a secret of its own, held at the gate to what its person
  may still spend; a sandbox that cannot open is the refusal `failed`.
- **On a template.** A start or a resume may name the agent template
  its person picked (ORC-0077 point 10), which the hub held to one they
  may use. Graft refuses one it does not run, or one with no agent of
  its own, as `failed`. Claude Code runs on the template's model with
  its instructions added to its own, and the gate lends the conversation
  the tools the template serves, for its person, as it lends a run on an
  item (`desk/hosted_template.go`). The sandbox stays on the estate's
  own image (below), so a template's own image and reach do not apply
  to a conversation. A tool that acts as the person needs their leave,
  which the refusal links. With no template it runs as Graft's own agent.
- **A job is a conversation.** Each template's catalog entry says
  whether it is `hosted`: it has an agent, and every tool it has is
  served, since a conversation reaches its tools only as served ones.
  The hub fires a hosted template's run as a conversation on the shared
  line (ORC-0077 point 1), and any other to the events port. Its
  read-back names the job: the
  install, the run, its workspace, and its mode, and its budget is what
  the install may still spend. The gate then lends the template's tools
  as it lends that job's run: a hub tool as the template's agent for
  the install, a person's tool for a personal job's person. Each turn
  that ends is the run's entry in the catalog, with its install, run,
  and cost, where the hub meters the install; a turn the sandbox cut
  short is a failed one.
- **Spares.** With `GRAFT_SANDBOX_SPARES`, the leader keeps that many
  sandboxes of the estate's own template and image standing ready
  (GRF-1008, `sandbox/spares.go`), marked as spares on the Sandbox
  itself. A start takes a ready one in one change that names its
  version, so two starts never take the same one, and makes a spare in
  its place. A spare holds no token and no secret until it is taken, the
  stray sweep passes over it, and one made with an older image is ended
  and made again.
- **The runner inside.** The image is the estate's own, never a
  template's, so the engine is always the same Graft as the line: a
  template's image can lag behind, and its engine would not run the
  runner Graft asks for. The sandbox's engine runs the same runner a
  person's machine runs (`runtime/claude/runner.go`, `POST /runner`),
  through the workspace's `/pipe` and `graft engine runner`: the first
  line names the person and the folder, the rest are the contract's
  commands, and its frames come back as they go. The runner's own hello
  stays here; the rest goes up the line as it is.
- **The end.** When the session ends, by a stop, by going idle for
  `GRAFT_SANDBOX_IDLE`, or by the agent's exit, Graft keeps its files
  (below), then closes the sandbox, its secret, and its budget. A quiet
  conversation holds no sandbox and no place in its person's spend. A
  sandbox that stops before its runner said so ends its turn failed and
  its session `exited`, and keeps nothing. The stray sweep counts each
  sandbox held while it lives.
- **A ceiling.** A conversation's sandbox is held to its template's
  `ceiling`, else the program's `limits.ceiling`, else 1Gi and one core
  (ORC-0077 point 15, `program/ceiling.go`); a template may lower the
  program's, never raise it. Past the memory ceiling the kernel kills
  the sandbox. Graft reads the kill from the pod (`desk/ceiling.go`),
  counts it in `graft.sandbox.ceiling_kills`, ends the turn with why
  the person can read, and tells the next sandbox's agent in its
  instructions, once. A spare is made at the program's ceiling, and
  only a conversation on that ceiling takes one.
- **Files kept.** A sandbox is throwaway (ORC-0077 point 9, GRF-1009).
  The runner keeps its sessions, and Claude Code its own
  (`CLAUDE_CONFIG_DIR`), under `<work>/.conversation`, so the work
  folder is the whole conversation but its words. As a session ends,
  Graft packs the folder in the sandbox as one zstd tar and sends it to
  the hub (`PUT /api/v1/sprout/shared/{id}/files`, `desk/kept.go`),
  which keeps it in place of the last. A start or a resume unpacks it
  into the new sandbox before the runner starts, so the resume finds its
  session and the agent its files. A conversation the hub kept nothing
  for starts empty.

## Sprout's seats

A seat is one person's Sprout conversation (ORC-0071). With
`GRAFT_SEAT_TEMPLATE` set, a seat is a conversation like any run
(ORC-0077): its turn runs in a sandbox of the conversation's own, opened
from that template's entry through `startConversation`
(`desk/conversation.go`), the one path every run's sandbox opens through
too. The agent runs inside it with Claude Code's own tools, a shell and
files: the launch reaches the sandbox's engine through the workspace's
`/pipe` and `graft engine seat`, and the engine there, a computer, takes
any built-in tool and the gate the sandbox was given. The sandbox is kept
by the conversation's id, so its files last across its turns, and ends
once no turn used it for `GRAFT_SANDBOX_IDLE`; the stray sweep counts it
held while it lives. The rest of this section is the shared seats' engine,
for a Graft that sets `GRAFT_SEAT_ENGINE` instead. The hub keeps all
of it: the conversation, its tools, its instructions, and its
transcript. For each turn the hub's Agent SDK starts Claude Code in
Graft in place of a process of its own, across one WebSocket on the
events port: `GET /v1/seats/{seat}/process` (`web/seat.go`). Only the
sender `GRAFT_LIVE_SENDER` names may open it.

- **The pipe.** The first message is the launch as JSON: the Claude Code
  version, the folder `/tmp/seat-<seat>`, the working folder in it, the
  folder the SDK resumes a transcript into (`/tmp/claude-resume-<uuid>`),
  the arguments, the environment, and the files the SDK wrote (the
  transcript, the plugins). Both folders have the same paths here as in
  the hub, so the transcript's mirror holds. Each binary message is the process's input
  or output; `{"end":true}` ends the input; the last message is
  `{"exit":<code>}`, or `{"error","refused"}` for a turn Graft did not
  run. The hub closing the socket stops the turn.
- **Read back.** `RunSeat` (`desk/seat.go`) reads the seat back
  (`vantage.Client.Seat`, `GET /api/v1/sprout/seats/{id}`): it must be
  running a turn now and have budget left. The launch's folder must be
  the seat's own.
- **The gate.** Graft makes the turn a secret of its own, owned by
  `seat:<seat>`, and holds it to the budget the hub gave, the way a run
  is held (GRF-4001). The engine reaches the model only through the
  gate (`GRAFT_SEAT_GATE`), with that secret as its key. When the turn
  ends, the secret, the budget, and the gate's count of it are gone. A
  seat the hub opened for a turn sent to the background reads back its
  `steps` too (ORC-0071 point 6): Graft sets Claude Code's `--max-turns`
  to them, in place of any the launch names, so the money and the steps
  that bound it are both Graft's.
- **The engine.** `graft engine seats` runs on a pod of its own, with no
  sandbox, reached over the network with a token
  (`runtime/claude/seat.go`). It refuses a launch that reaches past its
  folder, names a credential, skips permissions, or holds a tool that
  runs commands or edits files: a seat holds only the hub's tools and
  the few Claude Code tools in `SeatTools`. It fetches the version the
  SDK names once, runs the turn in its folder, and removes the folder
  when the turn ends. At most `GRAFT_SEAT_SLOTS` turns run at once.
- **The computer.** Where `GRAFT_SANDBOX_SCRATCH_TEMPLATE` is set, the
  launch carries the gate's `/computer` (GRF-1004), and the engine adds
  it to the process's MCP servers as `computer`, under the seat's
  secret: the tools `run`, `read_file`, `write_file`, and `list_files`
  (`desk/computer.go`, `web/computer.go`). It answers each message as
  JSON and opens no stream. A seat that never calls one starts nothing.
  The first call asks the sandbox port for a scratch box: a Sandbox from
  the estate's scratch template, whose record is a run of the global
  action `graft_<program>_sandbox_scratch`, handed no secret, no entry, and no reach, and bound
  to no session, so nothing in it reaches the gate. Later calls reuse
  it. It ends with the seat's process, or once no call used it for
  `GRAFT_SANDBOX_IDLE`, and the seat's next call starts another. The
  copy of Graft that runs the seat holds it; the stray sweep counts it
  held. `graft.sandbox.start` times each start, by outcome.

## The handle

An agent reaches a live system one way: `graft tool call <id>`. The CLI
is the same binary, on the engine container's path. It finds the handle
file, `.graft-handle`, beside the clone and never inside it, and calls
the handle port with the secret in it.

```
agent ── graft tool call ──▶ handle port ──▶ the hub's tool door ──▶ a runner ──▶ the system
           (secret)              (machine token, lent to the person)     (the runner's key)
```

- The secret is 32 random bytes. Graft keeps only its SHA-256, on the
  request. It works while the request is being investigated or built, and
  is replaced for each agent session.
- Graft names only tools that the repository's `graft.yaml` declares
  on its main branch. For each `run` tool it has put one hub action per
  environment tier the program names a runner for. For an `action` tool it
  names the hub action the file names.
- The hub decides. Graft sends the call with who it is for: the person,
  the lane's action, the repository's entity, and, during a build under an
  approved plan, that plan's run. The hub checks the tier on every call and
  runs the command on its own runner with that runner's key.
- The answer is kept as numbered evidence and printed with its number. A
  call the hub refuses is an answer too, so the agent reads why. A call
  that failed or was refused is kept as its own kind, and proves no
  "done when" line.
- A call that read production marks the request. Annals gets the shape
  of the call: which tool, which tier, which environment, how it ended.
  Never its inputs or its answer.

`graft evidence add <where> "<what it shows>"` keeps a code reference or
a test run as evidence the same way.

## The hub

Graft uses two hub credentials.

- A **source token** declares Graft's own actions and writes its
  entities. Its source needs the `actions` grant, and each runner that
  serves Graft's tools names that source in its `serves.sources`.
- A **machine access token** asks for runs, lends tool calls, reports, and
  checks grants. Its role holds `actions.ask`, `tools.lend`,
  `actions.report`, and `actions.list`.

A lane is the program's, and one hub action, `graft_<program>_<lane>`, on
the blueprint of the program's repositories. It has no form and a `caller`
backend.

- A person **holds a lane** when the lane's `members` in the program file
  let them in, as the hub judges those grants on the person's own record
  (`POST /v1/access/lets-in`). What the person may see in the hub plays no
  part. A person no lane names holds the fallback lane. Graft keeps each
  person's answer for a minute. The request enters the highest lane held.
- A **plan approval** is a run of that action that Graft asks as itself,
  with its machine token, for the person: `requestedFor` names them, and
  the plan is its inputs. The action's access lets Graft's token in; the
  person needs no access, sees nothing, and is told nothing of it by the
  hub. They decide the run only in a lane marked `self_approve`, where the
  ask says `requesterDecides` and the approvers let them in; never their
  agent (GRF-2008). Whatever they hear comes from Graft. In a
  lane whose plans wait, the ask names the approvers and the run waits for
  one of them. In a lane with `approval: false` it names none and runs at
  once. Graft reads the run every 30 seconds.
  Approved, Graft reports it `running` and keeps it so while it builds,
  so the tiers the run was granted stay live; it reports it finished when
  the request ends.
- A run that asks for **more tiers** than the lane carries always waits,
  and only someone who holds those tiers approves it. Such a plan names
  the approvers in every lane. Once approved, a tool call lent to the
  person's request with the run carries those tiers, even when the person
  may not ask for the lane's action in the hub.
- A plan **answered** by its approvers (sent back with a note in the hub,
  or a note on the ticket from someone the approvers let in) is planned
  again as its next round, and the new ask names the run of the round
  before as the one it revises: the hub supersedes it when it still waits,
  and keeps one approval. A plan asked again for any other reason, such as
  a build that reached past it, ends the old run first and asks afresh. A
  run decided while its next round was written is taken as decided: a
  decline ends the request, a note sent back is planned in too, and an
  approval of the round before ends unused.
- The run carries the **brief** as a `markdown` input, shown first and
  open on the run's page, the **build plan** as an `attachment`, folded
  until it is opened, and the person's **files** as links to Graft's
  page. The hub's approvals inbox shows them, the brief first.
- Graft names the plan's **approvers** on each ask that waits: the
  program's, or the repository's own, as the hub's grants. The hub lets only them decide the
  run, and no admin by override; the person who asked only as above. Graft
  checks again before it acts (`refusal` in `plan.go`): the person who
  asked decides only in a `self_approve` lane, the run must
  carry the approvers Graft named, and the decider must be one of them,
  which Graft asks the hub as it judges them now
  (`POST /v1/access/lets-in`). A decision that fails is refused: the run
  ends failed with why, and the same round is asked again. A plan that
  waits that the hub lets go ahead with nobody's decision is never built:
  the run ends failed and the request waits for a person.
- The decision, who made it, when, and their note are kept on the request,
  shown on the page to the person who asked, and written to the catalog
  record.

Each agent template is an `agent_template` entry, and each run of one an
`agent_run` entry that points at it (ORC-0060, `hub/templates.go`). The
copy that leads writes them at start and after a version's tests run; a
template whose version differs from the one Graft last wrote (its mark
`catalog:<template>`) is written with `vet: true`, so a hub that holds the
blueprint keeps it to its vetting audience until a person releases it
(ORY-2005). Before a template takes an item, Graft asks the hub whether
the person sees its entry (`Sees`), and only then judges the template's
`handed_by` and whether its version serves them. A run's entry is written
whenever its request is shown, at each start, suspend, resume, and end of
its sandbox, and at most every 30 seconds while the gate counts its model
calls (below, Spend).

A template's model and image are links, not copies (GRF-5009,
`hub/links.go`). Where the program file names `models.blueprint`, the
`agent_template` blueprint is offered with a relation `model` to it, and
each entry relates to `<blueprint>:<model>`; `images.blueprint` gives the
relation `image`, to `<blueprint>:<registry/repository:tag>`, a pinned
digest left out (`program.ImageKey`). Graft never offers either target:
the hub relates only to a blueprint it holds, and an entry's relation to
an entity not yet there waits for it. Where the program names no
blueprint for one, the template says it as a text field instead. Each
write of a template reads both entries (`missingLinks`), and a missing one
is said in its `tested` field and logged; the template runs all the same.

A template that cannot run stops only itself (GRF-6009).
`program.LoadTemplates` sets aside a file that does not parse, and the
second file of one name; `UseTemplates` one that does not fit the program;
and `templateAgents` in `cmd/graft` one whose agent cannot sign in. Each is
in `Program.Broken`, and `DeclareTemplates` writes why to its entry with
`hub.SetAside`, a patch of its `problem` field. A version whose tests could
not start keeps why, and the piece it lacked, in its `template_tests` row
as no result (`keepUnstarted`), which its `tested` field and every copy's
refusal say until a try runs. Its entry's `setup` lists each piece the
estate gives it (`Desk.setup`, GRF-6010). The lead keeps the templates
beside its main loop (`keepTemplatesAside`), so a slow test holds up no
request. A run's entry lists in `refused` the tool calls Graft
or the hub refused it (`desk.refusals`, from its evidence), so its reason is
read where its log is not.

Both blueprints are offered in the hub's own shape, an `id` and `fields`
of the hub's types, and relations as the hub reads them: a `target`
blueprint, with a title. The hub creates one it lacks, and adds to one it
already holds every field that one lacks, however a person made it; one
defined in git or by the hub itself is kept as it is.

Graft's save of an action never carries access. The admin sets it in the
hub: a grant that lets Graft's machine token ask the lane, and the tool
tiers the lane carries.

A request is also written to the catalog as a `change_request` entity. It
is a view; a hub that refuses it loses nothing. Besides its state and lane
it carries `requested_by` (who asked), `requested_at` (when), `updated_at`
(its last change in Graft), `ended_at` (when it ended; empty while it is
worked or waits), `round` (its plan's round), `plan` (the plan's run page),
`decision`, `decided_by`, `decided_at`, and what its agents spent:
`cost_usd`, `cost_screen_usd`, `cost_plan_usd`, `cost_build_usd`, and
`agent_runs` (below, Spend). The record is written again as each agent run
ends. At every start Graft writes
every request it holds, open or ended, in one incremental run of the scope
`change-requests`, two hundred a call: a record an earlier Graft wrote
gains what it lacked, and a record that already holds what it is sent
costs the hub nothing. A run that is not a snapshot never marks a record
missing. Graft also sends the hub a heartbeat as its source every 30
minutes, so a quiet day does not read as a stopped source.

## The ticket is a Vantage item

A request's ticket is an item in its repository's work kind in Vantage
(GRF-5007): the `work` its `vantage.yaml` names on main, else the `work`
the program file names for it (`workKind` in `tools.go`). Graft files it
before any change, by its own key (the request's id), so filing twice
makes one item. Graft writes no forge issue. A request filed before
items keeps its forge issue until it ends, behind the same `ticketing`
interface (`tickets.go`), and is never moved.

Graft signs in to the hub with an automation token pinned to one
workspace that signs in Graft's own agent. Everything it writes reads as
that agent, and the hub names a person's note by their sign-in.

- **Its life.** Before each stage Graft moves the item to a state of
  class `in-progress` that does not wait, then claims it: the hub has no
  work to claim on an item that waits on a question. The run's ticker
  renews the claim while a stage runs long, and Graft claims again before
  it finishes an item, since only the holder may. When the request waits on a person
  (a plan to decide, a review, a stall, a request filed or failed for a
  person), Graft asks on the item, which moves it to the state its kind
  waits in, and lets it go. Released or answered, it moves to a `done`
  state; declined or withdrawn, to a `parked` one. Graft finds each path
  in the kind's own lifecycle (`Kind.Path`), taking only moves an agent
  may make as author, asker, or holder, so any work kind serves.
- **A template's agent.** Each template has an agent of its own in the
  hub, signed in by its own token (`GRAFT_VANTAGE_AGENT_TOKEN_DIR`). The
  desk writes on a template's items as that agent (`tracker`), and the
  sweep reads each template agent's feed after a mark of its own
  (`vantage:<template>`), for the kinds the template is offered on. A
  workspace job with a hub tool has its agent too, as a `vantage.Door`
  (`door.go`) the gate alone calls: `confined` (`hubtools.go`) checks the
  hub narrows it to the run's install before the run, and `callAsHub`
  names the install on every call and keeps what the hub refused, so the
  same act is never sent twice in a run (GRF-5012). A call's `file`
  input is a file the sandbox's `graft tool call` read from its disk,
  swept and sent as the body; `save` hands the answer back as a file the
  command writes to the disk, and the evidence keeps its size and type
  alone.
- **One seam.** `Hear` (`hear.go`) takes what changed on Graft's items,
  as `vantage.Change`s: the sweep calls it with the feed after its mark,
  and a subscriber to the estate's broker calls it the same way, with each
  `vantage.item.*` event as the change it names. It hands each delegation
  to the agent to `Take`, each note a person wrote to the run working an
  item to `tellRun`, and every other item a person wrote on, answered,
  attached a file to, or acted on a run of to `Listen`. A change is a
  hint: each of those reads the item and the request again.
- **A handed item.** `Take` is the one seam a handoff reaches, through
  `Hear`. It reads the item (`Read`:
  its card, body, notes oldest first, and links), maps its state to a lane
  through the program file's `items`, sweeps the words, and opens the
  request at investigate, or at build when the item's last request holds
  an approved plan that never shipped. It is keyed by the handoff's
  position, so the same handoff twice opens one request. A handed
  request's `describe` writes a note: the item's body is the person's.
- **The sweep.** Nothing calls Graft. Every 30 seconds `SweepItems` reads
  the hub's change feed for the program's work kinds, and the kinds it
  takes handed items from, after a mark kept in the store (`marks`), and
  hands it all to `Hear`; a delegation counts when it names the agent
  `GET /me` names for the token. The mark moves only once `Hear` acted on
  all of it. Each request reads the feed from its own `Seen`, so nothing
  is read twice. A work run that waits for its person is read again on
  its poll (`pollWork`), every `listenEvery`, whatever the feed brought;
  when only its `Seen` moved, `KeepSeen` writes that one field and leaves
  the request's updated time, which its wait is counted from.
- **A note to a run.** A note a person wrote to the run working an item
  names the run by its id on the hub (`runID`: the request and the run's
  number). `tellRun` takes it only for the request's open run, from
  someone who may direct it (`mayTell`: an approver for a change, the
  person for a work run), swept for secrets. While a prompt works, the
  open run holds its agent session (`live.agent`, set by `prompt`), and
  `runtime.Tell` hands the note to it; the engine writes it to the running
  Claude Code as its next message, and the run reads it at its next turn. Between prompts it waits in `live.pending` for the
  next prompt. The run keeps the note's feed position in `Run.Told`, and
  `listen` passes over those positions, so no round reads it again. A run
  that ends with notes no prompt read drops their positions, and the next
  round reads them as words. A note to the next round on a stalled
  request goes to `Doc.Told`, and the next prompt takes it (`toldNow`).

## Notes on the ticket

A request reads its ticket under a lock on the request, past the last
change it read, while its plan waits, while it waits for a retry or may be
withdrawn, and once it ended while a retry may still bring it back.

- An agent's note, Graft's own among them, and an app's are passed over.
  On a forge issue, Graft's own comments and a bot's are, and a comment's
  author is the address their forge profile shows; with none, it is
  passed over.
- It counts only when the plan's approvers let that address in, as the hub
  judges it now (`POST /v1/access/lets-in`).
- Each note passed over is logged with why: `ticket note not taken`.
- A note whose words look like they hold a secret is left out, with its
  files, and the ticket is told which note and what kind of secret, never
  the secret. A note sent back in the hub is swept too: it is planned with
  the secret cut out.
- What counts joins the request's thread, and the request goes back to the
  investigator for the next round. When every new note is from the
  ticket, the investigator may answer with a reply instead, which Graft
  writes on the ticket; the round stands and still waits.
- A note that is exactly `/graft retry`, from the person who asked or one
  of the request's approvers, tries again the stage that failed
  (GRF-6001, GRF-2008), as the page's button does. A retry or a refine
  of the failed run on the item is the same (`commandOf`); a refine's
  note to the next round, from an approver, goes to the retry's prompt.
- A note that is exactly `/graft withdraw`, or a withdraw of the failed
  run on the item, from the person who asked, ends the request declined
  while it waits (`withdraw` in `withdraw.go`).
- On a work run's item, a picked answer is its command (`pickCommand`):
  "Accept", "Allow act n", "Try again", and "Withdraw". "Try again" on a
  result sends it back as it stands. `options` in `item.go` gives
  the answers a question offers; a plan's offers none.
  The person who asked is matched before any approver check; everyone
  else is held to the approvers by `approverOf`.
- The files a person attaches to the item come with their next note
  (GRF-2006). Graft reads each through the hub's API by its id, at most 10
  MiB and a byte, and holds it to the request's limits with `attach.Take`.
  On a forge issue, a GitLab upload is read through the forge's API, and a
  GitHub one cannot be, which the ticket is told. A file taken waits in
  the request's `incoming`, unread by anyone, and its note names it. A
  file not taken is listed on the ticket with why, and the round goes on.
  The next round starts by sweeping `incoming` in a sandbox of its own, as
  a person's files are swept: a file that holds a secret, or cannot be
  read, is deleted and the ticket told; the rest join the request's files.

## Runs on the ticket

A run is one pass of one stage from its start (GRF-6003). `Run` calls
`begin` before each stage and `after` once it returns: a stage of another
kind, a wait for a person, or an end closes the run well, and `stop` closes
it failed. The investigating and planning stages are one run, the round's;
the gate is a step of the build's. A run opened again after a restart, or a
stage held, goes on in its run.

- **The record.** `store.Run`, one row a run in `runs`: its kind, round,
  attempt, the run it retries or revises, its steps, the criteria of the
  plan and what proves each, its screenshots, its failure, its note, how
  much of it the item holds (`On`, `Stepped`, `Reported`), and the notes
  that reached it (`Told`). The request lists them in `Doc.Runs`. A work
  run's round is a run too (`RunWork`).
- **On an item** (`live.go`, VAN-3065), a ticker per open run reports
  what the item does not hold yet, every 5 seconds: the start
  (`startOf`), each step since (`stepOf`), and, as the run ends, its end
  (`runEnd`, `endSummary`, `evidenceOf`). Each event goes to `POST
  /items/<key>/runs`, keyed `graft:<run>:started`, `:step:<n>`, or
  `:ended`, so one sent again after a restart or a refusal lands once. A
  run reports its start once its ticket exists; a revision or a retry
  says first what it revises or retries (`openingSteps`). No note is
  written a run.
- **On a forge issue**, the comment is written when the run opens, or when
  the ticket is written for a first investigation, by the worker alone,
  and the ticker edits it when a step waits and the last edit is 30
  seconds behind; the run's start, end, and failure are written at once.
  Either way the ticker reads the agent's report every 5 seconds, and
  every write keeps the run in the store.
  `note` puts Graft's own steps on the open run, and the stages add their
  clones, gate verdicts, commits, and pipelines.
- **The agent's report.** A folder beside the clone, `report/`, cleared at
  the start of each agent stage: `progress.jsonl`, one strict JSON entry a
  line (`step`, `found`, `test`, `stuck`), and `shots/` with
  `manifest.json` and the pictures, and `out/` with the files the run
  carries and `page`, the name of the one that is its summary page.
  `graft report` writes them and calls nothing. Graft reads them through
  the workspace, at most 256 KB of progress and 64 KB of manifest, and
  sweeps every line for secrets.
- **The files a run carries** (GRF-6008). Once the agent of a build or a
  work run has stopped, and before the sandbox shuts, Graft takes each
  file in `report/out/`: at most 7, 10 MB each, swept for secrets, put on
  the item, and kept on the run. The run's end names their ids in `files`
  and the summary page in `report`. A file left off is named on the run
  with why. Graft opens none of them and makes none.
- **Screenshots.** At the end of an investigation whose findings pass, and
  of a build whose gate passes, Graft reads each picture through the
  workspace, holds it to its kind by its bytes and to the limits (12 a run,
  5 MB each, 25 MB together, named once, in the folder), copies the bytes
  it will attach back into the box, reads them with OCR there, sweeps the
  text, and attaches what passes to the ticket: a file on the item, linked
  by the id its change carries; on a forge issue, GitLab's project uploads
  API, and a forge that takes none has each checked and named.
  What an earlier attempt of the round proved and showed is kept with the
  unfinished work, and counts.
- **Failures.** `failed` writes the cause, where the run stopped, what it
  tried, what its agent said stopped it, and how to retry into the run's
  note, and ends it. `earlierFailures` hands the failures of a stage's
  runs since its last success to the next attempt's prompt. A retry gives
  the builder its rounds back, and goes on from the work an unfinished
  build kept.

## The gate and the fences

Before the builder starts, the workspace installs the browser each
Playwright version the repository pins wants into the cache (GRF-1001).
The builder is told the repository's commit rules and its check, and says
in `report/finish.json` that it is finished, or what is left (GRF-6005). A
round stopped at its budget or its time, or a builder that says what is
left, ends the build unfinished at once. Otherwise the runner checks,
through the workspace:

0. Build output the tests left untracked is removed (`sweepLitter`).
1. The tree is clean and no rebase is in progress.
2. There is at least one commit since the base.
3. Every commit message names the ticket. The builder is told to end each
   message with `Work: <item>`, since a repository whose `vantage.yaml`
   names a work kind refuses a commit without it. Graft names it itself
   first: each of the builder's commits whose message lacks the trailer
   (`Work: <item>`, or `Refs: #<number>` for a forge issue) is written
   again with it under its message, keeping its subject, tree, author, and
   date (GRF-5005, GRF-5007). The repository's commit-msg hook judges each
   new message; what it refuses goes back to the builder, to name the
   ticket in a form the hook takes.
4. The commit messages pass `release-damnit check-commits`, where the
   repository versions with release-damnit.
5. The repository's check passes: `check` in its `graft.yaml`, else
   `make check` where the root Makefile has one.
6. The builder said whether the work is finished.

Failing any sends the report back into the same session as the next
prompt, up to `GRAFT_BUILD_ROUNDS`; past it, the build is unfinished.

Then the proof. `gaps` lists each criterion with no test or screenshot and
no waiver, a change people see (by the plan's screens, or by the kinds of
file it changes) with no screenshot after it, and screenshots that do not
say what data they show. Where any is open, the prover runs, in a session
of its own (`graft-<request>-prove`) in the same sandbox, with
`limits.budget.prove`; what it commits is left out, since what lands is
the builder's commit as the gate passed it. Still open after it, or a
criterion the prover says does not hold, and the build is unfinished.

An unfinished build (`buildLeft`) takes its commits into the runner's
clone as `refs/graft/agent`, keeps `store.Unfinished` (the part left,
the list, the commit, and what was proven) on the request, and stalls the
build with the list on its note. Nothing reaches the forge. A retry
seeds the next sandbox from that commit and hands the builder the list;
where only the proof is left, the builder is skipped.

Then the fences judge the diff, read in the runner's own clone:

- **The plan as a contract.** A protected path the plan did not name, or
  more than twice the plan's lines, means the plan no longer says what is
  shipped. Graft asks again with what was built; the new ask replaces
  the old. In a lane not marked `protected`, a protected path ends the
  request as filed.
- **A small fix.** A build nobody was asked about ships only when every
  mark holds: it adds at least one test file and edits or deletes none; the
  repository's check fails with only the new tests on the old code,
  and passed with the fix; no protected path; no dependency manifest; no
  migration or schema file; no more changed lines, outside the new tests,
  than `small_fix_lines`. Fail one and Graft asks about the plan, and
  lands what was built once a person approves.

## Landing and watching

Landing takes the agent's commits into the runner's clone and rebases them
onto the forge's main there, so a conflict becomes the agent's next prompt
instead of a failed request.

- A lane without `review` lands on main: a plain push, or, where the
  repository releases with release-damnit, a landing with its proof
  (`prove.go`). release-damnit's own `land` would run the repository's
  check in the runner's clone, beside the forge credential and the key,
  and that check is code the agent wrote. So Graft splits it. It seeds a
  sandbox (`graft-<request>-land`) with the runner's main, checks that the
  sandbox holds the same tree, and runs the `check` the release config
  names there. A check that fails goes back to the builder: main and its
  commits do not pass together. Passed, the runner signs it with
  `release-damnit attest`, using `GRAFT_SIGNING_KEY_FILE` as git's SSH
  signing key in its own clone, and lands with `release-damnit land
  --proven`, which runs no check and pushes main and the proof together.
  When main moved, that exits 3; Graft fetches, rebases, and starts over
  on the new tree, up to five times. With no key, the landing stops before
  any check and names the setting. A repository whose config names no
  check lands with `land --proven` and no proof.
- A lane with `review` pushes the branch `graft/<id>` and opens a pull
  request. Graft first checks that the forge itself keeps a change off
  main until a review; where it does not, the request ends as needing a
  person and nothing lands. Graft reads the pull request every 30
  seconds. Approved, it asks the forge to merge. Merged, it watches the
  commit main got. Closed, the request is declined.

Watching waits for every pipeline run the forge starts for the landed
commit (GRF-6006). Only success is green: failed, cancelled, skipped, and a
GitLab pipeline waiting for a click are not. Once every run is green, in a
repository that releases with release-damnit, Graft looks on main for
the first release commit after the landed one (`chore: release`,
`chore(release):`), keeps it as `Request.Release`, and watches its runs
too; they are the release. A run cancelled because main moved past its
commit is superseded (`superseded`): Graft watches the first release
commit after it, or main's tip where none follows, since that pipeline
carries the change. Any other run that is not green stalls the request at
`watching`, with each such run and each failed job (`FailedJobs`) linked
on the note. A retry watches again: green, it is released; failed jobs,
their logs become the builder's next prompt, with the rule to fix forward.

When a stage sends the build back past the last round (a landing whose
rebase still conflicts), Graft writes one commit that undoes every commit of
the request on main, which it tells apart by the ticket they name (the
`Work: <item>` trailer, or for a forge issue `#<number>`), and
lands that. A green revert ends the request as filed. A red revert stops
the repository, opens an incident on the application, and ends the request
as needing a person.

## What stops shipping

Two checks run before a build starts and before a landing, in every lane:

- **The stop switch.** One per repository. A person who helps run the
  repository flips it on the page. A critical open incident on the
  repository's service flips it until the incident closes. An incident that
  opens within an hour after Graft's own release there flips it and sends
  the request to a person.
- **Working hours.** With `hours.schedule` set, Graft builds and lands
  only while that on-call schedule has a person on. Reading and answering
  go on at any hour.

A request held by either stays where it is and is looked at again in a few
minutes.

## The suite

- **Catalog hub.** Above.
- **Incident desk.** Graft asks for open incidents on the repository's
  service and on what the catalog says it needs. It opens an incident only
  when a person must come. It records each release as a change, checks in
  with a heartbeat, reads the on-call schedule, and sends three kinds of
  notice, which it declares so each person can choose how to hear of them:
  `graft.report_answered`, `graft.fix_shipped`, and
  `graft.request_filed`.
- **Annals.** Every step is one event, under Graft on behalf of the
  person who asked, and each names the one before it as its cause. A
  down Annals loses events and stops nothing.
- **Cost reader.** Not Graft's code, and not needed for Graft's own
  record of spend. An estate may run its shipper beside the engine; each
  agent session is keyed `graft-<request>-investigate` or
  `graft-<request>-build`.

## Spend

Every prompt to the agent runtime is an agent run, and goes through
`prompt` (or `askModel`, for the screen) in `desk/spend.go`, which keeps what
it consumed (GRF-6004).

- **What the runtime says.** Claude Code writes a result for each message
  it answered, with its turns and each model's usage since the last
  result (`model_usage_since_last_result`): tokens, cache reads and
  writes, and its list price. The engine adds them up and ends the run's
  output with its report on the last line, `Run: {...}`, with how the run
  ended and the last result's text, the answer an `Ask` returns. It does so
  after an error too, so a run the gate stopped says what it spent. The
  adapter reads only the output's last line, so nothing an agent printed
  passes as the report. Without one the run's spend is `unknown`, and
  counts as nothing. A run before 13.0 that Ion stopped at its budget may
  say `stopped`, the dollars of Ion's stop line.
- **How a run ends.** A run is over when the engine closes it, not when
  the agent ends a turn: a run that waits on a command it started in the
  background is followed until the engine wakes and closes it, and its
  report counts every turn and token of it. Then `prompt` ends the agent's
  session, and every command still running in it ends with it, before
  anything reads what the agent did; every prompt says so. A later prompt
  with the same key continues the conversation.
- **What is kept.** One row in `agent_runs` a prompt: its stage (`screen`,
  `investigate`, `revise`, `build`), plan round, the run on the ticket it
  belongs to, that run's attempt, its try within it, whether it is a
  wind-down, its session, and the figures. The open run adds it to its own
  tally (`Run.Agents`). A request's spend is read from its rows, never kept
  twice: `store.Spend` is its total and each stage of each round.
- **Where it shows.** The catalog record, written again as each run ends
  (`show`). The page's detail, for whole readers alone (`Full.Spend`), and
  the floor's sums by request, line, and hour (`store.RequestSpends`,
  `store.SpendHours`). The
  ticket, only with `ticket.cost`: otherwise a run says its prompts and
  turns, and no dollar, its end carries no cost, and causes name the
  program key that gives more room, never an amount.
- **Counted.** `graft.agent.spend` (US dollars) and `graft.agent.runs`,
  by `program`, `lane`, and `stage`; the runs also by `outcome` and `cost`.

Graft also counts what a run costs where it can see it (GRF-6007,
`desk/meter.go`). The runtime's figure stays beside it, never added.

- **The gate's tokens.** The model's door wraps each `/v1/messages` answer
  in a meter that reads the bytes the proxy copies, so the stream is never
  held: a streamed answer's `message_start` gives the model and the input,
  cache read, and cache write tokens, and its `message_delta` the output;
  a plain answer's `usage` gives all four. When the answer is closed the
  desk keeps it in `gate_usage`, one row a request and model
  (`CountCall`). An answer whose usage cannot be read in full (a stream cut
  short, a body with no usage) is a call of unknown usage: it counts as a
  call and adds no tokens. An error status is the provider refusing, and
  is no model call. A call from the shared engine names no session, so it
  is counted in the metrics alone.
- **The sandbox's time.** A box started for its session is `Timed`: a
  Sandbox Graft made (named in `Box.Run`) and a pod per session; the
  shared engine is not. The desk keeps each `start` (from when the box was asked
  for), `suspend`, `resume`, and `end` in `sandbox_events`.
  `store.SandboxTime` sums each span from a start or a resume to the next
  event; the last, while it runs, until now.
- **Prices.** A model's are its catalog entry's (`hub.ModelPrice`): the
  entity keyed by the model each gate row names, in the blueprint
  `models.blueprint` names, read with the machine token and kept five
  minutes, an entry's absence too; a failed read is never kept. A
  sandbox's are the program file's `prices.sandbox`
  (`program/prices.go`), per hour, one for all templates or one a
  template. `meterOf` prices the gate's tokens and the sandbox's time; a
  model with no entry or no price, an entry not read, a call of unknown
  usage, or a sandbox with no price leaves that cost unknown, and the
  run's `cost_usd` is their sum only while both are known. The retired
  `prices.models` is refused at parse.
- **The run's entry.** `showRun` writes `agent_run` with the time, the
  tokens and calls, both costs and their sum, the runtime's figure
  (`cost_runtime_usd`) and whether it saw more tokens than the gate
  (`tokens_unseen`), each "done when" line and whether it is proven, the
  agent's summary, the peaks its sandboxes' records hold, and links to
  the log, the newest file on the item, and the newest sandbox's run in
  the hub.
- **Counted.** `graft.gate.tokens` by `model` and `kind`,
  `graft.gate.metered` by `model` and `usage` (`known`, `unknown`), and
  `graft.sandbox.seconds` by `program` and `template`, added as each span
  ends, and `graft.sandbox.records.waiting`, the records of ended
  sandboxes the hub has not taken. A model the program does not name is labelled `other`.

Each agent run is also started with a limit: its stage's budget from the
program file, `limits.budget.investigate`, `.revise`, `.build`, or `.prove`
(GRF-6002), and a small fixed sum for the screening call. The prompt tells the agent its budget.

The gate holds that limit (GRF-4001, `desk/budget.go`). `prompt` holds the
request's run to its budget before it runs (`holdBudget`, a row in
`run_budgets` with what the gate had counted of the request then), and
releases it after. Before each `/v1/messages` call, the model's door asks
`Admit`: the run's tokens since the hold, priced from each model's
catalog entry, against the budget, and the tokens of models with no price
against `limits.budget.tokens`. Once either is reached, the door refuses
the call with a 400 in the provider's own error shape that says the
budget is spent, which Claude Code shows and ends the run on, and keeps
why. `prompt` reads that as `runtime.ErrBudget`: the run was stopped at
its budget (`capped`), whatever the runtime said. So Graft starts the run with four fifths of
the budget, and a run that reaches it is sent one more prompt in the same
session, with the fifth held back and a few turns: write what you must now.
What it wrote is then read as any run's is, and taken when it passes; a run
that ran out with nothing that passes fails its stage with that cause.

## When a stage fails

`Run` hands every stage's error to `stop` in `stall.go`, with the stage.
The cause is kept in plain words on the request's `Stall`, with the stage a
retry runs again and how many times it failed.

- A round that answers the approvers (open notes, a plan, and the plan's
  run still `awaiting` in the hub) goes back to `awaiting_plan`. The plan
  and verdict of the round before are put back if the failed round had
  already replaced them, and the new round's findings are kept on the
  stall as its draft. The notes stay open.
- Any other stage from `investigating` on writes the ticket if there is
  none, writes the cause and how to retry on it, and waits as `stalled`. An
  approved run stays `running` in the hub, labelled as waiting for a retry.
  Then `agentNext` reads the lane's `retries` against the request's
  `AgentRetries`: with unasked attempts left the stall starts the next at
  once (`rerun`), as the agent; with asks left `askRetry` asks a retry run
  in the hub (`hub.AskRetry`: the lane's action, kind `retry`, on a line of
  its own), keeping it on the stall as `Ask` with what the agent will do
  differently (the failed run's last `next` line, `Failure.Next`).
- A stage before `investigating`, or a stall whose ticket cannot be written
  or written on, ends `failed`. The owner is told first, so the person's
  answer says a person knows only when the ticket or a sent notice told
  one.

A retry (`Retry`, from the page or a note on the ticket) takes the person who asked,
or checks the asker against the request's approvers with the hub, as a
decision is checked (`mayRetry`). It withdraws a retry run that still
waits, then `rerun` puts the request back at the stall's stage (asking
about the draft, where there is one), clears its answer and error, and
lets a worker take it. `Retryable` also reads a request that failed before
stalls were kept, from what a failed revision leaves on it, and one that
ended because nobody answered its stall.

`pollStalled` in `withdraw.go` reads a stalled request every sweep: a retry
run that was decided (`askDecided`: approved by someone `mayRetry` takes,
it ends succeeded and the stage runs again; any other end ends the request
declined), then the lane's wait (`expireStall`), then the ticket when its
read is due. `withdraw` takes the person who asked alone, while the request
holds, waits for a plan, or stalls; it withdraws each run of it that waits
in the hub and ends it declined.
