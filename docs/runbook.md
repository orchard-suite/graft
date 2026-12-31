# Runbook

## Where it runs

As one or more copies of one pod, on one Postgres database (ORC-3002).
Every copy answers the ports; the copy that holds the lead runs the
shared host's line, the template tests, and the sweeps, and another
takes the lead within seconds when it stops, so a release rolls with no
downtime. With `GRAFT_SANDBOX=shared` each pod has three containers from
one image: the agent runtime's engine, `graft workspace`, and `graft`.
With `GRAFT_SANDBOX=agent-sandbox` or `kubernetes` it has `graft` alone,
and each agent session gets a sandbox Graft makes itself from the
estate's template, or a pod of its own (below).

The manifests live with the estate that runs it, not in this repository.
One Graft serves one program; a second program is a second Graft.

### Many copies, rolling releases

Graft keeps nothing on a local disk, so a pod needs no volume of its own
and any copy can stop at any time. Run it as a Deployment of two or more
copies that rolls with a surge:

```yaml
spec:
  replicas: 2
  strategy:
    type: RollingUpdate
    rollingUpdate: { maxUnavailable: 0, maxSurge: 1 }
  template:
    spec:
      terminationGracePeriodSeconds: 45
      containers:
      - name: graft
        # No volume for GRAFT_DATA_DIR: an emptyDir, or none.
        readinessProbe:
          httpGet: { path: /readyz, port: 8080 }
          periodSeconds: 2
          failureThreshold: 2
        livenessProbe:
          httpGet: { path: /healthz, port: 8080 }
          periodSeconds: 10
---
apiVersion: policy/v1
kind: PodDisruptionBudget
spec:
  minAvailable: 1
  selector: { matchLabels: { app: graft } }
```

- **Ready.** `/readyz` on any port answers 200 once every port is bound
  and while the database answers, and 503 with why otherwise. With
  `GRAFT_SANDBOX_SPARES`, a copy that does not lead also waits until its
  own spares stand ready, for up to three minutes, so a release never
  makes a person wait for a sandbox to start. Probe readiness here, never
  at `/healthz`, which answers while the process runs.
- **Stopping.** A stopping copy says it is not ready, answers what was
  sent to it for `GRAFT_DRAIN` (5s), and closes its ports; the leader
  leaves each conversation going for the next (GRF-1005). Keep the
  grace period past `GRAFT_DRAIN` and 30 seconds.
- **Every port behind a Service.** The page, the handle port, and the
  events port each reach any copy: the gate answers a sandbox's call on
  any copy, and the hub's events on any copy.
- **What a copy that stops loses.** Nothing a conversation needs. The
  calls in flight on it when its ports close fail, and the agent's
  client tries again. A conversation's runner lives in its sandbox;
  the next leader picks it up. One note lives in the leader's memory:
  that a conversation's last sandbox passed its memory ceiling, which
  its next sandbox's agent is told; a lead that moves before the next
  message forgets it.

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
- **The request desk's tables.** A Graft that ran the request desk kept
  its requests and what they held. The first start of a release that
  hosts alone drops those tables (ORC-0077 point 7). Going back is the
  release before, on a database restored from before the upgrade.
- **Tests.** `make check` needs Postgres. It starts a throwaway server
  from `initdb` and `postgres` on the path, `pg_config --bindir`, or
  `/usr/lib/postgresql/*/bin`, or uses `GRAFT_TEST_DATABASE_URL`.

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
`ghcr.io/orchard-suite/graft` (the toolchains, for building software). A
template that does no building names the runtime image. A pull request
runs `make check` too. A change to Markdown or `docs/` alone cuts no
release.

A release that stops reading a file in the shape an estate wrote it is a
`feat!`, and its `BREAKING CHANGE:` footer says, for each file that
changed shape, how to move it. The release's notes print the footer.

### Taking a new release

An estate takes a release only once it reads the estate's own files.
`graft check` runs Graft's own loader on the program file, the shelf, and
the templates, and opens nothing else: no database, no sandbox, no
sign-in. Run it from the release's own image, on the files the estate
would mount:

```sh
graft check -json -templates config/agents -shelf config/shelf config/program.yaml
```

`-templates` and `-shelf` read the folders where the estate keeps them,
in place of the mount paths the program file names. With
`GRAFT_VANTAGE_URL` and `GRAFT_VANTAGE_TOKEN` set, it reads the jobs a
member ships too; without them, a file that wires one is set aside, saying
so. It exits 0 when every file loads and 1 when Graft would not start
(`stops`) or would set a file aside (`aside`: each file's kind, name, file
name, and why, which says how to move it). It exits 2 when called wrong.

A deploy runs it from the release it would take and from the release it
runs, and holds the new release when it sets aside a file the running one
loads, naming each file. A file the running release already sets aside
does not hold a release. A release older than the check has none, so the
first check compares with nothing set aside.

Give the deploy its own key to the hub, at viewer: reading shipped jobs
needs nothing more, and Graft's own key can write. Without one, both
releases set aside every file that wires a shipped job alike, so a
release that breaks one of those files is never held.

## The program file

`GRAFT_PROGRAM_FILE` names it. The platform admin owns it. Graft reads
it once at start and refuses to start on a key it does not know. A key of
the request desk Graft no longer runs (`approvers`, `lanes`, `intake`,
`items`, `hours`, `incidents`, `notices`, `ticket`, `owner`, `runners`, a
repository's `entity`, `service`, `protected`, `owner`, `approvers`, or
`work`, and every limit but `tokens` and `ceiling`) is refused with what
took its place.

```yaml
program: acme
forge:
  kind: gitlab            # github or gitlab
  url: https://gitlab.example.com     # required for gitlab; github defaults to https://github.com
  owners: [acme]          # the estate's own at the forge, a GitHub organization or a GitLab group: a conversation that forges as its person reaches every repository under them, and the forge decides what that person may do in each (GRF-2016)
  withheld: [acme/vault, "acme/lz-*"]  # repositories, or groups under an owner, that a sandbox reads and none changes, whoever asks: a fetch is lent, a push is refused; a star at the end withholds every name that starts so, those made later too
committer:
  name: Graft             # the default, on a job's commits
  email: graft@example.com          # required: the address on a job's commits; a person's conversation commits as its person (GRF-2016)
admins:                   # who runs Graft's page and reads the whole program (GRF-2011), as the hub's grants on a person
- { path: teams, values: [platform] }
repositories:             # the repositories a template may name, lent with the forge's own token; a person's conversation reaches these too
- path: acme/api          # as the forge names it
- path: acme/web
limits:
  tokens: 10000000        # tokens of every kind one session may spend on models with no price in the catalog; ten million when left out
  ceiling: { memory: 1Gi, cpu: "1" }   # a conversation's sandbox on a template that names no ceiling; left out, 1Gi and one core
templates: agents         # the folder of agent templates, one file each, beside this file when relative (GRF-5009)
shelf: shelf              # the folder of shelf tools, one file each, that templates and a person's packs name by name and level (ORC-1023, ORC-0080)
ships: [vantage]          # the members whose shipped jobs and shelf tools the folders wire (ORC-0060 point 5); read from GRAFT_VANTAGE_URL at start
judges: [gpt-5]           # models of other makers the model gateway serves on Claude's wire, which a judge (judge: true) may run on (GRF-4001 point 4)
models:
  blueprint: llm_model     # the catalog blueprint whose entities are the models, keyed by the id a caller sends (GRF-6007)
images:
  blueprint: container_image   # the catalog blueprint whose entities are the images, keyed registry/repository:tag (GRF-5009)
prices:                   # list prices a sandbox's cost is read from (GRF-6007); left out, it is unknown, never zero
  sandbox:                # US dollars per hour a sandbox runs
    hour: 0.12            # every template's sandbox
    templates:            # a template's own, where its size differs; each must be a template in the folder
      brief-writer: 0.48
live:
  packs_as: brief-writer  # the template whose agent identity a live session's pack tools act through (GRF-2017); left out, a live session holds no pack tools
tenants:                  # the sign-in provider's other tenants a shelf tool may reach, by the name it gives in `tenant` (A tool in another tenant, below)
  old:
    id: 00000000-0000-0000-0000-0000000000aa
    identities:           # the agent identity there of each template that may hold its tools
      brief-writer: 00000000-0000-0000-0000-0000000000bb
```

### Agent templates

Each file in the program file's `templates` folder is one agent template
(GRF-5009). A template is the agent, and there are no kinds of run
(ORC-0077 point 10): a person picks a template in the hub, and any item
they hand an agent enters at build, as a conversation on that template
whose first message is the item. Graft reads the folder at start. A file
it cannot parse (a key it does not know, a tool written out in full), one
that names a tool or a level the shelf lacks, the second file of one
name, a template that does not fit the program, and one whose agent
cannot sign in are set aside: Graft starts and runs the rest, logs each at start as `agent
template set aside`, and says why on its catalog entry, in `problem`
(GRF-6009). A key that named a kind of run (`discipline`, `offered`,
`handed_by`, `proof`, `runs: item`, `runs_per_person`, `waits`) is
refused with why.

```yaml
name: brief-writer          # the template's slug, and its agent's name in the hub
version: 3                  # raise it with each change; a new version is tested again
owner: lead@example.com     # who answers for it
identity: 00000000-0000-0000-0000-000000000001   # its agent's own identity at the sign-in provider, for a tool that acts as the person
image: registry.example.com/agents/brief-writer:1.4.0   # the engine image its runs start from, built from a pack on Graft's base; left out, the estate's own
model: claude-sonnet-5-5
instructions: |
  Write a one-page brief from the files and notes on the item.
budget: { run: 4, window: 200, per: 7d }   # US dollars: one test task, and the window the page shows its spend in; a job's install sets its own in the hub (GRF-5015)
lives: 2h                   # how long one test task may work
reach: [registry.npmjs.org] # hosts its sandbox reaches besides Graft; none gets a credential
ceiling: { memory: 1Gi, cpu: "1" }   # the most a conversation's sandbox on it may use; a part left out is limits.ceiling's, else 1Gi and one core. It takes the place of the limits its SandboxTemplate sets, so a template whose sandbox needs more, such as one that builds, names it here. A sandbox's folders kept in memory count against it. Past its memory a command the agent runs is killed first; if the agent is killed too, the person reads why, and its next sandbox's agent is told first (ORC-0077 point 15). A template never raises its base's
sandbox: graft-mail         # with agent-sandbox: the estate's SandboxTemplate its tests start from; left out, GRAFT_SANDBOX_TEMPLATE (GRF-6010)
systems: read               # its conversations change no repository, cluster, or cloud: each such tool a person's pack holds is held at its highest level that changes nothing, and left off when it has none (ORC-0080); leave it out for a template that builds
repositories: [acme/web]    # the program's repositories its conversations may fetch and push through the forge door, and land in; none, and it is lent no forge
plugins: [{ repository: acme/handbook, ref: released }]     # plugins its conversations load that only some people may read: each is fetched as the conversation starts, as its person at the forge; ref left out is the default branch
tools: { files: read, mail: send }   # tools from the shelf, each by its name and a level (ORC-1023); a template writes no tool out
risks: { strangers: false, private: true, acts: true }   # with strangers and private data, a tool that sends out must wait, so only a live template may hold one
release: [{ values: [lead@example.com] }]                   # who a version serves until its tests pass
tests:
- task: Write a brief for a customer called Example Ltd that buys widgets.
  expect: [Example Ltd, widgets]
```

A conversation and a test on a template run in its own `sandbox` and
`image` (The shared host, in `docs/architecture.md`). A template that
names no `image` runs on the estate's own, `GRAFT_SANDBOX_IMAGE`: name
one only for layers of your own, built on Graft's base. On an image
other than Graft's own, the engine still runs this Graft's binary,
copied in from Graft's image. Its model, instructions,
served tools, repositories, and ceiling are what every conversation on
it holds.

#### Layers: a template on a base

A template stacks five layers, lowest first (ORC-0075): Graft, the
estate, the domain, the program, and the person. Graft's layer is its
image and its own brief to the agent. Each layer above it is a template
file in the same folder: a **base** (`base: true`) is only built on,
never offered, tested, or run, and a template names the one base it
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
  Globex's rules bind every conversation: no customer data leaves the estate.
budget: { run: 10, window: 400, per: 7d }
lives: 4h
reach: [mirror.globex.example.com]
risks: { private: true }
---
# engineering.yaml: the domain, on the estate
name: engineering
base: true
extends: globex
version: 5
owner: lead@example.com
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
repositories: [acme/api, acme/web]
budget: { run: 6 }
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
the line that loosens, a template that raises a budget or how long a
test task lives, or names one of its base's tools again at a higher
level on the shelf. Naming a base's tool again at a lower level narrows
it. A base that does not load,
a base that is missing, a chain that comes back to itself, and a
template that extends one that runs set aside every template on them.

### Wiring a shipped job

A member the program file names in `ships` ships jobs and the shelf
tools they name (ORC-0060 point 5). Graft reads Vantage's at
`GET /api/v1/jobs/shipped` with its own token at start, trying for half a
minute, and logs `shipped jobs read` or `shipped jobs unread`. Each runs
only where a file of the estate wires it:

```yaml
# shelf/hub.yaml: how the shipped tool hub is served
wires: vantage/hub
authority: hub
serve: { url: VANTAGE_HUB_URL, token: VANTAGE_HUB_TOKEN }
levels:                   # optional: each level's scopes, by the shipped level's name
  - { name: work, scopes: [api://hub/access] }
```

```yaml
# agents/triage.yaml: who runs the shipped job triage, on what, for how much
wires: vantage/triage
name: triage
version: 1                # the wiring's own; the job's version is the shipped one plus this
owner: lead@example.com
model: claude-sonnet-5-5  # only where the shipped job names none
budget: { run: 1, window: 40, per: 7d }   # no more than the shipped job's
instructions: |           # added after the shipped job's
  Requests here come from the shop floor.
```

A wiring may also set `identity`, `image`, `sandbox`, `ceiling`,
`lives` (no longer than the job's), `reach`, `release`, and `tests`
(added to the job's). It may not set `runs`, `tools`, `risks`, `fits`,
`settings`, `work`, `fence`, `after`, `judge`, or anything else the job owns. An
estate's own tool with the id of a shipped one is set aside: wire it
instead. A template's catalog entry names the shipped job it stands on,
as `vantage/triage@3`. Every five minutes Graft reads what Vantage ships
again, and stops when it changed, so its next start loads the new jobs.

A template's catalog entry names each base it stands on, as
`name@version`. Its reach names each base by name alone, and holds
what the base adds to its hosts, tools, and the rest. So a base's new
version vets again every template on it only when it changes what they
reach: a base that only moves its image or its words vets none of them
again (GRF-5016).

- **A served tool** (GRF-2012). Every shelf tool but a `hub_only` one
  names `serve: { url: ORRERY_MCP_URL }` (a machine tool names it to be
  held by a workspace job), and a plain
  client in a sandbox reaches it at the address that variable holds, as it would
  reach the product. Name `token:` too when the client needs a key to
  send: it gets the session's secret, which reaches nothing but Graft.
  The names are upper case, once across each template that names the
  tool, and never
  `ANTHROPIC_`, `AZURE_`, `CLAUDE_`, `GIT_`, `GRAFT_`, `IDENTITY_`,
  `HOME`, `KUBECONFIG`, `PATH`, `REQUESTS_CA_BUNDLE`, `SHELL`, or `USER`. The session's Claude Code reaches every served tool as an
  MCP server named for the tool, under the session's secret: a tool
  whose product is one MCP server names `mcp: true`, its endpoint alone
  in its levels' `paths`, and the server's tools each level may call in
  its `tools` ("An MCP server on the shelf", below), and Claude Code
  reaches that server through the gate; any other tool is an MCP server the gate runs, at
  `/mcp/<tool>` on the handle port, whose one tool, `call`, makes one
  call under the tool's paths. A `hub_only` tool belongs to live
  templates alone, and a live template holds every tool unserved, since
  it has no sandbox. A machine tool belongs to live templates and
  workspace jobs (below). A conversation's tool
  in `waits_for` holds each act for its person's Send on the hub's card
  (GRF-2014); a job may not serve one.
- **A live card** (ORC-0085). A served tool whose calls take a while
  names `card`, and each call in a conversation shows on a card in the
  chat while it runs, in place of its plain row:

  ```yaml
  card:
    label: Ask Beacon          # the tool, as a person says it
    title: body.intent         # the input the card leads with
    shows: body.query          # the input shown as code
    as: sql                    # sql, json, or text
    limit: 2m                  # the product's own limit on one call, under the tool's timeout
    product: Beacon            # the product, as a person says it
    rows:                      # where an answer holds its rows
      columns: columns
      rows: rows
      more: hasMore
  ```

  `title` and `shows` are paths into the call's input: for a tool the
  gate runs as `call`, its `method`, `path`, `query`, and `body`; for an
  MCP server, the tool's arguments. The card's timer runs to the
  tool's `timeout` ("How long a call may take", below), with a mark at
  `limit`. A product tells its steps
  as it works one of two ways. A plain product, asked with an `Accept`
  that names `text/event-stream`, answers as an event stream: `event:
  progress` frames, each a step, then one `event: answer` whose data is
  `{"status": 200, "body": <the answer>}`, which the agent reads as if
  the product had answered plainly. An MCP server sends
  `notifications/progress` on its streamed answer, the step's details
  under `_meta["orchard/step"]`. A step is
  `{"message", "progress", "total", "tone", "rows", "masked", "preview"}`:
  one line of words, how far along, `ok`, `warn`, or `fail`, the rows so
  far, the columns it masked, and `{"columns", "rows"}` of the first
  rows; all but the message may be left out. The gate tells the hub the
  call began and each step, keyed by the id Claude Code gives the call,
  at most 50 steps a call. Once a plain product answered, the gate
  reads the answer at the paths `rows` names (its column names, its rows
  as lists of cells or as objects by column, and whether the product
  holds more) and tells the hub every row once, at most 10,000, so the
  card shows them all and a person can download or save them; a tool
  that names no `rows` shows the rows its steps preview. A tool with no
  card sends nothing new.
- **A cluster** (GRF-2009 point 3). A tool that acts as the person on a
  Kubernetes API server names `serve: { kubeconfig: <context> }` in
  place of `url`: the sandbox's kubeconfig (`KUBECONFIG`, written
  outside the conversation's kept folder) has that context, pointed at
  the tool's address on the gate, so `kubectl` works as on a laptop.
  kubectl sends no token without TLS, so the gate knows its calls by the
  sandbox's bound address, and lends each the person's pass for the
  product's audience in `scopes`. A product no public authority signs,
  such as a cluster's own API server, names it in `ca` (PEM), trusted
  for that tool's calls alone. An exec, attach, or port-forward is lent
  as a change, so a tool that only reads makes none.

  ```yaml
  # shelf/kubernetes.yaml
  id: kubernetes
  description: The cluster, as the person.
  authority: person
  product: https://cluster.example.com
  ca: |
    -----BEGIN CERTIFICATE-----
    ...
  serve: { kubeconfig: example-prod }
  levels:
    - name: use
      description: Every kubectl verb, as the person's own role allows.
      scopes: [00000000-0000-0000-0000-000000000000/user.read]
      paths: [/]
      changes: true
  ```
- **A cloud** (GRF-2009 point 3). A tool that acts as the person on
  Azure Resource Manager names `serve: { azure: <cloud> }` in place of
  `url`, and its product is the cloud's Resource Manager over https.
  The runner writes the conversation's Azure configuration
  (`AZURE_CONFIG_DIR`, outside its kept folder): a cloud of that name,
  the first one current, whose Resource Manager is the tool's product, at
  its own address: https, with no port or path. Its calls there are
  carried to the gate, so a full address works in `az rest --url`, and
  the address of a next page or a long operation is followed as on a
  laptop. Its managed identity is the gate's (`IDENTITY_ENDPOINT`
  at `/identity` on the handle port, `IDENTITY_HEADER` the session's
  secret), so the agent signs in once with `az login --identity`, as
  its instructions say, and then `az` works as on a laptop. The
  identity answers a stand-in: a token shaped as Entra's that carries
  the session's secret in place of a signature, worth nothing past the
  gate. The gate knows the session by it and lends each call the
  person's pass for `scopes`, held to the level: a level with no
  `calls` reads, by GET alone, so `az group list` works and `az group
  create` is refused. A refusal answers in Resource Manager's error
  shape, code `GateRefused`, since `az` shows no other: the agent reads
  why, not a bare "Forbidden". The Azure command line sends a token only over
  TLS, so the handle port answers TLS beside plain HTTP on the same
  port, with a certificate of the gate's own for the handle's host
  (`GRAFT_HANDLE_URL`) and one for each host a tool serves, made once
  and kept sealed, so it needs `GRAFT_SEAL`; the sandbox trusts them
  beside the system's roots (`REQUESTS_CA_BUNDLE`), and they sign nothing
  else. The runner puts its own `az` before the image's, on `PATH`, so any
  image that holds an `az` works. A Graft whose
  shelf serves a cloud and that cannot answer TLS refuses to start.

  ```yaml
  # shelf/azure.yaml
  id: azure
  description: The estate's Azure subscriptions, as the person.
  authority: person
  product: https://management.azure.com
  serve: { azure: example }
  levels:
    - name: read
      description: Reads what the person's Azure roles let them read.
      scopes: [https://management.azure.com/user_impersonation]
      paths: [/]
    - name: use
      description: Changes it too, as the person's Azure roles allow.
      changes: true
  ```
- **A cloud's Microsoft Graph.** A tool of its own on the same cloud
  names `serve: { azure: <cloud>, endpoint: graph }`, with Graph's
  address as its product, so `az ad` and `az rest` read the directory
  and Intune as the person. `scopes` lists what the pass may ask Graph
  for; the person's own directory roles still bound it. Each scope is
  granted to the template's agent identity at the sign-in provider
  first; one that is not is refused with why, and the pass is asked for
  all of a level's scopes at once, so one missing refuses the level.
  Entra blocks some Graph scopes for an agent identity, such as
  `Group.ReadWrite.All`. Graph takes some reads as a POST: name each in
  `calls`. A session that holds a Graph tool and not the cloud's Resource
  Manager is held without it, since `az` signs in there first.

  ```yaml
  # shelf/graph.yaml
  id: graph
  description: The directory and Intune, as the person, through az.
  authority: person
  product: https://graph.microsoft.com
  serve: { azure: example, endpoint: graph }
  levels:
    - name: read
      description: Reads what the person's directory roles let them read.
      scopes:
        - https://graph.microsoft.com/Directory.Read.All
        - https://graph.microsoft.com/Group.Read.All
        - https://graph.microsoft.com/DeviceManagementApps.Read.All
        - https://graph.microsoft.com/DeviceManagementConfiguration.Read.All
        - https://graph.microsoft.com/DeviceManagementManagedDevices.Read.All
        - https://graph.microsoft.com/DeviceManagementServiceConfig.Read.All
      paths: [/v1.0/, /beta/]
    - name: use
      description: Changes Intune's configuration too, as those roles allow.
      scopes:
        - https://graph.microsoft.com/Directory.Read.All
        - https://graph.microsoft.com/Group.Read.All
        - https://graph.microsoft.com/DeviceManagementApps.Read.All
        - https://graph.microsoft.com/DeviceManagementConfiguration.ReadWrite.All
        - https://graph.microsoft.com/DeviceManagementManagedDevices.Read.All
        - https://graph.microsoft.com/DeviceManagementServiceConfig.Read.All
      changes: true
  ```
- **A tool in another tenant** (GRF-2009 point 7). An estate may keep
  systems in a second tenant of its sign-in provider. A tool that acts as
  the person there names it in `tenant`, by a name the program file's
  `tenants` gives, and is otherwise written as any other. A person still
  signs in once, at home: their one grant makes the pass there too. An
  agent identity gets passes only in the tenant it was made in, so each
  template that holds such a tool has one of its own there, in
  `tenants.<name>.identities`; a template with none is held without the
  tool. A cloud there is reached beside the home one, by the same `az`:
  the agent signs in to it as well with `az login --identity --client-id
  <name>`, and picks a tenant by its subscription.

  With Microsoft Entra, once: make the blueprint and the sign-in client
  multi-tenant (`AzureADMultipleOrgs`), make a principal for each in the
  other tenant, and make the template's agent identity there under the
  blueprint. Then grant there, as its admin, the sign-in client the
  blueprint's scope with `openid`, `profile`, and `offline_access`, and
  the agent identity the scopes its tools name. Grant each for one person
  (`consentType: Principal`), and the provider refuses the agent a pass
  for anyone else, whoever holds the tool. A refusal there names the
  tenant and the person, and never costs them their grant at home. To
  take the tenant away, drop its tools and its entry, and delete the
  three principals there.

  ```yaml
  # shelf/azure-old.yaml
  id: azure-old
  description: The old tenant's Azure subscriptions, as the person, read only.
  authority: person
  product: https://management.azure.com
  tenant: old
  serve: { azure: example }
  levels:
    - name: read
      description: Reads what the person's Azure roles there let them read.
      scopes: [https://management.azure.com/user_impersonation]
      paths: [/]
      calls: [POST /providers/Microsoft.ResourceGraph/resources]
  ```
- **A second forge** (GRF-2016). The program file names one forge, and an
  estate may keep repositories on another. Where that forge takes a
  token of the estate's own sign-in provider, as Azure DevOps takes
  Entra's, a tool that acts as the person on it names `serve: { git:
  [<address>, ...] }`: each address its repositories are cloned from, on
  the product's own host, ending in `/`, inside the tool's `paths`. Git
  in the conversation reads each as the tool's address on the gate, so a
  repository is cloned by its usual address, and the gate lends each
  fetch and push the person's pass for `scopes`. They sign in nowhere
  new. A level that names no `changes` is lent the fetch alone, and a
  push is refused with why; a template with `systems: read` holds the
  tool at such a level. The forge's API is the same tool, as an MCP
  server the gate runs, so an agent opens a pull request with it. Name
  every form an address is copied in, such as the one with the
  organization's name before the host, since git matches it as text.
  `paths` holds the tool to the estate's own organization.

  ```yaml
  # shelf/azure-devops.yaml
  id: azure-devops
  description: The organization's Azure DevOps repositories, as the person.
  authority: person
  product: https://dev.azure.com
  serve: { git: [https://dev.azure.com/acme/, https://acme@dev.azure.com/acme/] }
  levels:
    - name: read
      description: Reads every repository the person may open.
      scopes: [499b84ac-1321-427f-aa17-267ca6975798/vso.code]
      paths: [/acme/]
    - name: use
      description: Pushes to them too, and opens pull requests.
      scopes: [499b84ac-1321-427f-aa17-267ca6975798/vso.code_write]
      changes: true
  ```
- **What an estate gates before it names a host.** A command line in a
  sandbox reaches a host only as a shelf tool names it: a cluster by
  `kubeconfig`, a cloud by `azure`, the program's forge by `authority:
  forge`, a second one by `git`.
  Every other host it calls gets no credential, and a sandbox with no
  route out reaches none. Before an estate names one, it makes sure:
  1. The product judges each person itself: the cluster's role
     bindings, the cloud's role assignments, the forge's branch rules.
     The pass is the person's, so what they may do there is all the
     agent may do, and Graft decides nothing for them.
  2. The agent identity of each template that holds the tool is
     granted, at the sign-in provider, the one scope the tool's levels
     name, for every person (admin consent), and no other. A template
     whose identity lacks it is refused with why.
  3. The tool's lowest level only reads, and a level that changes says
     `changes: true`, so a template that does not declare it acts is
     never given it.
  4. A product no public authority signs names its own in `ca`.
- **The forge, as the person** (GRF-2016). A tool with `authority:
  forge` names no product, scopes, paths, or calls, and `serve: {}`: git
  in the conversation fetches every repository under the program's
  `forge.owners`, and every one it lists, with its person's own sign-in
  at the forge. A level with `changes: true` pushes too, to every one but
  those in `forge.withheld`. Name both levels, so a template with
  `systems: read` holds the first. The person signs in once at `/api/forge/connect` on
  Graft's page, which the gate's refusal links; set
  `GRAFT_FORGE_CLIENT_ID` and `GRAFT_FORGE_CLIENT_SECRET_FILE`. A job
  never holds one.
  ```yaml
  # shelf/forge.yaml
  id: forge
  description: The estate's repositories, through git, as you.
  authority: forge
  serve: {}
  levels:
    - { name: read, description: Reads them. }
    - { name: use, changes: true, description: Changes them too. }
  ```
- **The forge's command line.** At a GitLab, `glab` works in the same
  conversation, where its sandbox's image holds it: Graft sets
  `GITLAB_HOST`, `GITLAB_API_HOST`, `API_PROTOCOL`, and `GITLAB_TOKEN` to
  the gate, and the gate lends a call as the person. A script that sets
  `GITLAB_HOST` to the forge's own host, as a laptop needs, still calls
  the gate. It lends a list: projects, their code,
  pipelines, jobs and logs, merge requests, issues, and releases to read,
  and, at a level that changes, opening or editing a merge request and
  retrying or cancelling a pipeline or a job. It never lends a CI
  variable, a token, a key, a hook, a runner, a setting, a merge, or a
  new pipeline. It needs the `api` scope (The forge credential, below).
- **The public web** (GRF-2015). A tool with `authority: public` names
  no product, scopes, paths, or calls, and `serve: {}`: the gate fetches
  a page for the conversation by GET, with no credential, from a public
  address on port 80 or 443, and only an address the conversation holds
  from outside its agent: its person's words, a web search the model
  ran, or a link on a page it fetched. Claude Code reaches it as an MCP
  server whose one tool is `fetch`, and its own `WebFetch` is denied. A
  template that names one declares `strangers`; a held one raises it,
  so a tool that sends out waits in a conversation and is left off a job.
- **What a job says to the hub.** A job may name `fits` (the kinds of
  space it may be installed in: `personal`, `team`, `program`,
  `program:<key>`, `scope:<key>`, `workspace:<slug>`), `settings` (what
  each person picks, as `- { name: times, choices: [morning 07:00, end
  of day 17:00] }`), `work: each` (run at every time picked), and
  `fence: own` on a personal job (its runs write only in its person's
  own space, and its agent's words reach only its person; the template
  needs a tool that calls the hub as its person), and `after: <job>` on a
  personal job (the personal job of the same person it starts after: at
  a time its person picked, the hub waits for their run of that job at
  the time of the same name to end; Graft sets aside a job after one no
  template here runs). Graft writes them on
  the template's catalog entry; the hub that holds the installs reads
  and enforces them (VAN-2024).
- **A job** (`runs: workspace` or `runs: personal`, GRF-5010) is a
  template an admin installs into a workspace in Vantage; the install
  says who it runs for. The hub fires each run as a conversation on the
  shared host (ORC-0077 point 1), whose read-back names the install. A
  workspace job has no tool that acts as the person. The install's model
  wins over `model`. A job may name `model: strongest`: each run takes
  the model its install answers, and the hub answers an install on the
  word with the model its estate names strongest in its job settings. A
  job's tests run on that model too, and a run or a test with no model to
  answer the word does not start, and says why.
- **A live template** (`runs: live`, ORC-0063) is tools for the hub's
  own agent to call for a person who is there. It names `covers`,
  `tools`, each a shelf tool that acts as the person or a machine tool,
  `identity` when a tool acts as the person, `risks`, `waits_for`, and `fits`, and
  nothing else: no `image`, `model`, `instructions`, `budget`, `lives`,
  `reach`, `repositories`, `tests`, `release`, `settings`, `work`, or
  `fence`, and no tool with `authority: hub`. It needs no agent token.
  The hub opens a session for each person (`GRAFT_LIVE_SENDER` and
  `GRAFT_EVENTS_TOKEN_DIR`, required once a template runs live). A new
  version waits for its own yes at the hub, and the version approved
  before it serves meanwhile, from the copy Graft keeps. A session keeps
  the version it opened on; one whose copy Graft does not hold is refused
  its calls until the hub opens it again. A machine tool on the shelf names the hub `action` it calls and
  its `inputs`. One that also names `serve` may be held by a workspace
  job too (below); a live template holds it unserved.

  `covers` says whose tools it names (ORC-0067). `covers: workspace` is
  a system a team uses: an admin installs it into a workspace in
  Vantage, and it serves the people that install names. `covers:
  personal` is one person's own things: an admin switches it on in
  Vantage for the whole organization, at one version, and it serves
  everyone with no install; it names no `fits`. After a new version of a
  personal template loads, the version switched on goes on serving until
  the admin switches the new one on, for everyone or for the people they
  try it with first: the hub names the version for each person.

  A tool that acts as the person reads under its level's `paths`. Past a
  read, it makes any call under them when its level says `changes:
  true`, or only the calls its level names in `calls`: each a method and a path, where `*` stands
  for one part of the path. Name the calls wherever the product puts a
  call that reaches other people under the same path as one that does
  not. A call named there may be a read the product takes as a POST, on
  a tool that changes nothing.

  Mail and calendar on Microsoft Graph, as one personal template: mail
  is read and searched, a draft is written and never sent, the calendar
  is read, a meeting and its transcripts are read, a free time is found,
  and an invite waits for the person's Send. Mail's `draft` level holds
  its `read` level and cannot send; the invite is a tool of its own,
  since every act of a tool in `waits_for` waits. The template's agent
  identity needs these delegated scopes, consented by the tenant's
  admin; a transcript is read only once the tenant's admin allows Graph
  to reach transcripts. A live session lists each tool's product host
  and whether it changes anything, so the hub finds its reads by them.
  Each `---` part is its own file.

  ```yaml
  # shelf/mail.yaml
  id: mail
  description: Your mail.
  authority: person
  product: https://graph.microsoft.com
  undo: true
  serve: { url: MAIL_URL }
  levels:
  - name: read
    description: Reads and searches it. Send $search, $filter, $select, and $top in query.
    scopes: [Mail.Read]
    paths: [/v1.0/me/messages, /v1.0/me/mailFolders]
  - name: draft
    description: Writes a draft in your mailbox, new or as a reply. It cannot send; you send it from your mail.
    scopes: [Mail.ReadWrite]
    changes: true
    calls:
    - POST /v1.0/me/messages
    - PATCH /v1.0/me/messages/*
    - POST /v1.0/me/messages/*/createReply
    - POST /v1.0/me/messages/*/createReplyAll
    - POST /v1.0/me/messages/*/createForward
  ---
  # shelf/calendar.yaml
  id: calendar
  description: Your calendar.
  authority: person
  product: https://graph.microsoft.com
  serve: { url: CALENDAR_URL }
  levels:
  - name: read
    description: Reads it. Send startDateTime and endDateTime in query to /v1.0/me/calendarView.
    scopes: [Calendars.Read]
    paths: [/v1.0/me/calendarView, /v1.0/me/events, /v1.0/me/calendars]
  - name: free-time
    description: Finds a time that is free for you and the people you name. It changes nothing.
    scopes: [Calendars.Read.Shared]
    paths: [/v1.0/me/findMeetingTimes, /v1.0/me/calendar/getSchedule]
    calls: [POST /v1.0/me/findMeetingTimes, POST /v1.0/me/calendar/getSchedule]
  ---
  # shelf/meetings.yaml
  id: meetings
  description: Reads your online meetings and their transcripts. Find a meeting by its join link with $filter JoinWebUrl eq '<link>' in query to /v1.0/me/onlineMeetings, then list /v1.0/me/onlineMeetings/{id}/transcripts and read one's content.
  authority: person
  product: https://graph.microsoft.com
  serve: { url: MEETINGS_URL }
  levels:
  - name: read
    scopes: [OnlineMeetings.Read, OnlineMeetingTranscript.Read.All]
    paths: [/v1.0/me/onlineMeetings]
  ---
  # shelf/invite.yaml
  id: invite
  description: Puts a meeting on your calendar and invites the people you name. It waits for your Send.
  authority: person
  product: https://graph.microsoft.com
  serve: { url: INVITE_URL }
  levels:
  - name: send
    scopes: [Calendars.ReadWrite]
    paths: [/v1.0/me/events]
    changes: true
    sends_out: true
    calls: [POST /v1.0/me/events]
  ---
  # agents/mail.yaml
  name: mail
  version: 1
  owner: lead@example.com
  runs: live
  covers: personal
  identity: 00000000-0000-0000-0000-000000000002
  tools: { mail: draft, calendar: free-time, meetings: read, invite: send }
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
  person's organization; no agent widens who reads a file. The hub calls
  these tools by their names, so the shelf keeps them.

  ```yaml
  # shelf/read.yaml
  id: read
  description: Finds and reads your files. Search with /v1.0/me/drive/root/search(q='words'). A file's content is /v1.0/me/drive/items/{id}/content, with save to take the file and format=pdf in query for a PDF copy. Its versions are /v1.0/me/drive/items/{id}/versions.
  authority: person
  product: https://graph.microsoft.com
  serve: { url: FILES_URL }
  levels:
  - { name: use, scopes: [Files.Read.All], paths: [/v1.0/me/drive, /v1.0/drives] }
  ---
  # shelf/save.yaml
  id: save
  description: Saves a file to your store with file. Over a file, send the eTag you read as stamp, at /v1.0/me/drive/items/{id}/content; a new file goes to /v1.0/me/drive/items/{folder-id}:/{name}:/content. A save keeps the file's label, and the version before it stays in its history.
  authority: person
  product: https://graph.microsoft.com
  undo: true
  serve: { url: SAVE_URL }
  levels:
  - name: use
    scopes: [Files.ReadWrite]
    paths: [/v1.0/me/drive/items]
    changes: true
    calls:
    - PUT /v1.0/me/drive/items/*/content
    - PUT /v1.0/me/drive/items/*/*/content
  ---
  # shelf/cells.yaml
  id: cells
  description: Changes cells and formulas in a workbook, also while it is open, at /v1.0/me/drive/items/{id}/workbook/worksheets/{name}/range(address='A1:B2') with values or formulas in body.
  authority: person
  product: https://graph.microsoft.com
  undo: true
  serve: { url: CELLS_URL }
  levels:
  - { name: use, scopes: [Files.ReadWrite], paths: [/v1.0/me/drive/items], changes: true, calls: [PATCH /v1.0/me/drive/items/*/workbook/worksheets/*/*] }
  ---
  # shelf/restore.yaml
  id: restore
  description: Puts a file back to one of its versions, which undoes a change. The version it had stays in its history.
  authority: person
  product: https://graph.microsoft.com
  undo: true
  serve: { url: RESTORE_URL }
  levels:
  - { name: use, scopes: [Files.ReadWrite], paths: [/v1.0/me/drive/items], changes: true, calls: [POST /v1.0/me/drive/items/*/versions/*/restoreVersion] }
  ---
  # shelf/preview.yaml
  id: preview
  description: A link that shows a file in the person's browser, fresh each time.
  authority: person
  product: https://graph.microsoft.com
  hub_only: true
  levels:
  - { name: use, scopes: [Files.Read.All], paths: [/v1.0/me/drive/items], calls: [POST /v1.0/me/drive/items/*/preview] }
  ---
  # shelf/share.yaml
  id: share
  description: A view link anyone in the person's organization opens a file with, for a file the hub made to share.
  authority: person
  product: https://graph.microsoft.com
  hub_only: true
  levels:
  - { name: use, scopes: [Files.ReadWrite], paths: [/v1.0/me/drive/items], changes: true, calls: [POST /v1.0/me/drive/items/*/createLink] }
  ---
  # agents/files.yaml
  name: files
  version: 1
  owner: lead@example.com
  runs: live
  covers: personal
  identity: 00000000-0000-0000-0000-000000000002
  tools: { read: use, save: use, cells: use, restore: use, preview: use, share: use }
  risks: { strangers: true, private: true, acts: true }
  ```

  Chat on Microsoft Graph, as one personal template: the person's chats
  and their teams' channels are read, and a message waits for their
  Send.

  ```yaml
  # shelf/chat.yaml
  id: chat
  description: Reads your chats and your teams' channels. Your chats are /v1.0/me/chats, a chat's messages /v1.0/chats/{id}/messages, your teams /v1.0/me/joinedTeams, and a channel's messages /v1.0/teams/{team}/channels/{channel}/messages.
  authority: person
  product: https://graph.microsoft.com
  serve: { url: CHAT_URL }
  levels:
  - name: read
    scopes: [Chat.Read, ChannelMessage.Read.All, Team.ReadBasic.All, Channel.ReadBasic.All]
    paths: [/v1.0/me/chats, /v1.0/chats, /v1.0/me/joinedTeams, /v1.0/teams]
  ---
  # shelf/chat-post.yaml
  id: chat-post
  description: Posts a message in a chat or a channel, or replies in a thread. It waits for your Send.
  authority: person
  product: https://graph.microsoft.com
  serve: { url: CHAT_POST_URL }
  levels:
  - name: send
    scopes: [ChatMessage.Send, ChannelMessage.Send]
    paths: [/v1.0/chats, /v1.0/teams]
    changes: true
    sends_out: true
    calls:
    - POST /v1.0/chats/*/messages
    - POST /v1.0/teams/*/channels/*/messages
    - POST /v1.0/teams/*/channels/*/messages/*/replies
  ---
  # agents/chat.yaml
  name: chat
  version: 1
  owner: lead@example.com
  runs: live
  covers: personal
  identity: 00000000-0000-0000-0000-000000000002
  tools: { chat: read, chat-post: send }
  risks: { strangers: true, private: true, acts: true }
  waits_for: [chat-post]
  ```

  Orrery's catalog, as one personal template: what exists, where it
  runs, who owns it, and its health, read as the person through
  Orrery's agent door, `/mcp` on its machine port. Orrery takes the
  issuer's access token with the scope its `AUTH_API_SCOPE` names,
  decides what the person sees, and records the caller as the
  person's agent. The template's identity needs that scope, consented
  by the tenant's admin. Being part of the suite earns Orrery this
  sample and nothing else: an estate copies it into its own shelf and
  templates folders with its own product address and identity. The
  same shelf tool serves a conversation that names it at `use`.

  ```yaml
  # shelf/orrery.yaml
  id: orrery
  description: The estate's catalog in Orrery, as you. POST /mcp a JSON-RPC body; tools/list names Orrery's tools, and tools/call runs one, such as search_entities or get_entity.
  authority: person
  product: https://orrery-machine.example.com
  mcp: true
  serve: { url: ORRERY_MCP_URL }
  levels:
  - name: read
    scopes: [api://00000000-0000-0000-0000-000000000003/access_as_user]
    paths: [/mcp]
    tools: [who_am_i, modelling_guide, describe_model, estate_summary,
      search_entities, run_query, get_entity, traverse, get_status,
      get_changes, get_scorecard, list_findings, list_actions,
      get_action_run, list_tools, get_load, get_budgets, get_ground,
      get_map, get_model_definition, get_report, check_report_layout,
      list_datasets, open_link]
  - name: use
    description: It changes the catalog too as your own access allows.
    tools: [run_action, propose_changes, withdraw_run, call_tool, set_budgets, edit_model,
      delete_from_model, rename_blueprint, fold_blueprint, merge_entities]
    changes: true
  ---
  # agents/orrery.yaml
  name: orrery
  version: 1
  owner: lead@example.com
  runs: live
  covers: personal
  identity: 00000000-0000-0000-0000-000000000002
  tools: { orrery: read }
  risks: { strangers: true, private: true, acts: false }
  ```
- **A workspace job that works the hub's items** (GRF-5012) names a
  shelf tool with `authority: hub`, whose levels name the `paths` under
  the hub's `/api/v1` it may call; `changes: true` lets it write. Its agent signs in with a token an
  org admin makes with `workspace: installs` (`POST /api/v1/tokens` with
  `kind: automation`, `workspace: installs`, `role: author`, and `agent:
  <template name>`), mounted in `GRAFT_VANTAGE_AGENT_TOKEN_DIR`, one file
  for each template, named for it. A template whose token is missing, or
  does not sign in, is set aside (above). Only the gate holds it. Every
  call names the run's install in `X-Vantage-Install`, and the hub
  narrows the token to that install's workspace; a hub that does not is
  found before the run, which then ends failed and says so. An act the
  hub refuses is final for the run: the gate never sends it again. A
  call carries a file each way, at most 10 MB.

  ```yaml
  # shelf/hub.yaml
  id: hub
  description: The hub, as the job's own agent, in its install's workspace.
  authority: hub
  undo: true
  serve: { url: VANTAGE_HUB_URL, token: VANTAGE_HUB_TOKEN }
  levels:
  - { name: work, description: Reads and works the workspace's items., paths: [/text/read, /items], changes: true }   # under /api/v1
  - { name: plan, description: Reads its kinds and installs too., paths: [/kinds, /installs] }
  ---
  # agents/<job>.yaml, in part
  runs: workspace
  tools: { hub: work }
  ```
- **A workspace job that calls the catalog hub's actions** (GRF-2018)
  holds a shelf machine tool served on the gate. Its client reaches it by
  the variable `url` names (`token` hands a client that sends a key the
  session's secret): one `POST` to that address with
  `{"inputs": {...}}` answers `{state, text, truncated}`, or 403 with
  why. Claude Code reaches it as an MCP server named for the tool, whose
  one tool, `call`, takes the action's inputs as its arguments. The gate
  calls the action through the catalog hub's tool door as the template's
  own agent for the run's install, never lent to a person; a call from
  anything but a workspace job's run is refused. A personal job, a
  conversation, and a live template that serve one are refused with
  why, and a workspace job that holds one unserved is told to serve it.
  The hub needs Orrery 3.85.0 or later, which lends a tool to an agent
  (`as.agent`). The template's action, `graft_<program>_agent_<template>`,
  gives the agent its tiers: an admin names Graft's machine token in a
  grant on its access, with the tiers its tools need in `tiers`. The
  job needs no agent token of its own for this.

  ```yaml
  # shelf/spend.yaml
  id: spend
  description: The estate's cloud spend, through the catalog hub's runner.
  authority: machine
  action: acme_spend_read             # a hub action with tool: { tier: read }
  inputs:
    month: The month to read, as 2026-12
  serve: { url: SPEND_URL }           # token: SPEND_TOKEN only where the client sends a key
  levels:
  - { name: read, description: Reads a month's spend. }
  ---
  # agents/cost-review.yaml, in part
  runs: workspace
  tools: { spend: read }
  ---
  # on the catalog hub, the template's action, set by an admin
  # graft_<program>_agent_cost_review
  access:
    grants: [{ values: [<Graft's machine token name>] }]
    tiers: [read]
  ```
- **Its model and image in the catalog** (GRF-5009). Where the program
  file names `models.blueprint`, a template's `model` names an entity
  there, keyed by the model's id (`claude-sonnet-5-5`); where it names
  `images.blueprint`, its `image` names one there, keyed by
  `registry/repository:tag`. A digest pinned after the tag
  (`...:1.4.0@sha256:...`) is the template's own: its tests start from
  it, and the catalog is looked up by the tag. The template's entry
  relates to both instead of copying them; where the program names no
  blueprint for one, the entry says it as text. A template whose model or
  image has no entry still runs: its log says so, and so does its entry's
  `tested`. A model's entry carries its prices (below).
- **Its image.** A template's image replaces the sandbox's `engine`
  container image for its tests, so it carries the agent runtime and
  `graft`. The shared sandbox runs one image, so a template is tested
  only where each session gets a sandbox of its own. The sandbox mounts a
  fresh home over the image's, so plugins, skills, and settings the image
  installs go outside home, with `CLAUDE_CONFIG_DIR` set to that folder
  (such as `/opt/claude`); one under `~/.claude` is never seen.
- **Its tests.** The copy that leads runs a version's test tasks once,
  with no tools, beside its main loop, and keeps how they went. A test
  acts for nobody, so it lends no tool of any authority: its agent is
  told so, with the tools its conversations have. A task checks what the
  agent would do, never what a tool answers. For a template that reads
  its instructions through a tool, such as a hub guide topic, put what
  the test needs in `instructions` and ask which tool it would call and
  how: `task: Say which tools you call to measure a goal and note it.`,
  `expect: [measure, note]`. A failed task keeps how its answer began,
  and the floor and the entry's `tested` say it. Until they pass the
  version serves its `release` group alone; a conversation another
  person starts on it, or a job's fire, is refused with how its tests
  stand, and why they could not start where they could not.
- **What it needs from the estate** (GRF-6010). Its entry's `setup`
  lists every piece, each `found`, `missing`, `not checked yet`, or the
  hub's to judge, and how to give it: a workspace job's agent token,
  with `agent-sandbox` the SandboxTemplate its tests start from and the
  access of the action its sandbox's record is a run of, and for each
  `machine` tool the tier its action carries. Graft grants none of them.

### The shelf and a person's packs

Every tool an agent holds is declared once, one file in the program's
`shelf` folder (ORC-1023). A template names tools from it by name and
level, and so does a person's pack: a live session, a conversation on an
item, and a job hold a tool the same way. A template writes no tool out:
one that does is set aside, and says where its tools go.

A shelf tool says what it is: its `id`, its `description`, how it gets
its authority (`authority`: `person`, `machine`, `hub`, `public`, or
`forge`), its `product` or hub `action`, and how a sandbox reaches it
(`serve`, `mcp`, `ca`). Its `levels`, lowest first, say what it may do.
A level is a name in plain words, a `description` of what it adds, and
what it adds to the level below it: `scopes` at the product, `paths` it
reads under, `calls` past a read, an MCP server's `tools`, and
`changes` and `sends_out`. A level
holds everything below it, so a draft level that names its calls holds
the read below it and never the send above it.

```yaml
# shelf/catalog.yaml
id: catalog
description: The catalog, as the person.
authority: person
product: https://catalog.example.com
mcp: true
serve: { url: CATALOG_URL }
levels:
  - name: read
    scopes: [api://catalog/.default]
    paths: [/mcp]
    tools: [search, get]
  - name: use
    description: It changes the catalog too.
    tools: [edit]
    changes: true
```

```yaml
# agents/brief-writer.yaml, in part
tools: { catalog: read }
```

To add a tool:

1. Write its file in the shelf folder, and add the file to what the
   deployment mounts there. Graft checks each level as it starts, as it
   would check the tool in a template. A tool file that does not load is
   set aside and stops only itself (GRF-6009): Graft starts, logs it as
   `shelf tool set aside` with why, sets aside each template that names
   it, and leaves it off each pack that holds it.
2. Name it from a template, `tools: { catalog: read }`, or from a
   person's pack in Toolshed. A template on a base may name a base's
   tool again at a lower level, never a higher one.
3. Raise the template's `version`. Its catalog entry lists its tools by
   name and level, as `catalog at read: person`.

#### How long a call may take

An agent waits five minutes for one call of a tool. A tool whose product
may take longer names `timeout`, a duration from `1s` to `30m`:

```yaml
# shelf/ledger.yaml, in part
id: ledger
timeout: 10m       # how long an agent waits for one call
card:
  label: Ask the ledger
  limit: 6m30s     # when the product itself gives up
```

The product should be the one that gives up, since it can say why. So
`timeout` is the product's own limit plus room for a wait in its queue,
and a card's `limit`, which is that product's limit, must be under it: a
file whose `limit` is at or past its `timeout`, or past the five minutes
of a tool that names none, is set aside with why. A tool that ships from
a member takes its `timeout` from the file that wires it.

`timeout` is the whole path's one limit. Graft writes it on the tool's
MCP server for Claude Code, whose limit on a call that sends nothing for
a while follows it, and the live card's timer runs to it. The gate waits
as long as its caller. In a live session the hub's own agent is the
caller and sets its own wait: Graft names the time in the tool's
`timeout_ms`, for a hub that reads it. A conversation keeps the times it opened with. A
sandbox whose image holds a Graft from before `timeout` waits five
minutes.

A proxy between the gate and the product may close a call that says
nothing for a while. A product that answers a carded call as an event
stream, with a comment every few seconds, keeps it open.

A tool a command line calls (`kubeconfig`, `azure`, or the forge), one
that reads the public web, and a `hub_only` one name no `timeout`:
nothing would read it.

To prove a long call on an image, name the image. The test asks a product
that takes six and a half minutes, through the gate, from the image's own
Claude Code:

```bash
GRAFT_SLOW_CALL_IMAGE=ghcr.io/orchard-suite/graft-runtime:<version> \
  go test ./internal/desk -run TestASlowProducts -v -timeout 12m
```

#### An MCP server on the shelf

An MCP server takes every call as a POST to one path, so a path cannot
tell a read from a send there. A tool whose product is one is held to the
server's own tools, by name (ORC-1023 point 4):

1. Write the tool as `catalog` above: `authority: person`, `mcp: true`,
   and the server's one endpoint in the lowest level's `paths`. It names
   no `calls`.
2. Ask the server what it offers: its `tools/list`, as you, from any MCP
   client. Read what each tool does. Its name and the server's own hints
   are not proof that it only reads.
3. Name each tool on the lowest level that needs it, in that level's
   `tools`, by its whole name. A pattern is refused. Set `changes` or
   `sends_out` on a level that names one that does either.
4. Run `graft check`, then name the tool from a template or a pack.

The gate reads the tool each call names and refuses one the level does
not list, saying which it lists. It takes every other tool out of the
server's list, so the agent is shown only its own. A tool the server adds
later is neither shown nor called until you name it on a level; one the
server drops or renames fails there, and its old name on the level holds
nothing. The gate takes the server's tools alone: a call for its
resources or prompts is refused, and so is a batch of messages or one
over 8 MB. A conversation holds the names it opened with until it ends.

A shelf file from before Graft 23 named the POST in `calls` and no tools.
It is set aside, saying so: take `calls` off, and name `tools` on each
level. Graft 22 does not know `tools`, so move the file and the release in
one change.

A change to a shelf tool's reach (its product, a level's scopes, paths,
calls, or tools, or what it changes or sends) changes the reach of every
template that names it, so each waits for an admin's yes at the Vantage
hub (GRF-5016); a change to its words waits for none. A tool taken off the shelf, or a level renamed,
sets aside each template that names it, and its entry says which tool.

The Vantage hub's admin page lists the shelf from what Graft tells it
as it starts (`PUT /runtime/templates`, `shelf`). Admins read each
tool's `description` and each level's there, first sentence first, so
write them for a person: what it is, then what each level adds. The log
line `templates told to the hub` counts the tools it told, as `shelf`.

Where `GRAFT_TOOLSHED_URL` is set, a person's conversation reads
`/v1/people/<person>/packs?target=session` as it starts (ORC-0080). Each
shelf tool a pack holds is added to the template's own at its level,
served like them; a tool the template names already stays the
template's, and one that would act beyond the template's risks, act as
the person on a template with no identity, or reuse a variable the
template sets or a context it names is left off, with a warning in the log. Its Claude Code
loads only the plugins and skills the packs hold, among those the image
installs (a command in the image's `commands` folder counts as a skill of
its file's name), so the image installs every one a session pack hands out. A
Toolshed with no answer gives the person's last one; with none, the
session holds its template alone and none of the image's plugins or
skills. A conversation that builds an item as a builder the shed declares
reads `/v1/builders/<builder>/packs?target=session` in place of its
person's: it holds its entry's packs, with those the entry sits under,
and none of the person's, while its tools still act with the person's
sign-in. The hub names the builder as Graft reads the conversation back,
and takes the builder's layers from the same answer, so a builder's tools
and its instructions never come from two places. A build no builder is
declared for holds its person's packs. A job's run loads no packs: its
tools are the ones its install was turned on with.

A plugin only some people may read goes in neither the image nor the
shed. A template names its repository in `plugins`, and each
conversation on it fetches the plugin as it starts, through the forge
door, with its person's own sign-in at the forge (GRF-2016). The
repository may be under an owner `forge.owners` does not name; it is lent
to fetch alone, and the plugin's manifest, `.claude-plugin/plugin.json`,
is at its top. A person who may not read it, or has not signed in at the
forge, gets a conversation without it: the engine logs `a conversation
starts without a plugin`, with the repository and what git said. It is
fetched again at each start and never kept with the conversation, so a
right taken back is gone from the next session. A job names none. A new
entry is new reach, so the version is vetted again (GRF-5016).

A live session holds a person's pack tools too (GRF-2017). As it opens,
Graft reads the same `/v1/people/<person>/packs?target=session` and adds
each shelf tool a pack names, at its level, beside its live templates'
tools. The pack is the person's grant, so no install or switch stands
behind it. Each pack tool acts as the person through the agent identity
of the template the program file's `live.packs_as` names: the template a
person's conversation runs on, whose identity already holds the scopes of
every shelf tool a pack hands out. Name it there, or a live session
holds no pack tools; it must be a template in the folder that runs no
`live` and names an `identity`, or Graft refuses to start. A pack tool is
listed as `<packs_as>.<tool>`, such as `brief-writer.notes`, and called,
gated, and held for the person's Send like a live template's tool. A
pack only adds: a tool a live template of the session holds stays that
template's. The hub's `apps` hold a live session's tools back as they do
a conversation's, and there a live template's name limits every tool it
holds. A live session has no sandbox, so it holds only a pack tool
that acts as the person on a product; a cluster, cloud, forge, public web, or
machine tool, and one that would act beyond the `packs_as` template's
risks, is left off with a warning in the log. A Toolshed with no answer,
now or kept, opens the session with its templates' tools alone. The tools
are read once, as the session opens. `live session opened` logs
`packTools`, and Annals `live.opened` carries `pack_tools`.

A person's own conversation also takes six things the hub hands it as
it reads the conversation back (ORC-0080). Its model: the hub orders an
admin's lock, the conversation's pick, and the person's default, and
names the winner; with none named it runs on its template's model. How
hard that model thinks, where its person picked it: the runner passes it to
Claude Code as `--effort`. Its person may change both between two messages
(`runs` on the send), and the runner moves the session it has. What
the hub's chat that draws its words is (how a turn folds, how keys and
sources show, and the cards under an answer), with its role in the
person's conversation for the day, which follows the template's own
instructions; its session also runs with `VANTAGE_CHAT_DRAWN=1`, so the
Vantage plugin's Stop hook never sends a reply back for titles the chat
draws itself. And its stack of instructions, which the hub works out and
which follows both, so a lower layer never undoes the template: a
person's own is the organization's words, the persona's, those of the
entries they hold, the space's, and their own. A builder and a job are
handed theirs the same way, with nothing of a person's. Graft reads the
conversation back with `?opening=1` as a session opens, so the hub knows
which layers the agent holds, and brings another space's with the answer
of the first tool that touches it. And the skills the person's team spaces wrote in the hub, at
the versions the conversation began with: the runner writes each space's
as a plugin outside the kept folder, `space-<slug>`, again at each start,
and loads it beside the packs' plugins. One with a name no folder may
take is left out, and the engine logs `a conversation starts without a
space's skill`. And `apps`, the apps an admin of the hub holds the
person's agent back in, each a shelf tool's id with the most it may do
there: `none`, `read`, or `change`, which is anything that reaches nobody
else. Its session holds each tool, the template's own and the packs', at
its highest level within that, and leaves off one that has none, with a
warning in the log. A limit only narrows: Toolshed still says who holds
what. It is read as the session opens, and again when its person sends an
act that waited. Each start logs `session equipped` and sends
Annals `conversation.equipped`, with the packs, the shed's digest, the
stack's version, and each layer's name and version.

### What a run cost

Graft counts a session's cost itself (GRF-6007), where nothing can hide
from it:

- **Tokens, at the gate.** Every model call a sandbox makes passes the
  gate, which reads the answer's usage as it streams through: input,
  output, cache read, and cache write tokens, by model. A call whose
  usage cannot be read (a stream cut short) counts as a call of unknown
  usage and adds no tokens. An error answer from the provider is no
  model call. Claude Code is kept to the session's own calls
  (`CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC`): no session title, no
  telemetry, no update check. It is also kept from reminding the agent
  to speak (`CLAUDE_CODE_SILENT_TURN_REMINDER=0`, ORC-0082), so a quiet
  run writes no lines, and spends no tokens, that its layers did not ask
  for.
- **Time, at the gate.** Every model call writes one `model call` log
  line: its path, the request it counts against, the provider's status,
  `first_ms` until the answer began, and `ms` until it ended. A
  conversation that sits silent between steps reads here as one slow
  call, as several calls, or as no call at all.
- **Cost.** The tokens are priced from each model's entry in the
  catalog blueprint `models.blueprint` names: its
  `input_usd_per_million_tokens`, `output_usd_per_million_tokens`,
  `cache_read_usd_per_million_tokens`, and
  `cache_write_usd_per_million_tokens`, by the model each answer names.
  Graft keeps what it reads for five minutes. A sandbox's time is priced
  from the program file's `prices.sandbox` (above). A model with no
  entry or a kind with no price, an entry Graft could not read, a call
  of unknown usage, or a sandbox with no price leaves that cost unknown:
  the field is empty, never zero. A program file that still holds
  `prices.models` does not start: its message says the prices now come
  from the model's catalog entry.
- **The budget** (GRF-4001). The gate holds a session to its budget,
  never the agent's engine: a conversation to what the hub says it may
  still spend, a job's turn to what its install may, and a template's
  test task to its `budget.run`. Once its priced spend reaches the
  budget, or its tokens of models with no price `limits.tokens`, the
  gate refuses its next model call with an answer that says the budget
  is spent, and Claude Code ends the turn on it.

Each turn of a job's conversation is an `agent_run` entry in the
catalog, with its install, its run, its person, its model, its sandbox's
peaks and time, the gate's tokens and calls, and its costs: the sandbox
(`cost_sandbox_usd`), the model (`cost_model_usd`), their sum
(`cost_usd`) while both are known, and the runtime's own word
(`cost_runtime_usd`), kept beside and never added. The hub meters the
install from it.

Graft's offer carries no access: a field already on the blueprint keeps
the access an admin gave it. To hold the cost fields closer, an admin
adds a field class to the hub's access policy, matching `cost_*` on
`agent_run`, with the audiences who may see what agents spent.

## What the admin sets in the hub

Graft declares; the admin grants. None of this is in Graft's files.

- **A source** for Graft, with the `actions` grant, registered for the
  `agent_template` and `agent_run` blueprints. Its token is
  `ORRERY_PUSH_TOKEN`. Graft sends the hub a heartbeat as this source
  every 30 minutes, so give it a cadence of an hour or more.
- **A machine access token** whose role holds `actions.ask`,
  `tools.lend`, `actions.report`, and `actions.list`. It is
  `GRAFT_ORRERY_TOKEN`.
- **Agent templates** (GRF-5009). Graft offers both blueprints at its
  first write; a blueprint a person made by hand, even an empty one,
  gains every field Graft offers that it lacks, while one defined in git
  is kept as it is, so give it the fields there. Graft writes each
  template as an `agent_template` entry (its version, owner, reach,
  tools, repositories, whether it is `hosted`, whether its tests passed,
  and its `model` and `image`: relations to their entries where the
  program file names `models.blueprint` and `images.blueprint`, else
  text; a job on the word `strongest` says the word as text). The entry is
  the inventory's: show it to whoever should read the inventory, and to
  nobody else if you like. Who may use a template, and which version of it
  runs, an admin of the Vantage hub says there, at Admin, Sprout, Agents
  (ORC-2008). A new template, and each version whose reach changed (its
  hosts, tools, waits, risks, identity, repositories, or fence), waits
  there for a yes; a version that changes only its words does not
  (GRF-5016). A `holds` on this blueprint gates nothing any more.
- **Each template's action**, `graft_<program>_agent_<template>`, which
  Graft declares on the `agent_template` blueprint. Its access says whose
  machine tool calls a live session on the template may be lent, and its
  `tiers` the tool tiers they carry. For a workspace job's machine tools
  (GRF-2018), its access names Graft's machine token in a grant, and its
  `tiers` are what the job's agent holds.
- **The sandbox actions'** access: one grant that lets Graft's machine
  token ask `graft_<program>_sandbox_agents`, with no approval (A sandbox Graft
  makes itself, below).

## Environment

| Variable | Default | Meaning |
|---|---|---|
| `GRAFT_PROGRAM_FILE` | required | The program file |
| `GRAFT_AUTH_MODE` | required | `proxy` trusts the front door's identity headers; `none` signs every request in as `local@localhost` (local only) |
| `GRAFT_LISTEN` | `:8080` | The page's port |
| `GRAFT_EVENTS_LISTEN` | `:8083` | The events port, where the Vantage hub asks whether Graft holds a person's grant, and opens live sessions |
| `GRAFT_EVENTS_TOKEN_DIR` | | A directory with one file per sender, named for it, holding the bearer token it sends. Read on every request. Unset, the events port is off; required once a template is a job or runs live |
| `GRAFT_LIVE_SENDER` | | The one sender, by its file's name in `GRAFT_EVENTS_TOKEN_DIR`, that may open and end live sessions and answer their acts: the Vantage hub (ORC-0063). Unset, Graft opens none; required once a template runs live |
| `GRAFT_CONSENT_RETURN` | the origin of `GRAFT_VANTAGE_URL` | Comma-separated addresses whose origins Graft may send a person back to after their pass through the sign-in provider |
| `GRAFT_HANDLE_LISTEN` | `127.0.0.1:8082` | The handle port. Loopback only, unless sandboxes run as pods or the hub runs live sessions; then `:8082`, behind a network policy |
| `GRAFT_HANDLE_URL` | `http://<GRAFT_HANDLE_LISTEN>` | How a sandbox reaches the handle port: the gate |
| `GRAFT_PUBLIC_URL` | | Where a person opens Graft. It is the origin a change on the page must come from, and the address of the consent link |
| `GRAFT_DATABASE_URL` | required | The Postgres database Graft keeps everything in (The database, above) |
| `GRAFT_DATABASE_AUTH` | `password` | `password`: the URL's own. `azure`: the pod's Azure workload identity |
| `GRAFT_DATA_DIR` | `data` | Where the engine in Graft's own process keeps its sessions, where no engine socket is set, as on a laptop. Scratch: Graft reads nothing kept there across a restart, and a cluster needs no volume for it |
| `GRAFT_DRAIN` | `5s` | How long a stopping copy answers what was sent to it after `/readyz` says it is not ready, before it closes its ports |
| `GRAFT_WORK_DIR` | `work` | The agents' work folders, as the engine and the workspace see them |
| `GRAFT_SANDBOX` | `shared` | Where an agent session runs: `shared` (the engine and the workspace beside Graft), `agent-sandbox` (a Sandbox Graft makes from the estate's SandboxTemplate, GRF-1007), or `kubernetes` (a pod per session, for a cluster with no agent sandbox interface). `starter` is refused, with what to set in its place |
| `GRAFT_SANDBOX_TEMPLATE` | `graft` | With `agent-sandbox`: the estate's SandboxTemplate every sandbox starts from, but a template's that names its own in `sandbox` (GRF-6010) |
| `GRAFT_SANDBOX_IMAGE` | | With `agent-sandbox`: the image a conversation's engine starts from, the estate's own. Unset, the SandboxTemplate's own |
| `GRAFT_SANDBOX_LIVES` | `24h` | With `agent-sandbox`: the longest a conversation's sandbox may live; the cluster deletes it then |
| `GRAFT_SANDBOX_SPARES` | `0` | With `agent-sandbox`: how many sandboxes the leader keeps standing ready for each shape of sandbox in use (GRF-1008). A shape is what the pod is made of: its SandboxTemplate, image, and ceiling. Agent templates whose conversations make the same pod share their spares, and a conversation that takes one names its own template on it. A shape is in use while a conversation holds a sandbox of it, and for a day after one last started on a template that makes it, as the database keeps it; one nobody uses keeps none. A template's test starts its own. Each spare holds its pod's requests all the time |
| `GRAFT_SANDBOX_SPARE_SHARE` | `0` | With `agent-sandbox`: the percent of a shape's own sandboxes in use that also wait ready as its spares, rounded up, when that is more than `GRAFT_SANDBOX_SPARES` (GRF-1008). The spares grow with use: a spare the nodes have no room for waits to be placed, which makes the cluster add a node before a start needs one, and the spares past the share end as use falls, so the node empties |
| `GRAFT_SANDBOX_POD_FILE` | | With `kubernetes`: the Pod manifest every sandbox starts from. Required |
| `GRAFT_SANDBOX_NAMESPACE` | Graft's own | With `agent-sandbox` or `kubernetes`: where the sandboxes are made, and with `agent-sandbox` where the SandboxTemplates are read |
| `GRAFT_SANDBOX_PORT` | `8090` | With `agent-sandbox` or `kubernetes`: the workspace's port in the sandbox |
| `GRAFT_SANDBOX_START_WAIT` | `5m` | With `agent-sandbox` or `kubernetes`: how long a sandbox may take to be ready |
| `GRAFT_PRIVATE_RANGES` | none | Ranges in public address space the estate uses privately, such as a cluster's pods (`100.0.0.0/16`), comma separated: the gate's public web fetch never reaches them, beside every range kept private (GRF-2015) |
| `GRAFT_SANDBOX_IDLE` | `15m`, or `GRAFT_SANDBOX_START_WAIT` and `5m` when that is longer | With `agent-sandbox` or `kubernetes`: how long a conversation may rest before its sandbox ends, and how long a sandbox Graft asked for may stand with no session holding it before the leading Graft ends it (GRF-1004). Longer than `GRAFT_SANDBOX_START_WAIT` |
| `GRAFT_WORKSPACE_URL` | `http://127.0.0.1:8090` | With `shared`: where Graft reaches the workspace |
| `GRAFT_WORKSPACE_LISTEN` | `127.0.0.1:8090` | Where `graft workspace` listens. Graft sets it in a sandbox pod |
| `GRAFT_WORKSPACE_TOKEN` | | The bearer token `graft workspace` asks for. Graft sets it in a sandbox pod; never set it yourself |
| `GRAFT_FORGE_TOKEN_FILE` | | A file holding the forge token the forge door lends: a GitLab project or group access token, or a GitHub token. Read on every use. Set this or the GitHub App, not both |
| `GRAFT_GITHUB_APP_ID` | | A GitHub App, for a GitHub forge |
| `GRAFT_GITHUB_APP_KEY_FILE` | | The App's private key (PEM) |
| `GRAFT_FORGE_CLIENT_ID` | | The forge's sign-in for people: the GitHub App's client id, or a GitLab application's id. Its callback is `GRAFT_PUBLIC_URL` with `/api/forge/callback`. Unset, git in a conversation reaches the forge as no person, and a forge tool's fetch or push is refused |
| `GRAFT_FORGE_CLIENT_SECRET_FILE` | | With `GRAFT_FORGE_CLIENT_ID`: a file holding its client secret, read on each use |
| `GRAFT_FORGE_SCOPES` | `read_user read_repository write_repository` | What a person's sign-in at a GitLab asks for. Add `api` for `glab`, once the application holds it |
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
| `GRAFT_SIGNING_KEY_FILE` | | The SSH private key the sign door signs landing proofs with, a mounted file (The landing key, below). Unset, no conversation signs a landing proof |
| `GRAFT_ORRERY_URL` | required | The catalog hub's machine port |
| `GRAFT_ORRERY_TOKEN` | required | The machine access token |
| `ORRERY_PUSH_TOKEN` | required | The source token |
| `GRAFT_ORRERY_PUBLIC_URL` | | Where a person opens the hub, for the link to a sandbox's run |
| `GRAFT_VANTAGE_URL` | required | The Vantage hub whose conversations, live sessions, and installs Graft hosts |
| `GRAFT_VANTAGE_AGENT_TOKEN_DIR` | | One file for each workspace job with a hub tool, named for its template, holding an automation token made with `workspace: installs` that signs in the template's own agent. Required when the program names such a template |
| `GRAFT_VANTAGE_TOKEN` | required | Graft's automation token there: it holds the shared host's line and reads back what the hub asks Graft to open |
| `GRAFT_TOOLSHED_URL` | | The estate's Toolshed. A session reads its person's packs there as it starts, and holds their shelf tools, plugins, and skills. Unset, a session loads its template alone and every plugin and skill its image installs |
| `GRAFT_TOOLSHED_TOKEN` | with `GRAFT_TOOLSHED_URL` | A Toolshed viewer's service token |
| `GRAFT_DISPATCH_URL` | | The incident desk's API port. Unset, Graft sends it no heartbeat |
| `GRAFT_DISPATCH_TOKEN` | | A token the incident desk issued Graft |
| `GRAFT_ANNALS_URL` | | The API of Annals, the audit log. Unset, no event is posted |
| `GRAFT_ANNALS_TOKEN` | | The token Annals issued for source `graft` |
| `FARO_URL` | | Where the page's browser telemetry is relayed: sessions, web vitals, errors, and how long a person waits for each view. Unset, the page's batches are taken and dropped |
| `FARO_API_KEY` | | The relay's key, read optional |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | | OTLP/HTTP receiver for the server's own telemetry, set up by the platform kit: a span and `http.server.request.duration` per route and port, build info, and the process's CPU and memory |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, or `error`. Logs are JSON lines with `trace_id` |
| `GRAFT_ENGINE_SOCKET` | | The agents' engine's socket. In the shared kind, Graft reaches the engine container there; in a sandbox, the workspace runs `graft engine run` against it. Unset, as on a laptop, the engine runs in Graft's own process |
| `GRAFT_SHARED_HOST` | | `true` makes this Graft its hub's shared host: it runs each person's conversation in a sandbox of its own, on its template's sandbox and image, else the estate's own (ORC-0077 point 4). The leader holds the hub's shared line as the hub's own runtime; the hub moves new conversations there with Sprout's `hosts.shared` setting. When a conversation goes quiet, its sandbox ends and its work folder goes to the hub, up to 2 GiB, and comes back with its next message (GRF-1009). It needs `agent-sandbox` or `kubernetes` |
## The agents' engine

The agents run on Claude Code (GRF-4001), which the image carries,
pinned. `graft engine serve` answers the socket `GRAFT_ENGINE_SOCKET` and
runs Claude Code for each prompt, in its own container, where the
agent's files and tools are: without a screen, stream-json in and out,
with no permission prompts (the sandbox is the fence). Each keyed session
keeps Claude Code's own session id, which the engine names itself and
keeps beside the socket; a later prompt resumes it. `graft engine
runner` starts the host contract's runner there for a conversation on
the shared host.

Claude Code reaches the model only through the gate: `ANTHROPIC_BASE_URL`
is the handle port's `/model`. Its key is the session's own secret, which
Graft hands the engine. Where a sandbox holds no secret, the engine
starts Claude Code with a key that is no credential, through its
`apiKeyHelper`, so it needs no login. No engine config file is an
estate's to write. Only a Claude model runs: a template that names
another provider's model refuses to load.

## The runner on a person's own machine

`graft-runner` is the runner alone (ORC-0077), one file a platform. A
release publishes it as the signed artifact
`ghcr.io/orchard-suite/graft-runner:cli-<version>` and among the release's
files. Where T3 Code is on the machine (the `t3` command on the path or
in `~/.t3/bin`, or `GRAFT_T3` naming one), each conversation is a thread
of T3 Code, under the title and the emoji it has on the hub, and T3 Code
must be open when one starts. A rename on either side reaches the other. A thread the runner started is settled once it is
through (its last run ended done, and nothing it left running is under
way), and comes back with the next message; one that builds an item is
settled only when the hub lets it go: the item closed, waits, or asks its
person. Elsewhere it needs the `claude` command on the machine's path,
signed in as the person, or `GRAFT_CLAUDE` naming one. `--agent t3-code`
or `--agent claude-code` picks one; `auto` is the default.

```sh
graft-runner --person ada@example.com
```

It reads the hub's commands on its input and writes its replies and events
on its output, so it is started by whatever holds the line to the hub, and
never by hand. `--dir` is the folder Claude Code's sessions work in (the
person's home; a T3 Code thread works in T3 Code's own place for threads
with no project, and a run of an item whose repository is a project of
T3 Code's works in a worktree of it, which T3 Code makes for that thread
alone and keeps with its own), `--state` where it keeps each conversation's session
(`~/.config/graft/runner`), `--model` the model to ask for when the hub names none, `--effort`
how hard it then thinks, `--idle` how long a session may rest before it is ended (15m; 0 never),
and `--work` how long a command a turn left running keeps a Claude Code session from
resting (2h; 0 never ends one). A thread of T3 Code has no such limit, and goes on when the
runner ends: the next runner tells the rest of it. `--instructions` names a file whose words each
Claude Code session adds to its own, and `--mcp-config` a file of MCP
servers it adds, in Claude Code's `--mcp-config` form, as a sandbox's
runner is handed its chat's: Vantage's Sprout evals run the runner so,
as a plain process. `--agent scripted` runs the contract's scripted agent
in place of Claude Code, for the contract's suite.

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
  `GRAFT_SANDBOX_NAMESPACE`: one every conversation and test starts from
  (`GRAFT_SANDBOX_TEMPLATE`), one for each template that names its own
  in `sandbox`, such as one that changes repositories and needs the
  toolchains' hosts. Each has a container named `workspace` running `graft workspace`
  on `:8090` with `GRAFT_WORKSPACE_CLAIMABLE=true`: it takes its token
  from Graft's first call. Each has a container named
  `engine`, with `ANTHROPIC_BASE_URL` set to the handle port's `/model`
  and no key. The runtime class (such as `kata-vm-isolation-v2`), the
  limits, the node pool, the volumes, and the labels its network policy
  reads are the estate's to set there.
- **What Graft changes.** It copies the SandboxTemplate's pod, puts the
  session's image on the container named `engine`, or on `workspace`
  where there is no engine, and adds two labels. A conversation's sandbox
  is also held to its ceiling (ORC-0077 point 15): that container's
  memory and CPU limits are the ceiling, and a request the estate set
  above it comes down to it. It changes nothing else. It refuses a pod
  that holds a secret of any kind, as it does a pod manifest (GRF-2009,
  below).
- **What Graft's service account may do.** One Role in the sandbox
  namespace, bound to Graft's service account. It changes nothing
  anywhere else in the cluster; what it may read there, to tell the hub
  its room, is below. Graft's pod mounts its service account's token.

  ```yaml
  apiVersion: rbac.authorization.k8s.io/v1
  kind: Role
  metadata: { name: graft-sandboxes, namespace: graft-sandboxes }
  rules:
  - { apiGroups: [agents.x-k8s.io], resources: [sandboxes], verbs: [create, get, list, patch, delete, watch] }   # patch takes a spare (GRF-1008); watch: says at once when a box is taken
  - { apiGroups: [extensions.agents.x-k8s.io], resources: [sandboxtemplates], verbs: [get] }
  - { apiGroups: [metrics.k8s.io], resources: [pods], verbs: [list] }   # a sandbox's peaks; leave out and a record carries none
  - { apiGroups: [""], resources: [pods], verbs: [list, watch] }   # whether a conversation's agent passed its memory ceiling; watch: says at once when a box comes or goes
  ```

  Graft can make a Sandbox only in that namespace, and cannot write a
  SandboxTemplate, read a secret, or change a pod. An estate that wants
  the cluster to check each Sandbox as well puts an admission policy on
  Sandboxes in that namespace: the images it admits, and the runtime
  class.
- **What it may read to tell its room.** To a hub that takes it, the
  leading Graft says once a minute what its sandboxes run on: each
  node one may stand on, what each box keeps and uses there, what the
  rest of the cluster keeps on those nodes, and what the cluster's
  autoscaler does. The hub shows it to admins. While an admin has the
  page open, Graft says it every 10 seconds and at once when a node, a
  sandbox, or its pod changes (`watch` on each; a heartbeat is no change),
  and asks each node itself what is used there, since the cluster's meter
  is up to a minute old. Every right here only
  reads, and each may be left out: the page then says what it was not
  told, and conversations run the same.

  ```yaml
  apiVersion: rbac.authorization.k8s.io/v1
  kind: ClusterRole
  metadata: { name: graft-room }
  rules:
  - { apiGroups: [""], resources: [nodes], verbs: [list, watch] }   # watch: says at once when a node comes or goes
  - { apiGroups: [""], resources: [nodes/stats], verbs: [get] }   # what is used on a node, from the node itself
  - { apiGroups: [metrics.k8s.io], resources: [nodes], verbs: [list] }
  - { apiGroups: [""], resources: [pods], verbs: [list] }   # what other pods keep on a sandbox's node; it lists every pod of the cluster
  ---
  apiVersion: rbac.authorization.k8s.io/v1
  kind: Role
  metadata: { name: graft-room, namespace: kube-system }
  rules:
  - { apiGroups: [""], resources: [configmaps], resourceNames: [cluster-autoscaler-status], verbs: [get] }
  ```

  Never give `nodes/proxy` in place of `nodes/stats`: it lets its holder
  run commands in any pod of the node. Graft calls each node at its own
  address, on the port the node names (10250), and checks its certificate
  against the cluster's, so a network policy on Graft's pod must let it
  out to that port. Where a node does not answer, the meter's word stands.

  Bind the first with a ClusterRoleBinding and the second with a
  RoleBinding in `kube-system`, both to Graft's service account. Listing
  pods across the cluster shows each pod's spec, which can hold plain
  values an app put in its environment; Graft reads only what a pod asks
  for, its labels, and its owner. It asks for the pods of one node at a
  time, only the nodes a sandbox may stand on.
- **Each session.** Graft makes one Sandbox named `graft-<id>`, labelled
  `graft.sandbox.users.io/program` with its program's name and
  `graft.sandbox.users.io/sandbox` with its own, on the Sandbox and on
  its pod. It waits for the Sandbox's `Ready` condition, reads the pod's
  address from the Sandbox's status, claims the workspace there, binds
  the address to the session for the gate, and deletes the Sandbox when
  the session ends.
- **A sandbox nobody ends still ends.** Every Sandbox carries a
  `shutdownTime` with `shutdownPolicy: Delete`: `GRAFT_SANDBOX_LIVES`
  from when it was asked for, or a template test's `lives` and an hour.
  The cluster deletes it then, whether Graft is there or not. The stray
  sweep ends one sooner (GRF-1004).
- **The record.** Graft keeps each sandbox of a template's tests in
  its own database, and the copy that leads
  sends it to the hub as a run it asks for the person and reports into:
  `running` once the sandbox stands, and `succeeded` or `failed` at its
  end. The run's outputs carry the real times, since the hub hears of it
  after the fact: `asked_at`, `ready_at`, `ended_at`, `ready_seconds`,
  `ran_seconds`, `sandbox`, and the peaks `peak_memory_bytes` and
  `peak_cpu_millicores`. Graft declares, from the copy that leads, the
  actions these are runs of, each with the `caller` backend:
  `graft_<program>_sandbox_agents` for every agent template (on
  `agent_template`, GRF-6010).
  Give each action access that lets Graft's machine token ask it, with
  no approval, once; the token's role holds `actions.report`. While an
  action lacks that access its sandboxes still start, their records
  wait, and `graft.sandbox.records.waiting` stays above zero. A record
  goes from Graft's database a month after its sandbox ended. The
  actions `graft_<program>_sandbox` and `graft_<program>_sandbox_warm`
  of the request desk are no longer declared; an admin may delete them.
- **What is missing.** A template's entry lists in `setup` each piece it
  needs: whether the newest start of its sandbox found the
  SandboxTemplate and was let make a Sandbox from it, and whether the
  hub took the newest record. `tested` says why the last try could not
  start (GRF-6009, GRF-6010). Both are kept in the database, so a
  refusal on any copy says the same.
- **Network policy.** Only Graft's pod reaches a sandbox's workspace port,
  since the first claim wins; a sandbox reaches Graft's handle port and
  the hosts its SandboxTemplate lets out. Graft's pod reaches the
  cluster's API.

## A pod per session

Each sandbox is a pod of its own; only the package caches outlive one
(GRF-1001, below).

With `GRAFT_SANDBOX=kubernetes`, the estate writes one Pod manifest and
mounts it at `GRAFT_SANDBOX_POD_FILE`. Graft makes one pod from it for
each agent session, and deletes it after.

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
    image: registry.example.com/graft:20.0.0
    command: [/usr/bin/tini, --, graft, engine, serve]
    env:
    - { name: GRAFT_ENGINE_SOCKET, value: /engine/engine.sock }
    volumeMounts:
    - { name: work, mountPath: /work }
    - { name: engine, mountPath: /engine }
    readinessProbe: { exec: { command: [graft, engine, health] }, periodSeconds: 2 }
  - name: workspace                      # must have this name
    image: registry.example.com/graft:20.0.0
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
  Service for that port, so a sandbox reaches the gate.
- Network policy: only Graft's pod reaches a sandbox's workspace port.
  A sandbox reaches Graft's handle port, which is the gate to the model,
  every tool, and the forge, and the package registries its builds need;
  a template's sandbox reaches the hosts its `reach` names, which Graft
  writes on the pod as the annotation `graft.reach`. It reaches no other
  pod, and not the model provider: the gate does that for it.
- **The package caches.** The image points every package cache at
  `/cache`: `NUGET_PACKAGES` and `NUGET_HTTP_CACHE_PATH`,
  `npm_config_cache`, `PLAYWRIGHT_BROWSERS_PATH`, `GOMODCACHE` and
  `GOCACHE`, `UV_CACHE_DIR`, `PIP_CACHE_DIR`, `BUN_INSTALL_CACHE_DIR`,
  `CARGO_HOME` (the crates Cargo fetches), and `SCCACHE_DIR` (the
  crates `rustc` compiled, through `RUSTC_WRAPPER=sccache`). Mount one
  volume at `/cache` in the engine's container and the workspace's, and
  keep it across sandboxes with a PersistentVolumeClaim so each
  conversation starts warm. Several sandboxes write it at once, so it is
  ReadWriteMany, or on one node's disk where every sandbox runs on that
  node. Give it to this Graft alone. Clearing it is safe while no
  sandbox runs. Set none of those variables in the manifest: the
  image's are the ones Graft and its docs mean.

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

The forge door lends it, one call at a time, to a conversation on a
template that names the repository (GRF-2013). No agent ever holds it.

- **GitLab.** A project or group access token in
  `GRAFT_FORGE_TOKEN_FILE`, with the `read_repository` and
  `write_repository` scopes and a role that may push to the main branch
  of each repository a template names.
- **GitHub.** A GitHub App installed on each repository, with Contents
  (write). Or a token in `GRAFT_FORGE_TOKEN_FILE` with the same reach.

A repository the program file lists that no template names is lent to
nobody with this credential.

**As the person** (GRF-2016). A conversation that holds a forge tool
pushes with its person's own token from the forge's sign-in:

- **GitHub.** The same GitHub App's user sign-in: its client id in
  `GRAFT_FORGE_CLIENT_ID`, a client secret in
  `GRAFT_FORGE_CLIENT_SECRET_FILE`, and the callback URL
  `<GRAFT_PUBLIC_URL>/api/forge/callback`. A token reaches what both the
  person and the App may, so the App is installed on each repository,
  with Contents (write).
- **GitLab.** An application with the scopes `read_user`,
  `read_repository`, and `write_repository`, and the same callback. For
  `glab`, give the application the `api` scope as well, then set
  `GRAFT_FORGE_SCOPES` to `read_user read_repository write_repository
  api`: in that order, since GitLab refuses a sign-in that asks for a
  scope its application lacks. Each person then signs in again once at
  `<GRAFT_PUBLIC_URL>/api/forge/connect`; until they do, git works as
  before and a `glab` call answers with that link.

## The landing key

A repository that releases with release-damnit and names a `check` in its
`release-please-config.json` refuses a release whose commit carries no
landing proof: a statement, signed with an SSH key the estate trusts, that
the check passed on the tree that landed. A conversation lands its own
change, the way its repository says, with `release-damnit land`; it signs
the proof through the gate's sign door, so the key never enters a
sandbox (`docs/architecture.md`, The gate).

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

With no key set, Graft logs `no landing key` at start, and a conversation
gets no signing key: a landing that needs a proof fails in the
conversation, which says why. A repository whose config names no check
lands without a proof, as release-damnit does.

## What the deployment must add

Graft cannot do these itself.

- **Network.** The page's port admits the front door alone. The handle
  port is loopback, or admits the sandbox pods alone, and the hub's pods
  where the estate runs live sessions. Graft reaches the Vantage hub; the
  hub reaches Graft's events port, and nothing else of Graft's, unless
  the estate runs live sessions (below). The engine's container needs
  nothing past the gate but the hosts it is let reach.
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
  provider asks of it. `trusted` is retired; a program file that says
  `trusted: true` refuses to start.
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
  (AADSTS700231); the sign-in client holding the blueprint's scope among
  its API permissions, and a redirect URI of
  `<GRAFT_PUBLIC_URL>/api/consent/callback`, since Entra lets neither a
  blueprint nor an agent identity sign a person in (AADSTS82018); and one
  agent identity under the blueprint for each such template, named in
  the template's `identity`, granted the product scopes its tools name.
  A tool whose agent identity lacks a scope it names is refused with
  what is missing, and the person's grant stands: grant the scope and
  call again. Grant the sign-in client admin consent for the blueprint's
  scope, so a person's pass shows no prompt. The provider sends the
  admin back to the same redirect URI, and Graft answers that the
  organization's consent is recorded; the provider holds that grant, not
  Graft. Graft keeps one grant for each person, taken once at
  `/api/consent`: the hub sends a person's page there silently on their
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
- **The hub's token** on the events port. Mount a secret at
  `GRAFT_EVENTS_TOKEN_DIR` with one key, the token the Vantage hub sends,
  and give the hub the same token and the events port's address. Let the
  hub's pods reach the events port.
- **The shared host.** With `GRAFT_SHARED_HOST=true`, Graft's Vantage
  token holds the hub's shared line and reads back each conversation,
  install, and job it is asked to open. The hub moves new conversations
  there with Sprout's `hosts.shared` setting, and fires every job there.
- **Live sessions**, where a template runs `live` (ORC-0063). The hub's
  agent calls its tools on the handle port, so that port must listen
  past loopback (`GRAFT_HANDLE_LISTEN=:8082`) behind a Service. Network
  policy: the hub's pods reach Graft's events port and handle port, and
  nothing else new reaches either; a sandbox still reaches the handle
  port alone. Name the hub's token file in `GRAFT_EVENTS_TOKEN_DIR` in
  `GRAFT_LIVE_SENDER`. Give the hub the events port's address and the
  handle port's. Graft's Vantage token must read live sessions
  (`GET /api/v1/live/{id}`), the installs of its workspace templates,
  and the organization's switches of its personal ones
  (`GET /api/v1/switches/{template}`). The handle port answers a live
  session's secret its tools alone: no model.

## Sign-in

With `GRAFT_AUTH_MODE=proxy`, the front door signs people in and sets
`X-Forwarded-Email` after removing any copy the client sent. Every `/api/`
request without it gets 401, and the page reloads so the front door can
sign the person in again. Anyone the front door lets through may open the
page; only the program file's `admins` read it (The page, below).

## Metrics

Beside the server's own telemetry (`OTEL_EXPORTER_OTLP_ENDPOINT`), Graft
counts what its agents spent and what it sees itself (GRF-6007). A model
is labelled by its name where a template names it, and `other` otherwise.
No metric carries anything a person wrote, or a conversation or a person.

| Metric | Counts |
|---|---|
| `graft.agent.spend` | US dollars the shared host's conversations spent, as the runner reported each turn, by `program` and `template` |
| `graft.agent.runs` | Turns the shared host's conversations took, by `program`, `template`, and `outcome` |
| `graft.conversation.restarts` | Shared conversations a Graft stop crossed, by `program` and `outcome`: `left` going by the stopping Graft, `picked_up` by the next, or `lost` (GRF-1005) |
| `graft.gate.model_calls` | Model calls the gate passed, by how each was taken |
| `graft.gate.tokens` | Tokens the gate read from the model's answers, by `model` and `kind` (`input`, `output`, `cache_read`, `cache_write`) |
| `graft.gate.metered` | Model answers the gate read, by `model` and `usage` (`known`, `unknown`) |
| `graft.sandbox.ceiling_kills` | Conversation sandboxes whose agent was killed for passing its memory ceiling, by `program` and `template` (`claude-code` for none) |
| `graft.sandbox.start` | Seconds from asking for a conversation's sandbox until it answered, by `outcome` and `stage` |
| `graft.sandbox.records.waiting` | Records of ended sandboxes the catalog has not taken yet (GRF-1007), read on the copy that leads. It stays above zero while the catalog does not answer, or an action does not let Graft ask it |
| `graft.live.tool_calls` | Tool calls live sessions made, by `state` (`succeeded`, `failed`, `refused`, `waiting`) |

Graft also checks in at the incident desk as the heartbeat `graft`, every
minute, expected within five, and at the catalog hub as its source, every
30 minutes.

## The page

Graft's page is its admins' console (GRF-2011): the people the program
file's `admins` name read the whole program. Anyone else who opens the
page reads that it is for Graft's admins, and that their conversations
are in the hub.

`GET /api/floor` feeds the floor: what needs a person (a template whose
tests fail or could not run, a line the program file no longer names),
one sentence of what the window spent and where, the spend of each day
by line, and each agent template with its tools, risks, budget, tests,
and what it spent in its window. A template's sheet asks the lead to run
its tests again: the lead takes one template at a time, on its next
turn, and keeps the result as a pass of its own
(`POST /api/templates/{name}/tests`). The program button opens the
program file as Graft loaded it.

The page remembers three settings in the browser: the window (7, 30, or
90 days), the theme (auto, light, or dark), and what it last showed. It
reads the floor again every 20 seconds while it is open.

## When something is wrong

- **Someone who runs the program sees the outside page.** The program
  file's `admins` do not let them in, as the hub judges those grants on
  their own catalog record.
- **A conversation does not start on a template.** The hub's line says
  why Graft refused it: a template Graft does not run, a live one, one the
  hub does not let the person use, a version whose tests have not passed for that person, a sandbox that
  could not open, or no budget left. The template's catalog entry says
  how its tests stand and what its `setup` lacks.
- **A template is set aside.** The log line `agent template set aside`
  and its entry's `problem` say why: a key it does not know, one that
  named a kind of run, a tool that is not served, a layer that loosens
  its base, or an agent token that does not sign in.
- **A conversation cannot push.** Git's own `ERR` line says why: its
  template names no repositories, or not that one; the repository is
  under no owner the program file names and not listed; or the file
  withholds it.
- **A landing proof is not signed.** No `GRAFT_SIGNING_KEY_FILE`, or the
  conversation's template names no repositories.
- **A tool call is refused.** The agent reads why: the person has not
  passed through consent (the link is in the answer), the call reaches
  past the tool's `paths` or `calls`, or the tool's agent identity lacks
  a scope.
- **A tool call fails or is slow.** Each call the gate makes for a tool
  logs one `gate call` line: its `tool`, `method`, the product's
  `status` (0 where it gave none), `ms`, and `outcome`. `answered` is
  any status the product gave; `canceled` is a caller that stopped
  waiting, such as the agent's own client; `timeout` is a wait on the
  way that ran out, such as a dial; `failed` is any other error, named
  in `error`. The gate sets no limit of its own on a product's answer:
  a call lasts as long as its caller waits. The agent waits the
  tool's `timeout`, or five minutes where its shelf file names none; a
  call `canceled` near that mark is a product slower than the agent's
  wait, so give the tool a longer `timeout` ("How long a call may
  take").
- **Graft does not start.** A setting of the request desk is still set,
  or a key of it is in the program file; the message names it and what
  took its place.

## State

The Postgres database is the only state: person grants, sessions, what
the gate lends each conversation open now, live sessions and their acts,
budgets, the gate's counts, sandbox records, template tests, each
template's last use, and the lead. Nothing is kept on a local disk. What matters beyond it is in Vantage, the
conversations and their kept files, and on the forge, what a
conversation landed.
