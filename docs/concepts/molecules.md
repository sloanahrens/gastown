# Molecules

Molecules are workflow templates that coordinate multi-step work in Gas Town.

## Molecule Lifecycle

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

**Polecat molecules:** a polecat dispatch bonds its work formula root-only
(`bond_root_only` in the town's `daemon.json`), so the dispatch creates one root
marker: the molecule root, with no poured steps. The checklist is the attached
formula as `bd cook` produces it; `gt prime` renders those steps inline from the
formula, not from any bead. Nothing advances a step, because there is no step
bead to advance: the seat works the checklist and runs `gt done`. The molecule
keeps no step statuses, so its history is the root marker's events, which the
daemon's history archive writes out; to read a past dispatch, query that archive
([Querying the town's history archive](../guides/town-history-queries.md)).

**Pour** (`bd mol pour`): creates a persistent mol. Its steps are stored as beads
and sync like any other bead (`bd dolt push` / `bd dolt pull`). Use it for work
you want to keep in the database, such as feature work that spans sessions.

## Core Concepts

| Term | Description |
|------|-------------|
| **Formula** | Source TOML template defining workflow steps |
| **Protomolecule** | Frozen template ready for instantiation |
| **Molecule** | Active workflow instance: a root issue, plus the step children a pour gives it |
| **Wisp** | Ephemeral molecule for patrols and polecat work (never synced) |
| **Root marker** | The one bead a polecat dispatch bonds, with no poured steps; `gt prime` renders its checklist from the cooked formula |
| **Pour** | `bd mol pour`: persistent mol whose steps sync like any other bead |

## How Agents See Steps

Agents do NOT use `bd mol current` or `bd close <step-id>` for formula workflows.
Instead, formula steps are rendered inline when the agent runs `gt prime`:

```
**Formula Checklist** (10 steps from mol-polecat-work):

### Step 1: Load context and verify assignment
Initialize your session and understand your assignment...

### Step 2: Set up working branch
Ensure you're on a clean feature branch...
```

The agent works through the checklist and runs `gt done` when complete.

## Molecule Commands

### Beads Operations (bd)

```bash
# Formulas
bd formula list              # Available formulas
bd formula show <name>       # Formula details
bd cook <formula>            # Formula → Proto

# Molecules (data operations)
bd mol show <id>             # Proto details
bd mol wisp <proto>          # Create an ephemeral wisp
bd mol bond <proto> <parent> # Attach to existing mol
```

### Agent Operations (gt)

```bash
# Hook management
gt hook                    # What's on MY hook?
gt prime                   # Shows inline formula checklist
gt mol attach <bead> <mol>   # Pin molecule to bead
gt mol detach <bead>         # Unpin molecule from bead

# Patrol dispatch
gt sling mol-pr-feedback-patrol <rig>   # Dispatch a patrol formula run
```

## Polecat Workflow

Polecats receive work via their hook — one root marker, the bonded molecule
root, attached to an issue, with no step beads. They see the formula checklist
inline when they run `gt prime` and work through each step in order.

### Polecat Workflow Summary

```
1. Spawn with work on hook
2. gt prime               # Shows formula checklist inline
3. Work through each step
4. Persist findings: bd update <issue> --append-notes "..."
5. gt done                # Submit, preserve handoff metadata, exit
```

### Molecule Types

| Type | Command | Storage | Use Case |
|------|---------|---------|----------|
| **Wisp** | `bd mol wisp` | `.beads/` (ephemeral, never synced) | Polecat work, patrols, operational loops |
| **Pour** | `bd mol pour` | `.beads/` (persistent, synced) | Feature work you want to keep in history |

**Heuristic**: If the work should stay in the database and sync with git, pour it.
Operational work that is frequent or disposable belongs in a wisp.

## Patrol Workflow

A patrol formula (`wisp_type = "patrol"`, `scan_interval_seconds`) is dispatched
by the daemon: its `scheduled_slings` patrol slings the formula on an interval
(internal/daemon/scheduled_slings.go), and `patrol_scan` restarts a session that
died still holding the run. The session works the checklist and starts the next
cycle by reopening the cycle's own step beads
(internal/formula/formulas/mol-pr-feedback-patrol.formula.toml, `loop-or-exit`); a
session near its context limit hands off instead (`gt handoff`).

## Best Practices

1. **Persist findings early** — `bd update <issue> --append-notes "..."` before session death
2. **Run `gt done` when complete** — mandatory for polecats (pushes, submits to MQ/PR path, exits)
3. **Report discovered work** — `gt done --finding`; the town files the bead, don't fix it yourself
