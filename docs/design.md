# Design: hosting agent conversations

Graft hosts agent conversations (ORC-0077 point 7). A Vantage hub decides
who talks to which agent, and about what; Graft runs the conversation in
a sandbox of its own and holds every call the agent makes out of it. It
plans, approves, and lands nothing. A conversation that changes a
repository lands its own work, the way that repository's own
instructions say.

This file says what Graft does and why. `docs/architecture.md` says where
each part lives in the code, and `docs/runbook.md` how to run it.

## What Graft hosts

- **Conversations.** A person's conversation on an agent template, or a
  job an install fired, each in a sandbox of its own on the shared host.
- **Live sessions.** The tools of a `live` template, for the hub's own
  agent to call for a person who is there.
- **Template tests.** Each template version's test tasks, run once before
  the version serves everyone.

## A template is the agent

An agent template says what one agent is (GRF-5009, ORC-0077 point 10):
the image its sandbox starts from, its instructions, its model, its
tools and how each gets its authority, the hosts its sandbox reaches,
the repositories it may change, its budget for one run and for every run
in a window, and how long a run may work. There are no kinds of run. A
person picks a template in the hub and talks to it; an item a person
hands to an agent enters at build, as a conversation whose first message
is the item, and the agent works it through the hub's own tools. Who may
use a template is the Vantage hub's to say, never a list in Graft.

The program file names the folder an estate keeps its templates in; each
is one file, changed by review, parsed strictly. Graft ships none. A key
of the old request desk (`discipline`, `offered`, `handed_by`, `proof`,
`runs: item`, `runs_per_person`, `waits`) is refused with what took its
place.

A template builds on a base (ORC-0075). A run stacks five layers, lowest
first: Graft, the estate, the domain, the program, and the person. A base
is only built on, never run; a template names the base it extends, and
the folder stacks the chain: instructions in order, hosts, tools, and
repositories added. A higher layer never loosens a lower one: no budget
or life raised, no tool given more reach. A base's new version vets again
every template on it only when it changes their reach; a new image or new
words does not (GRF-5016).

A suite member ships the jobs that work its own model (ORC-0060 point
5): what each does, whom it runs for, the tools it holds, and its tests.
The program file names the members it runs jobs from in `ships`, and
Graft reads each at start from the member's hub. The estate's files wire
what a member ships: a shelf file with `wires` says how a shipped tool is
served (its authority, its address, each level's scopes), and a template
file with `wires` says who answers for a shipped job, who its agent signs
in as, its model where the job names none, its image, and a budget no
larger than the job's, with instructions and tests of its own added. A
wiring sets nothing the job owns. A shipped job or tool no file wires
does not run; a member that cannot be read sets aside only what wires
it. The program is read once, so Graft reads each member again every
five minutes and restarts when what it ships changed.

A judge, a job that grades other runs (`judge: true`), may run on a
model of another maker that the program file names in `judges`, where
the estate's model gateway serves one on Claude's wire (GRF-4001 point
4). Every other template runs on Claude.

A template says how its jobs run (`runs`): `workspace`, a job an install
fires that works the workspace for no one person; `personal`, a job an
install fires for each person it names, acting for that person; or
`live`, tools alone for the hub's own agent. With no `runs` it is an
agent a conversation runs on. Where a job runs is never the template's:
the Vantage hub holds each install (GRF-5010).

**A tool is declared once, on the shelf** (ORC-1023). Each tool is one
file in the program's shelf folder: its product, how it gets its
authority, and its levels, lowest first. A level is a name in plain
words and what it may do, and holds every level below it. A template
names tools from the shelf by name and level, and writes none out; so
does a person's pack. A live session, a run on an item, and a job hold a
tool the same way, so a tool given to one is a tool every kind of agent
can hold. A live session holds what its person's packs name beside its
live templates' tools, each acting through the agent identity of the
template a person's conversation runs on (GRF-2017). A tool's reach lives in one place: a change to it vets again
every template that names it, and a tool taken off the shelf sets aside
each template that names it, saying which.
A session holds the tools it opened with until it ends: a Graft that
takes the lead picks a conversation up with that same set, whatever its
person's packs hold by then, and the next session takes the change.

**The hub reads the shelf from Graft** (ORC-1023 point 10). With the
templates, Graft tells the conversations' hub every tool on the shelf:
its description, its product's host, how it gets its authority, and each
level in words, with whether it changes something or sends something
out. Each template names the tools
and levels it holds, and which of their acts wait for a Send. The hub is
never told an address, a scope, a path, a call, a server's tool, or a
credential.

**An MCP server is held by its tools' names** (ORC-1023 point 4). It
takes every call on one path, so each level lists the server's tools it
may call. The gate reads each message whole and sends on what it read,
never the client's own bytes, so the server cannot find another tool in it
than the gate judged. It refuses a tool the level does not list before
anything else happens, so such a call never waits on a card. It takes the
other tools out of the server's list, on every answer and stream that may
carry one. The server's resources and prompts are refused, since no level
names them. So a tool the server adds is held by nobody until a level
names it.

**The grant is the boundary** (GRF-2010). A template's tools, with their
authority and scopes, are everything its agent may do, and inside them it
acts without asking. An act that needs a person's yes gets it in the
system it lands in. Each tool says whether it changes something, whether
that can be undone, and whether it sends something out of the estate. A
template that reads text from strangers and reaches private data may not
hold a tool that sends something out: Graft refuses to load it, unless
the template names it in `waits_for`, and each of its acts then waits
for the person's Send. Only a template whose person is there to click
may: a `live` one, or a conversation. A job has nobody to send it.

**Every tool is served** (GRF-2012). A conversation reaches its
template's tools only on the gate: a plugin's MCP server or a command
line in the sandbox works as it does on a laptop, with no key there. A
shelf tool names `serve`, the variable its client reads the address from, and
the gate gives each call the tool's own authority and holds it to the
tool's own reach. A template with an agent whose tool names no `serve` is
refused with why. A tool only the hub reads belongs to live templates
alone. A machine tool is a live template's or a workspace job's
(GRF-2018): a live template holds it unserved and lends each call to
the person who is there; a workspace job holds it served, and the gate
calls the hub action through the catalog hub's tool door as the
template's own agent, for the run's install, never lent to a person.
A personal job and a conversation hold none.

**A cluster is the person's, through the gate** (GRF-2009 point 3).
kubectl in the sandbox reaches a cluster as on a laptop: its kubeconfig
names a context at the gate, which lends each call the person's own
pass for that cluster, so the cluster's own rules decide what they may
do. The sandbox holds no cluster credential. Who holds the tool is the
person's packs.

**A cloud is the person's, through the gate** (GRF-2009 point 3). The
Azure command line in the sandbox reaches a cloud as on a laptop: it
calls the cloud's own hosts, its Resource Manager and its Microsoft
Graph, each a shelf tool of its own, and signs in as a managed identity
whose endpoint is the gate's. A call to a host a tool serves is carried
to the gate, which answers as that host, reads the call, and lends it.
So an address the cloud answers with, such as the next page's or a long
operation's, is followed through the gate as any other. The gate carries
no other host, and makes no stand-in for one. The gate answers a stand-in, a token that
carries only the session's secret and is worth nothing past the gate,
and lends each call the person's own pass for that cloud, held to the
tool's level, so the cloud's own roles decide what they may do. The
Azure command line sends a token only over TLS, so the handle port
answers TLS too, with a certificate of the gate's own, and one for each
served host, that the sandbox trusts and that sign nothing else.

**Another tenant is reached under the same grant** (GRF-2009 point 7). A
shelf tool may name another tenant of the sign-in provider. The person's
one grant, given at home, makes a pass there through an agent identity the
template has there, so nobody signs in twice and Graft keeps nothing more.
That tenant's own consent decides whom the agent may act for. The gate
tells one tenant's call from another's by the stand-in it made for that
sign-in, which picks among the tools the session holds and adds none. A
refusal there says nothing of the grant, so it never drops it.

**A second forge is the person's, through the gate** (GRF-2016). The
program names one forge. Where an estate keeps repositories on another
that takes a token of its own sign-in provider, a shelf tool serves that
forge to git: a repository is cloned by its usual address, and the gate
lends each call the person's own pass there, so that forge's own rules
decide what they may do. A level that changes nothing fetches and never
pushes.

**The public web is read by the gate** (GRF-2015). The sandbox has no
route out. A conversation reads a public page through its `fetch`
tool: the gate fetches it, by GET with no credential, from a public
address, and only an address the conversation was given from outside
its agent: its person's words, a web search the model ran, or a link
on a page it read. An address the agent made up, such as one with a
secret in its query, is never fetched.

**A served act that waits goes on the person's Send** (GRF-2014). In a
conversation on the shared host, an act of a served tool that waits (a
`tools/call` to an MCP server, any call past a read to another product)
never reaches the product when the agent makes it. The gate keeps only
its shape, a hash of its inputs, and hands the inputs to the hub, which
shows the person a card that says what will go, with Send and Cancel.
The agent hears that it waits. On Send the hub hands the inputs back:
Graft checks they are the act's shape, lends the call its tool's
authority from the person's packs again, makes it once, and forgets the
act. The card shows what the tool said: an MCP server answers a tool
that failed with a 200 too, so Graft reads the tool's own answer to a `tools/call`, through an MCP
tool or sent as JSON-RPC through another, and
one it cannot read failed. Cancel forgets it. The agent hears how it went with the person's
next message. A pack's sending tool, which a template with all three
risks would refuse, waits in a conversation this way, and is left off a
job.

**The forge, for its repositories alone** (ORC-0077 point 7). Git in the
sandbox reaches the forge through the gate's forge door, which adds the
forge's token. A conversation on a template that names `repositories` is
lent fetch and push for those with the forge's token. One whose
template or person's pack holds a forge tool is lent every repository
under the estate's owners at the forge, which the program file names,
with its person's own sign-in at the forge, which they give once on
Graft's page, so the forge holds each push to what they may do
(GRF-2016). That is what the person's own machine reaches, so one
conversation carries a job across every repository it touches, as it
would there (ORC-0074). A repository the estate withholds is fetched and
never pushed to. A chat reads and a builder changes (ORC-0080): a template
that says `systems: read` holds a person's forge, clusters, and clouds at
the level that changes nothing, so the person's pack stays one and the
template decides. A plugin only some people may read is fetched into a
conversation as its person, so one who may not read it works without it.
One on any other template is lent nothing, and a refusal says
why. A conversation that lands signs its
landing proof through the gate's sign door, so the key stays in Graft.
Who protects a branch or a path is the forge's own rules, never Graft's.

**What it needs from the estate** (GRF-6010). A template asks the estate
only for grants Graft may not give itself: a token for its own agent
where it signs in as one, and the tier on a machine tool's action: for
a live template, through the people its access lets in, and for a
workspace job, through a grant that names Graft's machine token. Its sandbox needs nothing of its own: every template's
sandbox record is a run of one action, which an admin grants once, and
starts from the program's SandboxTemplate unless the template names its
own in `sandbox`. Its catalog entry lists every piece, found or missing,
and how to give it.

**In the catalog.** Each template is a catalog entry, with its version,
its owner, what it may reach, and whether it is `hosted`: every template
with an agent is. The entry is the inventory's: who sees it decides
nothing about who may use the template.

**Who may use it.** The Vantage hub says so (ORC-2008). Graft tells it
which templates exist (`PUT /api/v1/runtime/templates`): when its line
to the hub opens, on every pass over the templates, and after a
version's tests run. Each read-back then names the copy that runs, by
its version and its mark, or why none does. A new version waits at the
hub for an admin's yes only when its reach changed, and the approved one
runs meanwhile, from the copy Graft keeps of each version. A version
that changes only its words is approved by itself, and its tests gate it
(GRF-5016). While the hub names no copy, nothing runs.

## Conversations on the shared host

The hub starts a conversation; Graft runs it (ORC-0077 point 4). The
leading Graft holds one line to the hub as its shared host, and each
start or resume opens the conversation's own sandbox. Graft reads the
conversation back from the hub first, and opens one only for the person
the hub names, while the hub still runs it here, with budget left. The
budget is the hub's: the gate holds the conversation to what its person
may still spend. A quiet conversation holds no sandbox; its files are
kept in the hub between sandboxes, so a resume finds its session and its
work (ORC-0077 point 9). A release never stops a conversation: its
runner goes on in its sandbox while Graft restarts, and the next Graft
picks it up where it stands (GRF-1005).

A sandbox is held to its template's `ceiling`, else the program's, else
1Gi and one core (ORC-0077 point 15). Past the memory ceiling the kernel
kills a command the agent runs before it kills the agent, which reads
that and goes on. If the agent is killed too, the person reads why, and
the next sandbox's agent is told first.

### Jobs an install fires

An admin installs a job template into one workspace in Vantage, and the
install is the consent (VAN-3106, ORC-0062). The hub holds the install,
its switches, and its trigger, and fires each run as a conversation on
the shared host (ORC-0077 point 1). Its read-back names the job: the
install, the hub's run, the workspace, the mode, who turned it on, and
what the install lets a run do (`acts`). The budget is what the install
may still spend. A job's call as its person names the hub's run and its
install (`X-Vantage-Run`, `X-Vantage-Run-Kind: routine:<install>`), so
the hub holds it to what the install lets a run do. The gate adds both;
a sandbox cannot leave them off. Each turn that ends is the run's entry
in the catalog, with its install, run, and cost.

**Acting for a person** (GRF-5013). A tool that acts as the person uses
the person's one grant at the sign-in provider. Turning a job on asks
nobody anything. The hub asks Graft on the events port whether it holds
the person's grant (`GET /v1/people/{person}/pass`); when it does not,
the person's next visit to the hub sends their page, silently, to
Graft's `GET /api/consent?silent=1&person=<them>&return=<the same page>`.
That route stands outside Graft's front door and reads no identity from
it. Graft sends them to the provider, which shows no prompt where the
estate's admin consented for Graft's sign-in; the provider answers at
`/api/consent/callback`; and Graft keeps the grant sealed, under the
person the provider signed in and only when that is the person the hub
named, and sends them back to `return` with `graft=granted`,
`graft=declined`, or `graft=refused` and a `reason`. Only an
`access_denied` the person chose is a decline; any other error is a
refusal, with the first line of the provider's `error_description`.
Graft sends a person back only to an origin `GRAFT_CONSENT_RETURN` names,
the Vantage hub's by default. Each pass is the template's agent identity
on behalf of the person, so the history names both. A call with no grant
is refused, and says so.

**Working the hub's items** (GRF-5012). A workspace job may work the
items of the workspace its install is in, as its template's own agent: a
tool with `authority: hub` calls the hub's API at the paths it names.
The agent's token is an automation token an admin makes with `workspace:
installs`. Only the gate holds it; the sandbox holds the session's
secret alone. Every call names the run's install in `X-Vantage-Install`,
and the hub narrows the token to that install's workspace. Under the
install's `acts: suggest` the agent is told to change nothing itself and
to say each change in a note or a proposal; `do` lets it act. Who may do
what on an item stays the hub's to judge on every call.

A person's own conversation that reaches the hub with their pass names
one run for the whole conversation, its session, in `X-Vantage-Run`. A
claim it holds and a wait it asks for stay its own when it resumes in a
new process, so the hub wakes it when that wait ends.

**A fenced job** (`fence: own`) writes only to its person's restricted
area. The hub holds the fence on every write (VAN-2024); Graft carries
the template's word to the hub and keeps none of the run's words.

### Live sessions for the hub's own agent

A person who is there talks to the hub's own agent, which runs inside the
hub with no sandbox (ORC-0063). Its tools outside the hub are a template
that runs `live`: tools, how each gets its authority, and its risks. It
names no image, model, instructions, budget, or tests, because it has no
agent of its own, and no tool that calls the hub, because the hub's agent
already holds the hub's. It is a catalog entry like any other.

A live template says whose tools it names (ORC-0067). `covers: workspace`
names tools over a system a team uses: an admin installs it into one
workspace, and the install is the consent of the people it names.
`covers: personal` names tools over what belongs to one person, their
mail, calendar, chat, and files: an admin switches it on for the whole
organization once, with its version, and that is every person's consent.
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
  },
  "apps": { "mail": "read" }
}
```

`apps` are the apps an admin of the hub holds the person's agent back in,
and the most it may do there: `none`, `read`, or `change`, which reaches
nobody else. Graft holds each tool of the session at its highest level
within that. A limit only narrows what a template or a pack gives. A
conversation on the shared host reads back the same.

`grants` are the live templates the hub gives the person. `version` 0
takes the version the hub says runs. A workspace template is named with the
install that covers the person, which Graft reads back: it must be of
that template and workspace, of mode `live`, on, and name the person. A
personal template is named alone, as `{ "template": "mail" }`, and Graft
reads the organization's switch back
(`GET /api/v1/switches/{template}?person=`):

```json
{ "template": "mail", "version": 3, "on": true, "by": "admin@example.com", "covers": true }
```

The switch must be on, and `covers` must say the person is one of the
organization's. It names the version for this person, so an admin can go
back, or try a newer one with a few people first. The version it names
serves from Graft's own templates or from the copy Graft keeps of it. A template that fails any of this is skipped, with
why, and the session holds the rest. `hub` is what the hub declares of
its own tools, the way a template does.

Graft answers the session's secret, once, with its tools:

```json
{
  "session": "live_01JZ...",
  "secret": "...",
  "until": "2026-01-01T12:00:00Z",
  "grant": true,
  "tools": [{ "id": "desk.send", "tier": "person", "waits": true }],
  "hub_tools": ["files.preview"],
  "skipped": [],
  "all_risks": true,
  "hub_waits": ["vantage_publish"],
  "max_file": 262144000
}
```

Only the one sender the estate names (`GRAFT_LIVE_SENDER`, the hub) may
open a session, because the answer is a secret. `grant` says whether
Graft holds the person's grant; without one the hub sends them through
the pass before a tool that acts as them works.

**Call.** The hub's agent lists and calls the session's tools on the
gate, with the secret: `GET /tools` and `POST
/tools/<template>.<tool>/call` with `{ "inputs": { ... } }`. A tool that
acts as the person is called with a pass traded for their one grant,
held to the tool's paths and methods. A machine tool goes through the
hub's tool door, lent to the person. Past a read, a tool that names its
`calls` makes only those: the mail template's draft tool may `POST
/v1.0/me/messages` and may not `POST /v1.0/me/messages/{id}/send`,
whatever scopes the person's pass carries. A file crosses as bytes:
`file` sends one and `save` takes one, so the hub turns a Word or Excel
file into text and back and the model never reads its bytes. A save
carries the version stamp it read and keeps the file's label, and the
product's 412 and 423 come back as a file that changed and one open
somewhere (VAN-5028). A file past 10 MB, or a part of one, crosses as a
stream: `GET` or `PUT /tools/<template>.<tool>/file`, with the product's
path and query in the headers `Graft-Path` and `Graft-Query`, the file's
own bytes as the body, `Range` on a read, and the stamp in `If-Match` on
a save (none makes a new file). It takes files up to `max_file` bytes,
250 MB. The product's status and headers come back as they are under
`Graft-Answer: product`; the gate's own refusal is a call's JSON under
`Graft-Answer: gate`. The gate keeps a save on its disk while it checks
the label, and of the file as it is now reads only the parts that name
it. A `hub_only` tool is in no agent's list: its answer is a key for the
person's browser, and the hub calls it. The session's answer names such
tools apart, in `hub_tools`, so the hub knows what it holds and never
offers one to its agent. Nothing of a call is kept: Annals gets the
call's shape.

**The three risks, on the whole set.** When a session opens, Graft checks
the set it holds: every template's risks and the hub's. A set that reads
text from strangers, reaches private data, and can act is never refused.
In that session every tool that sends out waits (ORC-0068): the
templates' are held by the gate, and `hub_waits` names the hub's own for
the hub to hold.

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
lives an hour at most. Nobody is there to click, so its session sends no
act: an act that waits is left as a card for its person to send later.

**End.** `DELETE /v1/live/{session}` when the person left. The secret
stops working at once. A session the hub never ends stops after 12 hours.

## Versions and test tasks

A template carries a version and test tasks, each with words its answer
must hold. Graft runs a version's tests once, in a sandbox of its image,
and keeps how they went. A test acts for nobody, so it lends no tool. Its
agent is told which tools its conversations have and says what it would
do with them, and a failed task keeps how its answer began. A test the
sandbox, its session, or its runtime could not run is no result: Graft
keeps nothing and tests the version again on its next pass. A version
serves its first group (`release`) alone until its tests pass, then
everyone the hub lets use the template.

## The gate

No credential of any kind enters a sandbox (GRF-2009): no model key, no
cloud key, no token for a person. A sandbox holds its session's secret,
which reaches nothing but Graft's handle port, and every model call and
tool call leaves through it.

- **The model.** The sandbox's engine calls the model at the handle
  port's `/model/`, with its session's secret; the gate passes the
  model's messages alone to the provider and adds the credential, which
  only Graft's container holds. It counts each answer's tokens and
  refuses the next call once the session's priced spend reaches its
  budget (GRF-4001).
- **A tool that acts as the person.** For a product that already judges
  each person: their files, their mail, their tracked work. The person
  passes through the estate's sign-in provider once; what lets a template
  act for them is a conversation of theirs, an install that names them
  (GRF-5010), or a live session the hub opened for them (ORC-0063). Graft
  keeps the one renewing grant that yields, sealed with a key from the
  estate's vault, and trades it for a pass that names the template's
  agent and the person, for that one product, for minutes. A product may
  be an MCP server, one Streamable HTTP endpoint: when the body is a
  JSON-RPC request, the gate sets the MCP headers from it
  (`MCP-Protocol-Version`, `Mcp-Method`, and `Mcp-Name` for `tools/call`,
  `resources/read`, and `prompts/get`, base64 in `=?base64?...?=` when
  not plain ASCII), so they always say what the body says. A body that
  names no version gets the version the server speaks in `params._meta`:
  the gate asks each server once with `initialize`, offering
  `2026-07-28`, keeps what it answers, and asks again after the server
  refuses a call.
  A session's own client opens each server with `initialize`, which a
  server of `2026-07-28` alone refuses. The gate asks each server once
  with `server/discover`. For one that answers it, the gate answers the
  client's handshake, its notices, and its `ping` in the server's place,
  and gives each other request the version, client, and headers the
  server wants. Any other server gets the client's messages as they are.
- **A tool that acts as a narrow machine identity.** For a shared system,
  through the hub's tool door: lent to the person, on a live template,
  or to the template's own agent, on a workspace job (GRF-2018).
- **Reach is the smallest of three.** The person's own (a pass never
  widens what they may do), the template's (its scopes, its paths, and
  whether it may change anything), and the session's (the secret names
  one conversation or one live session, only while it is open).
- **Every call's shape goes to Annals**: the tool, how it got its
  authority, the person, the agent, and how it ended. Never its inputs or
  its answer.

## What it costs

A session's cost is what Graft counts itself (GRF-6007): the gate's
tokens from each answer as it passes, priced from each model's own
catalog entry, and its sandbox's running time, priced from the program
file's `prices.sandbox`. A call whose usage cannot be read, a model with
no entry or no price, an entry that could not be read, and a sandbox with
no price leave the cost unknown, never zero. The program file holds no
model price.

## What Graft asks of the catalog hub

| Need | Contract |
|---|---|
| A template's entry | An `agent_template` entity Graft's source writes, with its version, owner, tools, risks, `hosted`, `setup`, and the relations to its model and image (GRF-5009). |
| Who a grant lets in | `POST /v1/access/lets-in`: whether the program file's grants (`admins`, a template's `release`) let a person in, judged on their own record. |
| A sandbox's record | A run of the sandbox's action, asked by Graft for the person and reported `running`, then `succeeded` or `failed`, with its peaks (GRF-1007). |
| A job turn's entry | An `agent_run` entity, with its install, run, and cost, so the hub meters each install. |
| A machine tool | An action with `tool: { tier }`, called through the tool door on the template's action: lent to the person for a live session, or to the template's own agent (`as.agent`, Orrery 3.85.0) for a workspace job (GRF-2018). |

## What Graft asks of the rest of the suite

| Member | What Graft does |
|---|---|
| Vantage | Starts every conversation and job, holds each install and switch, and judges every write a conversation makes. Graft reads each back before it acts on it. |
| Annals | Gets each call's shape and each signature. Graft runs while Annals is down. |
| The incident desk | Gets Graft's heartbeat. |

## Crossings

Graft reaches each of these through an adapter, and names no estate:

- **The forge.** GitHub and GitLab: a clone address and its credential,
  for the forge door.
- **The agent runtime.** Claude Code, behind the engine: run a session
  in a directory with a model and a time limit, and answer what it
  consumed.
- **The sandbox service.** A Sandbox Graft makes from the estate's
  template, or a pod per session (GRF-1007).
- **The sign-in provider.** Consent, grant, and pass (GRF-5013).
- **The vault.** The key that seals each person's grant.
