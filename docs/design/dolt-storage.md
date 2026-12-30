# Dolt Storage Architecture

> **Status**: Current reference for Gas Town agents
> **Updated**: 2026-12-30
> **Context**: Dolt is the storage backend for Beads and Gas Town, except rigs routed to the tracker, whose issues are in Postgres ([ADR 0006](../adr/0006-tracker-replaces-dolt-backed-beads.md))

---

## Overview

Gas Town uses [Dolt](https://github.com/dolthub/dolt), an open-source
SQL database with Git-like versioning (Apache 2.0). One Dolt SQL server
per town serves all databases via MySQL protocol on port 3307. There is
no embedded mode and no SQLite. JSONL is used only for disaster-recovery
backups (the JSONL backup patrol exports scrubbed snapshots every 15 minutes to one
separate git-backed backup repository), not as a primary storage format.

The `gt daemon` manages the server lifecycle (auto-start, health checks
every 30s, crash restart with exponential backoff).

## Server Architecture

```
Dolt SQL Server (one per town, port 3307)
├── hq/       town-level beads  (hq-* prefix)
├── gt/       rig beads
├── om/       rig beads
├── hm/       rig beads
└── ...       one database per rig
```

**Data directory**: `~/gt/.dolt-data/` — each subdirectory is a database
accessible via `USE <name>` in SQL.

**Connection**: `root@tcp(<host>:3307)/<database>` — before connecting, read
[Accounts](../guides/dolt-container.md#accounts): every account has a password; no client connects as root.

## Endpoint

The town's Dolt endpoint (host, port) lives in `mayor/town.json`:

```json
"dolt": {"host": "100.64.0.5", "port": 3307}
```

`gt install --dolt-host <host>` names a Dolt server that already runs elsewhere.
The install writes that host into the endpoint, starts no local Dolt and
creates the hq database on that server. The host is a bare host name or IP
address (no port, scheme or path) and not a loopback address. A local install,
which has no `--dolt-host`, drops a host the town names, so the endpoint is this
machine's again.

`gt install` writes it (`--dolt-port`, default 3307) and
`gt config set dolt.port <port>` changes it. A town whose `town.json`
predates the field reads the listener in `.dolt-data/config.yaml`. gt never
reads the endpoint from the environment (gt-y3pgh.3): `gt dolt start` writes
the server's `config.yaml` from it, `gt rig add` stamps it into each new
rig's `.beads/config.yaml` (`dolt.port`, `dolt.host`) through
`bd config set`, and gt exports it to the agents and bd processes it starts:

| bd (Beads) | Purpose |
|------------|---------|
| `BEADS_DOLT_SERVER_HOST` | Server host (bd defaults to `127.0.0.1` if unset) |
| `BEADS_DOLT_SERVER_PORT`, `BEADS_DOLT_PORT` | Server port |

The exported variables are outputs for bd; setting them in a shell does not
move gt. gt no longer exports `GT_DOLT_HOST` or `GT_DOLT_PORT` (gt-y3pgh.9):
nothing read them. The daemon ignores `patrols.dolt_server.port` and `.host`
under `daemon.patrols` in `settings/config.json` for the same reason: the town's endpoint is the one source.

**Remote Dolt servers**: If Dolt runs on a different machine (e.g., over
Tailscale), set `"host"` in `town.json`'s `dolt` block. gt exports it as
`BEADS_DOLT_SERVER_HOST` to all bd subprocesses, overriding bd's hardcoded
`127.0.0.1` default.

**A containerized daemon**: the daemon in the container reaches the same server
by a name the Mac does not answer to, so the `dolt` block may also hold
`"container_host"`:

```json
"dolt": {"host": "127.0.0.1", "container_host": "host.docker.internal", "port": 3307}
```

A daemon started by the rendered compose file (`GT_DAEMON_SUPERVISOR=container`)
uses `container_host` wherever `host` would be used, for both its own
`IsRemote` decision and the `BEADS_DOLT_SERVER_HOST` it exports; on the Mac,
and for every other supervisor, the key is ignored (gt-qpeei.17). Set it by
hand before a cutover to the container supervisor; it is the same server in
both places.

**A Dolt server in a Docker container**: to run the town's server under a
container memory limit, name the container in the `dolt` block:

```json
"dolt": {"host": "127.0.0.1", "port": 3307, "external_container": "gt-dolt"}
```

Set, that container owns the server and gt manages it from outside: `gt dolt
start`, `stop` and `restart` run `docker start` and `docker stop` on it.
`gt dolt status` reads the server from a SQL ping at the town's endpoint. The
daemon's health tick first reads the container's state with `docker inspect`
and pings only a container that reports running; a state it cannot read is left
alone for that tick, with no stop and no start, so a transient Docker failure
cannot stop a healthy Dolt server. In this mode gt reads and writes no pid file
and never spawns or signals a host `dolt` process. The value is a Docker container name
(letters, digits, `_`, `.` and `-`, starting with a letter or digit); a value
outside that shape is an error, never a fallback to a host process. gt never
creates, removes or reconfigures the container: it must already run Dolt on the
town's `.dolt-data`. Set the key by hand in `mayor/town.json`; `gt config set`
has no key for it, and removing it returns the town to the host-process server.

## Commands

```bash
# Daemon manages server lifecycle (preferred)
gt daemon start

# Manual management
gt dolt start          # Start server
gt dolt stop           # Stop server
gt dolt status         # Health check, list databases
gt dolt logs           # View server logs
gt dolt sql            # Open SQL shell
gt dolt init-rig <X>   # Create a new rig database
gt dolt list           # List all databases
```

If the server isn't running, `bd` fails fast with a clear message
pointing to `gt dolt start`.

## Gas Town Scope vs `bd --global`

Gas Town's town-level beads are the `hq` database. Access them by running
direct `bd` commands from the town root (`~/gt`) or with `bd -C ~/gt ...`.
Direct `bd` commands from rig worktrees use that rig's `.beads` redirect and
database, so do not assume an `hq-*` ID will retarget the command.

Do not use `bd --global` for Gas Town town beads. In Beads, `--global`
means the standalone shared-server database named `beads_global`; it does
not mean Gas Town's `hq` database, and `BEADS_DOLT_DATABASE=hq` does not
retarget `--global`.

For Gas Town Dolt health, use `gt dolt status`. `bd dolt status` reports
the Beads client/runtime view and can say no Beads-managed server is running
even when the Gas Town Dolt server on port 3307 is healthy.

## Write Concurrency: All-on-Main

All agents — polecats, crew, the overseer, the daemon — write directly
to `main`. Concurrency is managed through transaction discipline: every
write wraps `BEGIN` / `DOLT_COMMIT` / `COMMIT` atomically.

```
bd update <bead> --status=in_progress
  → BEGIN
  → UPDATE issues SET status='in_progress' ...
  → CALL DOLT_COMMIT('-Am', 'update status')
  → COMMIT
```

This eliminates the former branch-per-worker strategy (BD_BRANCH,
per-polecat Dolt branches, merge-at-done). All writes are immediately
visible to all agents — no cross-agent visibility gaps.

Multi-statement `bd` commands batch their writes inside a single
transaction to maintain atomicity.

## Dolt-Specific Capabilities

These are available to agents via SQL and used throughout Gas Town:

| Feature | Usage |
|---------|-------|
| `dolt_history_*` tables | Full row-level history, queryable via SQL |
| `AS OF` queries | Time-travel: "what did this look like yesterday?" |
| `dolt_diff()` | "What changed between these two points?" |
| `DOLT_COMMIT` | Explicit commit with message (auto-commit is the default) |
| `DOLT_MERGE` | Merge branches (integration branches, federation) |
| `dolt_conflicts` table | Programmatic conflict resolution after merge |

The `dolt_history_*` and `AS OF` rows above are Dolt server capabilities, not
queries an agent runs: `bd sql` is the only route, one read-only statement per
call (`internal/bdgateway/policy.go`) under a read timeout. On 2026-11-21
`SELECT * FROM dolt_history_dependencies WHERE issue_id='gt-sqsj8v'` failed
(`[mysql] packets.go:58 read tcp ...: i/o timeout`, `Error: invalid connection`)
scanning every commit; `dolt_log` then held 65,976 (`SELECT COUNT(*) FROM dolt_log`,
under a second). `AS OF '<timestamp>'` is refused (`string is not a valid branch or hash`).

```sql
SELECT created_at, created_by FROM dependencies WHERE issue_id='gt-xxx';  -- the table's own columns
SELECT commit_hash, date, message FROM dolt_log WHERE message LIKE '%gt-xxx%' ORDER BY date DESC LIMIT 5;
SELECT * FROM dependencies AS OF 'commit-hash';  -- a hash from dolt_log
```

**Auto-commit** is on by default: every write gets a Dolt commit. Agents
can batch writes by disabling auto-commit temporarily.

**Conflict resolution** default: `newest` (most recent `updated_at` wins).
Arrays (labels): `union` merge. Counters: `max`.

## Data Lifecycle

Dolt is git under the hood: every write is a commit, so storage grows with the
commit graph, not only with live rows. Deleting a row does not remove the commit
that wrote it. Four daemon jobs keep the store bounded:

| Job | Owner | What it does |
|-----|-------|--------------|
| Close and delete rows | `wisp_reaper` (`wisp_reaper.go`) | Deletes closed wisp rows. Agents and `gt done` close the beads. |
| Run gc | `scheduled_maintenance` (`scheduled_maintenance.go`) | Runs `CALL dolt_gc('--full')`, described below. |
| Rewrite history | Rolling squash (`internal/doltsquash`) | The only routine history rewrite. Runs for the databases in `patrols.scheduled_maintenance.squash.databases`. |
| Monitor | Compactor patrol (`compactor_dog.go`) | Counts commits and store size and escalates. It never rewrites history. |

Flatten history by hand only when a database passes 2 GB, following
[dolt-history-offline.md](../dolt-history-offline.md).

**The one GC actor.** `scheduled_maintenance` (scheduled_maintenance.go,
maintenance_gc.go) is the only path in gt that runs a manual gc. Dolt's own
auto-GC stays on. The reconciler starts a cycle when a duty is due; the cycle
measures each database under the Dolt data dir and runs `CALL dolt_gc('--full')`
on one when either holds:

- weekly: its last patrol gc is a week old (7 days less 4 hours of slack, so
  the run does not drift a day later each week), or none is recorded;
- old-gen growth: `.dolt/noms/oldgen` is more than 20% larger than right after
  its last patrol gc.

The old-gen trigger reads the server's data dir, so it applies where that dir
is on the daemon's host. In the pod it is not: the weekly rule alone decides,
the database list comes from the server over SQL, and the run records its time
without a size.

Old-gen is the trigger because it is where history accumulates; a total-size
trigger fires on growth gc cannot remove.

The databases are every directory with a `.dolt` subdirectory under the
Dolt data dir (discovered each run), not the `wisp_reaper` database list,
whose fallback is `hq` alone. The patrol is skipped (logged) when the
server is externally managed or not on a loopback host: the trigger reads
the data dir from this host's disk.

Per database, `daemon/maintenance_state.json` (atomic write) records
`last_gc`, `post_gc_bytes`, `post_gc_oldgen_bytes` (the growth baseline) and
`reclaimed_bytes`. If the size cannot be re-measured after a gc, no run is
recorded, so the next cycle gc's that database again. A gc on a host that
cannot read the data dir (the pod) records its time alone and drops that
database's `reclaimed_bytes`: a figure from an older measured gc describes no
gc of this run, while the size baselines stay as they were.

The same file's `squash` map holds, per database, the rolling squash's last
run: `last_run` and `outcome`, one of `completed`, `failed` or `conflict`.
`last_run` is the 24-hour gate a run must pass, so it survives a
daemon restart. Each run also appends one JSON line to
`daemon/squash_ledger.jsonl`: `db`, `started`, `finished`, `outcome`,
`commits_before` and `commits_after`, the step durations `rebase_ms`,
`catchup_ms` and `swap_ms`, `retries`, and `error` (or `conflict`) when the run
did not complete. A run refused by the run marker (`squash_run.lock`, held by
another daemon) is not a run: it writes neither the state record nor a ledger
line.

The squash check fails closed. A state file it cannot read stops it: it checks
no database, raises one `squash:state` alert, and is due again after an hour,
because an unreadable record would otherwise reopen the 24-hour gate it holds.
A run record refuses to overwrite a state file it cannot parse: the file is
left as it is and its bytes are kept once as `<file>.corrupt`, a later refusal
leaving that first copy standing.

Before any gc, the same cycle takes the night's backup: per
database, under its own pause marker, `CALL dolt_backup('sync-url',
'file://~/gt-backups/dolt/<date>.partial/<db>')` through the running server,
then a `backup.json` manifest and a rename to `<date>`; rotation keeps fourteen
nights. A Dolt backup is the server's consistent snapshot of every branch and
the working set, dolt_ignored tables included, so the server never stops. The
backup comes first because the gc is the step that has correlated with a Dolt
panic: a failed backup escalates and skips that night's gc. A night already on
disk is not taken again when a deferred gc retries. If the daemon was down,
the reconciler starts the cycle that takes the backup and runs the gc once a
duty is due. It judges each duty's last good result
against a freshness limit, so a missed night or a database whose last gc is past
the limit is collected by that cycle. Restore: `docs/dolt-restore.md`.

Due databases run largest first, ties by name, one at a time, each bounded by 10
minutes: a run that stops early must not cut off the database that needs the
most time. Before each database the patrol re-checks the guard: no hard daemon
work in flight — a landing pass, a scheduled slings cycle, the install
lock — no container-gate slot or in-flight marker held by anyone, and no
pause marker held by another actor. If a hold is in flight it logs which
one and stops; the next 5-minute tick retries, and databases
already gc'd drop out. A gc error stops the run, logs, and escalates once;
the patrol does not retry until the next cycle. It never flattens, never
pushes and never restarts Dolt.

The town does not have to be idle. Soft work (plugin runs, dog cycles, the
daemon's own ticks and scans) reruns from the next tick. Each run logs how many
polecats held a fresh `working` heartbeat and which soft daemon work was in
flight; nothing in that line gates the run.

Around each database's gc the patrol also:

- writes the pause marker `<town>/daemon/dolt.pause` (internal/doltpause;
  actor `daemon/scheduled_maintenance`, until = now + 15 minutes) before the
  call and removes it after, whatever the outcome. No marker, no gc: a write
  failure fails the run. A marker the daemon cannot remove, or one left by a
  daemon that died mid-gc, lapses at its until.
- takes the write side of the daemon's Dolt-task lock (non-blocking). The
  daemon's own Dolt tasks (wisp_reaper, doctor_dog,
  jsonl_git_backup, the compactor_dog cycle) take the read side and skip
  their tick with `<task>: skipped: gc in flight`; a task in flight makes the
  gc defer with `daemon Dolt task in flight`. Nothing blocks the select loop.
- holds off a health-driven Dolt restart while the gc call is in flight and
  under its 10-minute timeout (plus 2 minutes' grace). Past that it escalates
  once and lets the restart proceed. A dead server is still started.

A cycle that finds the town busy defers, and the duty stays due, so the
reconciler starts a cycle again on a later pass. A database whose gc did not
run — overdue past the duty limit plus the reconciler's grace — raises
`job-overdue:wake:duty:gc:<db>`, which the `job.overdue_wake` rule hands to the
overseer. The old deferral-streak keys in `maintenance_state.json` are gone; a
file that still holds them loads.

`--full` matters: Dolt's gc is generational, and auto-gc and plain
`dolt_gc()` only collect the new generation. Chunks promoted to the old
generation stay until a `--full` pass.

Settings (`daemon.patrols.scheduled_maintenance` in `settings/config.json`):

```json
"scheduled_maintenance": { "enabled": true, "town_state_backup_root": "" }
```

`town_state_backup_root` must be present: an empty string leaves the nightly
town-state backup off, and a path there turns it on (a section without the key
raises the `town_state_backup:nightly` alert every night). The `window` key is
retired: it still loads, the load warns that it is ignored, and the CLI
refuses it. Before
`gt config migrate` (historical layout) that patrol block lived in `mayor/daemon.json`. The
schedule and trigger are
policy, not settings. The retired keys (`interval`, `threshold`, `mode`,
`gc_min_bytes`, `gc_growth_ratio`) still parse, so a `daemon` section carrying
them decodes strictly, and the daemon logs them as ignored.

`patrols.compactor_dog.threshold` is a report line only; the compactor patrol
never compacts, it escalates on store size, and a commit count over the
threshold is shown on the status line as an advisory. The default is
`DefaultCompactorCommitThreshold` in `internal/daemon/compactor_dog.go`.

### Dolt GC

**Automatic GC is ON by default** in Dolt. It triggers when the journal file
(`.dolt/noms/vvvv...`) reaches 50MB. No manual gc or server stop is required
for it; the server handles it. Routine gc on the town is the one
`scheduled_maintenance` run above, which uses `--full`.

Gas Town managed Dolt configs keep `auto_gc_behavior` enabled with
`archive_level: 0` (the legacy chunk format), the value named by
`doltAutoGCArchiveLevel` in `internal/doltserver`. The live container memory
cap is 8 GiB. The lever for memory is the size of the gt database and its
write churn, not the Dolt settings or the cap. The config is regenerated only
when the managed Dolt server starts; a deployed change takes effect on the next
Dolt restart.
Set `operational.dolt.auto_gc` to `off` in `settings/config.json` before that
restart to emit `enable: false` and `archive_level: 0` as an operational
rollback switch.

If auto-GC was disabled long enough for a database to bloat, schedule one
explicit `dolt gc --full --archive-level=0` in a maintenance window to reset
the storage/RSS baseline. That one-time reclaim is an operator action, not a
hidden daemon task; after it completes, auto-GC handles ongoing chunk
reclamation.

### Pollution Prevention

Pollution enters Dolt via four vectors:

1. **Commit graph growth**: Every mutation = a commit. The rolling squash and gc bound it.
2. **Mail pollution**: Agents overuse `gt mail send` for routine comms. Reach
   the overseer with `gt escalate`, `gt ask` or a bead comment; sessions do not
   send `gt mail` or `gt nudge` to each other.
3. **Test artifacts**: Test code creating issues on production server.
   Firewall in store.go refuses test-prefixed CREATE DATABASE on port 3307.
4. **Zombie processes**: Test dolt-server processes that outlive tests.
   The doctor patrol kills these.

Prevention is layered:
- **Firewall** (store.go): refuses test-prefixed CREATE DATABASE on port 3307
- **Reaper patrol**: DELETEs closed wisps, auto-closes stale issues
- **Compactor patrol**: monitors commit growth, escalates when a DB crosses threshold
- **Doctor patrol**: kills zombie servers, detects orphan DBs, monitors health
- **JSONL backup patrol**: scrubs exports, rejects pollution, spike-detects before commit

All these daemon patrols are enabled by default via `EnsureLifecycleDefaults()` in
lifecycle_defaults.go. The daemon auto-populates missing patrol entries
in the `daemon` section of settings/config.json on startup (`gt init` / `gt up`). To disable a specific
patrol, set `"enabled": false` in its `daemon.patrols` entry — the auto-populate
logic preserves explicitly configured entries.

### Communication Hygiene (Reducing Commit Volume)

Every `gt mail send` creates a bead and a Dolt commit. Reach the overseer with
`gt escalate`, `gt ask` or a bead comment; sessions do not send `gt mail` or `gt nudge` to each other.

## No Dolt Remote Sync

Gas Town does not push, pull or fetch Dolt remotes (ADR 0002,
`docs/adr/0002-no-dolt-remote-sync.md`). The daemon's `dolt_remotes` patrol,
`gt dolt sync`, `gt dolt pull`, the DoltHub remote that `gt rig add` created,
the old Dolt maintenance verb's remote-divergence pre-flight, and the fetch
and push steps in the compactor-dog and dolt-archive plugins are all gone.
Nothing syncs `refs/dolt/data` any more.

The backup is local: scheduled_maintenance takes a nightly backup of every
database in `~/gt/.dolt-data` into `~/gt-backups/dolt/<date>/` before its gc,
keeping fourteen nights (restore procedure in `docs/dolt-restore.md`),
and the JSONL export, committed to one separate backup repository, is the
human-readable current state.

Why: a git-protocol remote kept a second full copy of history on disk, pushed
on a timer, and turned every history rewrite into a force-push.

`gt doctor --check dolt-remote-leftovers` reads files only and reports any old
remote state still on disk; it reports none on a town with the remotes removed.

## File Layout

```
~/gt/                            Town root
├── .dolt-data/                  Centralized Dolt data directory
│   ├── hq/                      Town beads (hq-*)
│   ├── gt/                      rig beads
│   ├── om/                      rig beads
│   ├── hm/                      rig beads
│   └── ...                      one database per rig
├── daemon/
│   ├── dolt.pid                 Server PID (local-server mode only)
│   ├── dolt.log                 Server log (local-server mode only)
│   └── dolt-state.json          Server state
└── settings/
    └── config.json              Operator config (daemon.patrols.dolt_server)
```
