# Molecules

Molecules are workflow templates that coordinate multi-step work in Gas Town.

## Lifecycle

```
Formula (source TOML) ─── "Ice-9"
    │
    ▼ bd cook
Protomolecule (frozen template) ─── Solid
    │
    ├─▶ bd mol pour ──▶ Mol (persistent) ─── Liquid
    │
    └─▶ bd mol wisp ──▶ Wisp (ephemeral) ─── Vapor
```

A **pour** (`bd mol pour`) creates a persistent mol whose steps are stored as
beads like any other. Use it for work that spans sessions and should stay in
the database. A **wisp** (`bd mol wisp`) is ephemeral and never synced; patrols
and other frequent, disposable work use it. `bd formula list`, `bd formula show`
and `bd mol --help` list the data operations; `gt mol attach <bead> <mol>` and
`gt mol detach <bead>` pin a molecule to a bead.

## Polecat molecules

A polecat dispatch bonds its work formula root-only (`bond_root_only` in the
town's `daemon.json`): one root marker, the molecule root, with no poured
steps. The checklist is the attached formula as `bd cook` produces it, and
`gt prime` renders its steps inline (for example "Formula Checklist (10 steps
from mol-polecat-work)"). Nothing advances a step, because there is no step
bead: the seat works the checklist in order and runs `gt done`. Agents do not
use `bd mol current` or `bd close <step-id>` for these formulas.

The molecule keeps no step statuses, so its history is the root marker's
events, which the daemon's history archive writes out; to read a past dispatch,
query that archive
([Querying the town's history archive](../guides/town-history-queries.md)).

```
1. Spawn with work on the hook
2. gt prime        # formula checklist inline
3. Work each step; persist findings: bd update <issue> --append-notes "..."
4. gt done         # submit, preserve handoff metadata, exit
```

## Patrol molecules

A patrol formula (`wisp_type = "patrol"`, `scan_interval_seconds`) is dispatched
by the daemon: its `scheduled_slings` patrol slings the formula on an interval
(`internal/daemon/scheduled_slings.go`), and `patrol_scan` restarts a session
that died still holding the run. The session works the checklist and starts the
next cycle by reopening the cycle's own step beads
(`internal/formula/formulas/mol-pr-feedback-patrol.formula.toml`,
`loop-or-exit`); a session near its context limit hands off instead
(`gt handoff`).

## Best practices

1. Persist findings early with `bd update <issue> --append-notes "..."`, before
   the session dies.
2. Run `gt done` when complete: it is mandatory for polecats (pushes, submits
   for landing, exits).
3. Report discovered work with `gt done --finding`; the town files the bead,
   so do not fix it yourself.
