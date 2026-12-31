# Property Layers: Multi-Level Configuration

> Implementation guide for Gas Town's configuration system.

## Overview

Gas Town uses a layered property system for configuration. Properties are
looked up through multiple layers, with earlier layers overriding later ones.
This enables both local control and global coordination.

## The Four Layers

```
┌─────────────────────────────────────────────────────────────┐
│ 1. WISP LAYER (transient, town-local)                       │
│    Location: <rig>/.beads-wisp/config/                      │
│    Synced: Never                                            │
│    Use: Temporary local overrides                           │
└─────────────────────────────┬───────────────────────────────┘
                              │ if missing
                              ▼
┌─────────────────────────────────────────────────────────────┐
│ 2. RIG BEAD LAYER (persistent, synced globally)             │
│    Location: <rig>/.beads/ (rig identity bead labels)       │
│    Synced: Via git (all clones see it)                      │
│    Use: Project-wide operational state                      │
└─────────────────────────────┬───────────────────────────────┘
                              │ if missing
                              ▼
┌─────────────────────────────────────────────────────────────┐
│ 3. TOWN DEFAULTS                                            │
│    Location: ~/gt/config.json or ~/gt/.beads/               │
│    Synced: N/A (per-town)                                   │
│    Use: Town-wide policies                                  │
└─────────────────────────────┬───────────────────────────────┘
                              │ if missing
                              ▼
┌─────────────────────────────────────────────────────────────┐
│ 4. SYSTEM DEFAULTS (compiled in)                            │
│    Use: Fallback when nothing else specified                │
└─────────────────────────────────────────────────────────────┘
```

## Lookup Behavior

### Override Semantics (Default)

For most properties, the first non-nil value wins:

```go
func GetConfig(key string) interface{} {
    if val := wisp.Get(key); val != nil {
        if val == Blocked { return nil }
        return val
    }
    if val := rigBead.GetLabel(key); val != nil {
        return val
    }
    if val := townDefaults.Get(key); val != nil {
        return val
    }
    return systemDefaults[key]
}
```

### Stacking Semantics (Integers)

For integer properties, values from wisp and bead layers **add** to the base:

```go
func GetIntConfig(key string) int {
    base := getBaseDefault(key)    // Town or system default
    beadAdj := rigBead.GetInt(key) // 0 if missing
    wispAdj := wisp.GetInt(key)    // 0 if missing
    return base + beadAdj + wispAdj
}
```

This enables temporary adjustments without changing the base value.

### Blocking Inheritance

You can explicitly block a property from being inherited:

```bash
gt rig config set gastown auto_restart --block
```

This creates a "blocked" marker in the wisp layer. Even if the rig bead
or defaults say `auto_restart: true`, the lookup returns nil.

## Rig Identity Beads

Each rig has an identity bead for operational state:

```yaml
id: gt-rig-gastown
type: rig
name: gastown
repo: git@github.com:sloanahrens/gastown.git
prefix: gt

labels:
  - status:operational
  - priority:normal
```

These beads live in the rig's database, so all clones of the rig see the same state.

## Rig Control

### Level 1: Park (Town-Local)

```bash
gt rig park gastown --reason "local upgrade"   # dispatch + daemon skip the rig
gt rig unpark gastown                          # allow dispatch and auto-start
```

- Stored as one record `{since, by, reason}` on the rig's entry in
  `mayor/rigs.json` (gt-y3pgh.4). `gt rig park` / `gt rig unpark` are its only
  writers; `gt rig config` refuses the `status` key.
- Read through the config kernel (`townconfig.IsParked`) by dispatch and the
  daemon, failing closed: if the town config does not load, every rig reads
  as parked.
- Only affects this town
- Use: Local maintenance, debugging
- Older gt versions stored park as `"status": "parked"` in
  `.beads-wisp/config/<rig>.json`. Such a rig still reads as parked;
  `gt rig park --migrate` moves the record into `mayor/rigs.json`.

### Level 1b: Dispatch Hold (Town-Local, Dispatch Only)

```bash
gt rig hold gastown --reason "drain the landing backlog"   # new automatic dispatches skip the rig
gt rig release gastown                                     # automatic dispatch resumes
```

- Stored as a `dispatch_hold` record `{since, by, reason}` on the rig's entry
  in `mayor/rigs.json` (gt-vty1v). `gt rig hold` / `gt rig release` are its only
  writers.
- Stops the automatic dispatchers only — the spec dispatcher and its background
  slings read it through `dispatch.RigHold`.
  Running polecats, the daemon's auto-start and a `gt sling` an operator types
  are untouched, which is the difference from park.
- Read off the registry (`townconfig.DispatchHeldReason`), failing closed: a
  registry that is present and does not load holds the rig. The town-wide
  operator hold file wins over every rig's record.
- The hold and the park record are separate: each command owns one and neither
  changes the other.
- Use: let a landing backlog drain while running work finishes

### Level 2: Dock (Global, Persistent)

```bash
gt rig dock gastown      # Set status:docked label on rig bead
gt rig undock gastown    # Remove label
```

- Stored on rig identity bead
- Syncs to all clones via git
- Permanent until explicitly changed
- Use: Project-wide maintenance, coordinated downtime

### Daemon Behavior

The daemon checks both levels before auto-restarting: the park record in
`mayor/rigs.json` (fail closed), then the rig bead's `status:docked` label.

## Configuration Keys

| Key | Type | Behavior | Description |
|-----|------|----------|-------------|
| `auto_restart` | bool | Override | Daemon auto-restart behavior |
| `max_polecats` | int | Override | Max concurrent polecats in this rig; `0` = uncapped (town-wide cap: `scheduler.max_polecats`) |
| `priority_adjustment` | int | **Stack** | Scheduling priority modifier |
| `maintenance_window` | string | Override | When maintenance allowed |
| `dnd` | bool | Override | Do not disturb mode |

## Commands

### View Configuration

```bash
gt rig config show gastown           # Show effective config (all layers)
gt rig config show gastown --layer   # Show which layer each value comes from
```

### Set Configuration

```bash
# Set in wisp layer (local, ephemeral)
gt rig config set gastown key value

# Set in bead layer (global, permanent)
gt rig config set gastown key value --global

# Block inheritance
gt rig config set gastown key --block

# Clear from wisp layer
gt rig config unset gastown key
```

Values are parsed according to the key's type from the table above. Integer keys
(`max_polecats`, `priority_adjustment`) require a whole number, and boolean keys
(`auto_restart`, `dnd`, `auto_start_on_up`) accept `true`/`false`/`1`/`0`. A value
that does not fit the key's type is rejected rather than stored in a form the
key's reader would ignore; keys with no declared type are still guessed
(number, then boolean, then string).

### Rig Lifecycle

```bash
gt rig park gastown          # Local: prevent dispatch + restart
gt rig unpark gastown        # Local: allow dispatch + restart

gt rig dock gastown          # Global: mark as offline
gt rig undock gastown        # Global: mark as operational

gt rig status gastown        # Show current state
```

## Examples

### Temporary Priority Boost

```bash
# Base priority: 0 (from defaults)
# Give this rig temporary priority boost for urgent work

gt rig config set gastown priority_adjustment 10

# Effective priority: 0 + 10 = 10
# When done, clear it:

gt rig config unset gastown priority_adjustment
```

### Local Maintenance

```bash
# I'm upgrading the local clone, don't restart services
gt rig park gastown

# ... do maintenance ...

gt rig unpark gastown
```

### Project-Wide Maintenance

```bash
# Major refactor in progress, all clones should pause
gt rig dock gastown

# When done:
gt rig undock gastown
```

### Block Auto-Restart Locally

```bash
# Rig bead says auto_restart: true
# But I'm debugging and don't want that here

gt rig config set gastown auto_restart --block

# Now auto_restart returns nil for this town only
```

## Implementation Notes

### Wisp Storage

Wisp config stored in `.beads-wisp/config/<rig>.json`:

```json
{
  "rig": "gastown",
  "values": {
    "priority_adjustment": 10
  },
  "blocked": ["auto_restart"]
}
```

### Rig Bead Labels

Rig operational state stored as labels on the rig identity bead:

```bash
bd label add gt-rig-gastown status:docked
bd label remove gt-rig-gastown status:docked
```

### Daemon Integration

The daemon reads rig status before starting a rig's agents: a parked or docked
rig is skipped.

## Role Directives and Formula Overlays

See [directives-and-overlays.md](directives-and-overlays.md) for how role
directives and formula overlays layer over these properties.

## Related Documents

- `wisp-architecture.md` - Wisp system design
- `agent-as-bead.md` - Agent identity beads (similar pattern)
- [directives-and-overlays.md](directives-and-overlays.md) - Full reference
