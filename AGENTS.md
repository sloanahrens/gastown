# Agent Instructions

**CLAUDE.md** is generated locally for each clone and ignored by git, so a fresh clone does not have one. Read [Understanding Gas Town](docs/overview.md) for the project overview instead.

This file exists for compatibility with tools that look for AGENTS.md.

> **Recovery**: Run `gt prime` after compaction, clear, or new session, and `gt hook` to find your assigned work

Full context is injected by `gt prime` at session start.

## Build and test

Before changing a build or test entry point, read its recipe in the `Makefile`; the lines here only say when to reach for each target.

- `make lint`: when your branch touches prose, so the doc and comment rules run before a reviewer sees it.
- `make presubmit`: as the cheap first look before submitting; `gt done` runs it for you.
- `make gate`: once, on a branch you believe is finished — the landing worker runs it on the merged tree.
- `make test`: when you need the container tiers. It needs a container slot, so run it under `gt slot run`.
- `make build`: only to check that the tree compiles; the targets above build it too.
- `make install`: to move the town onto merged `origin/main` — to exercise a local build instead, use `make install-local` with a temporary `INSTALL_DIR`.

A bare `go build` or `go test` fails on the ICU headers on macOS; the make targets export the flags for you.

## Architecture in five lines

Before changing how sessions are supervised or how work is landed, read [Understanding Gas Town](docs/overview.md). Before changing where beads are stored, read [Dolt Storage Architecture](docs/design/dolt-storage.md). Before moving a component to another host or cluster, read [Moving a component: metrics checklist](docs/metrics.md). The lines below are orientation only.

- The daemon is one Go process: it supervises agent sessions and is the only thing that restarts one.
- Its landing worker gates and merges branches that `gt done` marked ready, and is the only non-human route to `main`.
- Polecats are workers with persistent identity and ephemeral sessions: one bead, one branch, then `gt done`.
- Beads, mail and work history live in Dolt on port 3307; `bd` and `gt` read and write it.
- Forgejo is the origin the landing path merges into; GitHub is a read-only push mirror — before changing either, read the [Forgejo-primary landing design](docs/design/forgejo-primary-landing.md).

## Work and landing

Push your branch by name and submit it with `gt done --bead <id>`; the polecat steps are in [the role template](internal/templates/roles/polecat.md.tmpl). Before you submit, read how a branch lands in [docs/architecture.md](docs/architecture.md).

To reach the operator or overseer use `gt escalate`, `gt ask` or a comment on your bead; do not send mail or nudges.
