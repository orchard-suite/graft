# Architecture

One Go binary, one Postgres database, one program file, one agent runtime.
The unit of work is a conversation: a person's, a job's, or a Sprout
chat's, on an agent template. `docs/design.md` says what Graft hosts and
why; this file says where that lives in the code.

```
the Vantage hub ─line──▶ ┌──────────────────────────┐ ──▶ catalog hub
the hub ─events token───▶│ graft (ports + workers)  │ ──▶ incident desk (heartbeat)
an admin ─headers───────▶│                          │ ──▶ Annals (audit)
a sandbox ─secret───────▶└──────────────────────────┘
                              │ gate: model, tools, forge, sign
                              ▼
                     one sandbox per conversation
                     (engine + workspace, the runner inside)
```

Graft plans, approves, and lands nothing (ORC-0077 point 7). An item a
person hands to an agent enters at build, as a conversation whose first
message is the item (ORC-0077 point 10): the hub starts it on the template
the person picked, and Graft hosts it like any other. Nothing in Graft
knows an item, a stage, an approver, or a landing rule.

## Parts

- `cmd/graft`: wiring. `serve` runs the three ports and the workers.
  `workspace` serves a sandbox's work folder to Graft. `engine` runs the
  agent runtime's engine. `runner` is the host
  contract's runner.
- `cmd/graft-runner`, `internal/host`: the runner of the host contract,
  alone, for a person's own machine (below, The runner).
- `internal/program`: the program file and the agent templates in the
  folder it names (`template.go`), the shelf of tools they name by name
  and level (`shelf.go`), their layers (`extends.go`), the
  catalog blueprints a template's model and image link to (`links.go`),
  the price sheet (`prices.go`), and the ceiling (`ceiling.go`), parsed
  strictly. An unknown key is an error, so a typo cannot switch a fence
  off. A key of the request desk Graft no longer runs is refused with
  what took its place (`gone.go`).
- `internal/config`: the environment. Where to listen, where to keep
  things, and the addresses and credentials of what Graft talks to. A
  setting of the request desk still set is refused.
- `internal/store`: everything Graft keeps, in Postgres (ORC-3002):
  person grants and consents, the sessions the gate knows, live sessions
  and their acts that wait, the gate's counts (`gate_usage`), each
  session's budget (`run_budgets`), sandbox records, template tests and
  the asks to run them again, the agent runs and what each spent, the
  marks of what Graft last wrote to the catalog, and the lead.
  Migrations run in order, counted in `schema_migrations`, under a lock
  so copies that start together migrate once. `lead.go` is the lead
  across copies. `storetest` gives each test a database of its own.
- `internal/azure`: signs in as the pod's Azure workload identity, for
  the database's password and the vault.
- `internal/desk`: the host. `shared.go` is the shared host's line and
  each conversation on it; `hosted_template.go` runs one on its template,
  and as a job. `conversation.go` is `startConversation`, the one path
  every sandbox opens through. `livesession.go` and `liveacts.go` are live
  sessions. `gate.go` is the gate: sessions, a tool as the person, and
  a machine tool through the hub; `served.go`, `forgedoor.go`,
  `signdoor.go`, `mcp.go`, `files.go`, and `hubtools.go` are its doors
  and what crosses them. `budget.go`, `meter.go`, and `spend.go` hold a
  session to its budget and count what it cost. `sandbox.go`,
  `ledger.go`, `strays.go`, `kept.go`, and `ceiling.go` open, record,
  sweep, keep the files of, and bound sandboxes. `templates.go` is each template's catalog entry, who
  its version serves, and its test tasks. `serve.go` runs the leader's
  background work.
- `internal/hub`: the catalog hub: template entries and agent-run
  entries (`templates.go`), the links to models and images (`links.go`),
  the sandbox actions and their runs (`sandbox.go`), access checks, and
  the tool door.
- `internal/forge`: the forge crossing: the forge's address and a token
  for one repository. `forge/github` and `forge/gitlab` are the adapters.
- `internal/ghapp`: signs in to GitHub as a GitHub App and mints one
  short token per repository.
- `internal/vantage`: the Vantage crossing (ORC-0077): the shared host's
  line, a conversation, a live session, an install, and a switch
  read back, a workspace job's agent, and a conversation's kept files.
  `Fake` is a hub in memory for tests.
- `internal/runtime`: the agent runtime crossing: run a prompt in a
  folder under a model, a turn limit, and a time limit, answer what the
  run consumed (`Usage`), and stop a session. A run's spend limit is the
  gate's, not the runtime's (GRF-4001). `runtime/claude` is the adapter:
  the `Engine` runs Claude Code for each prompt behind the engine's
  socket (`Serve`), and Graft reaches it through the socket (`Client`),
  through a sandbox's workspace (`Remote`), or in its own process
  (`Local`). It also starts the host contract's runner in a sandbox
  (`runner.go`).
- `internal/sandbox`: the sandbox services' adapters behind the desk's
  one port (below, Where an agent runs).
- `internal/signin`: the sign-in provider crossing: consent, grant,
  pass. `signin/entra` is the Entra agent identity adapter; `Fake` is one
  in memory.
- `internal/seal`: seals a person's grant with a key from the estate's
  vault.
- `internal/web`: the three ports. `floor.go` is the admins' read of the
  whole program (GRF-2011): each template, what its tests spent in its
  window, the spend of each hour by line and model, the live sessions
  opened, and the program file as loaded. `static/` is the page itself,
  plain files the binary embeds, with the Grafana Faro scripts it relays
  through `POST /api/telemetry`.
- `internal/auth`: who is calling. The page's port reads the front door's
  headers through the platform kit's `door`; the events port matches a
  bearer token against the events token directory.
- `internal/workspace`: a sandbox's side. A server over the work folder
  that runs commands and moves files for Graft, and pipes a process's
  input and output (`/pipe`), with its client.
- `internal/annals`: the shape of each tool call, forge call, and
  signature as an Annals event.
- `internal/shell`: runs a command with its output copied where the
  caller says.

## Where an agent runs

Every agent session runs in a sandbox: a conversation, or a
template version's tests. A sandbox is an engine, where the agent's
commands execute, and a workspace, where Graft moves files in and out. It
is opened when the session starts and shut when it ends.

The desk asks one port for a sandbox (`desk.Sandboxes`), and names no
service: the estate brings the service its sandboxes come from, and an
adapter is each one (ORC-0060). `GRAFT_SANDBOX` picks one of three.

- **`agent-sandbox`: a Sandbox Graft makes itself**
  (`sandbox.AgentSandbox`, GRF-1007). Graft reads the estate's
  SandboxTemplate in the sandbox namespace: a template's `sandbox`, else
  `GRAFT_SANDBOX_TEMPLATE` (GRF-6010). It copies the template's pod, puts
  the session's image on the engine's container, labels it, refuses one
  that holds a secret (GRF-2009), and makes one Sandbox with a shutdown
  time, so the cluster deletes one nobody ends. The runtime class (such
  as a micro virtual machine's) and every fence are the template's. A
  start the cluster refuses for the estate's setup answers
  `desk.Unready`, naming the piece it lacks. Graft waits for the
  Sandbox's `Ready` condition, reads the pod's address from its status,
  claims the workspace there with a token made for it alone (the
  workspace takes one claim, from Graft's first call), binds the address
  to the session, so the gate takes its engine's calls from there, and
  drives the agent through the workspace. When the session ends, Graft
  deletes the Sandbox. No call to the hub is in the path.
- **`kubernetes`: a pod per session.** Graft makes a pod from a manifest
  the estate owns (`GRAFT_SANDBOX_POD_FILE`), waits until it is ready,
  and deletes it when the session ends. It changes only the pod's name,
  its labels, and the workspace's token. This is for a cluster with no
  agent sandbox interface.
- **`shared`: one pod for everything.** The engine and the workspace are
  containers beside Graft, and each session has its own folder there,
  removed when the session ends. One agent could read another's files
  while both run, so this fits an estate where everyone who may use
  Graft is trusted with everything any conversation reads.

- **The record** (GRF-1007, `desk/ledger.go`). Every box opens through
  `newBox`, which keeps a row in `sandbox_records` for a box that is a
  sandbox of its own: what it was for, who for, when it was asked for
  and ready, and, when it shuts, when and how it ended. A start that
  failed is a row too. On the copy that leads, `KeepRecords` runs every
  thirty seconds: it raises each standing sandbox's peaks from what the
  service reads now (`desk.Measures`), and sends each row the hub has not
  heard the end of, as a run of the sandbox's action that Graft asks as
  itself, for the person, and reports into: `running`, then `succeeded`
  or `failed`, with the real times and the peaks as the run's outputs.
  The actions are `graft_<program>_sandbox_agents` on `agent_template`,
  with the `caller` backend
  (`hub.DeclareSandboxes`). A hub that does not answer leaves the rows
  for the next pass. An action that does not let Graft ask it, or holds
  its run for an approval, which Graft withdraws, is left ten minutes and
  marked for the template's `setup`. A row whose sandbox the cluster
  ended is ended by the stray pass, and a row goes a month after its
  sandbox ended.
- **Strays** (GRF-1004, `strays.go`). A service that can list the
  sandboxes Graft asked it for implements `desk.Strays`. When a Graft
  takes the lead, and every five minutes after, `EndStrays` ends each
  one that no session of its own holds, once it has stood past
  `GRAFT_SANDBOX_IDLE`. A session holds its sandbox from its open until
  it is shut, so also while its kept files unpack and while they are
  packed at its end; one taken as a spare counts its age from when it was
  taken. A spare is passed over, and so is the sandbox
  of a conversation a stopping Graft left going (GRF-1005). A stopping
  Graft waits for its workers, so every other session shuts its sandbox
  first.
- **The room** (`desk/room.go`, `sandbox/room.go`, `sandbox/roomlive.go`). A sandbox service that
  can read what its sandboxes stand on implements `desk.Rooms`. The
  leader tells the hub's shared line the room once a minute, in a lane
  of its own, once the hub says it takes `room`: the nodes a sandbox may
  stand on, each box with what it keeps and uses, the shapes the last pass
  over the spares found in use, the autoscaler's state, and the late kills
  at a memory ceiling. What the cluster does not let Graft read is named as
  unread. While the hub says someone looks (`watched`, a word that wears
  off by itself), it is told every 10 seconds and as soon as the cluster's
  watches say a node or a box moved, with what is used asked of each node.
- **Spares** (GRF-1008, `sandbox/spares.go`). With
  `GRAFT_SANDBOX_SPARES`, the leader keeps that many sandboxes standing
  ready for each shape of sandbox in use, marked as spares on the
  Sandbox itself. A spare is keyed by its shape, what the pod is made
  of: a sum of the SandboxTemplate it starts from as the cluster holds
  it now, the image, Graft's own image, and the ceiling. Every agent
  template whose conversations make one shape shares its spares; the
  template's name and version are no part of it. A spare names no
  agent: a conversation's start reads its shape, takes a ready spare of
  exactly that shape in one change that names its version, so two
  starts never take the same one, and puts on it its agent template,
  request, stage, and a fresh shutdown time; then it makes a spare in
  its place. A template's test starts its own. A spare holds no token,
  secret, or person until it is taken: the session's secret, served
  tools, and instructions reach it through its workspace after, as they
  reach a sandbox made cold. A spare of a shape no start makes now (a
  new image, ceiling, or SandboxTemplate) is made again before it is
  ended. A release's new copy makes its own spares before it says it is
  ready (`WarmSpares`), for up to three minutes, unless it already
  leads: the copy before it goes on leading until the first conversation
  on the new one needs no pod start. So the leader leaves a spare of a
  shape it does not make alone for 15 minutes. Where only the
  SandboxTemplate's text changed, a ready spare of the earlier text, with
  the same image and the same Graft, stands in for the new one until that
  is ready, and a start may take it. A
  shape is in use while a conversation holds a sandbox of it, and for a
  day after one last started on a template that makes it; a shape
  nobody uses keeps none. When each template was last started on is
  kept in the database (`spare_uses`, `store/uses.go`), written at each
  start, so no restart, outage, or spare that the cluster ends at its
  shutdown time forgets it; each pass also keeps there a later start a
  conversation's Sandbox names. The use is kept by template, not by
  shape, since a release changes Graft's image and with it every
  shape's sum; each pass works each template's shape out again. With
  `GRAFT_SANDBOX_SPARE_SHARE`, a shape's number grows to that share of
  its own sandboxes in use, rounded up, so a spare the nodes cannot
  place makes the cluster add a node ahead of the starts that need it,
  and the spares past the share end as use falls.

Graft keeps its state in Postgres, so it runs as more than one copy
(ORC-3002). Nothing it keeps is on a local disk: `GRAFT_DATA_DIR` holds
only the sessions of an engine in Graft's own process, on a laptop.
Every copy answers the three ports. Only the copy that holds the lead,
an advisory lock on one database connection, runs the background work:
the shared host's line and so every conversation's runner, the template
tests, the records, the strays, the spares, the declarations, and the
heartbeats (`Store.Lead`). A sandbox's calls reach the gate on any copy,
so the gate never reads a conversation from the leader's memory: the
leader keeps what the gate lends each conversation, its person, its
template as its session holds it, its job, and whether it holds Sprout's
own tools, in `hosted_conversations` while its session runs, and the web addresses it holds in
`hosted_addresses` (`desk/gateview.go`). A copy that stops, or loses its
connection, lets the lead go, and another takes it within seconds and
picks up each conversation the first left going (GRF-1005); the gate
answers all the while. A copy is ready (`/readyz` on each port) once
every port is bound and while its database answers; a stopping copy
says it is not ready, answers for `GRAFT_DRAIN`, then closes its ports.
So a release rolls with a surge: the new copy is ready before the old
one lets go.

## Containers, one image

In the `agent-sandbox` and `kubernetes` kinds the engine and the
workspace are the sandbox pod's containers, and Graft is its own pod: the
ports and the workers. In the `shared` kind all three are containers of
one pod. They are the same image, Graft's engineering base
(`ghcr.io/orchard-suite/graft`), except the engine of a template that
names an image of its own: the lean runtime base
(`ghcr.io/orchard-suite/graft-runtime`), or an image an estate builds on
either (ORC-0075). One Dockerfile builds both bases: `runtime`, with the
binary, the engine, a browser, and document tools, and `engineering` on
it, with the toolchains.

- The engine container runs the agent runtime. The agent's shell
  commands execute there. It holds no credential of any kind (GRF-2009):
  it calls the model, its tools, and the forge through the gate with its
  session's secret.
- The workspace container runs `graft workspace` on the pod's address.
  Graft moves files in and out through it, and starts the engine's runner
  through its `/pipe`. It holds no credential.
- Graft's own container holds the forge's credential, the key that signs
  landing proofs, the hub's tokens, and the tokens for the incident desk
  and Annals. It never runs a command an agent wrote.

The engine (`runtime/claude/engine.go`) starts `claude -p` for each
prompt, stream-json both ways, in its own process group. A keyed
session's first prompt names its id (`--session-id`, a UUID the engine
makes and keeps by the key beside its socket), and each later one resumes
it (`--resume`). The environment carries the session's secret as
`ANTHROPIC_AUTH_TOKEN`, or, where there is none, an `apiKeyHelper` that
prints a key that is no credential, so Claude Code needs no login;
`CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC`, so it calls the model for the
run alone; and `CLAUDE_CODE_SILENT_TURN_REMINDER=0`, so Claude Code adds
no words of its own to a run: left on, it tells the agent to say what it
is doing after a few quiet steps, and when an agent speaks is said by
the layers its session loads (ORC-0082). `MCP_PROTOCOL_NEGOTIATION=legacy`
has it open each MCP server with `initialize` alone: the probe it sends
first otherwise gives a server five seconds, and drops one slow on its
first call for the whole run. The gate answers it for a server that
takes no handshake. `CLAUDE_CODE_DISABLE_AUTO_MEMORY=1` and
`CLAUDE_CODE_DISABLE_ORG_MEMORY=1` keep it from a memory of its own, in
every session Graft starts and on a person's own machine too: what an
agent keeps goes where its layers say. Nothing a template, an image, or the
engine's own environment sets turns any of them back. `Stop` and the
time limit end the whole group.

## Three ports

Each port trusts one thing and reads no other port's credential.

| Port | Default | Serves | Trusts |
|---|---|---|---|
| Page | `:8080` | `/api/...` and the page | The front door's identity headers. Only the front door may reach it. A change must also carry the page's own `Origin`. `/api/consent` and its callback sit outside the front door |
| Events | `:8083` | `GET /v1/people/{person}/pass`, `/v1/live...` | A sender's bearer token, matched against the events token directory. Only the sender `GRAFT_LIVE_SENDER` names, the hub, opens a live session, and each is read back (below) |
| Handle | `127.0.0.1:8082` | `/tools`, `/tools/{id}/call`, `/tools/{id}/file`, `/model/`, `/serve/`, `/mcp/{tool}`, `/forge/`, `/sign` | The secret of a session open now: a conversation, a template test, or a live session, which has its tools alone. With a sandbox per session it listens on the pod's address, and only sandbox pods, and the hub's pods where the estate runs live sessions, may reach it |

The page is the admins' console (GRF-2011): the people the program
file's `admins` name read the whole program, the floor and its map, and
ask a template's tests to run again; the lead takes that ask on its next
turn, one template at a time (`Desk.TestAsked`). Anyone else is told
where their conversations are.

The hub opens no conversation on a port: it holds the shared host's line
(below), and a job fires there as a conversation.

## The gate

The handle port is the gate (GRF-2009, `desk/gate.go`, `web/model.go`).
Each session gets a secret of its own when its box opens: its hash is
kept in `sessions` until the box shuts, so every copy of Graft knows it.
The engine gets it as `ANTHROPIC_AUTH_TOKEN`, with `ANTHROPIC_BASE_URL`
at the handle port's `/model`.

- **The model's door.** `/model/v1/messages`, its token count, and
  `/v1/models` alone, for the secret of a session open now. The gate
  strips the caller's credentials and adds the model's, read from
  `GRAFT_MODEL_KEY_FILE` on each call, then streams the answer back. It
  reads each message's usage as the answer passes (`web/meter.go`), and
  the desk keeps it against the session (below, Spend).
- **A tool as the person.** `callAsPerson` holds the call to the tool's
  reach (`productCall`: a path under its product and one of its `paths`,
  and a method that reads unless the tool changes something), then gets
  a pass (`personPass`): kept until ten minutes before it ends, else
  traded for the person's one grant (`person_grants`), which `seal` opens
  with the vault's key, and which is sealed again when the provider
  renews it. The grant is the person's pass through Graft's own sign-in;
  what lets a template use it is the conversation's person, or the
  install that names them (GRF-5010). A person passes once, at
  `/api/consent` on the page's port: the hub sends their page there
  silently on their first visit while Graft holds no grant for them, and
  asks first on the events port whether it does
  (`GET /v1/people/{person}/pass`) (GRF-5013). The provider answers at
  `/api/consent/callback`; Graft files the grant under who signed in at
  the provider, only when that is the person the hub named, and sends
  them back to `return` (an origin `GRAFT_CONSENT_RETURN` names) with
  `graft=granted`, `declined`, or `refused`. A job's call with no grant
  is refused, never held.
- **A served tool** (GRF-2012, `desk/served.go`, `web/served.go`). Every
  tool of a template with an agent is served: a plain client in the
  sandbox, such as a plugin's MCP server, reaches it at
  `/serve/<tool>/<path>`, as it would reach the product at `<path>`. The
  agent is told the address in the variable `serve.url` names, and the
  session's secret in `serve.token` where named (`servedEnv`). The gate
  takes the call under that secret or from the session's bound address;
  `Lend` holds it to the tool's paths and calls and gives it the person's
  pass, or for a workspace job's hub tool the agent's token and its
  install (`vantage.Agent.Lend`). The gate takes out the client's
  `Authorization`, `X-Api-Key`, `Cookie`, and `Proxy-Authorization`, sets
  its own, streams the answer back, and drops the product's
  `Set-Cookie`. Annals gets each call's shape. The session's Claude Code
  gets each served tool as an MCP server of its name (`servedOn`): a
  tool with `mcp` at `/serve/<tool><path>`, its product's own server;
  any other at `/mcp/<tool>` (`desk/servedmcp.go`, `web/servedmcp.go`),
  a server the gate runs whose one tool, `call`, goes through `Lend`.
  A call to a tool with `mcp` is held to the server's tools its level
  names (`desk/servertools.go`): `web/served.go` reads the message with
  `desk.ReadRPC` and sends on what it read, `Lend` refuses a tool the
  level does not list, and `Lent.Answer` cuts the server's list to the
  ones it does. A live session's call (`callProduct`) goes through the
  same three.
  A tool that names `serve.kubeconfig` is no MCP server: it is a context
  in the kubeconfig the runner writes (`desk/kubeconfig.go`,
  `runtime/claude/served.go`). A tool that names `serve.azure` is no MCP
  server either: it is an endpoint of a cloud in the Azure configuration
  the runner writes (`desk/azure.go`, `runtime/claude/served.go`), at the
  product's own address. The runner puts an `az` of its own before the
  image's (`carriedAz`), which sends its calls to each served host to the
  handle port by `CONNECT`, so it holds on an older image too; the gate
  ends their TLS with the host's certificate
  (`Desk.HostTLS`) and serves each as the session's tool for that host
  (`web/carried.go`). Its managed
  identity is `GET /identity` on the handle port (`web/served.go`),
  which answers the session a stand-in (`StandIn`) carrying its secret;
  `servedSession` reads the secret back out of it. The handle port
  answers TLS and plain HTTP on one port (`web/tlsboth.go`), with the
  certificate `Desk.HandleTLS` makes once for the handle's host, and one
  for each served host beside it, and keeps sealed in `gate_keys`. A tool's `ca` gives its calls a
  transport that trusts that authority alone (`desk/trust.go`), in
  `Lend`, `callLent`, and `callProduct`. A tool that names `serve.git`
  is an MCP server as any other, and git's too (`desk/servedgit.go`):
  `gitEnv` rewrites each of its addresses to `/serve/<tool>/`, and
  `lend` reads git's own calls there, a fetch's POST as a read and a
  push as a change. A call with an `Upgrade`
  header is lent as a POST. A public tool (GRF-2015,
  `desk/webfetch.go`) is lent nothing: its MCP server's one tool,
  `fetch`, has the gate fetch the page with `Desk.web`, whose dial
  refuses every address that is not public and the estate's
  `GRAFT_PRIVATE_RANGES`, and only an address in the conversation's
  ledger. The ledger holds the addresses in a send's or a steer's words
  (`desk/shared.go`), each a web search found (the model door's meter,
  `web/meter.go`), and the links on each page fetched.
- **A machine tool** goes through the hub's tool door on the template's
  action (`hub.CallTool`). A live session's is lent to its person
  (`CallLive`). A workspace job's is served (GRF-2018,
  `desk/servedmachine.go`): `lendHosted` answers `ErrMachineTool`, and
  the handle port's `/serve/<tool>` takes one POST of
  `{"inputs": {...}}` (`web/servedmachine.go`) while `/mcp/<tool>`
  offers one tool, `call`, whose arguments are the inputs
  (`web/servedmcp.go`). Both reach `CallServedMachine`, which refuses
  anything but a workspace job's run and lends the call to the
  template's own agent, `hub.Lend{Agent}`, never to a person.
- **The forge door** (GRF-2013, `desk/forgedoor.go`). Git in the sandbox
  reaches the forge at `/forge/<repository>.git/`: each conversation
  gets `GIT_CONFIG_COUNT` pairs that rewrite the forge's address to the
  door and send the session's secret as the gate's key (`forgeEnv`). A
  conversation whose template names `repositories` is lent fetch and
  push for those alone, with the forge's token for that repository
  (`forge.Basic`) added to the one call, and lands its own change the
  way its repository says (ORC-0077 point 7). A conversation whose
  template holds a forge tool (`authority: forge`, GRF-2016) is lent
  every repository the program reaches (`Program.Reaches`: under an
  owner `forge.owners` names, or listed)
  with its person's own token at the forge (`forgeAsPerson`, `desk/forgeperson.go`): the person signs
  in once at `/api/forge/connect`, behind the front door, through the
  forge's sign-in adapter (`signin/oauth`), and the grant is sealed in
  `person_grants` under the provider `forge`. A push is refused where the
  tool's level changes nothing (`Template.PushesAsPerson`) and where the
  program withholds the repository (`forge.withheld`), which is fetched
  like any other. A template's `plugins` names repositories lent to fetch
  alone, as the person too, under any owner; the runner clones each one
  outside the conversation's kept folder as it starts and gives it to
  Claude Code as `--plugin-dir` (`runtime/claude/plugins.go`), and one
  that does not come is left out with a line in the log. Any other
  repository, and any repository for a
  conversation on a template that holds neither, is refused. A refusal of git's first call is answered as git's own `ERR`
  line, so the agent reads why.
- **The forge's API** (`desk/forgeapi.go`). `glab` in the sandbox calls
  `/api/v4/` on the handle port, with the session's secret as its token
  (`forgeCLI`). `ForgeAPI` lends the calls `projectReads` and
  `projectActs` list, on a project the program reaches, with the
  person's token as a bearer, and takes a project's `runners_token` out
  of the answer (`Lent.Answer`).
- **What only reads** (ORC-0080). A template with `systems: read` holds a
  person's forge, cluster, and cloud tools at the highest level that
  changes nothing (`Program.Equipped`, `ShelfTool.ReadAt`).
- **The sign door** (`desk/signdoor.go`, `runtime/claude/signer.go`). A
  conversation that lands its own change signs release-damnit's landing
  proof with the deployment's key, which never enters a sandbox: git is
  set to sign with its public half (`user.signingkey key::...`), and the
  engine serves an SSH agent in the sandbox that holds only that half
  and sends each signature to `POST /sign` under the conversation's
  secret. The gate signs only ssh-keygen's signed data under the
  namespace `release-damnit-landing`, only for a conversation on a
  template that names `repositories`, and Annals gets each one.
- **The sign-in provider** is an adapter (`internal/signin`): the Entra
  agent identity adapter (`signin/entra`) trades consent with the
  blueprint and the sign-in client, each proving itself with the pod's
  projected service account token, and each pass by the agent
  on-behalf-of flow.
- **The seal** (`internal/seal`) encrypts each grant with a key of its
  own and wraps that key with the vault's: a Key Vault key that never
  leaves it (`wrapkey`, `unwrapkey`), or a key file.

## The shared host

With `GRAFT_SHARED_HOST=true`, Graft is its hub's shared host
(ORC-0077 point 4): the host every conversation runs on when no machine
of its person's does. The leader holds one line to the hub, as the hub's
own runtime: the hub's commands come down `GET
/api/v1/shared-host/frames`, as server-sent events, and what the
conversations say goes up `POST` to the same path, with a beat every 15
seconds (`vantage/shared.go`). Its hello names no person, and goes once
as the leader starts. It names in `can` what a conversation here can do
beyond the contract's verbs (`files`, `limits`, `rewind`, `fork`,
`grow`, `secrets`, `model`, `effort`, `switch`, `persona`), and the hub asks it only for
those. A send may name what its turn runs on (`runs`): the desk fills in the
template's model where the hub names none, and the runner moves the live
session before the turn, so the sandbox and the work running in it stay. It names in `holds` each conversation it picked up; the hub takes
every other conversation it thought was open here as gone.

- **The conversation is the line's unit** (ORC-0077,
  `desk/line_up.go`). Order matters only inside one conversation, so
  what the conversations say waits in a lane for each, and up to four
  batches of at most 500 lines go up at once, each lane on one batch at
  a time so its frames land in order. A person's lane goes ahead of a
  job's. A command's answer goes in its conversation's lane, in order
  with its events. What names no conversation, the hello first, goes up
  alone once nothing else is on its way. While a lane waits, the pieces
  of one answer's text that follow each other merge into one frame,
  numbered `from` its first `n` to its last, where the hub's answer to
  the last batch named `merged` in `takes`: a busy hub gets fewer,
  larger frames, and an idle one each piece as it comes. A batch the
  hub did not take goes again, ahead of what came since, with the next
  line or beat.
- **A chat here does all a chat does** (ORC-0063 point 11,
  `desk/handed.go`). The line never carries a file's bytes, only its
  path at the hub. A send's files are fetched under Graft's token into
  the work folder, under `attachments/<message>`, and its words say
  where; a second file of one name is numbered (`image-2.png`), and one the hub names outside the conversation is said missing.
  A send's `limits.usd` holds the gate's budget for the turn from the
  send on, and a turn the gate stops at it ends `stopped`, at the limit
  `cost`, `resumable`; the runner ends a turn past `limits.steps` the
  same way, at `steps`: a step is one answer of the agent's own, with
  every tool it calls. Either way the agent ends the turn in its own
  words: the step past the limit has its tools refused with why, before
  they run (Claude Code's `PreToolUse` hook, answered on its own line),
  and one that calls tools for three steps more is interrupted. A fifth of
  the cost is held back for those words (GRF-6002): once the gate counted
  four fifths, the desk sends the runner `wind-down`, a command of its
  own, whose answer never goes up to the hub. A send's `limits.more` is a
  bigger budget the turn moves to by itself, once: at its steps, or told
  to wind down, the runner raises both limits, says `turn.grew`, and the
  turn goes on. It does not where the turn goes in circles: its last
  twelve calls are four or fewer said over again, or its last eight all
  failed. The desk moves the gate's hold to the `more` the hub sent,
  never to a number the runner says, and adds to the event what the turn
  had spent. A turn's `costUsd` is
  what the gate counted of its session since the turn began, priced at
  the catalog's prices: Claude Code's own `total_cost_usd` carries a
  resumed session's earlier turns, so it stands only for a model with
  no price. A session that ends clears what the gate counted for its
  conversation, its hold on its person's spend, and its gate view in one
  step, first, and only while it still holds the conversation: when its
  sandbox was lost and a newer session took the conversation first, all
  three are the newer session's and stay. A newer session takes the
  conversation before it holds its person's spend. A picture a tool hands
  the agent the runner puts in its own folder in the sandbox, and names
  by where it is there; the desk reads it out, keeps it at the hub
  (`POST /api/v1/sprout/shared/{id}/pictures`), and sends the event up
  naming the hub's path. A resume's `from` goes on from a point of the
  session (`--resume-session-at`), or, with `fork`, from another
  conversation's session as a copy (`--fork-session`), in a sandbox
  restored from that conversation's files as they stand. Where the hub
  says the hub's chat draws a conversation (`sprout`), its Claude Code
  holds Sprout's own tools as the MCP server `sprout` at the gate
  (`POST /sprout/mcp` on the handle port), which hands each message to
  the hub (`POST /api/v1/sprout/shared/{id}/mcp`); Sprout's secret ask
  among them waits on its person as an `asked` secret card, and goes on
  only once the hub says the value was saved, which the agent never
  sees. The gate fetches a public page only on a site the estate's web
  lists let through, and never while its web is off.

- **A release never stops a conversation** (GRF-1005). The runner runs
  in the sandbox's engine under the conversation's key
  (`runtime/claude/kept.go`), not in Graft: when Graft's call goes, the
  runner and its turn go on, and the engine holds what it says. A
  stopping Graft keeps each conversation it leaves going in Postgres
  (`store/kept.go`): its sandbox, its session, and the last event it
  sent up. It ends none of its sandbox, its session, or its budget. The
  next leader finds each sandbox again (`desk.Rejoins`), binds the
  session to it, attaches, and says in its hello that it holds the
  conversation; the hub asks for any event it missed by its number. A
  conversation whose sandbox is gone ends.

- **One sandbox per conversation.** A start or a resume opens the
  conversation's own sandbox through `startConversation`
  (`desk/shared.go`): on a template, the template's own SandboxTemplate
  and image (ORC-0075), else the estate's own. Graft first reads the
  conversation back (`GET /api/v1/sprout/shared/{id}`): it opens one
  only for the person the hub names, while the hub still runs it here,
  with budget left. On a template, the hub names the copy that runs, or
  why its person may not use it (`hostedCopy`, ORC-2008). The sandbox gets a secret of its own, held at the
  gate to what may still be spent; a sandbox that cannot open is the
  refusal `failed`.
- **One engine, whatever the image.** A template's image is built on the
  Graft its estate last built it on, which can lag this one. So when a
  sandbox's engine starts from an image other than Graft's own, an init
  container from Graft's own image copies its binary into the pod, and
  the engine's command and probes call that copy (`sandbox/engine.go`).
  The copy sits in a memory volume: under a VM runtime such as Kata, a
  disk-backed one is a separate folder in each container.
  The template's image gives the agent its tools; Graft gives the engine,
  so it always runs the runner Graft asks for.
- **On a template.** A start or a resume names the agent template its
  person picked (ORC-0077 point 10), which the hub held to one they may
  use. Graft refuses one it does not run, a live one, and a version that
  does not serve the person yet (`hostedCopy`: the hub names no copy for
  them, or its tests have not passed and they are not in its first
  group), as `failed`, with why.
  Claude Code runs on the template's model with its instructions added
  to its own, and the gate lends the conversation the tools the template
  serves, for its person (`desk/hosted_template.go`). With no template
  it runs as Graft's own agent. An item a person hands to an agent is
  such a conversation, whose first message is the item; Graft reads
  nothing of it but the words the agent reads.
- **A job is a conversation.** Every template with an agent is
  `hosted` in its catalog entry. The hub fires an install's job as a
  conversation on the shared line (ORC-0077 point 1). Its read-back
  names the job: the install, the run, its workspace, its mode, who
  turned it on, and what it acts as, and its budget is what the install
  may still spend. The gate then lends the template's tools as that job
  holds them: a hub tool as the template's agent for the install, a
  person's tool for a personal job's person. An act that waits for a
  person is refused: a job has nobody to send it.
- **A served act that waits** (GRF-2014, `desk/hostedacts.go`). In a
  person's own conversation, `ActWaits` says a served call is an act of
  a tool in the template's `waits_for` (with the person's packs added): a
  `tools/call` to an MCP product, or a call past a read to any other.
  `HoldServed` keeps its shape in `live_acts` and posts the inputs to the
  hub (`POST /sprout/shared/{id}/acts`), which shows the card; a hub that
  refuses it drops the act. The agent's client gets the held words: a
  JSON-RPC result for an MCP client, 202 for any other. The hub's Send
  is `POST /v1/conversations/{conversation}/acts/{act}/send` with the
  person and the inputs: `SendHeld` checks the shape, equips the person's
  packs again, drops the act, lends the call, and answers what it came
  to. Cancel is the same address with `DELETE`. Each turn that ends is the run's entry in the
  catalog, with its install, run, and cost, where the hub meters the
  install; a turn the sandbox cut short is a failed one.
- **The runner inside.** The image is the estate's own, never a
  template's, so the engine is always the same Graft as the line. The
  sandbox's engine runs the same runner a person's machine runs
  (`runtime/claude/runner.go`, `POST /runner`), through the workspace's
  `/pipe` and `graft engine runner`: the first line names the person
  and the folder, the rest are the contract's commands, and its frames
  come back as they go. The runner's own hello stays here; the rest goes
  up the line as it is.
- **The end.** When the session ends, by a stop, by going idle for
  two minutes (or `GRAFT_SANDBOX_IDLE`, where it is shorter), or by the
  agent's exit, Graft keeps its files
  (below), then closes the sandbox, its secret, and its budget. A quiet
  conversation holds no sandbox and no place in its person's spend. A
  sandbox that stops before its runner said so ends its turn failed and
  its session `exited`, and keeps nothing.
- **A ceiling.** A conversation's sandbox is held to its template's
  `ceiling`, else the program's `limits.ceiling`, else 1Gi and one core
  (ORC-0077 point 15, `program/ceiling.go`); a template never raises
  its base's. Past the memory ceiling the kernel kills one process or
  all of them. A command the agent runs goes before the agent does
  (`runtime/claude/memory.go`): the agent reads the kill in the command's
  answer, and its turn goes on. The kernel weighs size too, so a
  container that requests little leaves little between the two. When the
  agent is killed too, the runner
  says so from the container's own count (`host/memory.go`), since a
  cluster is told nothing of a kill inside a virtual machine; a container
  killed whole is read from its pod. Either way Graft
  (`desk/ceiling.go`) counts it in `graft.sandbox.ceiling_kills`, ends
  the turn with why the person can read, and tells the next sandbox's
  agent in its instructions, once.
  A spare is made at its template's ceiling, and only a conversation on
  that ceiling takes one.
- **Files kept.** A sandbox is throwaway (ORC-0077 point 9, GRF-1009).
  The runner keeps its sessions, and Claude Code its own
  (`CLAUDE_CONFIG_DIR`), under `<work>/.conversation`, so the work folder
  is the whole conversation but its words. At the end of each turn, in
  the background and one pack at a time, and as a session ends, Graft
  packs the folder in the sandbox as one zstd tar and sends it to the hub
  (`PUT /api/v1/sprout/shared/{id}/files`, `desk/kept.go`), which keeps
  it in place of the last; a sandbox that was lost keeps nothing more, so
  its next goes on from its last turn's pack. A start or a resume unpacks
  it into the new sandbox before the runner starts. The engine unpacks
  it, as it arrives (`graft engine unpack`): files in a memory-backed
  folder count against the container that writes them, and the engine's is
  the one sized for the agent's work. A conversation the
  hub kept nothing for starts empty, and a resume of a session no pack
  holds is refused `no-session`: the hub then tells the new session what
  was said, from its record (ORC-0063, Design). Claude Code's configuration stays the image's: each
  start links what the image installed in its own config folder
  (instructions, settings, skills, commands, plugins) into the kept one,
  in place of what is there, so the agent loads the image's toolkit and a
  conversation carried to a newer image reads the newer one. The skills a
  person's spaces wrote come with the conversation the hub reads back, and
  the runner writes them as plugins for `--plugin-dir`
  (`runtime/claude/spaceskills.go`).

## Live sessions

A live session serves a person who is there, in the hub's own agent
(ORC-0063), `desk/livesession.go` and `desk/liveacts.go`. It has no
sandbox and no agent of Graft's: `live_sessions` keeps the hub's id for
it, its secret's hash, its person, and the templates it holds, and
nothing of what was said.

- **Open.** The hub posts `POST /v1/live` on the events port, as the
  sender `GRAFT_LIVE_SENDER` names (`web/live.go`); any other sender is
  refused, since the answer is a secret. `OpenLive` reads the session
  back (`vantage.Client.Live`, `GET /api/v1/live/{id}`): it must be open
  and for that person. For each template the hub names, `liveGrant`
  reads the consent behind it back. A workspace template's is its
  install (`GET /api/v1/installs/{id}?person=`): of this template and
  workspace, of mode `live`, on, and naming the person. A personal
  template's is the organization's switch (`vantage.Client.Switch`,
  `GET /api/v1/switches/{template}?person=`, ORC-0067): on, at the
  version Graft serves, and covering the person. Either way the hub's
  answer names the copy it lets run (`serves`), which must be the one
  Graft runs now (`liveServes`, `desk/announce.go`). A template that fails is skipped with
  why, and the rest stands. The answer is the secret, the tools as
  `<template>.<tool>`, what was skipped, and whether Graft holds the
  person's grant.
- **The set check.** `OpenLive` ors the three risks over every template
  it holds and what the hub declares of its own tools. A set with all
  three is kept, marked `AllRisks`: `liveWaits` then holds each tool that
  sends out, and the answer names the hub's own tools that wait
  (`hub_waits`) for the hub to hold (ORC-0068).
- **Call.** The hub's agent calls `GET /tools` and
  `POST /tools/{id}/call` on the handle port with the secret. `CallLive`
  makes a person tool's call through `callProduct`, the same reach and
  pass as a sandbox's, and a machine tool's through the hub's tool door.
  `toolCall` holds a call to the tool's paths, and past a read to the
  calls it names (`program/calls.go`). Annals gets the call's shape. With
  no grant, the call is refused and says so, and the hub sends the
  person through the pass. A template whose version moved since the open
  is refused until the hub opens the session again.
- **A file as a stream.** `StreamLive` (`desk/filestream.go`) carries a
  file's own bytes each way, up to `MaxFile`, for a tool that acts as the
  person. `toolCall`, the pass, the stamp, and the label rule hold it as
  they hold a call. A save waits on the pod's disk, under the temporary
  folder, at most four at once (1 GB), and `desk/parts.go` reads the
  current file by range.
- **An act that waits.** `CallLive` keeps it in `live_acts` by person,
  template, tool, and the hash of its inputs, never the inputs, and
  answers `waiting` with the act's id. The hub shows the card and posts
  `.../acts/{act}/send` or deletes the act. Sent, the next call of
  exactly that shape is taken out of `live_acts` and goes through: one
  yes, one call. An act belongs to its person, not to a session.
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
  send, steer, answer, interrupt, stream, resume, stop) come in on the runner's
  input; its replies and each conversation's numbered events go out on
  its output (`contract.go`). The runner opens no port and dials nothing:
  whatever started it carries the lines.
- **One person.** A runner is started for one person, by sign-in
  address, and refuses to open any other person's conversation
  (`Host.opens`).
- **A session a conversation.** Each open conversation holds one agent
  session, which lives across its turns (`host.go`). One turn runs at a
  time: a send while one runs is refused as busy, and the hub keeps the
  line of waiting messages. A steer hands the turn under way one more
  message of its person's, which the agent reads between its steps
  (ORC-0077 point 12); a session whose agent cannot steer refuses it as
  `cannot`, one whose turn ended first as `no-turn`, and each steer is
  told as `steered`, taken or not, before its turn ends. A question the
  agent puts to its person is told as `asked`, and the turn waits in that
  tool call until an `answer` names it; a runner whose agent cannot ask
  says it `cannot` answer in its hello, and an agent that can do more
  than the verbs names it in `can`. A send carries its files by their
  path at the hub, never their bytes; one with bytes on it is refused as
  `bad-frame`. An interrupt
  stops the turn and leaves the session open; a turn that does not stop
  within `Halt` is ended with its session. A session no turn ran in for
  `--idle` is ended, and the hub resumes it for the next message. When
  the runner's input ends, or the runner is told to end, every session
  whose agent lives in it ends too. When a new release replaces the
  runner's program on disk, it ends the same way once no turn is under way
  that would end with it (`update.go`), and the listener that started it
  starts the new release.
- **A chat outlives its runner.** The runner's link to a conversation is
  not the conversation (`stands.go`). A thread of T3 Code works on with no
  runner beside it, so the runner lets go of one and never stops it: only
  the hub's `stop`, or an interrupt the agent does not obey, does. Work it
  left running has no limit here, since T3 Code says itself when that work
  is over. Each such conversation is written down as it goes, under
  `--state` in `open`: the place of its newest event, the newest of its
  log, the turn under way, the work it left running, and how far its
  thread was read. The next runner names them in its hello's `holds`,
  reads each thread whole, and tells what is new in it from the next
  place on (`t3follow.go`, `t3read.go`): the rest of the turn, a result
  that came, a turn it began. The hub asks it for any event the last
  runner's listener never delivered. A runner that was killed may have
  told more than it wrote down, so the next counts on from a place past
  that, and says of the places between that they are gone (`gap`). T3 Code
  may go away too, to update itself or because its person closed it: the
  runner tries until it is back, and a message sent meanwhile waits for
  45 seconds before its turn is told as failed.
- **What it pushed.** A sandbox runs no hooks that tell the hub of a
  commit, so the runner tells it (`pushes.go`). When a command or a task
  ends, or a turn does, it reads the log git keeps of each remote branch
  in the clones under the work folder and the temporary folder. A line
  there that says `update by push` is a push that landed, whoever ran it:
  the agent by hand, a script, or a tool that lands work. Each is told
  once, as `pushed`, before its turn ends: the repository by its own
  address, never the gate's; the branch; and each commit that was new at
  the forge, with its message and files. What a branch there already held
  when the push landed is left out, so a colleague's work the agent
  fetched is never told as its own. Only the runner in a sandbox looks: a
  person's own machine reports its commits itself.
- **What it keeps.** Each conversation's session id, on disk under
  `--state` (`kept.go`), so a resume works in a new process of the runner
  and one of a session it never held is refused. It keeps a
  conversation's newest events in memory to send again after a dropped
  line. Of a conversation that outlives it, it keeps the newest of them on
  disk too, in a file only its person reads, until the conversation is let
  go of. It keeps no other words.
- **The agent.** `Agent` is the seam (`host.go`). `ClaudeCode`
  (`claudecode.go`) runs each session as one Claude Code process with no
  screen, as the person who started the runner, with their own sign-ins
  and settings, in the folder `--dir` names; it asks no permission, since
  on a person's own machine the person is the fence and in a sandbox the
  sandbox is. Claude Code asks the session whether each tool may run, on
  its output, and the session lets every one run but its question and a
  plan to take, which wait on the person as an `asked`. A message goes in as stream-json, and what the agent does
  is read back as the contract's events (`translate.go`). A turn begins
  where Claude Code says the hub's message back. What the agent does with
  no turn under way is a turn of its own, with an id that starts `own_`.
  A steer is written with `priority: next`, as Claude Code takes a
  message typed while it works. `T3Code` (`t3code.go`) runs each session
  as a thread of T3 Code, the agent app its person uses on the machine
  (ORC-0077 point 5), so its person finds it among their own and may type
  into it there. The thread and the conversation share one title
  (`names.go`): the hub sends its title and the emoji of the
  conversation's kind (`mark`), and a `rename` when either changes; a
  title its person types in T3 Code goes to the hub as a `named` frame,
  and comes back behind the mark. The runner keeps the title it last saw
  on each thread, so it tells its person's change from its own, and one
  made while the runner or T3 Code was closed is found at the next read of
  the list. A hub that sends no mark gets 🐝 before the name, once. The runner reads T3 Code's whole
  list as it changes, for as long as it runs (`t3tidy.go`), and settles
  each thread it started once that thread is through: its last run ended
  done, nothing it left running is under way, and nothing waits on its
  person. A thread that builds an item is the hub's to let go: a send that
  says `hold` keeps it in the list however long it rests, and the hub's
  `settle` lets it go, since only the hub knows whether the item starts
  again. Work a turn leaves running (a test run, a build, a subagent) is
  the agent at work: the turn's end says `running`, so the hub starts no
  second builder, and the session does not rest until that work ends, or,
  in a Claude Code session, passes the runner's work limit. So a hand-out leaves the person's list even when its last run
  began by itself or ended while no session followed it; T3 Code brings
  one back with the next message, and a run that stopped or failed stays
  in sight. The runner
  keeps no process for it: it holds one socket to T3 Code's server on the
  machine (`t3line.go`), sends each message, steer, and interrupt as T3
  Code's own commands, and reads the thread's live events back as the
  contract's (`t3read.go`). A new thread starts on the model and the
  effort the hub names, which T3 Code finds by the model's id or another
  of its names (`opus` is its newest Opus). Where Claude Code's settings
  on the machine say what a family's name stands for
  (`ANTHROPIC_DEFAULT_OPUS_MODEL`), that model is the one: T3 Code lists
  models an estate's gateway may not serve. A model T3 Code does not
  offer is refused with why, never swapped. With none named, the thread
  takes T3 Code's default, read again at every start. A resume moves
  the thread to the model and effort the hub names then, on the account
  it is on; with none named it stays on its own. A send that names what its
  turn runs on (`runs`) moves the thread with its message, only when the hub
  names another than it last did, so a model its person picks in T3 Code
  itself stays. Its hello names `worktree`: a start that
  names the repository its session builds in, as the hub does for a run
  of an item, opens the thread in the T3 Code project that holds that
  repository, in a worktree T3 Code makes for the thread alone, cut from
  origin's default branch (`t3worktree.go`). So two builders the hub
  starts at once never share a folder. With no repository named, or none
  T3 Code holds as a project, the thread starts where a thread of no
  project does. Claude Code under the runner takes the hub's model and
  effort too, and moves to others in the process it has: the message goes
  once Claude Code says it moved, and a turn whose model cannot run fails
  with why. It names no `worktree`, and its sessions work in the one folder it was given.
  Both name `stack`: a start that carries the words its session reads, as
  the hub sends for an item's builder and a chief of staff, runs with
  those and none of the person's own instruction files (`words.go`).
  Claude Code takes them as its system prompt and leaves the files out by
  its own setting (`claudeMdExcludes`). T3 Code takes no words with a
  thread, so the runner waits for the thread's own folder, writes them
  there as `.claude/rules/vantage-stack.md`, with the setting in
  `.claude/settings.local.json`, keeps both out of git, and only then
  sends the first message. `--agent auto`, the
  default, takes T3 Code where it is on the machine, else Claude Code. `Scripted`
  (`scripted.go`) is the agent the contract's suite runs against with no
  model.
- **The suite.** `internal/host/testdata/host-suite.mjs` is the
  contract's suite as one file, built from the contract's source by
  `make host-suite`; `suite_test.go` runs it with node against the runner
  as a command, so `make check` holds the runner to the contract.

## The catalog hub

Graft uses two hub credentials. A **source token** declares Graft's own
actions and writes its entities. A **machine access token** asks for the
sandbox actions' runs, lends a live session's machine tools to its
person and a workspace job's to its template's agent, reports, and
checks access (`POST /v1/access/lets-in`, for `admins`).

Each agent template is an `agent_template` entry, and each turn of a
job's conversation, and each template test, an `agent_run` entry that
points at it (ORC-0060, `hub/templates.go`). The copy that leads writes
the templates at start and after a version's tests run. The entries are
the inventory: who sees one says nothing of who may use the template,
which the Vantage hub says (ORC-2008).

A template's model and image are links, not copies (GRF-5009,
`hub/links.go`). Where the program file names `models.blueprint`, the
`agent_template` blueprint is offered with a relation `model` to it, and
each entry relates to `<blueprint>:<model>`; `images.blueprint` gives the
relation `image`, to `<blueprint>:<registry/repository:tag>`. Graft never
offers either target. Where the program names no blueprint for one, the
template says it as a text field instead, and so does a job on the word
`strongest`, which has no entry and is priced from each run's own model.
A missing entry is said in the
template's `tested` field and logged; the template runs all the same.

A template that cannot run stops only itself (GRF-6009).
`program.LoadTemplates` sets aside a file that does not parse, and the
second file of one name; `UseTemplates` one that does not fit the
program; and `templateAgents` in `cmd/graft` one whose agent cannot sign
in. Each is in `Program.Broken`, and `DeclareTemplates` writes why to its
entry with `hub.SetAside`. Its entry's `setup` lists each piece the
estate gives it (`Desk.setup`, GRF-6010).

Both blueprints are offered in the hub's own shape. The hub creates one
it lacks, and adds to one it already holds every field that one lacks;
one defined in git or by the hub itself is kept as it is. Graft also
sends the hub a heartbeat as its source every 30 minutes.

## Template tests

A template version serves its first group alone until its test tasks
pass, then everyone the hub lets use it (GRF-5009, `desk/templates.go`).
The lead runs one version's tests at a time, beside its main loop
(`keepTemplatesAside`). Each task runs once, in a sandbox of the
template's own image and `sandbox`, under a secret of its own, held to
the template's `budget.run` and `lives`; the agent writes its answer to a
file, which must hold every word the task expects. A version whose tests
could not start keeps why, and the piece it lacked, in its
`template_tests` row as no result (`keepUnstarted`), which its `tested`
field says until a try runs. An admin asks for another try on the page.
A job's run fired while its version's tests have not run yet waits for
them, up to 30 minutes, then is judged as any open is (`awaitTests`), so a
new version never fails the runs fired while Graft tests it.

## The suite

- **Catalog hub.** Above.
- **Vantage.** The shared host's line, the read-backs of a conversation,
  a live session, an install, and a switch, and a conversation's
  kept files.
- **Incident desk.** Graft sends it a heartbeat every minute; it opens
  no incident.
- **Annals.** Each tool call's, forge call's, and signature's shape, as
  Graft on behalf of the person. A down Annals loses events and stops
  nothing.

## Spend

Graft counts what a session costs where it can see it (GRF-6007,
`desk/meter.go`).

- **The gate's tokens.** The model's door wraps each `/v1/messages`
  answer in a meter that reads the bytes the proxy copies, so the stream
  is never held: a streamed answer's `message_start` gives the model and
  the input, cache read, and cache write tokens, and its `message_delta`
  the output; a plain answer's `usage` gives all four. When the answer is
  closed the desk keeps it in `gate_usage`, one row a session and model
  (`CountCall`). An answer whose usage cannot be read in full is a call
  of unknown usage: it counts as a call and adds no tokens.
- **Prices.** A model's are its catalog entry's (`hub.ModelPrice`), read
  with the machine token and kept five minutes. A sandbox's are the
  program file's `prices.sandbox` (`program/prices.go`), per hour, one
  for all templates or one a template. A model with no entry or no price,
  a call of unknown usage, or a sandbox with no price leaves that cost
  unknown, never zero.
- **The budget** (GRF-4001, `desk/budget.go`). A session is held to its
  budget before it runs (`holdBudget`, a row in `run_budgets` with what
  the gate had counted of it then), and released after. Before each
  `/v1/messages` call, the model's door asks `Admit`: the session's
  tokens since the hold, priced from each model's catalog entry, against
  the budget, and the tokens of models with no price against
  `limits.tokens`. Once either is reached, the door refuses the call with
  a 400 in the provider's own error shape that says the budget is spent,
  which Claude Code shows and ends the run on. A conversation's budget is
  what the hub says it may still spend; a template test's is the
  template's `budget.run`.
- **What is kept.** A template test's tasks are rows in `agent_runs`,
  with what the runtime said they spent beside the gate's count
  (`agentRunOf`, `byGate`). A job's turn is its `agent_run` entry, and
  the hub meters the install.
- **Counted.** `graft.agent.spend` and `graft.agent.runs` by template
  and outcome, `graft.gate.model_calls`, `graft.gate.tokens` by `model`
  and `kind`, `graft.gate.metered` by `model` and `usage`, and
  `graft.sandbox.records.waiting`, the records of ended sandboxes the hub
  has not taken (`docs/runbook.md`, Metrics).
