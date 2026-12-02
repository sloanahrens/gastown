# Understanding Gas Town

Gas Town is an orchestration layer that treats AI agent work as structured data.
Every action is attributed. Every agent has a track record. Every piece of work
has provenance.

As AI agents become central to engineering workflows, teams face new challenges:
accountability (who did what, which agent introduced this bug), quality (which
agents are reliable, which need tuning), efficiency (how to route work to the
right agent), and scale (how to coordinate agents across repos and teams).

The daemon is not an agent. It is a Go process that supervises agents and lands
work: it is the only process that kills or restarts a session, and its landing
worker is the only route to main
([ADR 0003](adr/0003-one-supervisor-no-idle-llm.md),
[ADR 0004](adr/0004-daemon-lands-work.md)).

| Role | Description | Lifecycle |
|------|-------------|-----------|
| **Polecat** | Worker with persistent identity, ephemeral sessions | Daemon-supervised ([details](concepts/polecat-lifecycle.md)) |
| **Crew** | Persistent worker with own clone | Long-lived, user-managed |

## The repositories

| Repository | What it is |
|------------|------------|
| gastown (this repository) | the orchestrator and landing system; read its [architecture](architecture.md). |
| [organic-mechanic](https://github.com/sloanahrens/organic-mechanic) | om, the code reviewer that returns a verdict on a diff. |
| [history-man](https://github.com/sloanahrens/history-man) | hm, search over the town's beads, docs, review verdicts and commit messages. |
| [beads](https://github.com/sloanahrens/beads) | bd, the issue tracker the town stores its work in (a fork). |
| [fractals-nextjs](https://github.com/sloanahrens/fractals-nextjs) | a fractal explorer web app the town builds and deploys. |
| [arkansas-beaver-committee](https://github.com/sloanahrens/arkansas-beaver-committee) | a static web site the town builds and deploys. |
| [agent-lab](https://github.com/sloanahrens/agent-lab) | a Go library for model calls and review evaluation. |
| [toolbox](https://github.com/sloanahrens/toolbox) | small hand-run tools for the operator. |
| [mango](https://github.com/sloanahrens/mango) (private) | a data analysis application. |
| devops (private) | cloud deploy, the auth broker and host setup. |

The operator's handbook lives in a private repository.

## One piece of work

A piece of work takes this path ([the town in ten lines](architecture.md#the-town-in-ten-lines)):

1. A person files it as a bead, a record in Dolt that agents read and write with `bd` ([the data plane](architecture.md#the-data-plane)).
2. The spec dispatcher slings the shaped bead to a free polecat in a sandbox ([the control plane](architecture.md#the-control-plane)).
3. The polecat works in a worktree and runs `gt done`, which marks its branch ready to land and never pushes `main` ([the agents](architecture.md#the-agents)).
4. The landing worker builds `land/<bead>` and merges only when the gate and om review are green on that candidate ([the life of a piece of work](architecture.md#the-life-of-a-piece-of-work)).
5. What a machine cannot decide becomes an item in the attention queue, where a person looks ([attention: how the town asks for a human](architecture.md#attention-how-the-town-asks-for-a-human)).

## Where to read next

- Before changing how any part of the town works, read [architecture.md](architecture.md) - every moving part of the town and how one piece of work travels from an idea to a published commit.
- When a term in a doc or a command name is unfamiliar, check [glossary.md](glossary.md) - the terms: MEOW, GUPP, NDI, town and rig.
- When you want the reason a feature exists, read [why-these-features.md](why-these-features.md) - the rationale: the work ledger, attribution, work history and capability-based routing.
- Before reasoning about what a polecat does between sessions, read [concepts/polecat-lifecycle.md](concepts/polecat-lifecycle.md) - the polecat's three lifecycle layers and its operating states.
- When you configure the town, run a command, or write a formula, read [reference.md](reference.md) - technical reference for Gas Town internals.
