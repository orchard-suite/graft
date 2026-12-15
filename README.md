# Graft

Graft hosts agent conversations. A Vantage hub starts a conversation on
an agent template a person picked, and Graft runs it in a sandbox of its
own. Every call the agent makes out of the sandbox, to a model, a tool,
or the forge, passes Graft's gate, which adds its authority after the
call has left the sandbox. The sandbox holds no credential.

Graft plans, approves, and lands nothing (ORC-0077 point 7). A
conversation on a template that changes repositories lands its own work,
the way the repository's own instructions say, with the forge lent by the
gate for those repositories alone.

## What it hosts

- **Conversations.** A person's conversation, or a job an install fired,
  runs on an agent template: its model, its instructions, its tools, its
  image, and the repositories it may change. A template is the agent;
  there are no kinds of run (ORC-0077 point 10). An item a person hands
  to an agent enters at build, as a conversation whose first message is
  the item.
- **Live sessions.** The hub's own agent calls a `live` template's tools
  for a person who is there, through the gate.
- **Sprout's seats.** A seat's turns, and the computer a seat may ask for.
- **Template tests.** Each template version's test tasks, run once, in a
  sandbox of its image, before it serves everyone.

## Settings

- The **program file** belongs to the platform admin: the forge, who runs
  Graft's page, the repositories a conversation may land in, the limits,
  the price sheet, and the folder of agent templates. One Graft serves one
  program.
- Each **agent template** is one file in that folder, parsed strictly.
  Graft ships none.

Who may use a template is the hub's access on its catalog entry, never a
list here. `docs/runbook.md` lists every setting and every environment
variable.

## Read more

- `docs/design.md`: what Graft does and why.
- `docs/architecture.md`: how the code is laid out.
- `docs/runbook.md`: how to run it.

## Develop

```bash
make check                 # lint and tests
make                       # ./graft for this machine
make image                 # the image, for linux/amd64
```

The tests need git, Postgres's binaries (`initdb` and `postgres`) or
`GRAFT_TEST_DATABASE_URL`, and no network. `make run` serves the page
with sign-in off; it needs a program file, `GRAFT_DATABASE_URL`, and the
hubs' and the forge's settings.

## Operate

`docs/runbook.md`. The deployment's manifests live with the estate that
runs it, not here.
