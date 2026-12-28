# Gas Town Plugins

This directory contains town-level plugins. The daemon heartbeat dispatches
them; see Scheduling below.

## Plugins

- `app-promote` — promotes each app rig's prod-proven release commit to GitHub.
- `polecat-image` — rebuilds `gastown-polecat:dev` when the installed gt or bd moves.
- `town-metrics` — appends one town snapshot an hour with `gt metrics snapshot`.

## Plugin Structure

Each plugin is a directory containing:
- plugin.md - Plugin definition with TOML frontmatter

## Script entry point

A script-type plugin names what the daemon runs under `[execution]`:

- `binary = "bin/thing"` — a program inside the plugin directory, exec'd
  directly with no shell and no arguments.
- `run.sh` beside `plugin.md` and no `binary` — run as `bash run.sh`.

A plugin that sets both runs the binary; the shim is a stepping stone to a
port, not a second entry point. The binary is a build artifact: `make build`
writes it into the plugin directory, which `gt plugin sync` then copies to the
town, so a sync ahead of a build keeps the town's previous binary until a sync
follows the build. The binary path resolves inside the plugin
directory: an absolute path, a `..` that leaves it, or a symlink whose target
lies outside fails parsing, and the scanner warns and skips the plugin. A
timeout, an exit code, `[plugin-result skipped]`, a deferral and the run
receipt read the same for either entry point.

## Gate Types

- cooldown: Time since last run (e.g., 24h)
- cron: Schedule-based (e.g., "0 9 * * *")
- condition: Metric threshold
- event: Trigger-based (startup, heartbeat)

## Scheduling

The daemon heartbeat is the only scheduler: it reads every plugin's gate on
each heartbeat and runs the ones whose gate is open — a script-type plugin
(`[execution] type = "script"` with a `run.sh` or a `binary`) in-process,
recording a plugin-run receipt. A failed run is logged and escalated with
`gt escalate` under the fingerprint `plugin:<name>:failed`; the plugin's next
good run (success or skipped) closes it. The cloud-check plugin keys this by
its finding set instead; before changing how a failure is keyed, read the
cloud-check paragraph of docs/design/plugin-system.md. Nothing runs
markdown-instruction ("agent") plugins any more: a cooldown plugin without a
script `run.sh` is logged as skipped every heartbeat. No patrol schedules
plugins: one the daemon dispatches runs twice if
a patrol step also runs it (gt-o1z7).

A `manual` gate parks a plugin off the automatic path, by design: the daemon
prints one skip line per heartbeat while it stays parked, and the only way to
run a markdown-instruction plugin is `gt plugin run <name>`. It prints the
instructions and nothing more, so whoever runs it executes the instructions
and records the result (`gt plugin record-run`) (gt-o1z7). A script-type
plugin is refused by `gt plugin run` — the command has no script interpreter —
so a script plugin on a manual gate has no `gt plugin run` path and is run by
invoking its entry point (the `binary`, else `run.sh`) directly (gt-o1z7).

`cron`, `condition` and `event` are parsed but nothing dispatches them
(gt-qehkn); a plugin on one of these gates has no automatic path today.
`gt plugin run <name>` still works on instruction plugins, printing their
instructions same as a manual gate, minus the cooldown check; a script-type
plugin is refused here too, so it is run by invoking its entry point (the
`binary`, else `run.sh`) directly.

## Querying your own run receipts

Plugin run receipts are **ephemeral wisps** (created by `gt plugin record-run`).
`gt bead list` hides ephemeral beads by design, so a plain query for them silently
returns `[]` even when receipts exist:

```bash
# WRONG — returns [] because the wisps are hidden by default
gt bead list --json --all -l type:plugin-run -l plugin:<name>

# RIGHT — add --include-infra to surface the wisps
gt bead list --json --all --include-infra -l type:plugin-run -l plugin:<name>
```

Prefer `gt plugin history <name> --json`, which already applies the correct
flags internally (see `internal/plugin/recording.go`).

**An empty result from such a query is not proof that nothing happened.** If a
plugin's own history shows recent receipts but a Step-1-style query returns `[]`,
the query is broken — treat that as a failed measurement and escalate; do not
record it as a clean "no results" success.

## Deployed copy

This `plugins/` directory is the source of truth. The town reads it through the
gastown build checkout at `<town_root>/.runtime/build-src/gastown/plugins`, which
the daemon keeps at the rig's main. The daemon runs plugins out of
`<town_root>/plugins`, a separate runtime copy that landing on main alone does
not update.

An edit made directly under `<town_root>/plugins` is a draft, not a change: the
next `gt plugin sync` overwrites it. Land the edit here first. A gate edited
there is a silent park (gt-o1z7). A sync keeps the town copy's bin/ files the source lacks.

One caller pushes this directory to the runtime copy, and it is not a
guarantee that the runtime copy is current:

- `make install` (the Go installer, `cmd/gt-installer`) runs plain `gt plugin sync`,
  with no source flag, after every successful install. The step is
  fail-open: a failed sync does not fail the install, and it is logged as
  "non-fatal" rather than discarded.

The `rebuild-gt` plugin ran the same script too, once; it is a daemon job in
Go now (internal/daemon/rebuild_gt.go, gt-4k3fj.8.6).

`gt plugin sync` reads the build checkout's plugins directory and never the
working directory, so standing in another checkout changes nothing about which
plugins it copies. A failed build checkout fails the sync and copies nothing;
there is no fallback to another checkout. `--source <dir>` reads a directory of
your choosing instead (see `gt plugin sync --help`). The town root is still found
from the working directory, so run the sync from inside the town.

`gt doctor`'s `patrol-plugin-drift` check is what catches divergence: it compares
the two copies and warns when they diverge,
including a plugin the runtime copy still has and this directory no longer does
(deleting a plugin directory here does not remove its runtime copy until
something prunes it), or when it cannot locate this source directory at all —
it never silently reports OK in that case. `gt doctor fix patrol-plugin-drift
--authorized-by <bead-id>` rewrites the runtime copy from this directory and
prunes those extras; it removes directories, so an agent needs the recorded
authorization gt-638go.3 requires. A runtime plugin holding edits this
directory never had is left in place, and the repair fails rather than
reporting success.
