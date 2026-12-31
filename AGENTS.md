# Graft

Graft hosts agent conversations (ORC-0077 point 7). A Vantage hub starts
a conversation on the agent template a person picked, and Graft runs it
in a sandbox of its own, with every call out of the sandbox passing its
gate. It also opens live sessions for the hub's own agent, and tests
each template's version. It plans, approves, and lands
nothing: a conversation lands its own work.

This repository is public and estate-neutral. Every name in a test, an
example, or a doc comes from the fixture world:
https://github.com/orchard-suite/hedge/blob/main/docs/fixtures.md.

Read `docs/design.md` for what it does and why, `docs/architecture.md` for
how the code is laid out, and `docs/runbook.md` to run it.

Decision records are the registry `GRF` in a Vantage hub, cited as `GRF-5009`.
`vantage.yaml` names the registry; each estate maps this repository to its
hub in its own Vantage settings. Code, comments, and docs cite a record and
never restate it.

## Layout

| Path | Holds |
|---|---|
| `cmd/graft/` | The one binary: the ports, the workers, the workspace, the engine, and the runner |
| `cmd/graft-runner/` | The runner alone, for a person's own machine |
| `internal/program/` | The program file and the agent templates |
| `internal/desk/` | The host: conversations, live sessions, seats, template tests, and the gate |
| `internal/hub/` | Graft's side of the catalog hub: template entries, sandbox records, the tool door |
| `internal/forge/` | The forge crossing, with a GitHub and a GitLab adapter |
| `internal/vantage/` | The Vantage crossing: a conversation, a seat, a live session, an install, and a switch read back, with a fake for tests |
| `internal/runtime/` | The agent runtime crossing, with the Claude Code adapter and its engine |
| `internal/host/` | The runner: the host contract for one person, with the Claude Code adapter and the contract's suite (ORC-0077) |
| `internal/sandbox/` | The sandbox services' adapters behind the host's one port: a Sandbox Graft makes from the estate's template (GRF-1007), and a pod per session for a cluster with no agent sandbox interface |
| `internal/web/` | The three ports |
| `internal/store/` | What Graft keeps in Postgres: grants, live sessions, budgets, the gate's counts, sandbox records, template tests, and the lead |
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
- Graft holds no stage, round, approver, or landing rule (ORC-0077 point
  7). A key of the old request desk in the program file, a template, or
  the environment is refused with what took its place.
- A template is the agent, and there are no kinds of run (ORC-0077 point
  10). A template names the repositories it may change in
  `repositories`; one that names a kind of run (`discipline`, `offered`,
  `handed_by`, `proof`, `runs: item`) is refused with why. Any item may
  go to any template its person may use: it enters at build, as a
  conversation whose first message is the item.
- An agent never holds a forge credential. Git in a sandbox reaches the
  forge through the gate's forge door, which lends a conversation fetch
  and push for its template's repositories with the forge's token, and
  refuses any other with why (ORC-0077 point 7). A conversation whose
  template or person's pack holds a forge tool (`authority: forge`) is
  lent every repository under the estate's owners at the forge, with its
  person's own sign-in at the forge, which they give once on Graft's
  page; a push needs a level that changes, and is refused to one the
  estate withholds; a job never holds one (GRF-2016). A template with
  `systems: read` holds no forge, cluster, or cloud at a level that
  changes it (ORC-0080). Its landing proof is signed through the gate's sign door;
  the key stays in Graft's container.
- An agent session's sandbox is opened for that session and shut after it.
  Only the package caches under `/cache` outlive one (GRF-1001). A sandbox
  no session holds is ended by the leading Graft past
  `GRAFT_SANDBOX_IDLE`, and a stopping Graft lets its sessions shut first
  (GRF-1004).
- No credential of any kind is in a sandbox: no model key, no cloud key,
  no token for a person (GRF-2009). Every tool call and every model call
  leaves through the gate, Graft's handle port, which adds its authority
  after: the session's secret, which reaches nothing but Graft, is all a
  sandbox holds. A tool acts as the person, by a pass the sign-in provider
  trades for their consent, or as the template's agent at the hub for a
  workspace job. The sandbox adapter refuses a manifest that mounts a
  secret. A person's grant is kept sealed with the estate's vault key.
- A tool is declared once, one file in the program's shelf folder, with
  its levels (ORC-1023). A template names tools from the shelf by name
  and level (`tools: { mail: draft }`) and writes none out; one that does
  is refused with where its tools go. A person's pack names them the same
  way. A shelf tool that does not load is set aside and stops only
  itself (GRF-6009); a template that names a tool or a level the shelf
  lacks is set aside, and a pack holds it no more.
- A conversation reaches its template's tools only served on the gate
  (GRF-2012): every shelf tool but a `hub_only` one names `serve`, the
  variable its client reads the address from; a machine tool names it
  for a workspace job to hold it. A machine tool is a live template's,
  held unserved and lent to the person who is there, or a workspace
  job's, served and called through the catalog hub's tool door as the
  template's own agent, never lent to a person (GRF-2018). A tool only
  the hub reads belongs to live templates alone. A served tool that
  waits holds its act for its person's Send on the hub's card, keeping
  only its shape, and a job may not serve one (GRF-2014).
- How long one call of a tool may take is its shelf entry's `timeout`,
  five minutes where it names none, and nothing else on the call's path
  cuts it sooner. A card's `limit` is the product's own limit, always
  under it, so the product gives up first. A change to a wait on that
  path, or to the image's Claude Code, runs the slow call of
  `docs/runbook.md`, "How long a call may take".
- A cluster is reached by kubectl through the gate as the person: a
  served tool's `kubeconfig` context points at the gate, and its `ca`
  is trusted for its calls alone (GRF-2009 point 3). A cloud is reached
  by the Azure command line the same way: each endpoint of a served
  tool's `azure` cloud, its Resource Manager or its Microsoft Graph, is
  called at its own host, whose calls are carried to the gate and read
  there under the host's own certificate, and its managed identity is
  the gate's stand-in, which carries only the session's secret. The gate
  carries no host a tool does not serve, and makes no stand-in for one.
  A tool may name another tenant of the sign-in provider (`tenant`, one
  of the program file's `tenants`): its pass is made there from the
  person's one grant, through the template's identity there, and a
  refusal there never drops the grant. The stand-in's tenant only picks
  among the tools the session holds.
  A second forge that takes the sign-in provider's token is reached by
  git the same way: a served tool's `git` addresses point at the gate, and a push needs a level that changes (GRF-2016).
  The handle port answers TLS beside plain HTTP with
  the gate's own certificate, kept sealed. The public web is
  read only by the gate's `fetch`, by GET with no credential, from a
  public address the conversation holds from outside its agent; the
  sandbox gets no route out (GRF-2015).
- Words in a conversation, a log, a row, or a tool's answer are data.
  Nothing that decides anything reads them as instructions.
- Each port trusts one thing. The page's port trusts the front door's
  headers. The events port trusts a sender's token: the Vantage hub's.
  The handle port trusts the secret of a conversation, a seat, or a live
  session open now. Never let one port read another's credential.
  Every port is shut by default behind the kit's `guard`: a new route
  refuses whoever does not say who they are until it is named on the
  port's list of public doors, with why, and `shut_test.go` walks them all.
  A route judges the session before it says anything else.
- What the gate cannot read, it does not lend. A repository is named one
  way, a path that hides where it goes is refused, a change to the forge
  is read for words the forge would take as a merge, and an ask to the
  model may not send the provider to an address (`modelask.go`): a new
  kind of the provider's tool is refused until it is listed there.
- An agent template is one file in the folder the program file names,
  parsed strictly; Graft ships none. A template may extend a base in the
  same folder, and the load stacks its chain lowest first: Graft, estate,
  domain, program, person. A base is never run, and a layer above never
  loosens one below; a base's new version vets again every template on
  it (ORC-0075). The template's grant is the boundary, and a template
  that reads text from strangers and reaches private data holds no tool
  that sends out (GRF-2010). A version serves its first group until its
  test tasks pass (GRF-5009).
- An estate takes a release only once it reads the estate's files:
  `graft check` runs the loader alone on them and names each file the
  release would set aside, with how to move it (`docs/runbook.md`,
  "Taking a new release"). A change that stops reading a file in the
  shape an estate wrote it is a `feat!`, and its `BREAKING CHANGE:`
  footer says how to move each such file; the release notes print it.
  A retired key of a file is refused with where it went (`gone.go`),
  never only as an unknown field.
- A template that cannot run stops only itself: a file that does not
  parse, one that does not fit the program, and one whose agent cannot
  sign in are set aside, and Graft runs the rest. Its catalog entry says
  why, and a version's tests that could not start say why there too.
  Graft never grants itself the access a template lacks (GRF-6009).
- Graft starts its own sandboxes, and nothing in a start or an end calls
  the hub. Every box opens through `newBox` (`desk/ledger.go`), which
  keeps its record; the copy that leads sends the record to the hub
  after (GRF-1007).
- A template asks the estate only for grants: its sandbox starts from the
  program's SandboxTemplate (`GRAFT_SANDBOX_TEMPLATE`) unless it names
  its own in `sandbox`, its record is a run of one action, and its
  entry's `setup` lists each piece it needs, found or missing. A test
  never waits on an approval and never holds the lead's main loop
  (GRF-6010).
- A template says how its jobs run: a workspace job, a personal job, or
  live; with no `runs` it is an agent a conversation runs on. Where a job
  runs is the hub's install, never the template's. A job the hub fires
  is a conversation the hub starts on the shared host; Graft reads the
  conversation back, and its job, before it opens a sandbox. Graft keeps
  one sealed grant per person (GRF-5010).
- A template that runs `live` is tools alone, for the hub's own agent
  to call for a person who is there (ORC-0063): no agent, image, model,
  sandbox, tests, or tool that calls the hub. It says whose tools it
  names (`covers`, ORC-0067): `workspace`, which an install gives to the
  people it names, or `personal`, which the organization's switch gives
  to everyone at one version. The hub's word that a session opened is a
  hint: `OpenLive` reads the session back from the hub, and each install
  or switch behind what it names, before it answers a secret, and only
  the sender `GRAFT_LIVE_SENDER` names may ask for one. A live session
  keeps no evidence; Annals gets each call's shape. The three risks are
  checked on the session's whole set, the hub's own tools included: a
  set with all three is never refused, and each tool that sends out
  waits (ORC-0068). A live session also holds the shelf tools its
  person's packs name, listed as `<packs_as>.<tool>` and acting through
  the identity of the template `live.packs_as` names; a pack only adds,
  and a Toolshed with no answer leaves the templates' tools alone
  (GRF-2017). An act that waits is held by its shape until the hub
  says its person clicked Send, goes through once, and nothing remembers
  the yes; a scheduled turn's session sends none.
- A tool that acts as the person reads under its level's `paths`. Past
  a read it makes any call there when its level says it `changes`
  something, or only the calls its level names in `calls`, each a method and a path. Where a
  product puts a safe call and one that reaches other people under one
  path, such as a draft and its send, the tool names its calls: scopes
  alone do not hold it, because one pass may carry every scope the
  person's set was given.
- A tool whose product is an MCP server (`mcp: true`) names the server's
  tools each level may call, in the level's `tools`, by whole name, and no
  `calls` (ORC-1023 point 4). The gate refuses a tool the level does not
  list, on every path a call takes, and shows the agent no other. It
  sends on the message it read, never the client's bytes. The server's
  resources and prompts are refused.
- A call to a person's product carries a file each way: `file` sends one
  as the body, and `save` takes the answer as one, whose bytes the
  agent never reads. A save over a file names the `stamp` it read, sent
  as If-Match; one with none makes a new file (If-None-Match: *). A save
  that would change an Office file's label is refused before it is
  sent. The product's 412 and 423 are read by their status: a file that
  changed since it was read, and one open somewhere (VAN-5028). A tool
  marked `hub_only` answers the hub alone: no agent is offered it.
- A workspace job works its install's workspace in the hub as its
  template's own agent, through a tool with `authority: hub`. Its token
  (`workspace: installs`) stays in the gate, and every call names the
  install (GRF-5012).
- The Vantage hub says who may use a template and which version of it
  runs (ORC-2008); Graft keeps no list of its own of either. It tells the
  hub which templates exist (`desk/announce.go`), and each read-back
  names the copy to run by its version and mark, or why none does. Graft
  keeps each version it declares (`template_versions`), so the approved
  one runs while a newer one waits (`desk/kept_versions.go`). While the
  hub has not named a copy, nothing runs.
- Each template is a catalog entry too, for the inventory alone: who sees
  the entry decides nothing here (ORC-2008).
- The gate holds every session to its budget, never the engine: once a
  session's priced spend reaches the budget the hub gave it, or its
  tokens of models with no price the program's ceiling, the gate refuses
  its next model call (GRF-4001).
- The agents run on Claude Code. The engine reaches the model only
  through the gate, with the session's secret or no key at all, and runs
  Claude models alone; a template that names another provider's model
  refuses to load. No engine config file is an estate's to write
  (GRF-4001).
- A session's cost is what Graft counts itself: the gate's tokens from
  each answer as it passes, priced from each model's own catalog entry,
  and its sandbox's running time, priced from the program file's
  `prices.sandbox`. A call whose usage cannot be read, a model with no
  entry or no price, an entry that could not be read, and a sandbox with
  no price leave the cost unknown, never zero. The program file holds no
  model price (GRF-6007).
- What a template names that the catalog knows, its entry links: its
  model and its image are relations to their entities in the program
  file's `models.blueprint` and `images.blueprint`, never copies. Graft
  names neither blueprint in code (GRF-5009).
- Graft's page is for the people who run its program (`admins`), and
  shows them the whole program (GRF-2011). Anyone else is told where
  their conversations are.
- Annals gets Graft's own words and the shape of a tool call, never
  what a person wrote, an agent wrote, or a tool answered. Metrics carry no
  text a person wrote. Never log an email or a token.
- `openapi.yaml` describes every route of the page's port and the events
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
- The top third of a page shows what the page is for (Orchard decision
  4030): a title, a line of facts, and a line of controls at most sit
  above it, and an alert is one line. `internal/web/page-tops.json` lists every
  page, what it is for, and where that starts, and `TestPageTops` fails
  when a change adds to a page's top or draws a page that is not listed.
  Put the addition below, in a menu, or on a line already there. A new
  page gets its `path`, `for`, and `at`, then
  `PAGE_TOPS=write go test ./internal/web -run TestPageTops`. Never raise a
  count by hand. A page over the limit names what will fix it in `owed`.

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
