# Plugin System Design

> **Status: current.** The daemon runs cooldown script plugins itself (see
> [Execution Model](#execution-model-daemon-runs-script-plugins)).

## Architecture

### Plugin Locations

```
~/gt/
├── plugins/                      # Town-level plugins (universal)
│   └── README.md
├── gastown/
│   └── plugins/                  # Rig-level plugins
│       └── rebuild-gt/
│           └── plugin.md
├── beads/
│   └── plugins/
│       └── rebuild-bd/
│           └── plugin.md
└── wyvern/
    └── plugins/
        └── rebuild-wv/
            └── plugin.md
```

**Town-level** (`~/gt/plugins/`): Universal plugins that apply everywhere.
**Rig-level** (`<rig>/plugins/`): Project-specific plugins.

The daemon scans both locations on each heartbeat.

### Execution Model: Daemon Runs Script Plugins

**Key insight**: Plugin execution should not depend on an agent being awake.

On each heartbeat the daemon scans plugins and, for every open cooldown gate,
runs the plugin in-process:

```
Daemon heartbeat
─────────────────
1. Scan town + rig plugin dirs
2. Evaluate cooldown gates (plugin-run receipts on the ledger)
3. For each open gate on a script plugin
   ([execution] type = "script" plus run.sh):
   └─ run run.sh with a timeout
4. Record a plugin-run receipt (success / skipped / failure)
5. On failure: log it and raise `gt escalate` (severity high) under the
   fingerprint plugin:<name>:failed, with the output tail.
   The plugin's next good run (success or skipped) closes that escalation.
   The cloud-check plugin's fingerprint adds a hash of the urgent finding ids
   in the patrol's report, so an unchanged finding set refreshes one
   escalation, a changed set raises its own and closes the previous set's as
   superseded, and a set whose escalation was closed stays quiet for 24 hours.
   A report that cannot be read, and a report whose urgent findings carry no
   identity to hash, each key by their own fixed name instead of a hash, and
   the escalation names the finding kinds and counts (gt-ggd75).
```

A cooldown plugin that is not a script plugin with a `run.sh` is logged as
skipped every heartbeat: nothing runs markdown-instruction plugins any more.
Manual-gate plugins are never auto-run; run them with `gt plugin run`.

The old top-level `agent` key (per-plugin agent preset) is ignored.

### Job List Rows

`gt jobs` reads a cooldown plugin's gate `duration` as its overdue cadence: that
duration plus the script timeout (`[execution] timeout`, or 10m when unset). A
definition that cannot be read — a `plugin.md` the scanner could not load — is
a failed row (state `unknown`, outcome `failed`, load error in `Job.error`),
never `no_cadence`, and every other row is unchanged. A loaded cooldown plugin
the daemon has nothing to run — no `run.sh`, binary or command — reads the same
failed row naming the plugin, not `never_run`; a plugin `container_off` lists
stays `off` in container mode, and other gate types are unchanged.

### State Tracking: Wisps on the Ledger

Each plugin run creates a wisp:

```bash
gt plugin record-run --plugin rebuild-gt --result success --rig gastown \
  --title "Plugin: rebuild-gt [success]" \
  --description "Rebuilt gt: abc123 → def456 (5 commits)"
```

**Gate evaluation** queries wisps instead of state files:

```bash
# Cooldown check: any runs in last hour?
bd list --all --label type:plugin-run --label plugin:rebuild-gt --created-after 1h -n 1
```

**Derived state** (no state.json needed):

| Query | Command |
|-------|---------|
| Last run time | `bd list --all --label=plugin:X --limit=1 --json` |
| Run count | `bd list --all --label=plugin:X --json \| jq length` |
| Last result | Parse `result:` label from latest wisp |
| Failure rate | Count `result:failure` vs total |

---

## Plugin Format Specification

### File Structure

```
rebuild-gt/
└── plugin.md      # Definition with TOML frontmatter
```

### plugin.md Format

```markdown
+++
name = "rebuild-gt"
description = "Rebuild stale gt binary from source"
version = 1

[gate]
type = "cooldown"
duration = "1h"

[tracking]
labels = ["plugin:rebuild-gt", "rig:gastown", "category:maintenance"]

[execution]
timeout = "5m"
notify_on_failure = true
+++

# Rebuild gt Binary

What run.sh does, and the manual procedure if it fails...
```

### TOML Frontmatter Schema

```toml
# Required
name = "string"           # Unique plugin identifier
description = "string"    # Human-readable description
version = 1               # Schema version (for future evolution)

[gate]
type = "cooldown|cron|condition|event|manual"
# Type-specific fields:
duration = "1h"           # For cooldown
schedule = "0 9 * * *"    # For cron
check = "gt stale -q"     # For condition (exit 0 = run)
on = "startup"            # For event

[tracking]
labels = ["label:value", ...]  # Labels for execution wisps

[execution]
type = "script"                # Daemon runs the entry point; required for auto-run
command = ["gt", "stale"]      # Script: argv run with no shell, preferred to run.sh
binary = "bin/work"            # Script: program inside the plugin directory, in place of run.sh
timeout = "5m"                 # Max execution time
notify_on_failure = true       # Escalate on failure
severity = "low"               # Escalation severity if failed
```

A script plugin names its entry point in `[execution]`. `command` is an argv
list run directly with no shell in the plugin directory, preferred to `run.sh`;
its first element is a program name found on the daemon's PATH and must not
hold a path separator, and a relative path among the arguments is read from
the plugin directory. `binary` names a program file inside the plugin
directory, run with no arguments, also in place of `run.sh`. `command` and
`binary` cannot both be set. A plugin with neither runs `bash run.sh`.

### Gate Types

| Type | Config | Behavior |
|------|--------|----------|
| `cooldown` | `duration = "1h"` | The daemon runs it when no run is recorded in the window |
| `manual` | (no gate section) | Never auto-run; `gt plugin run` |

The parser also accepts `cron`, `condition` and `event`; the daemon never runs
a plugin with one of those gates.

### Instructions Section

The markdown body after the frontmatter documents what the entry point does and how an operator runs or debugs it by hand. The daemon executes the declared command, binary, or `run.sh`, not the markdown.

---
