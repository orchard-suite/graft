# Runbook

## Where it runs

As one or more copies of one pod, on one Postgres database (ORC-3002).
Every copy answers the ports; the copy that holds the lead runs the
workers and the sweeps, and another takes the lead within seconds when it
stops, so a release rolls with no downtime. With `GRAFT_SANDBOX=shared`
each pod has three containers from one image: the agent runtime's engine,
`graft workspace`, and `graft`. With `GRAFT_SANDBOX=agent-sandbox` or
`kubernetes` it has `graft` alone, and each agent session gets a sandbox
Graft makes itself from the estate's template, or a pod of its own
(below).

## The database

The estate makes a database and a role named `graft` on its Postgres
server, and gives Graft the URL in `GRAFT_DATABASE_URL`. Graft makes its
tables at start and migrates them, one copy at a time.

- **Signing in.** `GRAFT_DATABASE_AUTH=password` signs in with the URL's
  own password. `azure` signs in as the pod's Azure workload identity:
  the URL names the role and carries `sslmode=require`, and the pod
  carries the workload identity webhook's `AZURE_TENANT_ID`,
  `AZURE_CLIENT_ID`, and `AZURE_FEDERATED_TOKEN_FILE`. Graft trades that
  token for an Entra token for Azure Database for PostgreSQL and uses it
  as the password, a fresh one for each new connection.
- **The move from SQLite.** A Graft that kept a SQLite file moves it
  once. Take the release with the database set and the old data volume
  still mounted at `GRAFT_DATA_DIR`. At start Graft copies the file, the
  files people sent, and every request's log into the database, checks
  every row, logs `moved the SQLite file into the database` with what it
  counted, and leaves the volume as it was. Run one copy for that start.
  Going back is the release before, on the same volume. Once moved,
  later starts move nothing, and the volume may be dropped. A file older
  than the last SQLite release (8.2.0) is refused: run that release once
  first. A database that already holds requests the file never moved into
  is refused too.
- **Tests.** `make check` needs Postgres. It starts a throwaway server
  from `initdb` and `postgres` on the path, `pg_config --bindir`, or
  `/usr/lib/postgresql/*/bin`, or uses `GRAFT_TEST_DATABASE_URL`.
The manifests live with the estate that runs it, not in this repository.
One Graft serves one program; a second program is a second Graft.

## Release

Land on `main` with `make land`: `release-damnit land` runs `make check` on
the tree that lands and signs a landing proof the release verifies first.
The release workflow runs `make check` again, versions
every `feat` and `fix` since the last release tag, commits the version, tags
it, and calls the build workflow, which publishes Graft's two bases
(ORC-0075), each signed with cosign keyless and with its SBOM attested:
the lean runtime, `ghcr.io/orchard-suite/graft-runtime` (the binary, the
engine, a browser, and document tools, for business work), and then the
engineering base on that runtime image by digest,
`ghcr.io/orchard-suite/graft` (the toolchains, for every builder). A
template that does no building names the runtime image. A pull request runs `make check` too. A change to Markdown or `docs/` alone
cuts no release.

## The program file

`GRAFT_PROGRAM_FILE` names it. The platform admin owns it. Graft reads
it once at start and refuses to start on a key it does not know.

```yaml
program: acme
notices: send             # hold: send no notice; keep each on its request instead
forge:
  kind: gitlab            # github or gitlab
  url: https://gitlab.example.com     # required for gitlab; github defaults to https://github.com
committer:
  name: Graft             # the default
  email: graft@example.com          # required: the address on Graft's commits
owner: { group: platform }            # who hears about requests that need a person: group, person, or chain
approvers:                # who decides a plan: the hub's grants on a person; the person who asked only where the lane says self_approve
- { path: teams, values: [platform] }
repositories:
- path: acme/api          # as the forge names it
  entity: repository:acme-api         # its catalog record
  service: acme-api       # its name at the incident desk; the entity's key when left out
  protected: [infrastructure/]        # graft.yaml is always protected
  owner: { person: lead@example.com } # overrides the program's owner
  approvers: [{ values: [lead@example.com] }]   # overrides the program's approvers
  work: ACME              # the Vantage work kind its items go in, where its vantage.yaml names none
ticket:
  runs: true              # each run is reported on the ticket as it goes; the default
  screenshots: true       # a run that changes what people see ends with screenshots on it; the default; needs runs
  cost: false             # true: each run shows its budget and what its agents spent; off by default
lanes:                    # lowest first; each is the program's, held on every repository or none
- id: user
  fallback: true          # everyone a port vouches for who holds no other lane; names no members
  outside: true           # reporters outside the program: fixed words only once production was read
- id: developer
  members:                # who holds it: the hub's grants on a person, never what they may see
  - { path: teams, values: [builders] }
  small_fix: true         # a clear defect whose build the fences judge a small fix ships with no plan approval
  self_approve: true      # the person who asked may decide their own plan; left out, someone else decides it
  retries:                # what an agent may try again when a stage stalls; left out, none (GRF-2008)
    unasked: 1            # attempts an agent starts on its own before anyone is asked
    asked: 5              # more it may ask for, each a retry run in the hub a person decides
    approvers: [{ values: [lead@example.com] }]   # who decides those runs; the plan's approvers when left out
    waits: 7d             # how long a stall or a retry run waits before the request ends; 7d when left out
- id: architect
  members: [{ path: teams, values: [platform] }]
  approval: false         # its plans go ahead unasked; left out, they wait for the approvers
  protected: true         # may change a protected path, when the plan names it
  review: true            # lands through a pull request
limits:
  small_fix_lines: 150
  spend_usd: 5            # the base the budgets below are shares of, where they are left out
  budget:                 # the most one agent run may spend, in US dollars
    investigate: 2        # the first round's investigator; two fifths of spend_usd when left out
    revise: 2             # a round that answers the approvers; investigate's when left out, and never less
    build: 3              # each builder run; three fifths of spend_usd when left out
    prove: 1              # the prover of each build; a fifth of spend_usd when left out
    tokens: 10000000      # tokens of every kind one run may spend on models with no price in the catalog; ten million when left out
  working: 2              # requests worked at once
  jobs: 8                 # runs installs fired worked at once, beside working
  plan_rounds: 3          # rounds a plan may take; at the last, it stands as it is
  requests_per_hour: 10   # per person
  context_days: 30        # how long captured context is kept
  ceiling: { memory: 1Gi, cpu: "1" }   # a conversation's sandbox on a template that names no ceiling; left out, 1Gi and one core
runners:                  # a tool's runs_as name, per environment tier
  reader:   { production: acme-reader-prod, nonproduction: acme-reader-nonprod }
  operator: { production: acme-operator-prod, nonproduction: acme-operator-nonprod }
intake:                   # which app may report against which repository
- app: acme-web
  repository: acme/web
  environment: production
  paths: [apps/web/, shared/web/]   # the part it is built from: where the investigation starts, never a fence
  tag: web-v{version}     # its release tag; empty, v{version} or {version}
hours:
  schedule: platform      # builds and lands only while this on-call schedule has a person on
incidents:
  needs: [depends_on]     # catalog relations whose targets are also checked for an open incident
templates: agents         # the folder of agent templates, one file each, beside this file when relative (GRF-5009)
items:                    # work kinds Graft takes an item from when one is handed to its agent (GRF-5008)
- kind: ACME              # the Vantage work kind
  repository: acme/api    # the repository its items change
  lanes:                  # the state an item stands in, to the lane its request takes
    doing: developer
    testing: user
models:
  blueprint: llm_model     # the catalog blueprint whose entities are the models, keyed by the id a caller sends (GRF-6007)
images:
  blueprint: container_image   # the catalog blueprint whose entities are the images, keyed registry/repository:tag (GRF-5009)
prices:                   # list prices a run's sandbox cost is read from (GRF-6007); left out, it is unknown, never zero
  sandbox:                # US dollars per hour a sandbox runs; time suspended is free
    hour: 0.12            # every template's sandbox
    templates:            # a template's own, where its size differs; each must be a template in the folder
      brief-writer: 0.48
```

A path under `protected` or an intake app's `paths` that ends in `/`
covers everything under it; any other is one file.

An intake app with `paths` is one app in a repository that holds several.
The investigator starts there, and reads the code at the app's `tag` for
the version the person was on. A request may change anything else in the
repository its fix needs, such as a service the app calls; only the
protected paths are held to a lane.

### Agent templates

Each file in the program file's `templates` folder is one agent template
(GRF-5009). Graft reads them at start. A file it cannot parse (a key it
does not know, a tool id that is not lowercase letters, digits, and `-`),
the second file of one name, a template that does not fit the program,
and one whose agent cannot sign in are set aside: Graft starts and runs
the rest, logs each at start as `agent template set aside`, and says why
on its catalog entry, in `problem` (GRF-6009).

```yaml
name: brief-writer          # the template's slug, and its agent's name in the hub
version: 3                  # raise it with each change; a new version is tested again
owner: lead@example.com     # who answers for it
discipline: work            # work: do it, prove it, a person accepts; change: the desk for a repository
runs: item                  # item: handed an item (the default); workspace or personal: a job an install fires; live: tools for the hub's own agent
identity: 00000000-0000-0000-0000-000000000001   # its agent's own identity at the sign-in provider, for a tool that acts as the person
image: registry.example.com/agents/brief-writer:1.4.0   # its sandbox's engine image, built from a pack
model: claude-sonnet-5-5
instructions: |
  Write a one-page brief from the files and notes on the item.
budget: { run: 4, window: 200, per: 7d }   # US dollars: one run, and every run in a window; a job's install may set its own window in the hub (GRF-5015)
runs_per_person: 2          # runs one person may have at work at once; one that waits for them, or is queued for its turn, holds no place
lives: 2h                   # how long one run may work
waits: 3d                   # how long a run may wait for a person before it ends
reach: [registry.npmjs.org] # hosts its sandbox reaches besides Graft; none gets a credential
ceiling: { memory: 1Gi, cpu: "1" }   # the most a conversation's sandbox on it may use; a part left out is limits.ceiling's, else 1Gi and one core. Past its memory every process in the agent's container is killed, the person reads why, and its next sandbox's agent is told first (ORC-0077 point 15). A template never raises its base's
sandbox: graft-mail         # with agent-sandbox: the estate's SandboxTemplate its sandbox starts from; left out, <GRAFT_SANDBOX_TEMPLATE>-<discipline> (GRF-6010)
tools:
- id: lookup                # graft tool call lookup
  description: Looks a customer up in the CRM.
  authority: machine        # machine: through the hub's tool door; person: a pass from the sign-in provider; hub: a workspace job's own agent at the Vantage hub
  action: acme_crm_lookup   # machine: the hub action it calls
  inputs: { customer: the customer's name }
- id: send-mail
  authority: person
  product: https://graph.example.com   # person: the product the pass is for, as the sign-in provider names it
  scopes: [Mail.Send]       # what the pass may do there
  paths: [/v1.0/me/sendMail]          # where under the product a call may reach
  changes: true             # it changes something outside the hub
  undo: false               # what it changes cannot be undone
  sends_out: true           # it sends something out of the estate
proof: [file, link, answer, yes]   # the evidence a "done when" line may carry; all four when left out
waits_for: [send-mail]      # the only acts that wait for a person; every other act goes ahead (GRF-2010)
risks: { strangers: true, private: true, acts: true }   # with strangers and private data, a tool that sends out must be in waits_for
handed_by: [{ path: teams, values: [customer-relations] }]   # who may hand it work, as the hub's grants
offered: { kinds: [CR] }                                    # the kinds whose items it takes
release: [{ values: [lead@example.com] }]                   # who a version serves until its tests pass
tests:
- task: Write a brief for a customer called Example Ltd that buys widgets.
  expect: [Example Ltd, widgets]
```

#### Layers: a template on a base

A run stacks five layers, lowest first (ORC-0075): Graft, the estate,
the domain, the program, and the person. Graft's layer is its image and
its own brief to the agent. Each layer above it is a template file in
the same folder: a **base** (`base: true`) is only built on, never
offered, handed, tested, or run, and a template names the one base it
builds on in `extends`. A base may extend another base.

For an estate called Globex, with its engineering domain and a shop's
builder on it:

```yaml
# globex.yaml: the estate's layer, under every domain
name: globex
base: true
version: 2
owner: lead@example.com
image: ghcr.io/orchard-suite/graft:19.0.0   # Graft's engineering base, or an image the estate builds on it
model: claude-sonnet-5-5
identity: 00000000-0000-0000-0000-000000000001
instructions: |
  Globex's rules bind every run: no customer data leaves the estate.
budget: { run: 10, window: 400, per: 7d }
runs_per_person: 3
lives: 4h
waits: 3d
reach: [mirror.globex.example.com]
risks: { private: true }
---
# engineering.yaml: the domain, on the estate
name: engineering
base: true
extends: globex
version: 5
owner: lead@example.com
discipline: change
instructions: |
  Write a failing test first, then the fix.
reach: [proxy.golang.org]
---
# shop-builder.yaml: the program's builder, on the domain
name: shop-builder
extends: engineering
version: 1
owner: lead@example.com
instructions: |
  The shop's repositories are Go; each one's own instructions load on top.
budget: { run: 6 }
handed_by: [{ path: teams, values: [shop] }]
offered: { kinds: [SW] }
tests:
- { task: Say hello., expect: [hello] }
```

Each `---` part is its own file. Graft loads the builder as one
template: every layer's instructions in order, lowest first, each
layer's hosts, tools, and acts that wait added, and what a lower layer
set kept where a higher one says nothing. The person's layer is the
person's own instructions, which the agent reads from its sandbox's
home, as on a laptop.

A higher layer never loosens a lower one. The folder sets aside, with
the line that loosens, a template that raises a budget, a person's
runs, how long a run lives or waits, takes proof its base does not,
changes its base's discipline, or names one of its base's tools again
with more reach: another authority or product, a scope or path its base
lacks, a change or a serve its base's tool does not make, or a limit
dropped. Naming a base's tool again with less reach narrows it. A base
that does not load, a base that is missing, a chain that comes back to
itself, and a template that extends one that runs set aside every
template on them.

A template's catalog entry names each base it stands on, as
`name@version`, in its reach, so raising a base's version vets again
every template on it (GRF-5016).

- **A served tool** (GRF-2012). Add `serve: { url: ORRERY_MCP_URL }` to
  a tool that acts as the person, or to a workspace job's hub tool, and
  a plain client in the sandbox reaches it at the address that variable
  holds, as it would reach the product. Name `token:` too when the
  client needs a key to send: it gets the session's secret, which
  reaches nothing but Graft. The names are upper case, once across the
  template, and never `ANTHROPIC_`, `CLAUDE_`, `GIT_`, `GRAFT_`, `HOME`, `PATH`,
  `SHELL`, or `USER`. A tool in `waits_for` is never served. For an MCP
  server, set `paths` to its endpoint and `changes: true`.
- **A person tool on an MCP server.** Name the server's endpoint in
  `paths` and set `changes: true`, since every MCP request is a POST. The
  agent sends the JSON-RPC request as `body`; Graft sets the MCP headers
  from it and tells the agent so.
- **Its agent.** Make one automation token for each template at the hub,
  signing in an agent named for it, pinned to the workspace its items
  live in (`POST /api/v1/tokens` with `kind: automation`, `workspace`,
  `role: author`, and `agent: <template name>`). Mount the tokens in
  `GRAFT_VANTAGE_AGENT_TOKEN_DIR`, one file each, named for the template.
  A template run on items whose token is missing, or does not sign in,
  is set aside (above). A job needs none unless it has a hub tool
  (below).
- **What a job says to the hub.** A job may name `fits` (the kinds of
  space it may be installed in: `personal`, `team`, `program`,
  `program:<key>`, `scope:<key>`, `workspace:<slug>`), `settings` (what
  each person picks, as `- { name: times, choices: [morning 07:00, end
  of day 17:00] }`), `work: each` (run at every time picked), and
  `fence: own` on a personal job (its runs write only in its person's
  own space, and its agent's words reach only its person: Graft hands
  them to the hub, which keeps them in the person's restricted area,
  GRF-5014; the template needs a tool that calls the hub as its person). Graft writes them on the template's catalog entry; the hub
  that holds the installs reads and enforces them.
- **A job** (`runs: workspace` or `runs: personal`, GRF-5010) is of the
  `work` discipline and names no `offered.kinds` and no `handed_by`: an
  admin installs it into a workspace in Vantage, and the install says who
  it runs for. A workspace job has no tool that acts as the person. Its
  runs come from the hub's fired events on the events port
  (`GRAFT_EVENTS_TOKEN_DIR`, required once a template is a job); docs/design.md
  has the event and the install read back. The install's model wins over
  `model`.
- **A live template** (`runs: live`, ORC-0063) is tools for the hub's
  own agent to call for a person who is there. It names `covers`,
  `tools`, each with `authority: person` or `machine`, `identity` when a
  tool acts as the person, `risks`, `waits_for`, and `fits`, and nothing
  else: no
  `discipline`, `image`, `model`, `instructions`, `budget`,
  `runs_per_person`, `lives`, `waits`, `reach`, `handed_by`, `offered`,
  `proof`, `tests`, `release`, `settings`, `work`, or `fence`, and no
  tool with `authority: hub`. It needs no agent token. The hub opens a
  session for each person (`GRAFT_LIVE_SENDER` and
  `GRAFT_EVENTS_TOKEN_DIR`, required once a template runs live). A new
  version is vetted in the catalog like any other, and a session opened
  on the version before is refused its calls until the hub opens it
  again.

  `covers` says whose tools it names (ORC-0067). `covers: workspace` is
  a system a team uses: an admin installs it into a workspace in
  Vantage, and it serves the people that install names. `covers:
  personal` is one person's own things: an admin switches it on in
  Vantage for the whole organization, at one version, and it serves
  everyone with no install; it names no `fits`. After a new version of a
  personal template loads, nobody holds it until the admin switches that
  version on.

  A tool that acts as the person reads under its `paths`. Past a read,
  it makes any call under them when it says `changes: true`, or only the
  calls it names in `calls`: each a method and a path, where `*` stands
  for one part of the path. Name the calls wherever the product puts a
  call that reaches other people under the same path as one that does
  not. A call named there may be a read the product takes as a POST, on
  a tool that changes nothing.

  Mail and calendar on Microsoft Graph, as one personal template: mail
  is read and searched, a draft is written and never sent, the calendar
  is read, a meeting and its transcripts are read, a free time is found,
  and an invite waits for the person's Send. The template's agent
  identity needs these delegated scopes, consented by the tenant's
  admin; a transcript is read only once the tenant's admin allows Graph
  to reach transcripts. A live session lists each tool's product host
  and whether it changes anything, so the hub finds its reads by them.

  ```yaml
  name: mail
  version: 1
  owner: lead@example.com
  runs: live
  covers: personal
  identity: 00000000-0000-0000-0000-000000000002
  tools:
  - id: read
    authority: person
    product: https://graph.microsoft.com
    scopes: [Mail.Read]
    paths: [/v1.0/me/messages, /v1.0/me/mailFolders]
    description: Reads and searches your mail. Send $search, $filter, $select, and $top in query.
  - id: draft
    authority: person
    product: https://graph.microsoft.com
    scopes: [Mail.ReadWrite]
    paths: [/v1.0/me/messages]
    changes: true
    undo: true
    calls:
    - POST /v1.0/me/messages
    - PATCH /v1.0/me/messages/*
    - POST /v1.0/me/messages/*/createReply
    - POST /v1.0/me/messages/*/createReplyAll
    - POST /v1.0/me/messages/*/createForward
    description: Writes a draft in your mailbox, new or as a reply. It cannot send; you send it from your mail.
  - id: calendar
    authority: person
    product: https://graph.microsoft.com
    scopes: [Calendars.Read]
    paths: [/v1.0/me/calendarView, /v1.0/me/events, /v1.0/me/calendars]
    description: Reads your calendar. Send startDateTime and endDateTime in query to /v1.0/me/calendarView.
  - id: meetings
    authority: person
    product: https://graph.microsoft.com
    scopes: [OnlineMeetings.Read, OnlineMeetingTranscript.Read.All]
    paths: [/v1.0/me/onlineMeetings]
    description: Reads your online meetings and their transcripts. Find a meeting by its join link with $filter JoinWebUrl eq '<link>' in query to /v1.0/me/onlineMeetings, then list /v1.0/me/onlineMeetings/{id}/transcripts and read one's content.
  - id: free-time
    authority: person
    product: https://graph.microsoft.com
    scopes: [Calendars.Read.Shared, Calendars.Read]
    paths: [/v1.0/me/findMeetingTimes, /v1.0/me/calendar/getSchedule]
    calls: [POST /v1.0/me/findMeetingTimes, POST /v1.0/me/calendar/getSchedule]
    description: Finds a time that is free for you and the people you name. It changes nothing.
  - id: invite
    authority: person
    product: https://graph.microsoft.com
    scopes: [Calendars.ReadWrite]
    paths: [/v1.0/me/events]
    changes: true
    sends_out: true
    calls: [POST /v1.0/me/events]
    description: Puts a meeting on your calendar and invites the people you name. It waits for your Send.
  risks: { strangers: true, private: true, acts: true }
  waits_for: [invite]
  ```

  Files on Microsoft Graph, as one personal template: a file is found,
  read, copied as a PDF, saved, changed cell by cell, and put back to a
  version from before. `save` on a read takes the file itself, never
  its words, and `file` sends one; the hub turns a Word or Excel file
  into text and back. A save names the `stamp` it read (the item's
  `eTag`), or makes a new file, and keeps the file's label. A 412 is a
  file that changed since it was read, and a 423 one open somewhere.
  The preview is `hub_only`: its link opens the file in the person's
  browser and is a key, so the hub calls it, and no agent is offered it.
  `share` is `hub_only` too: the hub shares only a file it made to show
  colleagues, a deck made into PowerPoint, with a view link scoped to the
  person's organization; no agent widens who reads a file.

  ```yaml
  name: files
  version: 1
  owner: lead@example.com
  runs: live
  covers: personal
  identity: 00000000-0000-0000-0000-000000000002
  tools:
  - id: read
    authority: person
    product: https://graph.microsoft.com
    scopes: [Files.Read.All]
    paths: [/v1.0/me/drive, /v1.0/drives]
    description: Finds and reads your files. Search with /v1.0/me/drive/root/search(q='words'). A file's content is /v1.0/me/drive/items/{id}/content, with save to take the file and format=pdf in query for a PDF copy. Its versions are /v1.0/me/drive/items/{id}/versions.
  - id: save
    authority: person
    product: https://graph.microsoft.com
    scopes: [Files.ReadWrite]
    paths: [/v1.0/me/drive/items]
    changes: true
    undo: true
    calls:
    - PUT /v1.0/me/drive/items/*/content
    - PUT /v1.0/me/drive/items/*/*/content
    description: Saves a file to your store with file. Over a file, send the eTag you read as stamp, at /v1.0/me/drive/items/{id}/content; a new file goes to /v1.0/me/drive/items/{folder-id}:/{name}:/content. A save keeps the file's label, and the version before it stays in its history.
  - id: cells
    authority: person
    product: https://graph.microsoft.com
    scopes: [Files.ReadWrite]
    paths: [/v1.0/me/drive/items]
    changes: true
    undo: true
    calls: [PATCH /v1.0/me/drive/items/*/workbook/worksheets/*/*]
    description: Changes cells and formulas in a workbook, also while it is open, at /v1.0/me/drive/items/{id}/workbook/worksheets/{name}/range(address='A1:B2') with values or formulas in body.
  - id: restore
    authority: person
    product: https://graph.microsoft.com
    scopes: [Files.ReadWrite]
    paths: [/v1.0/me/drive/items]
    changes: true
    undo: true
    calls: [POST /v1.0/me/drive/items/*/versions/*/restoreVersion]
    description: Puts a file back to one of its versions, which undoes a change. The version it had stays in its history.
  - id: preview
    authority: person
    product: https://graph.microsoft.com
    scopes: [Files.Read.All]
    paths: [/v1.0/me/drive/items]
    calls: [POST /v1.0/me/drive/items/*/preview]
    hub_only: true
    description: A link that shows a file in the person's browser, fresh each time.
  - id: share
    authority: person
    product: https://graph.microsoft.com
    scopes: [Files.ReadWrite]
    paths: [/v1.0/me/drive/items]
    changes: true
    calls: [POST /v1.0/me/drive/items/*/createLink]
    hub_only: true
    description: A view link anyone in the person's organization opens a file with, for a file the hub made to share.
  risks: { strangers: true, private: true, acts: true }
  ```

  Chat on Microsoft Graph, as one personal template: the person's chats
  and their teams' channels are read, and a message waits for their
  Send.

  ```yaml
  name: chat
  version: 1
  owner: lead@example.com
  runs: live
  covers: personal
  identity: 00000000-0000-0000-0000-000000000002
  tools:
  - id: read
    authority: person
    product: https://graph.microsoft.com
    scopes: [Chat.Read, ChannelMessage.Read.All, Team.ReadBasic.All, Channel.ReadBasic.All]
    paths: [/v1.0/me/chats, /v1.0/chats, /v1.0/me/joinedTeams, /v1.0/teams]
    description: Reads your chats and your teams' channels. Your chats are /v1.0/me/chats, a chat's messages /v1.0/chats/{id}/messages, your teams /v1.0/me/joinedTeams, and a channel's messages /v1.0/teams/{team}/channels/{channel}/messages.
  - id: post
    authority: person
    product: https://graph.microsoft.com
    scopes: [ChatMessage.Send, ChannelMessage.Send]
    paths: [/v1.0/chats, /v1.0/teams]
    changes: true
    sends_out: true
    calls:
    - POST /v1.0/chats/*/messages
    - POST /v1.0/teams/*/channels/*/messages
    - POST /v1.0/teams/*/channels/*/messages/*/replies
    description: Posts a message in a chat or a channel, or replies in a thread. It waits for your Send.
  risks: { strangers: true, private: true, acts: true }
  waits_for: [post]
  ```

  Orrery's catalog, as one personal template: what exists, where it
  runs, who owns it, and its health, read as the person through
  Orrery's agent door, `/mcp` on its machine port. Orrery takes the
  issuer's access token with the scope its `AUTH_API_SCOPE` names,
  decides what the person sees, and records the caller as the
  person's agent. The template's identity needs that scope, consented
  by the tenant's admin. Being part of the suite earns Orrery this
  sample and nothing else: an estate copies it into its own templates
  folder with its own product address and identity.

  ```yaml
  name: orrery
  version: 1
  owner: lead@example.com
  runs: live
  covers: personal
  identity: 00000000-0000-0000-0000-000000000002
  tools:
  - id: catalog
    authority: person
    product: https://orrery-machine.example.com
    scopes: [api://00000000-0000-0000-0000-000000000003/access_as_user]
    paths: [/mcp]
    calls: [POST /mcp]
    description: Reads the estate's catalog in Orrery, as you. POST /mcp a JSON-RPC body; tools/list names Orrery's tools, and tools/call runs one, such as search_entities or get_entity.
  risks: { strangers: true, private: true, acts: false }
  ```
- **A workspace job that works the hub's items** (GRF-5012) names a tool
  with `authority: hub` and the `paths` under the hub's `/api/v1` it may
  call; `changes: true` lets it write. Its agent signs in with a token an
  org admin makes with `workspace: installs` (`POST /api/v1/tokens` with
  `kind: automation`, `workspace: installs`, `role: author`, and `agent:
  <template name>`), mounted in `GRAFT_VANTAGE_AGENT_TOKEN_DIR` like any
  other. Only the gate holds it. Every call names the run's install in
  `X-Vantage-Install`, and the hub narrows the token to that install's
  workspace; a hub that does not is found before the run, which then ends
  failed and says so. The install's `acts` and `guidance` reach the run's
  brief: `suggest` tells the agent to change nothing itself. An act the
  hub refuses is final for the run: the gate never sends it again. A
  call carries a file each way, at most 10 MB, and the agent never reads
  its bytes: `graft tool call hub method=POST path=/items/REQ-1/files
  query=name=page.html file=out/page.html` sends a file on the sandbox's
  disk as the body, swept for secrets first, and `save=<path>` on a read
  writes the answer to the disk and prints its size and type.

  ```yaml
  runs: workspace
  tools:
  - id: hub
    authority: hub
    paths: [/items, /kinds]   # under /api/v1
    changes: true
    undo: true
    description: Reads and works the workspace's items.
  ```
- **Its model and image in the catalog** (GRF-5009). Where the program
  file names `models.blueprint`, a template's `model` names an entity
  there, keyed by the model's id (`claude-sonnet-5-5`); where it names
  `images.blueprint`, its `image` names one there, keyed by
  `registry/repository:tag`. A digest pinned after the tag
  (`...:1.4.0@sha256:...`) is the template's own: the sandbox starts
  from it, and the catalog is looked up by the tag. The template's entry
  relates to both instead of copying them; where the program names no
  blueprint for one, the entry says it as text. A template whose model or
  image has no entry still runs: its log says so, and so does its entry's
  `tested`. A model's entry carries its prices (below).
- **Its image.** A template's image replaces the sandbox's `engine`
  container image, so it carries the agent runtime and `graft` (the
  agent's handle). The shared sandbox runs one image, so a template runs
  only where each session gets a sandbox of its own.
- **A `change` template** is offered only on kinds the program file's
  `items` maps to a repository and lanes.
- **Its tests.** The copy that leads runs a version's test tasks once,
  with no tools, beside its main loop, and keeps how they went. A test
  acts for nobody, so it lends no tool of any authority: its agent is
  told so, with the tools its runs have. A task checks what the agent
  would do, never what a tool answers. For a template that reads its
  instructions through a tool, such as a hub guide topic, put what the
  test needs in `instructions` and ask which tool it would call and how:
  `task: Say which tools you call to measure a goal and note it.`,
  `expect: [measure, note]`. A failed task keeps how its answer began,
  and the floor and the entry's `tested` say it, with the tools the test
  lent none of. Until
  they pass the version serves its `release` group alone; an item
  another person hands it, or a job's fire, is refused with how its tests
  stand, and why they could not start where they could not.
- **What it needs from the estate** (GRF-6010). Its entry's `setup`
  lists every piece, each `found`, `missing`, `not checked yet`, or the
  hub's to judge, and how to give it: its agent's token (a template run
  on items, or a job with a hub tool), with `agent-sandbox` the
  SandboxTemplate its sandbox starts from and the access of the action
  its sandbox's record is a run of, and for each `machine` tool the tier
  its action carries. Graft grants none of them.
  A new template needs none of the sandbox pieces once they are given for
  its discipline.

### A work run on its item

- The item's "done when" lines are the contract: the list under a line
  that starts "Done when" (or "Done looks like") in its body, or its
  title alone.
- Each round is a run on the item, reported as it goes: its steps, then
  its end with every line and what proves it, and what is left. The item
  then asks the person, offering the answers it knows.
- **Accept** (or `/graft accept`), from the person who handed it over,
  accepts a result whose every line is proven and whose acts are all
  decided; the item moves to done. Anyone else's pick or word, and an
  agent's, counts for nothing.
- **Allow act n** (or `/graft allow <n>`) lets act `n` through once, for
  exactly the inputs the question shows; the run goes on.
- Any other note from that person sends the result back for another run;
  an act still waiting is then refused. A note to the run while a round
  works reaches its agent.
- **Withdraw** (or `/graft withdraw`) ends the run; **Retry**, **Refine**,
  or `/graft retry` tries a stalled run again. A run that waits past its
  template's `waits` ends.

### Lanes

A lane is the program's. Its `members` say who holds it, as grants in the
hub's shape (`{ path, field, values }`), which Graft asks the hub to judge
on the person's own catalog record (`POST /v1/access/lets-in`). What the
person may see in the hub plays no part, so a lane never depends on a
repository being visible to them. Every lane but the fallback names
members.

- **Anyone else** an intake app or the page vouches for holds the fallback
  lane. An intake app's request is never refused for want of a lane.
- **Several lanes.** A person enters the highest lane they hold: a lane
  above another names its members for more. On Graft's page they may
  pick a lower one they hold.
- **Whether a plan waits** is the lane's `approval`. Left out, the lane's
  plans wait for the approvers; `approval: false` ships them unasked, with
  no gate, and allows no `small_fix` (there is no wait to skip). The
  fallback lane always waits. A plan that asks for a tool tier waits for
  the approvers in every lane: only an approver grants a tier.
- **What may skip the wait** is the kind of change, in a lane marked
  `small_fix` alone (GRF-2004). A clear defect (the screen did not take the
  request for something new, the investigator found a defect, and the plan
  only makes the system do what it was meant to) is built first, and ships
  unasked when the fences judge it a small fix. A feature, a fix that
  changes what people see the system do, and everything in a lane without
  the mark wait for the approvers' decision on the brief.

  | Lane | A feature or a change in behaviour | A clear defect, built small | Any other defect |
  |---|---|---|---|
  | `approval: false` | Ships unasked | Ships unasked | Ships unasked |
  | Waits, `small_fix: true` | Waits | Ships unasked | Waits |
  | Waits | Waits | Waits | Waits |
- A lane whose plans wait needs approvers: the program's, or every
  repository's own.

### Budgets

Each agent run is held to the budget of its stage (GRF-6002). A run is one
prompt: the investigator's first try, its second try with the reason the
first did not pass, and each builder round after a gate report are a run
each, with a budget each. The screen is a fixed few cents.

| Key | Default | Applies to |
|---|---|---|
| `limits.budget.investigate` | Two fifths of `spend_usd`: $2.00 | The investigator of a request's first round |
| `limits.budget.revise` | `investigate`'s, and never less | The investigator of a round that answers the approvers |
| `limits.budget.build` | Three fifths of `spend_usd`: $3.00 | Each builder run |
| `limits.budget.prove` | A fifth of `spend_usd`: $1.00 | The prover of a build its builder says is finished, apart from the builder's budget (GRF-6005) |
| `limits.budget.tokens` | 10,000,000 | Tokens of every kind one run may spend on models the catalog gives no price |
| `limits.spend_usd` | $5.00 | Only the base the defaults above are shares of |

The gate holds the budget (GRF-4001), not the agent's engine. Before a
run, Graft holds it at the gate to its budget, from what the gate has
counted of the request so far. Each model call the run makes is priced
from its model's catalog entry as it passes. Once the run's spend reaches
its budget, the gate refuses its next call with an answer that says the
budget is spent, and Claude Code ends the run on it; tokens of a model
with no price count against `limits.budget.tokens` instead. The run then
ends as stopped at its budget (`capped`), and its log says the gate
stopped it.

Graft tells the agent its budget, and holds a fifth of it back. When a
run reaches the rest, the gate stops it, and Graft asks
the same session, with the fifth held back and at most 8 turns, to write
what it must now: the investigator its verdict and plan from what it found,
the builder a commit of what is done and a list of what is left, the prover
the proofs it has. An investigator's files that pass Graft's checks are
taken even from a run that ran out entirely. A builder that reached its
budget is never finished: its commits are kept on the request and the
build stalls (below, **A build that is not finished**). The ticket names the
key above that gives it more room.

### Runs on the ticket

Each run of a request is its record on its ticket (GRF-6003): the
investigation of round 1, each revision, each build, each landing, each
release, and each round of a work run. On an item, the run is live
(VAN-3065): Graft reports its start, each step within 5 seconds of it, and
its end, and the item's page shows the run step by step, in place of a
note a run. This needs Vantage 4.110.0 or later; an older hub refuses the
run's events, and the log says `run's start not reported on its item`. On
a forge issue kept from before, the run is one comment, written when the
run starts and edited as it goes: at most once in 30 seconds while steps
come, and at once when the run starts, ends, or fails. The plan stays in
the ticket's description.

| Key | Default | Means |
|---|---|---|
| `ticket.runs` | `true` | Each run is reported on the ticket. `false` writes the one-off notes Graft wrote before 6.4 |
| `ticket.screenshots` | `true` | A run whose plan changes what people see ends with before-and-after screenshots on its ticket. Needs `ticket.runs` |
| `ticket.cost` | `false` | Each run shows what its agents spent, its tokens, and its budget a prompt. Off, a run shows no dollar at all, and its end carries no cost: everyone who reads the ticket reads it |

- **What a run shows on an item.** Its start: Graft's runtime, the agent
  (Graft's own or the template's), the stage, the lane, the plan round,
  and what started it. Each step, Graft's and the agent's, with how it
  stands. Its end: done, failed, or out of budget; whether trying again
  can help; its commits, pull requests, pipelines, and tests; the evidence
  for each criterion or "done when" line, screenshots as files on the
  item; how long it took; its agent prompts and turns; and, with
  `ticket.cost`, what it spent and its tokens. A revision's first step
  names the round it revises, and a retry's the attempt it retries.
- **What the comment shows on a forge issue.** What the run is, its round
  and attempt, how it stands, how long it took, how many agent prompts and
  turns it took, its agent session, and what it does now; with
  `ticket.cost`, also what its agents spent and its budget a prompt. Then
  each criterion of the plan with its proof, the screenshots, why it
  stopped, and what comes next. Every step folded below.
- **A failure** is written into its run's end: the cause, where it
  stopped, what it tried, what its agent said stopped it, and how to retry.
  The next attempt of that stage is told all of it.
- **A note to the run.** A person writes a note to the run working the
  item, on its page. From an approver (the person, for a work run), swept
  for secrets, it reaches the live agent session at its next turn, and
  the run's steps say so; between prompts it waits for the next one. A
  note sent while no run works joins the next round. Graft hands it to
  the run's Claude Code as its next message, which it reads at its next
  turn: a note that lands as a prompt ends reaches no one, though it
  stays on the item.
- **Screenshots.** A plan that changes what people see names the screens
  and how its builder shows them. The builder takes them with the
  repository's own end-to-end tooling (its Playwright setup, for one) and
  its test or demo data, in the sandbox: the builder before the change, the
  prover after it, with what proves each criterion. A build lands only when
  each criterion is proven and a change people see has a screenshot after
  it, or an approver waived it (GRF-6005). Graft takes a
  picture only when its bytes are a PNG, JPEG, GIF, or WebP, under 5 MB, at
  most 12 a run and 25 MB together, and when OCR in the sandbox finds no
  secret in it; it attaches what passes to the ticket, and the note lists
  what it left off and why. On a Vantage item each picture says what it
  shows: its screen, before or after, and the data the run named, so the
  hub's showcase of the item can use it (VAN-3143). On a forge issue kept from GitHub, whose API
  takes no file for a comment, the screenshots are checked and named, not
  shown, and the comment says so.
- **Never production data.** Screenshots come only from the sandbox, with
  the repository's fixtures or demo data, and say which. Nothing in a
  sandbox signs in to a live environment. A check that looks at an
  environment after a release uses Test with demo data, never production.
- **Where to find them.** The catalog's `change_request` record lists every
  run in its `runs` field, each linked to its note, and so does a
  request's sheet on Graft's page, which lays each run and its agent
  prompts out on one clock.
- **The forge token** needs nothing new on GitLab: `api` writes and edits
  a note and uploads a file. The agent never holds it.

### What a request cost

Every prompt Graft sends an agent (the screen, each investigator try, each
builder round, the prover, each wind-down) is an agent run, kept with what the agent
runtime said it spent (GRF-6004): dollars, model, tokens in and out, cache
reads and writes, turns, time, and how it ended. A run that failed, timed
out, or was stopped at its budget is kept too. The figure is Claude Code's
own, from each result it writes, at its own list prices (GRF-4001); Graft
estimates nothing. A run Claude Code reported nothing of (a timeout before
its first result, a crash) takes the gate's count of its own calls, priced
from the catalog, marked `gate` (GRF-6011); only one whose model has no
price is `unknown` and adds no dollars. Every run keeps the gate's count
beside the runtime's report, and the gate's count of the whole request
sits on the run's entry (below).

Every agent run that did not end done says why, on its row, in the
request's log, and in Graft's log: its time limit (`timeout`), its budget
(`capped`), Graft's own stop (`stopped`), a person's stop
(`stopped-by-person`), a sandbox that stopped answering (`lost`), or the
engine's error in its own words (`failed`).

- **On the page.** A request's sheet shows its spend: the total, and each
  run with every agent prompt in it, laid out on one clock, a prompt that
  spent past its run's budget in red. The floor sums them by line and by
  day. Only who runs its repository and who decides its plans get it. The person who asked never
  does, on the page or through an intake app: the server leaves it out.
- **In the catalog.** Graft offers `change_request` these fields and keeps
  them current as each agent run ends. All are numbers; the dollars are US
  dollars to the cent, shown as money.

  | Field | Title | Holds |
  |---|---|---|
  | `cost_usd` | Cost | Everything the request's agents spent so far |
  | `cost_screen_usd` | Cost: screen | The one call that sorted it |
  | `cost_plan_usd` | Cost: plan | Every investigation and revision, and their retries |
  | `cost_build_usd` | Cost: build | Every builder round and prover, gate and pipeline repairs and retries included |
  | `agent_runs` | Agent runs | How many agent runs it took |

  A request no agent ran for has none of them. Requests worked before 6.5
  have no cost: their engine never kept a session's spend by the key
  Graft names it by, so none could be filled in.
- **On the ticket.** Only with `ticket.cost` (above).
- **Counted.** `graft.agent.spend` and `graft.agent.runs` (Metrics,
  below).

#### What an agent run cost

A run of an agent template is also counted by Graft itself (GRF-6007),
where nothing can hide from it:

- **Tokens, at the gate.** Every model call a sandbox makes passes the
  gate, which reads the answer's usage as it streams through: input,
  output, cache read, and cache write tokens, by model. A call whose
  usage cannot be read (a stream cut short) counts as a call of unknown
  usage and adds no tokens. An error answer from the provider is no model
  call. The engine gives each run's Claude Code its session's secret, so
  the shared engine's calls count against their request too; a call from
  the pod's loopback with no session's secret is counted in the metrics
  alone. Claude Code is kept to the run's own calls
  (`CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC`): no session title, no
  telemetry, no update check.
- **Sandbox time.** Each start, suspend, resume, and end of a run's
  sandbox is kept. Its time is every span it ran, from when it was asked
  for; time suspended is not in it. The shared engine keeps no time.
- **Cost.** The tokens are priced from each model's entry in the
  catalog blueprint `models.blueprint` names: its
  `input_usd_per_million_tokens`, `output_usd_per_million_tokens`,
  `cache_read_usd_per_million_tokens`, and
  `cache_write_usd_per_million_tokens`, by the model each answer names.
  Graft keeps what it reads for five minutes. The time is priced from the
  program file's `prices.sandbox` (above). A model with no entry or a
  kind with no price, an entry Graft could not read, a call of unknown
  usage, or a sandbox with no price leaves that cost unknown: the field
  is empty, never zero, and `cost_usd`, their sum, is empty too. Graft
  logs each model it could not price as it reads it (`no entry in the
  catalog`, `catalog entry not read`, `model cost unknown`). Change a
  price in the catalog and the next write of each run's entry, after at
  most five minutes, prices it again; change `prices.sandbox` and
  restart. A program file that still holds `prices.models` does not
  start: its message says the prices now come from the model's catalog
  entry.

Graft offers `agent_run` these fields, and writes the entry again at each
of the run's steps, at each start, suspend, resume, and end of its
sandbox, and at most every 30 seconds while its model calls pass the gate:

| Field | Title | Holds |
|---|---|---|
| `sandbox_seconds` | Sandbox time | Seconds its sandboxes ran |
| `cost_sandbox_usd` | Cost: sandbox | Sandbox time at its price per hour |
| `cost_model_usd` | Cost: model | The gate's tokens at each model's prices |
| `cost_usd` | Cost | The two together, while both are known |
| `cost_runtime_usd` | Cost: runtime's word | What the runtime reported its agents spent, kept beside, never added |
| `tokens_input`, `tokens_output`, `tokens_cache_read`, `tokens_cache_write` | Tokens | What the gate counted |
| `model_calls` | Model calls | Calls the gate passed |
| `model_calls_unknown` | Model calls: usage unknown | Calls whose usage could not be read |
| `tokens_unseen` | Runtime saw more | The runtime reported more tokens than the gate counted |
| `agent_runs` | Agent runs | Prompts Graft sent its agent |
| `tasks` | Tasks | Each "done when" line, proven or not proven |
| `summary` | Summary | How it ended, in its agent's words |
| `log_url` | Log | Its log in Graft |
| `output_url` | Output | The newest file it put on its item |
| `url` | Graft | Its request in Graft |
| `sandbox_run` | Orrery run | The record of its newest sandbox: the run Graft wrote for it in the hub (GRF-1007) |
| `requested_at` | Posted | When its item was handed over, or its job fired |
| `started_at` | Started | When its first sandbox started |
| `queued_seconds` | Time in queue | Seconds from posted to started |
| `ended_at` | Ended | When it ended |
| `peak_memory_mib`, `peak_cpu_cores` | Peak memory (MiB), Peak CPU (cores) | The most any of its sandboxes used at once, as Graft read it from the cluster's pod metrics; empty where it read none |

The hub adds a field Graft offers that a blueprint lacks, and keeps the
title of one it already holds. After an upgrade that renames a field, an
admin renames it on the blueprint in the hub.

Runs before 11.2 have none of the gate's counts and no sandbox time; none
is filled in. Hold the cost fields close with a class over `cost_*`
(below), listing `agent_run` beside `change_request`.

#### Who sees the cost fields in the hub

Graft's offer carries no access: the hub drops any it sends, and a field
already on the blueprint keeps the access an admin gave it. So the cost
fields are seen by whoever sees `change_request`. To hold them closer, as
before sharing the blueprint wider, an admin adds a field class to the hub's
access policy. Every field it matches is seen by its audiences alone, on
every entity, and the next field Graft adds under `cost_` is caught too:

1. In the hub, open **Security**. On **Overview**, under **Classes**, press
   **New class**:
   - id `agent-cost`, title `Agent cost`;
   - match `cost_*`, blueprints `change_request`;
   - audiences: who may see what agents spent, such as the platform's own.
2. Read the preview: it names everyone who gains or loses each field. Save.

The same change by the API, as an admin, is a `POST /v1/posture/policy` of
the whole policy with the class added under `classes` and `"save": true`:

```json
{ "id": "agent-cost", "title": "Agent cost", "audiences": ["platform"],
  "match": ["cost_*"], "blueprints": ["change_request"], "include": [], "exclude": [] }
```

A field in a class takes no rule of its own. To put `agent_runs` in the
class too, add `change_request.agent_runs` to its `include`. An estate whose
money class matches `*_cents` does not catch these fields, which hold
dollars, not cents; add them there instead to hold them with the rest of
the money.

### Holding notices

`notices: hold` stops every notice Graft sends: the answer to the person,
the shipped note, and the owner's "needs a person". Nothing goes to the
incident desk or any channel behind it. Each notice is kept on its request
instead, as one event:

```
notice held: graft.report_answered to person a@example.com
About your request: Orders page is blank

<the text it would have sent>
```

The incident checks, the incidents Graft opens, its releases recorded as
changes, and its heartbeat all go on as before: only notices are held.
Graft logs `notices=hold` at start, beside `templates` and `sandbox`, and
warns once that notices are held.

Turning it back to `send` (or leaving the key out) sends the notices that
come after. The held ones are never sent: the owner decides what to tell
people. To read them, open a request on the page and follow its steps, or ask `GET /api/requests/{id}/events` and keep the messages that
start `notice held: `. Whoever runs the repository or decides its plans
may.

## The repository file

`graft.yaml` at a repository's root. Graft reads it from the main
branch only, at start, every five minutes, and after each release. It is
always a protected path. A file that does not parse changes nothing: the
tools declared before stay.

```yaml
runbooks: docs/runbooks/
check: [make, check]      # the repository's own verify command, as argv
warm:                     # what Graft builds on main so each run starts warm
  run: [make, warm]
  keep: [target, web/node_modules]
tools:
- id: queue-depth
  title: Queue depth
  tier: read              # read, data, or act
  runs_as: reader         # an entry of the program's runners
  run: [az, servicebus, queue, show, --name, "{{ inputs.queue }}", --query, messageCount]
  timeout: 30s
  inputs:
    queue: { type: string, required: true }
- id: restart-api
  tier: act
  action: restart_service # a hub action that already exists
```

For each `run` tool, Graft puts one hub action per environment tier the
program names a runner for, declared from the repository's entity. It
removes the hub action of a tool that is gone.

`check` is the command that verifies a change in this repository: the
builder is told to run it before it says the work is finished, the gate
runs it on what was built, and a small fix's new test must fail it on the
code as it was. Left out, it is `make check` where the root Makefile has
that target, and the gate runs none otherwise. Give it in a repository
with no such target, or the gate checks only the tree and the commits.

`warm` is the repository's warm build (GRF-1006). Where Graft has
`GRAFT_WARM_DIR`, the copy that leads checks every five minutes for a
newer release on main (the newest tag main reaches, or main itself where
it has none). For one with no warm build yet, it clones that commit in a
sandbox of the warm template, the only one that may write the warm
volume, runs `run` at the clone's root, and keeps the `keep` paths that
exist as one archive per commit and toolchain. The toolchain is the
sandbox's compilers and runtimes and the path runs' clones sit at, so a
new image, or a change to where runs sit, starts new archives: build
tools write a checkout's path into what they keep.
Each warm build starts from the one before it, so it builds only what
changed. Graft keeps `GRAFT_WARM_KEEP` archives per repository and
deletes the rest.

Each run's clone unpacks the newest archive at or before its base, built
with its own toolchain. Build tools judge a file by its time, so every
tracked file is then dated 2000-01-01 and the files that changed since
the archive's commit are touched: only those are newer than what the
warm build left, and only those are rebuilt. The run's log says which
build it started from, or that it had none, in which case it builds from
nothing and Graft builds main warm for the next one. A run never writes
the archives: the warm volume is read-only in every other sandbox.

## What the admin sets in the hub

Graft declares; the admin grants. None of this is in Graft's files.

- **A source** for Graft, with the `actions` grant, registered for the
  `change_request` blueprint. Its token is `ORRERY_PUSH_TOKEN`. Graft
  sends the hub a heartbeat as this source every 30 minutes, so give it a
  cadence of an hour or more; a request that moves counts too.
- **A machine access token** whose role holds `actions.ask`, `tools.lend`,
  `actions.report`, and `actions.list`. It is `GRAFT_ORRERY_TOKEN`.
- **Each lane action's access**, on `graft_<program>_<lane>` that Graft
  declares at start: a grant that names Graft's machine token, so
  Graft may ask the lane's plan runs as itself, and leaves out
  `approval` (the program file says whether a plan waits):

  ```json
  { "grants": [{ "values": ["<the machine token's name>"] }] }
  ```

  Add `tiers` for the tool tiers that come with the lane, and a rule for
  the people whose own tool calls should carry them: a lane's tiers are
  lent to a person only where a rule lets them ask the lane. Who holds a
  lane is the program file's, never this rule's.
- **Each runner's `serves` rule**: its tiers, Graft's source under
  `sources`, and the repositories it may be declared from.
- **Agent templates** (GRF-5009). Graft's source is registered for the
  `agent_template` and `agent_run` blueprints too. Graft offers both at
  its first write; a blueprint a person made by hand, even an empty one,
  gains every field Graft offers that it lacks, while one defined in git
  is kept as it is, so give it the fields there. Graft writes each
  template as an `agent_template` entry (its version, owner, discipline,
  reach, tools, kinds, whether its tests passed, and its `model` and
  `image`: relations to their entries where the program file names
  `models.blueprint` and `images.blueprint`, else text), and
  each run of one as an `agent_run` entry that points at it. A new
  template, and each version whose reach changed (its hosts, tools,
  waits, risks, identity, or fence), is written marked to vet again; a
  version that changes only its words is not (GRF-5016). Hold the
  blueprint so a new entry waits for a person (ORY-2005, Orrery 3.13 or
  later):

  ```yaml
  holds:
    - blueprint: agent_template
      audience: platform        # who vets a new template and releases it
  ```

  Until a person releases an entry, the hub shows it to the vetting
  audience alone, and Graft offers the template to nobody else: an item
  someone else hands it is left, and told why. Graft asks the hub whether
  the person sees the entry each time an item is handed over
  (`POST /v1/access/lets-in` with the entity).
- **Each template's action**, `graft_<program>_agent_<template>`, which
  Graft declares on the `agent_template` blueprint. Its access says whose
  tool calls a run of the template may be lent, and its `tiers` the tool
  tiers they carry; a tool that acts as a machine identity goes through
  the tool door judged on it.

### Plans decided in the hub

A plan is read and decided on its run's page in the hub, and in the
estate's approvals inbox when the hub writes one.

- **Who asks it.** Graft, as its machine token, for the person who asked:
  the run names them as `requestedFor` (shown as "Asked by graft for
  them"), and they need no access in the hub. The hub tells them nothing
  of the run; what they hear comes from Graft, which `notices: hold`
  holds.
- **Whether it waits.** The lane's `approval` in the program file. A plan
  that waits names the approvers, and the hub holds it for one of them. A
  hub that lets such a plan go ahead with nobody's decision is not
  trusted: the run ends failed and the request waits for a person.
- **Who decides.** The program's `approvers`, or a repository's own: grants
  in the hub's shape, judged on each person's catalog record. The hub lets
  only them decide it: not someone the lane's rules trust, not an admin,
  and never an agent. The person who asked decides their own plan only in
  a lane marked `self_approve`, and only where the approvers let them in:
  Graft marks such a lane's runs `requesterDecides`, and the hub records
  that the requester decided (GRF-2008). Graft checks again before it
  builds: a decision by the person who asked outside such a lane, by
  someone the approvers do not let in, or on a run the hub did not hold to
  them, is refused. In a lane with `approval: false` a run that waits
  anyway (the hub's own rule) is decided by the hub's rules.

  ```yaml
  approvers:              # the Platform team decides every plan
  - { path: teams, values: [platform] }
  ```
- **What they read.** The run leads with the plan's brief, open: what was
  asked, what will change for the people who use the system, what will
  not and why, the judgment calls for them, what was checked, fit and
  risk, and a recommendation. The build plan is folded beneath it, and the
  person's files are linked.
- **Rounds.** Each answer is the plan's next round: a send back with a
  note, or a note on the ticket (below). The new round's run revises
  the one before, which the hub supersedes when it still waits, so the
  inbox holds one approval an ask, showing its newest round. This needs
  Orrery 1.134.0 or later; a lane with `self_approve` needs Orrery 3.2.0
  or later, which keeps `requesterDecides`.
- **The machine token** must hold `actions.ask`, which also lets Graft
  check a lane's member and a decider (`POST /v1/access/lets-in`).
- **The inbox.** With an approvals blueprint named under Access
  (`PUT /v1/access/approvals`), the hub writes each plan that waits there,
  with the brief first in `reason`, the requester, and the people who may
  decide it: one record an ask, keyed by its first round and titled with
  its round from the second on. Give the blueprint a `round` number field
  to keep the round in a field of its own. To tie each approval to its request, give that blueprint a
  relation to `change_request` and a relation rule that matches
  `target.plan == source.url`: the request's `plan` field holds its run's
  page, and so does the approval's `url`.
- **The record.** Graft offers `change_request` the fields
  `requested_by`, `requested_at` (Requested at), `updated_at` (Updated
  at: the request's last change in Graft, not the record's last write,
  which is the hub's own Last update), `ended_at` (Ended at; empty while
  the request is worked or waits), `round` (Plan round), `plan`,
  `decision`, `decided_by`, `decided_at`, and what its agents spent (above,
  What a request cost), and fills them as the request moves, the plan is
  decided, and each agent run ends. The hub adds a field it lacks to the
  blueprint it holds, and changes none it has.
- **At start** Graft writes every request it holds to the catalog again,
  in one incremental run (scope `change-requests`), so every record holds
  what its request holds now. It runs beside the ports and holds nothing
  up: 300 requests took 64 ms on a hub in a test, and 30 ms when nothing
  had changed, plus the network's time for four calls. The log says
  `requests written to the catalog` with how many; a hub that does not
  take them is tried again a minute later.

## The ticket in Vantage

A request's ticket is an item in Vantage (GRF-5007). Graft files it before
any change, in the work kind its repository names, and writes no forge
issue. A request filed before Graft 8 keeps its forge issue until it
ends; nothing moves it.

- **The work kind.** The repository's `vantage.yaml` on main names it
  (`work: WORK`). A repository that names none takes the program file's
  `work` for it. Graft refuses to ticket a request whose repository has
  neither, and the request stalls saying so. Once `vantage.yaml` names a
  work kind, release-damnit's commit rules refuse a commit without
  `Work: <item>`; Graft tells its builder to write it, and the gate adds
  it under any message that lacks it.
- **The kind's lifecycle.** Graft moves an item by its states' classes:
  to an `in-progress` state that does not wait while a stage runs, to the
  state that `waits` when it asks a person, to a `done` state once
  released or answered, and to a `parked` one once declined or withdrawn.
  At each step it asks the hub which moves are open to it on the item
  (`GET /items/<key>/moves`) and makes the one that leaves the least way
  to go; the hub judges who may make it and what it needs, and a refused
  move gives way to the next. Graft carries a plan's approval to the item
  only once the plan may go ahead. Where the rest of the way is the hub's
  proof, or an approval the plan has not had yet, the item stays where it
  got to. Where the hub opens Graft no move that helps, the item stays
  where it is and the log says `item not settled` or `item not moved to
  work`, naming the moves that were open.
- **Graft's key.** An automation token pinned to the workspace that holds
  the work kinds, at `author`, that signs in Graft's own agent
  (`POST /api/v1/tokens` with `kind: automation`, `workspace`, `role:
  author`, and `agent: Graft`; Vantage 4.26.0 or later). Everything Graft
  writes reads as that agent for the person who made the token, and an
  agent's note never counts as a person's. Graft refuses to start with a
  token that reaches more than one workspace. Disconnecting the agent on
  the hub's Account page ends the token.
- **What Graft writes.** The item's body is what was asked and the plan's
  round, as a forge issue's description was. Each run is reported on the
  item as it goes (below, Runs on the ticket); a note longer than the hub
  takes goes on the item as a file, its start as the note. Screenshots are
  files on the item. Graft claims the item while a stage runs, renews the claim
  every 15 minutes, and lets it go when the request waits or ends.
- **When Graft needs a person** it asks on the item: the item moves to the
  state its kind waits in, with the question, and the hub tells its owner.
  It asks when a plan waits for its decision (with the link to decide it
  in the hub), when a review waits, when a stage stalls, and when a
  request ends filed, waiting, or failed for a person. A work run's
  question offers the answers it knows ("Allow act n", "Accept",
  "Withdraw"); a plan's offers none, since it is decided in the hub.
- **An item handed to Graft's agent.** A person hands an item of a kind
  the program file's `items` names to Graft's agent on the item's page
  (delegate to the agent Graft's token signs in). Within a sweep Graft
  opens a request with that item as its ticket, in the lane its state
  maps to, for the person who handed it over. An item in a state the map
  leaves out is left, and Graft says so on it; move it and hand it over
  again. Graft writes its plan's rounds as notes, and never changes the
  item's body. Graft's token must sign in an agent: Graft refuses to
  start with one that does not.
- **How Graft hears.** Nothing calls Graft. Every 30 seconds it reads the
  hub's change feed for the program's work kinds, after the mark it keeps
  in its database (`marks`), and hands it to one seam, `Hear`: an item
  handed over, a note to a run, and each item a person wrote on, answered,
  attached a file to, or acted on a run of. A subscriber to the estate's
  broker reaches the same seam. A forge issue is read every two minutes
  while its request waits.

## Notes on the ticket

An approver may answer a plan with a note on the request's ticket, as
well as in the hub (GRF-2005). A note counts while the plan waits for a
decision, and only from someone the plan's approvers let in. The person
who asked may retry and withdraw their own request there, whoever the
approvers let in (GRF-2008).

- **Who wrote it.** On an item, the hub names each note's author by their
  sign-in. A note an agent wrote for a person, Graft's own among them,
  never counts. On a forge issue kept from before, Graft takes the
  address the author shows on their forge profile, which GitLab and
  GitHub let a user set only to an address they confirmed; a comment
  whose author shows none does not count.
- **What happens.** A change becomes the plan's next round: the ticket's
  description becomes that round, the round's run says it is
  ready, with a link to decide it and the round before folded, and the run
  in the hub revises the one before. A note that only asks a question is
  answered on the ticket in a note of its own, and the round stands.
  Graft's own notes, an agent's, and anyone else's change nothing.
- **Retry.** A note that is exactly `/graft retry` (any case), or
  **Retry** on the failed run on the item, tries again the stage that
  failed (below, **When a stage fails**). It counts from the person who
  asked and from the request's approvers, on a request that waits and on
  one that ended while a retry may still bring it back. **Refine** is a
  note to the next round, then a retry: an approver's note goes to the
  prompt of the run that tries again.
- **Withdraw.** A note that is exactly `/graft withdraw` (any case), or
  **Withdraw** on the failed run, from the person who asked, ends their request declined while it waits for
  someone (holding, waiting for a plan's decision, or stalled). Every run
  of it that still waits in the hub is withdrawn there, and the ticket
  says so.
- **Waive.** A note that starts `/graft waive`, then a criterion's
  number or `screenshots`, then why, lets an unfinished build land without
  that proof (GRF-6005). It counts from the request's approvers, never from
  the person who asked, and only while a build waits for its proof.
  Graft says on the ticket what it took; the build goes on at the next
  retry.
- **Files.** A picture or a PDF an approver attaches to the item comes
  with their next note, and joins the next round (GRF-2006).

## Environment

| Variable | Default | Meaning |
|---|---|---|
| `GRAFT_PROGRAM_FILE` | required | The program file |
| `GRAFT_AUTH_MODE` | required | `proxy` trusts the front door's identity headers; `none` signs every request in as `local@localhost` (local only) |
| `GRAFT_LISTEN` | `:8080` | The page's port |
| `GRAFT_API_LISTEN` | `:8081` | The token port |
| `GRAFT_INTAKE_TOKEN_DIR` | | A directory with one file per intake app, named for the app, holding its token. Read on every request. Unset, the token port is off |
| `GRAFT_EVENTS_LISTEN` | `:8083` | The events port, where the Vantage hub posts each fired job as a CloudEvent (GRF-5010) |
| `GRAFT_EVENTS_TOKEN_DIR` | | A directory with one file per sender, named for it, holding the bearer token it sends. Read on every request. Unset, the events port is off; required once a template is a job or runs live |
| `GRAFT_LIVE_SENDER` | | The one sender, by its file's name in `GRAFT_EVENTS_TOKEN_DIR`, that may open and end live sessions and answer their acts: the Vantage hub (ORC-0063). Unset, Graft opens none; required once a template runs live |
| `GRAFT_CONSENT_RETURN` | the origin of `GRAFT_VANTAGE_URL` | Comma-separated addresses whose origins Graft may send a person back to after their pass through the sign-in provider |
| `GRAFT_HANDLE_LISTEN` | `127.0.0.1:8082` | The handle port. Loopback only, unless sandboxes run as pods or the hub runs live sessions; then `:8082`, behind a network policy |
| `GRAFT_HANDLE_URL` | `http://<GRAFT_HANDLE_LISTEN>` | How the agent's CLI reaches the handle port from the engine's container |
| `GRAFT_PUBLIC_URL` | | Where a person opens Graft. It is the origin a change on the page must come from, and the link in notices, tickets, and the hub |
| `GRAFT_DATABASE_URL` | required | The Postgres database Graft keeps everything in (The database, above) |
| `GRAFT_DATABASE_AUTH` | `password` | `password`: the URL's own. `azure`: the pod's Azure workload identity |
| `GRAFT_DATA_DIR` | `data` | Where a Graft before Postgres kept its SQLite file, files, and logs. Read once by the move |
| `GRAFT_REPO_DIR` | `repos` | The runner's own clones, the ones it pushes from. The runner's alone |
| `GRAFT_WORK_DIR` | `work` | The agents' clones, as the engine and the workspace see them. The runner only needs the paths to exist |
| `GRAFT_SANDBOX` | `shared` | Where an agent session runs: `shared` (the engine and the workspace beside Graft), `agent-sandbox` (a Sandbox Graft makes from the estate's SandboxTemplate, GRF-1007), or `kubernetes` (a pod per session, for a cluster with no agent sandbox interface). `starter` is refused, with what to set in its place |
| `GRAFT_SANDBOX_TEMPLATE` | `graft` | With `agent-sandbox`: the estate's SandboxTemplate Graft's own sessions start from; an agent template's is `<this>-<discipline>`, or the one it names in `sandbox` (GRF-6010) |
| `GRAFT_SANDBOX_IMAGE` | | With `agent-sandbox`: the image Graft's own sessions' engine starts from. Unset, the SandboxTemplate's own |
| `GRAFT_SANDBOX_LIVES` | `24h` | With `agent-sandbox`: the longest one of Graft's own sessions' sandboxes may live; the cluster deletes it then |
| `GRAFT_SANDBOX_SPARES` | `0` | With `agent-sandbox`: how many sandboxes of the estate's own template and image, under the ceiling of a conversation on no template, the leader keeps standing ready (GRF-1008). A start of that template under that ceiling, such as a shared host's conversation, takes one with no pod start, and a new one is made in its place. Each spare holds its pod's requests all the time |
| `GRAFT_SANDBOX_SCRATCH_TEMPLATE` | | With `agent-sandbox` and `GRAFT_SEAT_ENGINE`: the SandboxTemplate a Sprout seat's computer starts from, with no network and no engine (GRF-1004). Unset, seats have no computer |
| `GRAFT_SANDBOX_SCRATCH_IMAGE` | `GRAFT_SANDBOX_IMAGE` | With a scratch template: the image a seat's computer starts from, such as Graft's lean runtime base, `ghcr.io/orchard-suite/graft-runtime` (ORC-0075) |
| `GRAFT_SANDBOX_POD_FILE` | | With `kubernetes`: the Pod manifest every sandbox starts from. Required |
| `GRAFT_SANDBOX_NAMESPACE` | Graft's own | With `agent-sandbox` or `kubernetes`: where the sandboxes are made, and with `agent-sandbox` where the SandboxTemplates are read |
| `GRAFT_SANDBOX_PORT` | `8090` | With `agent-sandbox` or `kubernetes`: the workspace's port in the sandbox |
| `GRAFT_SANDBOX_START_WAIT` | `5m` | With `agent-sandbox` or `kubernetes`: how long a sandbox may take to be ready |
| `GRAFT_SANDBOX_IDLE` | `15m`, or `GRAFT_SANDBOX_START_WAIT` and `5m` when that is longer | With `agent-sandbox` or `kubernetes`: how long a sandbox Graft asked for may stand with no session holding it and no waiting run keeping it, before the leading Graft ends it (GRF-1004). Longer than `GRAFT_SANDBOX_START_WAIT`. With `kubernetes`, every pod labelled `graft.request` in the namespace is this Graft's; with `agent-sandbox`, every Sandbox labelled `graft.sandbox.users.io/program` with its program's name |
| `GRAFT_WORKSPACE_URL` | `http://127.0.0.1:8090` | With `shared`: where the runner reaches the workspace |
| `GRAFT_WORKSPACE_LISTEN` | `127.0.0.1:8090` | Where `graft workspace` listens. Graft sets it in a sandbox pod |
| `GRAFT_WORKSPACE_TOKEN` | | The bearer token `graft workspace` asks for. Graft sets it in a sandbox pod; never set it yourself |
| `GRAFT_FORGE_TOKEN_FILE` | | A file holding the forge token: a GitLab project or group access token, or a GitHub token. Read on every use. Set this or the GitHub App, not both |
| `GRAFT_GITHUB_APP_ID` | | A GitHub App, for a GitHub forge |
| `GRAFT_GITHUB_APP_KEY_FILE` | | The App's private key (PEM) |
| `GRAFT_MODEL_URL` | `https://api.anthropic.com` | The model provider's API the gate passes a sandbox's model calls to |
| `GRAFT_MODEL_KEY_FILE` | required | The model's credential, mounted in Graft's container alone; read on each call |
| `GRAFT_MODEL_KEY_HEADER` | `x-api-key` | Where the gate puts the credential: `x-api-key`, or `authorization` as a bearer token |
| `GRAFT_SIGNIN` | | The estate's sign-in provider, for a tool that acts as the person: `entra`. Unset, no tool acts as a person |
| `GRAFT_SIGNIN_TENANT` | | With `entra`: the tenant |
| `GRAFT_SIGNIN_AUTHORITY` | `https://login.microsoftonline.com/` | With `entra`: the sign-in host |
| `GRAFT_SIGNIN_BLUEPRINT` | | With `entra`: the agent identity blueprint's client id; its credential is the pod's own service account token |
| `GRAFT_SIGNIN_CLIENT` | | With `entra`: the sign-in client's client id, the app registration a person signs in to; its credential is the pod's own service account token |
| `GRAFT_SIGNIN_SCOPE` | | With `entra`: the blueprint's delegated scope a person consents to |
| `GRAFT_SEAL` | | What seals a person's grants: `azure` (a Key Vault key) or `file`. Required with `GRAFT_SIGNIN` |
| `GRAFT_SEAL_KEY_URL` | | With `azure`: the Key Vault key's address |
| `GRAFT_SEAL_KEY_FILE` | | With `file`: a 32-byte key, hex or base64 |
| `GRAFT_SIGNING_KEY_FILE` | | The SSH private key Graft signs landing proofs with, a mounted file (The landing key, below). Unset, a repository whose release config names a check does not land |
| `GRAFT_ORRERY_URL` | required | The catalog hub's machine port |
| `GRAFT_ORRERY_TOKEN` | required | The machine access token |
| `ORRERY_PUSH_TOKEN` | required | The source token |
| `GRAFT_ORRERY_PUBLIC_URL` | | Where a person opens the hub, for the link to a plan's run |
| `GRAFT_VANTAGE_URL` | required | The Vantage hub where each request's ticket is an item |
| `GRAFT_VANTAGE_AGENT_TOKEN_DIR` | | One file for each agent template run on items and each workspace job with a hub tool, named for it, holding an automation token that signs in the template's own agent (a job's made with `workspace: installs`). Required when the program names such a template |
| `GRAFT_VANTAGE_TOKEN` | required | Graft's automation token there, pinned to one workspace, signing in Graft's agent (The ticket in Vantage, above) |
| `GRAFT_DISPATCH_URL` | | The incident desk's API port. Unset, no incident is checked or opened and nobody is told |
| `GRAFT_DISPATCH_TOKEN` | | A token the incident desk issued Graft. Required when `hours.schedule` is set |
| `GRAFT_ANNALS_URL` | | The API of Annals, the audit log. Unset, no event is posted |
| `GRAFT_ANNALS_TOKEN` | | The token Annals issued for source `graft` |
| `GRAFT_SCREEN_MODEL` | `claude-haiku-5-5` | Model for the screening call |
| `GRAFT_INVESTIGATE_MODEL` | `claude-sonnet-5-5` | Model for the investigator |
| `GRAFT_BUILD_MODEL` | `claude-sonnet-5-5` | Model for the builder |
| `GRAFT_INVESTIGATE_TIMEOUT` | `45m` | Wall clock for the investigator |
| `GRAFT_INVESTIGATE_TURNS` | `150` | Model turns for the investigator |
| `GRAFT_BUILD_TIMEOUT` | `2h` | Wall clock per builder round |
| `GRAFT_BUILD_TURNS` | `400` | Model turns per builder round |
| `GRAFT_RUN_CEILING` | `4h` | The most time a person may give one agent run, all its time added up |
| `GRAFT_QUIET_AFTER` | `10m` | How long a run may go with no event, and almost no CPU, before it is quiet |
| `GRAFT_WARM_DIR` | | Where the warm archives sit inside every sandbox (GRF-1006). Unset, Graft makes no warm build |
| `GRAFT_SANDBOX_WARM_TEMPLATE` | | With `agent-sandbox` and `GRAFT_WARM_DIR`: the SandboxTemplate a warm build runs in, the only one that mounts the warm volume to write |
| `GRAFT_WARM_KEEP` | `3` | How many warm archives each repository keeps |
| `GRAFT_WARM_LIMIT` | `90m` | How long one warm build may run |
| `GRAFT_BUILD_ROUNDS` | `3` | Builder rounds before the request is filed, or taken back out once it has landed |
| `GRAFT_PIPELINE_WAIT` | `30m` | How long to wait for a landed commit's pipeline |
| `GRAFT_OTLP_ENDPOINT` | | OTLP/HTTP receiver for the requests' metrics. Unset, none are sent |
| `GRAFT_METRICS_EVERY` | `30s` | How often they are sent |
| `FARO_URL` | | Where the page's browser telemetry is relayed: sessions, web vitals, errors, and how long a person waits for each view. Unset, the page's batches are taken and dropped |
| `FARO_API_KEY` | | The relay's key, read optional |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | | OTLP/HTTP receiver for the server's own telemetry, set up by the platform kit: a span and `http.server.request.duration` per route and port, build info, and the process's CPU and memory |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, or `error`. Logs are JSON lines with `trace_id` |
| `GRAFT_ENGINE_SOCKET` | | The agents' engine's socket. In the shared kind, Graft reaches the engine container there; in a sandbox, the workspace runs `graft engine run` against it. Unset, as on a laptop, the engine runs in Graft's own process |
| `GRAFT_SEAT_TEMPLATE` | | The agent template Sprout's turns run on, each conversation in a sandbox of its own from the template's entry, with a shell and files (ORC-0077). It takes the place of `GRAFT_SEAT_ENGINE`; it needs `agent-sandbox` or `kubernetes`. The hub's `SPROUT_RUNS_IN` must be `sandbox`, so its turns hold Claude Code's own tools |
| `GRAFT_SHARED_HOST` | | `true` makes this Graft its hub's shared host: it runs each person's conversation in a sandbox of its own, on the estate's own sandbox image (ORC-0077 point 4). The leader holds the hub's shared line as the hub's own runtime; the hub moves new conversations there with Sprout's `hosts.shared` setting. When a conversation goes quiet, its sandbox ends and its work folder goes to the hub, up to 2 GiB, and comes back with its next message (GRF-1009). It needs `agent-sandbox` or `kubernetes` |
| `GRAFT_SEAT_ENGINE` | | The seats' engine, `host:port`, where Sprout's turns run when `GRAFT_SEAT_TEMPLATE` is unset (ORC-0071). With neither, Graft runs no seat |
| `GRAFT_SEAT_TOKEN_FILE` | | The token Graft calls the seats' engine with. Required with `GRAFT_SEAT_ENGINE` |
| `GRAFT_SEAT_GATE` | | The handle port's `/model` as the seats' engine reaches it. Required with `GRAFT_SEAT_ENGINE` |
| `GRAFT_SEAT_SLOTS` | `4` | How many seat turns run at once; one more waits |

## The agents' engine

The agents run on Claude Code (GRF-4001), which the image carries,
pinned. `graft engine serve` answers the socket `GRAFT_ENGINE_SOCKET` and
runs Claude Code for each prompt, in its own container, where the
agent's clone and tools are: without a screen, stream-json in and out,
with no permission prompts (the sandbox is the fence). Each keyed session
keeps Claude Code's own session id, which the engine names itself and
keeps beside the socket; a later prompt resumes it. A note a person writes
reaches a running prompt as its next message.

Graft asks each prompt for its events: the engine then writes every
stream-json event Claude Code prints, the prompt and a person's words
among them, as event lines among the run's output, each led by the byte
`0x1e`; the desk keeps them and the log never shows them. The engine's
time limit is a timer that `graft engine extend` moves, and `graft engine
load` reads its container's CPU used and memory held from cgroup v2, which
the leading Graft reads each minute for every run working.

Claude Code reaches the model only through the gate: `ANTHROPIC_BASE_URL`
is the handle port's `/model`. Its key is the session's own secret, which
Graft hands the engine with each prompt. Where a sandbox holds no secret
(one claimed warm from a pool, which the gate knows by its address), the
engine starts Claude Code with a key that is no credential, through its
`apiKeyHelper`, so it needs no login. No engine config file is an
estate's to write. Only a Claude model runs: a template or a stage that
names another provider's model refuses to start.

## The seats' engine

`graft engine seats` answers Sprout's turns on `GRAFT_SEAT_LISTEN` (TCP),
to the token in `GRAFT_SEAT_TOKEN_FILE` alone (32 characters or more),
from the same image as the agents' engine. It keeps the Claude Code
versions it fetched under `GRAFT_SEAT_DIR` and runs each turn in
`/tmp/seat-<seat>`, removed when the turn ends. It holds no credential:
give its pod no secret but its token, and a network policy that lets in
Graft alone and lets out only the gate, DNS, and the npm registry.

## The runner on a person's own machine

`graft-runner` is the runner alone (ORC-0077), one file a platform. A
release publishes it as the signed artifact
`ghcr.io/orchard-suite/graft-runner:cli-<version>` and among the release's
files. Where T3 Code is on the machine (the `t3` command on the path or
in `~/.t3/bin`, or `GRAFT_T3` naming one), each conversation is a thread
of T3 Code, named for what it is, and T3 Code must be open when one
starts. Elsewhere it needs the `claude` command on the machine's path,
signed in as the person, or `GRAFT_CLAUDE` naming one. `--agent t3-code`
or `--agent claude-code` picks one; `auto` is the default.

```sh
graft-runner --person ada@example.com
```

It reads the hub's commands on its input and writes its replies and events
on its output, so it is started by whatever holds the line to the hub, and
never by hand. `--dir` is the folder Claude Code's sessions work in (the
person's home; a T3 Code thread works in T3 Code's own place for threads
with no project), `--state` where it keeps each conversation's session
(`~/.config/graft/runner`), `--model` the model to ask for,
and `--idle` how long a session may rest before it is ended (15m; 0
never). `--agent scripted` runs the contract's scripted agent in place of
Claude Code, for the contract's suite.

It runs every tool as the person, with no permission asked: a person names
their own machine as a host knowing that. It refuses any conversation that
is not its person's.

## A sandbox Graft makes itself

With `GRAFT_SANDBOX=agent-sandbox`, Graft makes each session's sandbox
itself, through the cluster's agent sandbox interface
(`agents.x-k8s.io/v1beta1`), from a SandboxTemplate the estate owns
(GRF-1007). No call to the hub is in the path: a hub that does not answer
delays a sandbox's record, and never its start.

- **The SandboxTemplates** are the estate's, in
  `GRAFT_SANDBOX_NAMESPACE`: one for Graft's own sessions
  (`GRAFT_SANDBOX_TEMPLATE`), one for each discipline its agent templates
  use (`<that name>-work` and `<that name>-change`, such as `graft-work`),
  one for the seats' computers where they have one, and one for warm
  builds where it makes them. A template that needs a fence of its own
  names its own in `sandbox`. Each has a container named `workspace`
  running `graft workspace` on `:8090` with
  `GRAFT_WORKSPACE_CLAIMABLE=true`: it takes its token from Graft's first
  call. Each but the seats' has a container named `engine`, with
  `ANTHROPIC_BASE_URL` set to the handle port's `/model` and no key. The
  runtime class (such as `kata-vm-isolation-v2`), the limits, the node
  pool, the volumes, and the labels its network policy reads are the
  estate's to set there. The seats' computers' template runs no engine,
  and its pods reach nothing: no DNS, no gate, no internet.
- **What Graft changes.** It copies the SandboxTemplate's pod, puts the
  session's image on the container named `engine`, or on `workspace`
  where there is no engine, and adds two labels. A conversation's sandbox
  is also held to its ceiling (ORC-0077 point 15): that container's
  memory and CPU limits are the ceiling, and a request the estate set
  above it comes down to it. It changes nothing else.
  It refuses a pod that holds a secret of any kind, as it does a pod
  manifest (GRF-2009, below).
- **What Graft's service account may do.** One Role in the sandbox
  namespace, bound to Graft's service account, and nothing else in the
  cluster. Graft's pod mounts its service account's token.

  ```yaml
  apiVersion: rbac.authorization.k8s.io/v1
  kind: Role
  metadata: { name: graft-sandboxes, namespace: graft-sandboxes }
  rules:
  - { apiGroups: [agents.x-k8s.io], resources: [sandboxes], verbs: [create, get, list, patch, delete] }   # patch takes a spare (GRF-1008)
  - { apiGroups: [extensions.agents.x-k8s.io], resources: [sandboxtemplates], verbs: [get] }
  - { apiGroups: [metrics.k8s.io], resources: [pods], verbs: [list] }   # a sandbox's peaks; leave out and a record carries none
  - { apiGroups: [""], resources: [pods], verbs: [list] }   # whether a conversation's agent passed its memory ceiling
  ```

  Graft can make a Sandbox only in that namespace, and cannot write a
  SandboxTemplate, read a secret, or change a pod. An estate that wants
  the cluster to check each Sandbox as well puts an admission policy on
  Sandboxes in that namespace: the images it admits, and the runtime
  class.
- **Each session.** Graft makes one Sandbox named `graft-<id>`, labelled
  `graft.sandbox.users.io/program` with its program's name and
  `graft.sandbox.users.io/sandbox` with its own, on the Sandbox and on
  its pod. It waits for the Sandbox's `Ready` condition, reads the pod's
  address from the Sandbox's status, claims the workspace there, binds
  the address to the session for the gate, and deletes the Sandbox when
  the session ends.
- **A sandbox nobody ends still ends.** Every Sandbox carries a
  `shutdownTime` with `shutdownPolicy: Delete`: `GRAFT_SANDBOX_LIVES`
  from when it was asked for, or an agent template's `lives` and an hour.
  The cluster deletes it then, whether Graft is there or not. The stray
  sweep ends one sooner (GRF-1004).
- **The record.** Graft keeps each sandbox it asked for in its own
  database, and the copy that leads sends it to the hub as a run it asks
  for the person and reports into: `running` once the sandbox stands, and
  `succeeded` or `failed` at its end. The run's outputs carry the real
  times, since the hub hears of it after the fact: `asked_at`,
  `ready_at`, `ended_at`, `ready_seconds`, `ran_seconds`, `sandbox`, and
  the peaks `peak_memory_bytes` and `peak_cpu_millicores`. Graft
  declares, from the copy that leads, the actions these are runs of, each
  with the `caller` backend: `graft_<program>_sandbox` for its own
  sessions (on its repositories' blueprint), `graft_<program>_sandbox_agents`
  for every agent template (on `agent_template`, GRF-6010), with
  `GRAFT_SANDBOX_SCRATCH_TEMPLATE` the global
  `graft_<program>_sandbox_scratch` for seats' computers (GRF-1004), and
  with `GRAFT_SANDBOX_WARM_TEMPLATE` `graft_<program>_sandbox_warm` for
  warm builds (GRF-1006). Give each action access that lets Graft's
  machine token ask it, with no approval, once; the token's role holds
  `actions.report`. While an action lacks that access its sandboxes
  still start, their records wait, and `graft.sandbox.records.waiting`
  stays above zero. A record goes from Graft's database a month after
  its sandbox ended. A sandbox on a repository with no catalog entry has
  no record in the hub.
- **What is missing.** A template's entry lists in `setup` each piece it
  needs: whether the newest start of its sandbox found the
  SandboxTemplate and was let make a Sandbox from it, and whether the
  hub took the newest record. `tested` says why the last try could not
  start (GRF-6009, GRF-6010). Both are kept in the database, so a
  refusal on any copy says the same.
- **Upgrading from the job starter.** Before 19.0.0 the kind `starter`
  asked the hub's job starter for each sandbox. Graft now refuses to
  start with it. In one change of the estate: grant the Role above and
  mount the service account's token in Graft's pod; name the runtime
  class in each SandboxTemplate, which the starter's own template named
  before; set `GRAFT_SANDBOX=agent-sandbox` and
  `GRAFT_SANDBOX_NAMESPACE`; move `GRAFT_SANDBOX_JOB_TEMPLATE` to
  `GRAFT_SANDBOX_TEMPLATE`; and drop `GRAFT_SANDBOX_STARTER`. The actions
  keep their names and their access; Graft declares them again with the
  new backend. A waiting run no longer suspends its sandbox: its session
  ends and the next round starts from the work kept (GRF-1002 point 4).
  The starter's own templates for Graft, and the starter where nothing
  else uses it, can go once no run of the old kind is left.
- **Network policy.** Only Graft's pod reaches a sandbox's workspace port,
  since the first claim wins; a sandbox reaches Graft's handle port and
  the hosts its template names. Graft's pod reaches the cluster's API.

## A pod per session

Each sandbox is a pod of its own; only the package caches outlive one
(GRF-1001, below).

With `GRAFT_SANDBOX=kubernetes`, the estate writes one Pod manifest and
mounts it at `GRAFT_SANDBOX_POD_FILE`. Graft makes one pod from it for
each agent session, and for each landing check (`graft-<request>-land`),
and deletes it after.

```yaml
apiVersion: v1
kind: Pod
metadata:
  labels: { app: graft-sandbox }
spec:
  automountServiceAccountToken: false    # a sandbox holds no cluster credential
  securityContext: { runAsUser: 1000, runAsGroup: 1000, fsGroup: 1000 }
  volumes:
  - { name: work, emptyDir: {} }
  - { name: engine, emptyDir: {} }
  containers:
  - name: engine                         # the agents' engine: Claude Code behind a socket
    image: registry.example.com/graft:13.0.0
    command: [/usr/bin/tini, --, graft, engine, serve]
    env:
    - { name: GRAFT_ENGINE_SOCKET, value: /engine/engine.sock }
    volumeMounts:
    - { name: work, mountPath: /work }
    - { name: engine, mountPath: /engine }
    readinessProbe: { exec: { command: [graft, engine, health] }, periodSeconds: 2 }
  - name: workspace                      # must have this name
    image: registry.example.com/graft:13.0.0
    command: [/usr/bin/tini, --, graft, workspace]
    env:
    - { name: GRAFT_WORK_DIR, value: /work }
    - { name: GRAFT_ENGINE_SOCKET, value: /engine/engine.sock }
    volumeMounts:
    - { name: work, mountPath: /work }
    - { name: engine, mountPath: /engine }
```

- The container named `workspace` runs `graft workspace`. Graft gives
  it its port and its token. It shares the engine's socket, because the
  agent is started from there.
- `GRAFT_WORK_DIR` in the pod must equal Graft's own.
- The pod is ready when its probes say so. Give the engine a readiness
  probe, or the first prompt may find no engine.
- No secret of any kind goes in the manifest (GRF-2009): Graft refuses one
  that mounts a secret, reads an environment variable from one, projects
  a service account token, mounts a secrets store, sets a model or cloud
  credential, or leaves `automountServiceAccountToken` unset. Graft sets
  the container named `engine` to reach the model through the gate
  (`ANTHROPIC_BASE_URL` and the session's own `ANTHROPIC_AUTH_TOKEN`).
  Its resource limits and its node pool are the estate's to add here.
- Graft's service account needs `create`, `get`, and `delete` on `pods`
  in the sandbox namespace, and nothing else.
- Set `GRAFT_HANDLE_LISTEN` to `:8082` and `GRAFT_HANDLE_URL` to a
  Service for that port, so the agent's `graft tool` reaches Graft.
- Network policy: only Graft's pod reaches a sandbox's workspace port.
  A sandbox reaches Graft's handle port, which is the gate to the model and
  every tool, the forge for reads, the package registries its builds
  need, and Playwright's download host; a template's sandbox reaches the
  hosts its `reach` names, which Graft writes on the pod as the
  annotation `graft.reach`. It reaches no other pod, and not the model
  provider: the gate does that for it.
- **The package caches.** The image points every package cache at
  `/cache`: `NUGET_PACKAGES` and `NUGET_HTTP_CACHE_PATH`,
  `npm_config_cache`, `PLAYWRIGHT_BROWSERS_PATH`, `GOMODCACHE` and
  `GOCACHE`, `UV_CACHE_DIR`, `PIP_CACHE_DIR`, `BUN_INSTALL_CACHE_DIR`,
  `CARGO_HOME` (the crates Cargo fetches), and `SCCACHE_DIR` (the
  crates `rustc` compiled, through `RUSTC_WRAPPER=sccache`). Mount one volume at
  `/cache` in the engine's container and the workspace's, so the browser
  the workspace installs is the one the agent runs, and keep it across
  sandboxes with a PersistentVolumeClaim so each request starts warm.
  Several sandboxes write it at once, so it is ReadWriteMany, or on one
  node's disk where every sandbox runs on that node. Give it to this
  Graft alone. Clearing it is safe while no sandbox runs. Set none of
  those variables in the manifest: the image's are the ones Graft and
  its docs mean.

  ```yaml
  spec:
    volumes:
    - { name: cache, persistentVolumeClaim: { claimName: graft-sandbox-cache } }
    containers:
    - name: engine
      volumeMounts:
      - { name: cache, mountPath: /cache }
    - name: workspace
      volumeMounts:
      - { name: cache, mountPath: /cache }
  ```

## The forge credential

- **GitLab.** A project or group access token in
  `GRAFT_FORGE_TOKEN_FILE`, with the `api` and `write_repository` scopes
  and a role that may push to the main branch of each repository, or, for
  a lane that lands through review, open and merge merge requests. The
  same token reads the files approvers attach to a forge issue's comments, for a request filed before items,
  through the project uploads API (`GET /projects/:id/uploads/:secret/:filename`),
  which needs GitLab 17.4 or later and any role in the project. On an older
  GitLab each such file is left out, and the ticket says it could not be
  read. When GitLab redirects a read to its object store, the token is not
  sent there.
- **GitHub.** A GitHub App installed on each repository, with Contents,
  Issues, and Pull requests (write), and Actions, Checks, and
  Administration (read). Or a token in `GRAFT_FORGE_TOKEN_FILE` with the
  same reach.

Git asks for the credential through `graft git-credential`, so
release-damnit's pushes get it too. It answers only for the program's forge
and only for the program's repositories.

## The landing key

A repository that releases with release-damnit and names a `check` in its
`release-please-config.json` refuses a release whose commit carries no
landing proof: a statement, signed with an SSH key the estate trusts, that
the check passed on the tree that landed. Graft runs that check in a
sandbox, on exactly the tree it lands, signs the result in the runner with
`release-damnit attest`, and lands with `release-damnit land --proven`,
which runs no check. When main moves meanwhile, it rebases and checks the
new tree again. The check never runs beside the forge credential or the
key.

Give Graft its key once per deployment:

1. Make an SSH key with no passphrase for this Graft alone:
   `ssh-keygen -t ed25519 -N "" -C graft-landing -f graft-landing`.
2. Keep the private half in the estate's secret store and mount it,
   read-only, in the `graft` container only, never in the engine's or the
   workspace's or a sandbox pod. Set `GRAFT_SIGNING_KEY_FILE` to its path,
   such as `/etc/graft-landing/key`. The file must not be readable by
   anyone else when the container's own user owns it (`defaultMode: 0400`
   on a Kubernetes secret).
3. Add its public half to the estate's allowed signers, the list each
   release pipeline's `release-damnit verify` reads, one line:

   ```text
   <fingerprint> namespaces="release-damnit-landing" <graft-landing.pub's contents>
   ```

   The fingerprint is what `ssh-keygen -l -E sha256 -f graft-landing`
   prints second (`SHA256:...`). A landing signed by a key the list does
   not name lands, and its release then fails at verify.

With no key set, Graft logs `no landing key` at start, and a landing that
needs a proof stalls with a message naming `GRAFT_SIGNING_KEY_FILE`;
nothing is pushed. A repository whose config names no check lands without
a proof, as release-damnit does.

## What the deployment must add

Graft cannot do these itself.

- **Network.** The page's port admits the front door alone. The token port
  admits the intake apps alone. The handle port is loopback, or admits
  the sandbox pods alone. Graft reaches the Vantage hub; the hub reaches
  Graft's events port, and nothing else of Graft's, unless the estate
  runs live sessions (below). The engine's
  container needs the model provider and nothing else that is not asked
  for: a run that read production must have no open internet, and that is
  the pod's network policy.
- **The cost reader, if the estate wants one.** Graft keeps each agent
  run's spend itself. An estate that also counts agent spend across its
  machines may run its cost reader's shipper as a sidecar that shares the
  engine's data volume. Sessions are keyed `graft-<request>-investigate`,
  `graft-<request>-build`, and `graft-<request>-prove`.
- **The landing key.** For a repository whose release verifies landing
  proofs: a key in `GRAFT_SIGNING_KEY_FILE`, and its public half in the
  estate's allowed signers (The landing key, above).
- **The model's credential.** Mount it in Graft's container alone, at
  `GRAFT_MODEL_KEY_FILE`; never in the engine's, the workspace's, or a
  sandbox pod's. In the shared kind, run the engine container as `graft
  engine serve`, set its `ANTHROPIC_BASE_URL` to
  `http://127.0.0.1:8082/model` and no key, and give it and the `graft`
  container the same `GRAFT_ENGINE_SOCKET` on a shared volume. A Claude
  subscription's token (`claude setup-token`) works as the credential with
  `GRAFT_MODEL_KEY_HEADER=authorization`: the gate adds the OAuth beta the
  provider asks of it. `trusted` is
  retired; a program file that says `trusted: true` refuses to start.
- **A sign-in provider**, for a template with a tool that acts as the
  person (GRF-2009). With Microsoft Entra: an agent identity blueprint
  (`GRAFT_SIGNIN_BLUEPRINT`) in the tenant (`GRAFT_SIGNIN_TENANT`); a
  delegated scope on it that a person consents to, with `offline_access`
  (`GRAFT_SIGNIN_SCOPE`, such as `api://<blueprint>/access_as_user`); a
  sign-in client (`GRAFT_SIGNIN_CLIENT`), an ordinary web app
  registration; on both the blueprint and the client, a federated
  identity credential for the pod's own service account (the cluster's
  OIDC issuer, subject
  `system:serviceaccount:<namespace>:<service account>`, audience
  `api://AzureADTokenExchange`), never for the pod's managed identity,
  since that identity's token was itself got through a federated
  credential and Entra refuses it as another app's assertion
  (AADSTS700231); the sign-in client holding the blueprint's scope among its API permissions, and a redirect URI of
  `<GRAFT_PUBLIC_URL>/api/consent/callback`, since Entra lets neither a
  blueprint nor an agent identity sign a person in (AADSTS82018); and one agent identity under
  the blueprint for each such template, named in the template's
  `identity`, granted the product scopes its tools name. A tool whose
  agent identity lacks a scope it names is refused with what is missing,
  and the person's grant stands: grant the scope and call again. Grant the
  sign-in client admin consent for the blueprint's scope, so a person's
  pass shows no prompt. The provider sends the admin back to the same
  redirect URI, and Graft answers that the organization's consent is
  recorded; the provider holds that grant, not Graft. Graft keeps one grant for each person, taken once
  at `/api/consent`: the hub sends a person's page there silently on their
  first visit while Graft holds no grant for them (GRF-5013). The pass
  stands outside Graft's front door, so the estate's front door must let
  `/api/consent` (and `/api/consent/callback`) through without its own
  sign-in; Graft reads no identity from it, and files the grant under the
  person the provider signed in.
- **The seal key**, for the grants a person's consent gives. With
  `GRAFT_SEAL=azure`, a Key Vault RSA key (`GRAFT_SEAL_KEY_URL`, such as
  `https://<vault>.vault.azure.net/keys/graft-seal`) that Graft's managed
  identity may `wrapKey` and `unwrapKey` (the Key Vault Crypto User
  role); the key never leaves the vault. With `GRAFT_SEAL=file`, 32 bytes
  (hex or base64) the estate's vault mounts into Graft's container alone.
  A grant sealed under another key is dropped, and the person consents
  again.
- **The intake tokens.** Mount a secret at `GRAFT_INTAKE_TOKEN_DIR` with
  one key per intake app. Give each app its own token and nothing else.
- **The hub's token**, for jobs. Mount a secret at
  `GRAFT_EVENTS_TOKEN_DIR` with one key, the token the Vantage hub sends,
  and give the hub the same token and `<events port>/v1/events` in its
  `JOB_RUNNER` setting: the hub posts each `vantage.job.fired` event
  straight here, in every estate, with or without a broker. Let the hub's
  pods reach the events port. Graft's Vantage token must read the installs of its
  program's job templates (`GET /api/v1/installs/{id}`).
- **Live sessions**, where a template runs `live` (ORC-0063). The hub's
  agent calls its tools on the handle port, so that port must listen
  past loopback (`GRAFT_HANDLE_LISTEN=:8082`) behind a Service. Network
  policy: the hub's pods reach Graft's events port and handle port, and
  nothing else new reaches either; a sandbox still reaches the handle
  port alone. Name the hub's token file in `GRAFT_EVENTS_TOKEN_DIR` in
  `GRAFT_LIVE_SENDER`: a broker with a token of its own on that port can
  post events, and can open no session. Give the hub the events port's
  address and the handle port's. Graft's Vantage token must read live
  sessions (`GET /api/v1/live/{id}`), the installs of its workspace
  templates, and the organization's switches of its personal ones
  (`GET /api/v1/switches/{template}`). The handle port answers a live session's secret its tools
  alone: no evidence and no model.
- **A browser for screenshots.** The image carries the system libraries
  Chromium needs, and no browser. Before each build the workspace installs
  the browser each Playwright version the repository pins wants (the
  lockfile's version, else the manifest's exact one) with that version's
  own `npx playwright@<version> install chromium`, into
  `PLAYWRIGHT_BROWSERS_PATH` (`/cache/ms-playwright`). Kept on the cache
  volume, it is fetched once a version. The workspace's container needs
  the npm registry and Playwright's download host for it. The browser runs
  the app inside the sandbox against the repository's fixtures; it never
  reaches a live environment.

## Sign-in

With `GRAFT_AUTH_MODE=proxy`, the front door signs people in and sets
`X-Forwarded-Email` after removing any copy the client sent. Every `/api/`
request without it gets 401, and the page reloads so the front door can
sign the person in again. Anyone the front door lets through may open the
page; what they may ask is by the lanes they hold, and what they see is in
**Reading a request**, below.

## Metrics

With `GRAFT_OTLP_ENDPOINT` set, one series per request changed in the
last day, labelled `request_id`, `repo`, and `lane`:

| Metric | Is 1 while |
|---|---|
| `graft_request_active` | The request is being worked or waits |
| `graft_request_waiting` | It waits on a person: a plan to decide, a pull request to review, a retry. Also labelled `state` |
| `graft_request_failed` | A stage of it failed: it waits for a retry, or it ended because Graft could not work it |

Beside the server's own telemetry (`OTEL_EXPORTER_OTLP_ENDPOINT`), two
counters of what agents spent, by `program`, `lane`, and `stage` (`screen`,
`investigate`, `revise`, `build`):

| Metric | Counts |
|---|---|
| `graft.agent.spend` | US dollars agent runs spent, as the runtime reported |
| `graft.agent.runs` | Agent runs, also by `outcome` (`done`, `capped`, `timeout`, `stopped`, `stopped-by-person`, `lost`, `failed`) and `cost` (`reported`, `stopped`, `gate`, `unknown`) |

Three more count what Graft sees itself (GRF-6007). A model is labelled by
its name where the program names it (a template's model or a stage's), and
`other` otherwise:

| Metric | Counts |
|---|---|
| `graft.gate.tokens` | Tokens the gate read from the model's answers, by `model` and `kind` (`input`, `output`, `cache_read`, `cache_write`) |
| `graft.gate.metered` | Model answers the gate read, by `model` and `usage` (`known`, `unknown`) |
| `graft.sandbox.seconds` | Seconds agent sandboxes ran, by `program` and `template` (`none` for Graft's own sessions), added as each span ends |
| `graft.sandbox.ceiling_kills` | Conversation sandboxes whose agent was killed for passing its memory ceiling, by `program` and `template` (`claude-code` for none) |
| `graft.sandbox.records.waiting` | Records of ended sandboxes the catalog has not taken yet (GRF-1007), read on the copy that leads. It stays above zero while the catalog does not answer, or an action does not let Graft ask it |

Four watch the agent runs working (GRF-6011), with no run in any label:

| Metric | Is |
|---|---|
| `graft.runs.working` | Agent runs working now on the copy that leads |
| `graft.runs.quiet` | Of those, the ones that are quiet: no event past `GRAFT_QUIET_AFTER`, and waiting on nothing or on a command that uses almost no CPU |
| `graft.runs.quietened` | A count of the times a run was found quiet |
| `graft.runs.first_event` | Seconds from an agent run's start to its first event, by `stage` |

Three count the warm builds (GRF-1006), with no repository in any label:

| Metric | Counts |
|---|---|
| `graft.warm.builds` | Warm builds of main, by `outcome` (`kept`, `failed`) |
| `graft.warm.starts` | Run clones seeded, by `outcome`: `warm` from a warm build, `cold` with none, `failed` where reading or unpacking one failed |
| `graft.warm.unpack` | Seconds a run's clone took to unpack its warm build and date its files |

One counts what live sessions asked of the gate (ORC-0063):

| Metric | Counts |
|---|---|
| `graft.live.tool_calls` | Tool calls live sessions made, by `state` (`succeeded`, `failed`, `refused`, `waiting`) |

No metric carries anything a person wrote. Graft also checks in at the
incident desk as the heartbeat `graft`, every minute, expected within
five, and at the catalog hub as its source, every 30 minutes.

## Files

A request may carry up to 5 files, 10 MiB each and 25 MiB together:
pictures of the page (PNG, JPEG, GIF, WebP) and PDFs, judged by their
bytes. They are kept in the database, one row a file, and deleted after
`context_days`, with the captured context.

At intake each file is read for text in a sandbox: `pdftotext` for a PDF's
own text, `pdftoppm` to draw its pages, and `tesseract` to read the words
in every picture and page. The image ships all three. What they read is
swept for secrets as the words are, and never written to the log. A hit
quarantines the request and deletes its files. A file the tools cannot
read is dropped, and the request's steps say which.

The investigator gets the files in `.graft-in/` inside its clone, with
each PDF's first 20 pages drawn as PNGs, and one line in its brief for
each. Whoever may read the request opens a file from the page (Reading a
request, below); the plan's run in the hub links to them there, so its
approvers open them from the run. A picture or a PDF is shown in the
browser, as the kind its own bytes say it is, with `nosniff` and a policy
under which nothing runs and nothing loads but the file.

## The page

Graft's page is its admins' console (GRF-2011). Apps and hubs send Graft
its work; the page is where the people who run the program watch it,
set it right, and try it. Who runs the program is anyone holding a lane
above the lowest. Anyone else who opens the page reads that it is for
Graft's admins, and a request they may read opens there by its link.

One read of the program, `GET /api/floor`, feeds two views:

- **The floor.** At the top, what is at work now against the program's
  limits. Then what needs a person: plans that wait, stalled and failed
  runs, runs that spent past a budget, a stopped repository, a template
  whose tests fail or could not run, and a line or an app the program file
  no longer names. Then one sentence of what the window spent and where,
  and the spend of each day by line. Then each line, a repository's change
  requests or an agent template, with where its runs stand now, its runs
  of the window, and what it spent against its template's budget. Lines
  that did nothing fold at the bottom.
- **The map.** Who calls each line (intake apps, item kinds, a workspace's
  or a person's installs, the hub's agent live, the page), the lines, and
  what each reaches (models, tools, the forge). A link's width is how many
  runs or how much spend passed that way in the window; a dashed link is
  set up in the program file and carried nothing. A column longer than the
  canvas folds its quietest into one node. Pick a node to see what it
  touches. On a phone the map is a list, one line at a time.

Any line, run, or node opens a sheet. A repository's sheet holds its stop
switch and a form to send a test request down its line, which runs every
stage as an app's request does. A template's sheet shows its tools, risks,
budget, and tests, and asks the lead to run its tests again: the lead
takes one template at a time, on its next turn, and keeps the result as a
pass of its own (`POST /api/templates/{name}/tests`). The program button
opens the program file as Graft loaded it.

The page remembers three settings in the browser: the view, the window
(7, 30, or 90 days), and the theme (auto, light, or dark). It reads the
floor again every 20 seconds while it is open, and a request that has not
ended every 5.

## Reading a request

A request's sheet shows its state and answer, the files sent with it,
and, once a plan was asked about, where it is decided and how it was: by
whom, when, and with what note. Three kinds of reader see a request
(GRF-2003, GRF-2011):

- **The person who asked** sees their own, by its link. They retry or
  withdraw it on its item in Vantage, never here: a person's door is
  Vantage (ORC-0077), and this page is Graft's admins'.
- **Who runs the program**, anyone holding a lane above the lowest, reads
  every request and every template's run, on the floor and in full: the
  verdict, the plan, each run and what its agents spent, and links to the
  evidence, the steps, the log, the ticket, the pull request, and the
  plan's run in the hub. Only they stop and start a repository, send a
  test request, and ask a template's tests to run again.
- **Who decides its plans**, anyone the repository's `approvers` (else the
  program's) let in, reads the request in full by its link, as who runs it
  does. Nothing more is set for this: the program file's `approvers`
  already name them.

Every reader reads the agents' conversation on the sheet, live while a
run works and whole after (GRF-6011): the prompt, the agent's words, each
tool call with its whole input, each result, subagents' turns, and each
turn's usage, swept of secrets, with a long string kept to its first 64
KB. A fenced job's run keeps only its shape (its tools, sizes, and
usage), and only its person reads it. While a run works the sheet shows
when it began, its last event, the tool it waits on, its computer's CPU
and memory, and when its time limit ends; a reader stops that one run
with a reason, or gives it more time up to `GRAFT_RUN_CEILING` in all. A
stopped run ends as `stopped-by-person`, and its stage waits for a retry.
A run with no event past `GRAFT_QUIET_AFTER`, waiting on nothing or on a
command whose computer does almost nothing, is quiet: its item says so,
`graft.runs.quiet` counts it, and the next event says it works again.

Anyone else signed in gets 404 for the request, its steps, and its files.
A link to one request is the page's address with `#<id>`; the plan's run
carries it as "The request in Graft", and the page opens it there. Each
read logs the call's `reader` (`requester`, `staff`, `approver`, or
`none`) and counts it: `graft.request.reads` by `reader`, and a refused
one as `graft.refusals` with `reason="not_a_reader"`.

| State | Means |
|---|---|
| `received`, `screening`, `checking`, `investigating`, `planning`, `building`, `landing`, `watching` | A worker is on it, or will be |
| `holding` | It waits for an incident to close |
| `awaiting_plan` | A person must decide the plan, in the hub, or answer it on the ticket |
| `awaiting_review` | A pull request waits for review |
| `stalled` | A stage failed, and waits for a retry: by the person who asked, one of the request's approvers, or a retry run its agent asked in the hub; nothing it held is lost |
| `answered` | The person got an explanation |
| `filed` | A ticket holds it for a person |
| `waiting` | It needs a person: a conversation, an unprotected main branch, a loop guard, a failed revert |
| `released` | The change is built and released |
| `declined` | Junk, abuse, a declined plan, or a closed pull request |
| `quarantined` | It held a secret; nothing read it |
| `failed` | Graft could not work it, and nobody could be told on its ticket, or it failed before the investigation; the log says why |

A request in `building` or `landing` with a hold is waiting for working
hours or for the repository to be started; its sheet says which.

## When something is wrong

- **Someone who runs the program sees the outside page.** They hold no
  lane above the lowest. Check the lane action's
  access rule in the hub, and that the rule names the person rather than
  leaning on an admin's override.
- **A plan never moves.** Open its run in the hub. `awaiting` waits for a
  decider; if nobody can decide it, the lane's rule names no one who may.
- **A decision was refused.** The steps say `decision refused:`, who
  decided, and why: they asked for the change themselves, the approvers do
  not let them in, or the hub did not hold the run to the approvers (an
  older hub). Graft asked the same round again. Only an approver decides
  it. An admin who must stop it withdraws the run.
- **An approver gets "no such request".** The hub does not let them in by
  the repository's `approvers`, else the program's: check the grants
  against their catalog record. An answer is kept a minute.
- **A file was dropped.** The steps name it: the sandbox could not read it
  for text, so no agent sees it. A request fails in `received` when the
  tools themselves are missing from the image.
- **A tool call is refused.** The agent's log shows why: the tier is not
  held (the lane's `tiers`, or the plan's run), or no runner serves the
  tool there (the runner's `serves` rule, or the runner is down).
- **Tools are missing.** The log line `tools not synced` has the reason: a
  `graft.yaml` that does not parse, a `runs_as` the program does not
  name, or a runner whose `serves.sources` does not name Graft's source.
- **A request stalled in `investigating`.** The verdict or the plan did
  not pass the checks twice (a brief missing a part, a check of a claim
  with no evidence, a brief that names a file, or one too long to read in
  two minutes), or the investigator ran past its budget with nothing that
  passes. The ticket and the log say which. Retry it (below).
- **A note on the ticket changed nothing.** The log line
  `ticket note not taken` says why: an agent wrote it (Graft's own among
  them), an app did, or its author is not one of the plan's approvers; on
  a forge issue, a bot's comment or an author whose profile shows no
  address. A note counts only while the plan waits; one on a plan already
  decided is passed over. `an item a person wrote on was not read` means
  the sweep will read it again; its mark has not moved.
- **An item does not move.** `item not settled` or `item not moved to
  work` names the hub's answer. The work kind draws no move Graft may make
  from where the item is (above, The kind's lifecycle), or Graft's token
  is not `author` in the kind's workspace.
- **A request stalled in `building`.** The gate failed after the last
  round, or the builder ran past its budget and what it left did not pass.
  The build run's end on the ticket says why, what it tried, and the
  end of the gate's report; the log ends with all of it. A retry starts
  the builder again from main with its rounds back, and tells it what the
  failed attempt hit.
- **A run is missing from its item.** The log says `run's start not
  reported on its item` (or its step, or its end) with the hub's answer;
  the next tick tries again, and each event lands once. A hub before
  Vantage 4.110.0 refuses every run's event. On a forge issue the log says
  `run comment not written` (or `not edited`). A screenshot left off is
  listed in the run's end with why.
- **A note to a run did not reach its agent.** The log says `note to the
  run not taken` (its author may not direct the request, or it held what
  looked like a secret), `kept for its next prompt` (no prompt worked),
  or `not handed to its agent` with the runtime's error; a kept note goes
  to the next prompt, and a run that ends first leaves it to the next
  round.
- **A build waits on its evidence set.** The plan names screens, and the
  builder did not end with screenshots and a proof for each criterion, or
  say why it could not. The gate's report says which. Its approved run stays running in
  the hub, labelled as waiting for a retry, so a retry builds under what it
  granted.
- **Nothing ships.** The repository is stopped (the page shows why), or
  nobody is on the `hours.schedule` schedule.
- **Any stage fails with `workspace:`.** The workspace container is down.
- **A stopped repository after a failed revert.** A person fixes main, then
  starts the repository on the page.

### When a stage fails

Nothing a request held is thrown away (GRF-6001). Every stage runs again
from its start, so a stage that failed can be tried again on the same
request: no new request, ticket, or approval.

- **A round that answers the approvers** fails while the round before still
  waits in the hub: the request goes back to `awaiting_plan` on that round,
  and its run is left as it was. The approvers may still decide it. The
  notes the failed round answered stay open, and the next try, or the next
  note, plans from them. Findings the failed round already wrote are
  kept, and a retry asks about them without writing them again. The person
  who asked hears nothing: what they wait on has not changed.
- **Any other stage from the investigation on** stalls the request
  (`stalled`), and writes its ticket first when it has none.
- **Either way** the ticket says what failed, in plain words, and how to
  try again, whatever `notices` says; the owner gets a `graft.request_filed`
  notice, held where notices are held.
- **Before the investigation**, or where the ticket cannot be written, the
  request ends `failed`. The person who asked is told a person knows only
  when the ticket or a sent notice told one. The stage stays retryable from
  the page.

To retry, the person who asked, as often as they like, or one of the
request's approvers (the repository's `approvers`, else the program's, as
the hub judges them at that moment):

- presses **Try again** on the failed run on its item in Vantage, or
- writes exactly `/graft retry` on the request's ticket.

An admin may also press **Retry** on the request's sheet on Graft's page
(`POST /api/requests/{id}/retry`).

An agent tries again only as its lane's `retries` say (GRF-2008):

- **On its own.** While it has `retries.unasked` attempts left, the stall
  starts the next attempt at once, and the ticket says so.
- **By asking.** Past those, while it has `retries.asked` left, Graft asks
  a retry run in the hub: a run of the lane's action whose `kind` is
  `retry`, on a line of its own, for the person who asked. Its brief says
  what failed and what the agent will do differently: the last thing its
  agent reported with `graft report next`, or Graft's words when it said
  nothing. `retries.approvers` decide it, else the plan's approvers, and
  the person who asked where they let them in; never an agent. Approved,
  the stage runs again from what was kept. Declined, or ended any other
  way, the request ends `declined`.
- **None.** A lane with no `retries` gives its agents none: the request
  waits for a person, as above.

**Waiting has an end.** A stall, or a retry run, that nobody answers within
the lane's `retries.waits` (seven days when unset) ends the request
`declined`, withdraws its waiting run, and says on the ticket why and how
to ask again. The person who asked or an approver may still retry it.

**Withdraw.** The person who asked ends their own request with
**Withdraw** on its failed run on the item, or `/graft withdraw` on its
ticket (an admin: **Withdraw** on Graft's page,
`POST /api/requests/{id}/withdraw`), while it waits for someone. It ends
`declined`, and every run of it that waits in the hub is withdrawn.

A request that ended `failed` before Graft kept the stage that failed is
retried the same way when it holds what a failed revision leaves: a ticket,
the plan's run, and an approver's note no round answered. It goes back to
writing that round from the note. The sweep reads its item as it reads a
waiting one's; the page's button needs nothing.

A request that was filed, declined, or answered is sent again, by the
person or by someone in a higher lane.

### A build that is not finished

A build lands only when its builder says it is finished and every
criterion of its plan is proven (GRF-6005). Otherwise the build stalls,
and its note has a **What is left** list.

| What the note says | Why | What to do |
|---|---|---|
| The builder ran past its budget | A run stopped at its budget is never finished | Raise `limits.budget.build`, or retry as it is: the next attempt goes on from the kept work |
| The builder hit its time limit | The same, for `GRAFT_BUILD_TIMEOUT` | Raise it, or retry |
| The builder said what is left | It said `graft report left` | Read the list; retry, or change the plan |
| The build did not pass the gate after N rounds | The repository's check or commit rules still fail | Read the gate's lines; retry |
| The prover found the work does not meet its criteria | A criterion does not hold | Retry: the builder is given what fails |
| Not every criterion is proven | No test or screenshot shows one | Retry, raise `limits.budget.prove`, or waive it |
| No screenshot after the change | A change people see has none that passed | Make the screen reachable in the sandbox, or waive the screenshots |

- **The work is kept.** Its commits are in the runner's clone, under
  `refs/graft/agent` in `GRAFT_REPO_DIR/requests/<id>`, never on the
  forge. The note names the last one.
- **A retry goes on from it.** The builder is given those commits and the
  list. Where only the proof is left, only the prover runs, and what
  earlier attempts proved stands.
- **Build output** the tests leave untracked (`__pycache__`,
  `TestResults`, `test-results`, `playwright-report`, coverage) is cleared
  by the gate, which says what it removed. Anything else untracked fails
  the gate, as before.

### A pipeline that is not green

Only a pipeline that succeeded is a release (GRF-6006). A run that failed,
was cancelled or skipped, or waits for a click stalls the request at
`watching`, and its note links each such run and each failed job.

- **Two pipelines.** Where the repository releases with release-damnit,
  its push pipeline's release job writes a release commit (`chore:
  release ...`) on main. Graft then watches that commit's pipelines too;
  released means they succeeded. The log says `the release job wrote
  <sha>`.
- **Superseded.** A newer push to main often cancels the landed commit's
  pipeline. Graft then watches the newer release commit, or main's tip,
  and the log says `cancelled because main moved on`. A person retries
  only when a run was cancelled and main did not move.
- **Retry.** A retry reads the pipeline again. Green now (a person ran it
  again on the forge), the request is released. Still failing, the builder
  is given each failed job's log to fix forward, with its rounds back. A
  pipeline with no failed job (cancelled, waiting for a click) is run again
  on the forge first.

## State

The Postgres database is the only state: the requests, their logs, and
the files people sent. What matters beyond it is in Vantage, the tickets,
and on the forge, the commits and the pull requests. A
request's clones are removed when it ends. Captured context and the files
a person sent are dropped after `context_days`.
