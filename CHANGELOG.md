# Changelog

All notable changes to the Gas Town project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.0.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Changed

- **The polecat image's bd is built from the installed bd's commit** (gt-7b7a5)
  — `make polecat-image` reads `bd version --json` and compiles bd from exactly
  that commit, checked out of `BD_SRC`'s object store into a clean worktree,
  instead of compiling whatever HEAD that checkout sat on. Host and sandbox
  therefore share one schema ceiling. When the checkout lacks that commit, the
  build fetches its `origin` once and looks again; it refuses only a commit still
  missing after that, or a fetch that fails, naming the commit.
  `BD_COMMIT=<sha>` builds another commit. The image records the commit in its
  `org.gastown.bd-commit` label.

- **`forgejo_host` on a sandbox profile is checked at load** (gt-qhxm6) — it
  must be a bare host name (dot-separated labels of letters, digits and hyphens),
  with no port, IPv6 literal, scheme or underscore. A value such as
  `forgejo:3000` or `fd00::1` used to load and then fail every sandbox start;
  it now fails at load with an error naming `forgejo_host`. A port comes from
  the rig's remote URL. The control-plane host fallback follows the same rule.

### Removed

- **`gt mol await-signal` keeps no state on an agent bead** (gt-00adnt) — the
  wait no longer reads or writes the `idle`, `backoff-until` or `heartbeat`
  labels, so `--agent-bead` is gone and every wait uses `--backoff-base` for its
  full interval. `--backoff-mult` is kept for old callers but ignored, and its
  help now says so. The result's `effort_level` is always `full` and
  `idle_cycles` is always 0.

- **The historical design notes are retired** (gt-tlcfg9) — `docs/plans/`
  (70 files) and `docs/research/` (16 files) are gone from the tree; the
  2026-11-05 decision keeps them in git history only. The commit that deleted
  them still holds them in its parent, and the checkout names that commit by
  what it did rather than by a hash written down here:
  `git log -1 --diff-filter=D --format=%H -- docs/plans docs/research`.
  With that commit, `git show <that commit>^:docs/plans/<file>` reads any note
  and `git ls-tree -r --name-only <that commit>^ docs/plans docs/research`
  lists all 86. A shallow clone may not reach them; deepen it first
  (`git fetch --unshallow`). Live docs and code comments that pointed at a
  note now state its substance without the path. `docs/reviews/` stays: the
  landing worker writes it and `internal/jev/scorecard` reads it.

- **The two-seat polecat keys** (gt-mukgk) — `polecat_pool.agent`, `max_seats`,
  `overflow_agent`, `max_overflow`, `pro_agent`, `pro_max` and `pro_label`,
  `daemon.patrols.spec_dispatch.hooked_agent`, `max_hooked` and `prefer_hooked`,
  `role_agents.polecat`, and `agent` on a `dispatch: "spec"` entry in
  `scheduled_slings` no longer load. `polecat_pool.seats` is the one source of
  truth for which agents run polecats and how many of each. A file that still
  holds an old key fails to load with a message naming what replaced it; run
  `gt pool migrate` (`--dry-run` first) to convert it, then restart the daemon.
  `gt pool set-second` is gone with the second seat, and the cost tiers no longer
  write `role_agents.polecat`.

- **The reserved pro seat** (gt-kr91q) — `polecat_pool.pro_agent`, `pro_max`
  and `pro_label` are retired with the seat they configured. A bead reaches a
  specific model through its `agent:<name>` label; nothing else is reserved.
  `gt pool show` and `gt pool set` drop the row and the name, `gt pool mix`
  drops `--keep-pinned` (name the pinned agent in the mix instead), and the
  dashboard drops the row. A settings file still carrying the keys decodes,
  warns once per process and ignores them. A bead still labelled `needs-pro`
  is held by the dispatcher, since no seat matches the label now: swap it for
  `agent:<name>`. A script that passes `--keep-pinned` to `gt pool mix` must
  drop the flag.

- **The steward job runner** (gt-4rizh, gt-m7ffk) — the daemon-side patrol that
  spawned one headless job per landing-queue event, its ledger and monitoring,
  and the plan jobs behind `patrols.steward_plan`. It was already off
  (`daemon.patrols.steward.enabled: false`), so `internal/steward` and
  `docs/guides/steward-jobs.md` were dead code and are gone. The retired
  `patrols.steward` and `patrols.steward_plan` keys are still tolerated and
  ignored, so a stale `mayor/daemon.json` or `settings/config.json` loads
  cleanly; the dispatcher spawns no planner and holds a needs-planning spec
  for the operator.

- **`rebuild-gt` plugin** (gt-4k3fj.8.6) — the lifecycle-shaped `run.sh` plugin
  that brought the installed `gt` in force from `main`. It is now the daemon's
  `rebuild_gt` job (below). Its replacement is not a deletion into nothing:
  nothing else in Go fetched, built or installed a binary, so a merged commit
  stayed inert until an operator ran `make install` (gt-oqbw).

- **Dog molecule pours** (gt-4k3fj.8.1) — the daemon's dog jobs (`doctor_dog`,
  `wisp_reaper`, `jsonl_git_backup`, `compactor_dog`, `checkpoint_dog`,
  `mayor_dispatch`) and the Dolt health warnings no longer pour a `mol-dog-*`
  wisp molecule per cycle as their receipt. Under load those pours hit the 15s
  bd deadline or lost to Dolt serialization and skipped the cycle. Each cycle
  now logs one `dog_cycle: <job> outcome=` line and writes a
  `dog_cycle_outcome` feed event when a step failed. The six `mol-dog-*`
  formulas and the pour-failure escalation are gone.

- **`dolt-log-rotate` and `github-sheriff` plugins** (gt-4k3fj.8.1) — the
  daemon heartbeat's `log-rotation` step already rotates `daemon/dolt.log`
  (and the other Dolt server logs) at 100MB keeping three copies, so the 6h
  script duplicated it. `github-sheriff` was a parked plugin.md with no
  script, for a town that merges through GitHub pull requests.

- **`git-hygiene`, `gitignore-reconcile` and `submodule-commit` plugins**
  (gt-4k3fj.8.5) — `git-hygiene` is now the daemon's `git_hygiene` patrol
  (below). `gitignore-reconcile` committed and pushed straight to main from
  `<rig>/mayor/rig`, around the landing gates, and in every recorded run found
  nothing to untrack. `submodule-commit` could never run: no rig has
  submodules, and its per-rig opt-in key does not exist in rig settings
  (gt-fcxe9.13). `plugins/rig-list-consumers/run_test.sh`, which tested the
  three scripts, goes with them.

- **`dolt-archive` and `dolt-snapshots` plugins** (gt-4k3fj.8.5) —
  `dolt-archive` exported each database's `issues` table hourly and pushed it
  to `~/gt/.dolt-archive/git`, the same repository and remote the daemon's
  `jsonl_git_backup` job pushes every 15 minutes with more tables, scrubbing
  and spike checks; the Dolt databases themselves are covered by the nightly
  backup in `scheduled_maintenance`. `dolt-snapshots` tagged databases at
  convoy events through an `event` gate that nothing dispatches (gt-qehkn): it
  has no run receipt and `hq` has no tags. It was the repository's only nested
  Go module.

- **`gt doctor --fix` and its blanket repair loop** (gt-638go.3, G4-09) — the
  town-wide fixer ran every repairable check's repair after one command, and
  agent-facing remediation text pointed at it, so a polecat chasing a stale
  worktree could kill other agents' sessions or remove a rig's shared
  `.repo.git`. `gt doctor` is now read-only; `--no-start` and
  `--restart-sessions` moved to the named repair.

- **The town-root `rigs.json` fallback copy** (gt-y3pgh.2.8) — the session
  prefix registry copied `mayor/rigs.json` to `<town>/rigs.json` and parsed
  that copy raw when the canonical file was missing. On the two-file layout
  the registry is the `registry` section of `mayor/town.json` and no
  `rigs.json` exists to copy, so the fallback was a second, non-strict reader
  of a retired file. `gt doctor`'s `rigs-json` check no longer offers to
  restore the canonical file from it: it reports whether the registry loads
  and carries rig prefixes.

### Added

- **The `disk_maintenance` patrol trims the shared cache claim** (gt-rm4am) —
  the claim a kubernetes sandbox profile mounts is now brought under
  `POLECAT_CACHE_CAP` by the patrol's daily window instead of by hand. It reads
  the claim's listing through a running pod that mounts it, builds the trim Job
  from `cachevol.BuildTrimManifest`, and in `apply` mode applies the shard
  ConfigMaps before the Job that mounts them and deletes the shards once the Job
  finishes. A listing that cannot be read trims nothing and the log says why;
  `dry_run` logs the objects it would apply and applies nothing.

- **`gt rig hold` / `gt rig release`** (gt-vty1v) — an operator can stop new
  automatic dispatches for one rig without parking it. The hold is a
  `dispatch_hold` record `{since, by, reason}` on the rig's entry in
  `mayor/rigs.json`; the spec dispatcher and its background slings skip the held
  rig, and so do the daemon's scheduled slings, which share the same
  `dispatch.RigHold` check the record is read through. Its running polecats,
  daemon auto-start and park record are untouched, and a `gt sling` the operator
  types still runs. The town-wide operator hold file still wins over every rig's
  record. `gt rig release` lifts one rig's hold and leaves the others
  dispatching.

- **`overseer_report` patrol** (gt-a6fg7) — every 15 minutes the daemon writes
  the status the overseer used to write by hand to
  `.runtime/overseer/reports/<UTC timestamp>.md`, where the dashboard's Report
  pane reads it: beads done since the previous report, working seats, the next
  beads `gt spec dispatch --dry-run` would sling and the ones it holds, open
  overseer questions and the town health line; the first report of each hour
  adds `gt report --hour`'s sections. Off unless
  `daemon.patrols.overseer_report.enabled` is true. `gt report` and the
  patrol share `internal/report`, and `gt tail` and the report share
  `internal/daemonlog`.

- **A launchd respawn loop is a doctor finding and a red health line**
  (gt-92qx3) — when launchd cannot initialize the daemon job it respawns it
  every `ThrottleInterval` without the program ever running: `launchctl print`
  reports no pid, a climbing `runs` count and `last exit code = 78`
  (EX_CONFIG), and nothing reaches `daemon.log`. `gt doctor`'s `daemon-respawn`
  check names that state and the repair, and `gt status --line` renders the
  daemon field RED rather than UNKNOWN, both off the same read-only
  `launchctl print`. The repair — `launchctl bootout` then `launchctl
  bootstrap` — is the operator's: gt never boots out or bootstraps a job.

- **A total cap on live polecats, beside the per-agent caps** (gt-bcpj5) —
  `polecat_pool.max_total` bounds live polecats across every seat, where
  `max_seats`, `pro_max` and `max_hooked` each bound one agent. Two agents each
  inside their own cap could run more polecats than the town wanted (5 live
  where 3 was intended) and no key said otherwise. Once the town is at its
  total the spec dispatcher skips the dispatch and `gt sling` refuses one,
  whichever agents the live polecats run on — the total is a property of the
  town, not of a seat, so unlike `max_seats` it also answers a request for an
  agent the pool does not own. The lower of the total and the per-agent cap
  wins. `gt pool set-total <n>` sets it and 0 removes the key (an absent key and
  a written 0 are both no total cap); `gt pool show` prints it. `gt sling`'s
  refusal names `polecat_pool.max_total` as the key to raise, not `max_seats`.

- **`gt pool show` and `gt pool set <agent> <n>`** (gt-yrjfg) — read the
  polecat seat caps and change them in one command. `n` of 0 closes the seat by
  removing its keys; the write keeps keys it does not own and leaves a
  timestamped backup beside the file.
- **Test-pollution sweep** (gt-4k3fj.6.2) — the retired deacon's
  test-pollution-cleanup step, as one daemon job on the doctor dog's cadence.
  It reaps orphaned embedded `dolt sql-server` processes and the temp
  directories of a killed beads suite (moved from `doctor_dog`), a foreign Dolt
  holding the town's port, the PID file of a session or poller whose process is
  gone (`.runtime/pids` and `.runtime/nudge_poller` had held one per agent that
  ever ran, since the only sweep ran during `gt down`), and the tmux servers
  bound to `gt-test-*` sockets. The sweep logic is `internal/tmuxsweep`, shared
  with `gt doctor`'s `tmux-test-socket` check.

- **GitHub gate evaluation in `patrol_scan`** (gt-4k3fj.6.2) — once an hour the
  tick runs `bd gate check --type=gh` in the town database and each scanned
  rig's, resolving a gate whose run succeeded. The deacon's gate-evaluation step
  deferred these to a step that never existed, so nothing evaluated them.

- **`gt doctor fix <check>`** (gt-638go.3, G4-09) — repairs exactly one named
  check and re-runs it to verify. It refuses an unknown name, a report-only
  check, and a check that could not determine a result (UNKNOWN / skipped),
  which a fixer must never act on (gt-fcxe9.1). A repair that can end a running
  process or destroy state (24 checks, marked by `DestructiveFixer`) requires
  `--authorized-by <bead-id>` when an agent runs it: an open bead labeled
  `doctor-fix-auth` that the mayor/overseer created, the guard `gt dolt
  cleanup` already uses (gt-61x). Humans at a terminal are not asked.

- **`rebuild_gt` daemon job** (gt-4k3fj.8.6) — brings the installed `gt`
  binary in force from `main` when it falls behind and the town is quiet, the
  job the deleted `rebuild-gt` plugin did. The daemon's own upgrade path does
  not cover this: `checkUpgradeRestart` only restarts onto a binary something
  else already installed, so a merged commit stayed inert until an operator
  ran `make install` (gt-oqbw). The trigger is the script's, in Go: read
  staleness in-process, escalate drift over 20 commits behind (and a count
  that cannot be read at all — that is not "0 behind"), refuse a dirty
  checkout or a checkout off `main`, fast-forward the source under
  `install-gt.sh`'s flock, yield to a container-gate holder (waiting one out
  after 30 minutes of a due binary), then run the town's one install path
  `scripts/install-gt.sh --source rebuild-gt` and map its RESULT line. A
  cycle that accomplished nothing — a busy gate, a lock another install
  holds, `install-gt` exit 3 — retries on the next heartbeat instead of
  spending the hour. The starvation and drift alarms survive under the same
  fingerprints. Everything the script persisted to
  `daemon/rebuild-gt-state.json` is in-memory now: the daemon is the process
  that restarts to consume an install, so an episode that outlives it is
  over. `gt plugin history rebuild-gt` has no successor; a cycle reads as one
  `dog_cycle: rebuild_gt outcome=` line in `daemon/daemon.log`.

- **`git_hygiene` daemon patrol** (gt-4k3fj.8.5) — every 12h (`patrols.git_hygiene`
  in `mayor/daemon.json`, on when absent) the daemon fetches with `--prune` in
  each rig's repository, deletes local branches merged into the default
  branch, local agent branches (`polecat/`, `dog/`, `fix/`, `pr-`,
  `integration/`, `worktree-agent-`) that origin no longer has, and merged
  agent branches on origin (a push guarded by the hash it checked), then runs
  `git gc`. It runs under the E-stop. Unlike the plugin it replaces, it never
  clears stashes and does not need `gh`.

- **Nightly Dolt backup in the maintenance window** (gt-8z769.5) — before its
  gc, `scheduled_maintenance` copies every database with
  `CALL dolt_backup('sync-url', ...)` through the running server into
  `~/gt-backups/dolt/<date>/<db>`, each under its own pause marker, and keeps
  seven nights. The gc runs only once the night's backup is on disk; a failed
  backup escalates and skips that night's gc. `gt health`, the Dolt health
  check and `doctor_dog` read backup freshness from it (stale after 36h).
  Restore procedure: `docs/dolt-restore.md`. The 15-minute `dolt_backup`
  patrol (`dolt backup sync` into `<town>/.dolt-backup` plus an iCloud rsync),
  the `dolt-backup` plugin, the `mol-dog-backup` formula and the `/backup`
  command are removed; a daemon.json `dolt_backup` key still parses and is
  ignored.

- **`gt done` submits only; `internal/land` lands on the merged tree** (gt-v4ssj.3,
  gt-v4ssj.9, ADR 0004) — `gt done` fetches, rebases onto the target, squashes
  auto-save commits, runs the local gate (`make lint`, `go build ./...`, the unit
  tier of `make test`), pushes the branch under a lease, and marks the work bead
  ready to land (label `gt:ready-to-land` plus a `READY TO LAND` notes block). It
  creates no MR bead and has no landing modes or bypass flags: `--pre-verified`,
  `--skip-tests`, `--skip-verify`, `--priority`, `--resume`, the `local` and
  `no_merge` modes and the default test-verify gate are gone. Every failure exits
  non-zero before the Witness hears anything and keeps the session: 10 push
  failed, 11 push unverified, 12 ready mark failed, 13 no-code close failed,
  14 rebase conflict, 15 local gate failed, 16 local gate could not run. `land.Lander.Land` merges the
  declared head into a throwaway worktree of the target, gates the merged tree
  while om reviews the same range, pushes with `--force-with-lease`, reads the
  tip back, and records the landing in `<town>/.runtime/landings/<rig>.jsonl`, a
  `LANDING RECORD` notes block and the close reason (`landed_commit`,
  `patch_id`). no_merge and review_only work with commits is submitted like
  any other and Land refuses it with `gt:needs-human`; a no-code completion
  still closes its own bead. The daemon worker that calls Land is
  gt-v4ssj.2: until it runs, submitted work waits on its label.

- **bd startup handshake** (gt-7iwy0.1) — `gt up`, `gt start`, `gt daemon
  start|run|restart`, `gt sling` and the start/restart verbs of every agent
  role refuse to run unless the `bd` on PATH is a beads fork build whose JSON
  contract version gt knows and whose schema level (`bd version --json`
  `db_schema_version`) equals the database's `schema_migrations` level. The
  refusal names what bd reported against what the town needs. Every agent
  session start in the `gt` binary (session.StartSession and the role
  managers' Start) asks the same gate, so a command path the list does not
  name, or the daemon's own restarts, cannot start a session on an unknown
  bd. `gt doctor`'s `beads-binary` check runs the same handshake. Read-only
  commands are not gated.

- **Hermetic test-isolation harness** (gt-lwi) — running `go test ./...` from
  a worktree inside a live town can no longer mutate that town. A process-wide
  harness (`testutil.HermeticMain` / `StartHermetic`) scrubs `GT_*`/`BD_*`/
  `BEADS_*` from the environment, redirects `HOME`/`CLAUDE_CONFIG_DIR`/
  `GT_TOWN_ROOT` into a throwaway sandbox town, poisons the Dolt port
  variables so stray connections fail fast instead of reaching the production
  server on `:3307`, disables bd's Dolt auto-start, and diffs the live town
  before/after the run — failing it if tests leaked databases, files, or
  events. Workspace resolution (`workspace.Find`) refuses to resolve the live
  town root under the harness (`GT_TEST_FORBIDDEN_TOWN_ROOT`), and `gt`
  subprocesses suppress cwd-resolved event writes (`GT_TEST_HERMETIC`). A
  dependency-closure-based enforcement test requires every package whose tests
  can reach Dolt, beads, or `gt`/`bd` subprocesses to run under the harness.

- **`_common.md`, a directive that every role loads** (gt-72kp) — policy that
  is not role-specific, such as host-hygiene and testing norms, previously had
  no home: it was either copied into each role's file or written to a filename
  no role resolved, which is how two rig directives sat dead since creation.
  `~/gt/directives/_common.md` and its rig-level twin now render for every
  role, ahead of the role's own file so the role keeps the last word.

### Fixed

- **`gt slot run` refuses a program its PATH reaches through the working
  directory** (gt-8p4f) — the hand-rolled PATH search checked every candidate
  with `exec.LookPath`, but a candidate always carries a separator, so that
  answered only "is this an executable file" and skipped the `exec.ErrDot`
  check a bare name gets: an empty or relative `PATH` entry made gt execute
  whatever sat under that name in its own working directory. The resolution
  now returns `exec.ErrDot` as `exec.LookPath` does, and naming the program by
  path (`./make`) remains the way to run it deliberately.

- **gastown never installs bd** (gt-fcxe9.8, gt-7iwy0.1) — `gt install` and
  `gt rig add` no longer `go install` upstream `bd@latest` into
  `~/.local/bin` when bd is missing, and no hint suggests it; the only install
  path is the beads fork's `make safe-install`. An unreadable bd version is an
  error, not a pass, and the 0.57.0 semver floor is gone. The daemon's skew
  guard reads `schema_migrations` and compares schema levels; it used to read
  a key the fork never writes and could not fire.

- **A bd outage no longer reads as a missing bead** (gt-fcxe9.2) — "not found"
  is no longer a substring match: only bd's not-found exit status, a JSON
  not-found error or bd's own not-found sentence count, so Dolt's "database
  not found" / "table not found" and a missing `bd` binary are failures
  (`beads.ErrUnavailable`). Prose or empty output from a `--json` call is an
  error instead of zero results, and the witness's MR lookup and
  `ListRigBeads` no longer truncate at 50 rows.

- **`gt done` exits non-zero when work did not land** (gt-fcxe9.3) — exit 10
  push failed, 11 push not verified on origin, 12 MR bead not created or not
  trusted, 13 source bead not closed, after the witness notification and
  session handling have run. `--skip-tests` skips the test gate.
  `--skip-verify` used to skip both the test gate (MR path) and push
  verification (every path); it is now a deprecated alias for `--skip-tests`,
  so on the MR path it still skips tests and on the no-MR and direct-merge
  paths it skips nothing. Push verification has no off switch. MR beads
  record `skip_tests: true`.

- **A rogue-bd scan spares the build output of the repo that builds `bd`**
  (gt-5zsc) — step 18 of `mol-deacon-patrol` flagged `<worktree-root>/bd` in
  every beads worktree that had ever run `make build`. The beads repo's
  `.gitignore` line 3 is `/bd`, the documented output of that very build, so
  those hits were normal artifacts of the same source that produces the town
  `bd`, and neutralizing them with `chmod 644` breaks the rig's own build and
  test loop while stopping no shadow. A hit is now a finding unless the
  worktree carrying it also carries `cmd/bd` — the source that produces that
  binary — and `git check-ignore` reports the path ignored. A symlink named
  `bd`, any `bd` whose directory is on `PATH`, and an unignored copy all stay
  findings. The check's candidate list is now a `mktemp` file removed on exit,
  so a patrol no longer leaves a `rogue-bd-candidates.<pid>` file behind in
  `/tmp` on every run.

- **A search pattern is no longer misread as a scan root** (gt-yts7) —
  `matchesUnboundedScan` resolved every non-flag argument against cwd, so
  `grep -rn polecats ./settings` run from a rig root, which holds a
  `polecats/` directory, was blocked as a scan of that directory. The guard
  now locates each scan tool's pattern slot — the value of `grep`/`rg`'s
  `-e`/`-f`, else the first positional argument, with `rg --files` taking
  none — and stops reading a bare relative name there as a directory. Every
  spelling that names a path by its form (absolute, `~`/`$HOME`, a glob, a
  token with a separator or a `.`/`..` segment) is still judged exactly as
  before, at the pattern slot too, as is every other argument: `rg -e TODO
  <town>` is still blocked, `rg -e TODO polecats` from a rig root is still
  blocked, and a bare word anywhere but the pattern slot is still a path. A
  scan with no path argument is judged on the working directory it walks
  (gt-3e6wa).
  A value-taking option's argument is judged as a scan root like any other,
  so a grammar that is wrong about an option re-blocks rather than spares;
  the values that would be a path the scan walks are all listed (fd's
  `--search-path`, `-C`, `--base-directory`).

- **A recursive scan that names no path is judged on the directory it runs in**
  (gt-3e6wa) — the unbounded-scan rule judged only the arguments an invocation
  spelled out, so `grep -rn TODO`, `rg foo`, `fd bar`, `ls -R`, `du -sh` and
  `find -name x` run from a rig root walked that whole rig unblocked: the
  town-tree rule's hazard with the root implied instead of written, and the
  worst place for it, since a rig root holds every worktree the rig has. A scan
  that names no path now resolves the directory it walks and puts it through
  the same three rules (the filesystem denylist, the home directory, the town
  tree), so the block names the tree the walk hit and the alternative names the
  working directory it started from. The resolution follows a `cd` in an
  earlier segment of the same line — `cd /tmp && grep -rn TODO` walks /tmp —
  while a cd in a pipeline, a background job or before `||` runs in a subshell
  of its own and leaves the root where it was; a cd it cannot resolve (`cd -`,
  an unseen variable, a directory that does not exist yet) leaves the root
  unknown, which blocks nothing. Naming a path still bounds the walk from any
  cwd, and `find`/`bfs` paths are read from before the expression that follows
  them, so `find /var/log -name x` names a root where `find -name x` does not.

- **Boot is no longer killed and respawned on every daemon heartbeat**
  (gt-w28o) — with `boot_mode: agent`, the daemon spawned Boot on each
  recovery heartbeat and `boot.Spawn` killed any live session first, so a Boot
  turn that outlasted a heartbeat (minutes on a local model) was killed
  mid-prefill and its replacement paid the same ~23k-token prefill again —
  every ~4 minutes in the 2026-09-16/18 logs, and the replacements never
  reached triage, so the "deacon healthy" suppression that should have slowed
  the cadence never engaged. The daemon now leaves a live Boot session alone
  until its triage run completes, and only a session with no completion stamp
  is held to `boot_turn_budget` (new key, default `10m`) before being reaped as
  wedged. `boot_spawn_cooldown` defaults to two heartbeats, derived from
  `recovery_heartbeat_interval` rather than a constant, since a cooldown
  shorter than the heartbeat it is checked against can never skip a tick; it
  gates only the agent spawn, so the default mechanical mode keeps triaging on
  every heartbeat.

- **`gt mq post-merge`'s merge proof now passes for a multi-commit MR that
  landed as its own commits** (gt-fq4e) — the `--landed-commit` binding only
  asked what files the attested commit changed by itself, so an MR whose diff
  spans several commits was refused whenever no single commit touched every
  file: main holds only the landing branch's last commit against the old
  target tip, and the proof could not see the rest of the MR in it. The
  binding now first asks whether the run of commits ending at the attested
  commit carries every commit of the submitted range by patch-id, which sees
  the same work whether the landing reproduced the MR as one commit (squash,
  merge) or as a fast-forward of the rebased branch. It stays anchored at the
  attested commit, so a later unrelated commit that merely sits on target
  after the MR still cannot attest for it, and a partially-landed MR is still
  refused: the commits that did not land end the run.
- **`gt mq post-merge` now asks for the conflict attestation itself, and
  accepts it when the submitted head already landed** (gt-mlla) — the
  `--landed-commit` flag existed for conflict-resolved merges but only the
  refinery formula's remembered cycles passed it, and an omitted attestation
  fails the merge proof outright, so those MRs closed only intermittently. The
  formula now reads `conflict_task_id` off the MR bead (`gt mq status --json`
  exposes it), passes the SHA it verified onto the target, and records it on
  the MR. Two smaller corrections came with it: the proof no longer rejects a
  redundant attestation when the submitted head is already reachable from
  target (a retry after a fast-forward) — it is accepted, since the default
  proof would have passed with no flag at all — and an abbreviated attestation
  is expanded to its full SHA before being persisted, because an abbreviated
  `merge_commit` cannot be resolved back to a commit once the branch is gone.
- **`gt mq post-merge`'s merge proof no longer mutates the MR it is checking**
  (gt-mlla) — `verifyMQPostMergeProof` assigned `mr.MergeCommit` as a side
  effect, so verifying was indistinguishable from applying and the check could
  not be run twice. It now returns the commit to record and the caller assigns
  it. The attestation path also gained its first git-level test: a real
  conflict-resolved rebase in a real repository, showing the submitted head
  fails the default proof, the landed commit satisfies the attestation, and an
  unrelated commit that merely happens to be on target still does not.

- **`gt mq post-merge` can clean a branch whose MR bead is gone** (gt-qjp2) —
  the command read the branch name from the MR bead, so once that bead was
  closed and purged the only record of the branch went with it: no argument
  could name it and no other tool deletes it, which is how a dozen refs
  accumulated in one rig. An argument that resolves to no MR bead is now read
  as a branch name and the branch is cleaned on its own, under the rails the
  MR path already had — the current remote tip must be preserved on the
  default branch, an open PR still protects the branch, and the delete is
  lease-guarded at the tip that was verified. Only a missing MR bead takes
  that path, so existing refusals are unchanged; merge targets are refused by
  name, `--skip-branch-delete` and `--landed-commit` are refused because both
  shape MR cleanup, and a ref naming neither an MR nor an existing `polecat/`
  branch is an error rather than a silent no-op.

- **A directive file named for no role is now reported instead of silently
  ignored** (gt-72kp) — `config.LoadRoleDirective` reads `<name>.md` only for a
  built-in role name, so `host-hygiene.md` and `testing.md` were listed by `gt
  directive list` as roles `host-hygiene` and `testing` that no agent has, and
  their content reached nobody. `gt directive list` marks such a file `UNUSED
  (no such role)`, `gt doctor`'s new `unused-directives` check warns with the
  path, and `gt prime` prints the same list for every role — including the ones
  that have a directive of their own, since they are the ones able to fix it.
  The check embeds `BaseCheck` and so cannot be auto-fixed: `gt doctor --fix`
  never deletes a directive file, because a misnamed keeper is indistinguishable
  from junk and the deletion would be town-wide and unrecoverable. A directory
  that cannot be read yields `StatusSkipped`, not a false all-clear.

- **`gt done`'s default test-verify gate no longer self-deadlocks** (gt-pnkd)
  — the gate that runs a polecat's changed packages before an MR bead is
  created bounded itself with two hardcoded constants, a 20m cap on waiting
  for the container-gate slot and a 10m budget on the test command itself,
  both of which were smaller than reality on a loaded host: `internal/cmd`
  alone measures 505-602s, and up to three suites queue for the one slot. A
  branch whose tests never ran was therefore refused for infrastructure
  reasons, and four one-shot `--skip-verify` exceptions had to be granted in
  24h — including one for the fix to the gate itself. The budgets are now
  resolved and rig-configurable instead of constant: the slot cap defaults to
  60m (the container-gate slot's own `gt slot run --timeout` default) and the
  run budget to the rig's per-package `-timeout` — read out of its Makefile
  test target with `make -n`, or its `test_command` — scaled by the number of
  changed packages, floored at 30m. `merge_queue.test_verify_run_timeout`,
  `test_verify_slot_timeout` and `test_verify_command` (with a `{packages}`
  placeholder) override them per rig, and the gate inherits the environment
  prefix of the rig's `test_command` so it cannot diverge from the refinery's
  suite. Every resolved value is written to the verify log's header before
  the gate does anything, and both the slot wait and the suite run emit
  progress lines (elapsed time, budget, log growth, current slot holder) to
  the pane and the log — a victim of this bug previously had nothing but a
  frozen 144-byte log and 0% CPU with which to tell slot contention from a
  test failure. A slot-acquire failure is now reported as slot contention,
  explicitly not a test failure, and slot wait is never counted against the
  run budget.
- **Dangerous-command guard now covers the town tree** (gt-6e2l) — a dog
  session's `grep -R "record-run" -n /Users/user/gt` ran unblocked and
  walked every rig, every `.repo.git`, and every worktree in the town (>64 MB
  of output, 15-minute load average 17). The unbounded-scan rule
  (`scanRootDenylist`) covered `/` and `$HOME` but not the town, which is the
  largest tree on the host. `matchesUnboundedScan` now also blocks
  `find`/`bfs`/`fd`/`rg`/`ag`/`du`, `grep -r`, and `ls -R` rooted at the town
  root, at anything directly under it (every rig root, plus the town's own
  `.dolt-data`/`logs`/`mayor`), at a rig's worktree-holding directories
  (`polecats`, `crew`, `refinery`, `witness`, `mayor` — derived from
  `rig.AgentDirs`), or at any `.repo.git`. A path inside a single repo or
  worktree is still allowed, and scan roots reached through `~`, `$HOME`,
  relative paths (`.`, `..`, `./x`), a shell variable assignment, or a nested
  `bash -c`/`$(...)` payload all resolve before being classified. Both the
  guard's `--help` text and the block banner's alternative line name the
  allowed shape.

- **Cross-rig event theft on refinery/witness channels** (gt-dsj) — the
  `refinery` and `witness` event channels were town-global directories
  (`~/gt/events/<channel>/`) but every rig's agent consumed them with
  `--cleanup`, so one rig's consumer could delete another rig's wake events
  (observed: beads/refinery ate om's MQ_SUBMIT wake, stalling om's merge
  queue until backoff cap). These channels are now per-rig: events live in
  `~/gt/events/<channel>/<rig>/`, with the channel→scope mapping owned by
  the `channelevents` package so emitters and `await-event` always agree.
  `emit-event`/`await-event` gained a `--rig` flag (defaults to `GT_RIG` or
  the rig containing the cwd); per-rig channels fail loudly when no rig
  context can be resolved. The daemon's refinery spawn gate now checks only
  the rig's own event directory. Town-global channels (e.g. `mayor`) are
  unchanged.

- **The daemon reads a rig's identity bead once per heartbeat, not once per
  caller** (gt-4nu3) — roughly ten call sites per rig per tick (patrol rig
  filters, witness and refinery auto-start, the convoy manager's `isRigParked`)
  each ran their own `bd show` of the rig's identity bead. That read is 0.4s on
  an idle host but spends its full 60s subprocess budget when the host is
  CPU-starved, so a busy town — exactly when the heartbeat matters — lost a
  minute per rig per caller. The bead read is now memoized for 60s, measured
  from when it answers rather than when it was issued (a failed read for a tick,
  since it fails closed either way); the local wisp layer that `gt rig park`
  writes stays un-memoized so parking still takes effect immediately. The
  failure is logged with its category, so a timeout no longer reads like a
  missing bead, and a rig whose status cannot be verified is escalated instead
  of only warned about.

### Changed

- **`rebuild_gt` coalesces landing-requested installs** (gt-aiby1) — a
  landing's install request now waits until 30 minutes have passed since the
  last accomplished install (the `rebuild_gt` record in `patrol_last_run.json`), so a
  burst of landings costs one build and one upgrade restart rather than one
  each. The request stays armed while it waits and logs one
  `rebuild_gt: install requested <age> after the last install; waiting for the
  <window> window` line. A bead labeled `gt:install-now` bypasses the window,
  and a deferred install-now request keeps its bypass for the retry. The
  patrol's own interval (`patrols.rebuild_gt.interval`, default 1h) is
  unchanged. The window is set by the new optional
  `daemon.patrols.rebuild_gt.min_interval` (a Go duration such as `"45m"`; an
  unset, invalid or non-positive value means the 30 minute default).

- **The dispatcher draws a free seat at random** (gt-kr91q) — an unlabelled
  bead now goes to a uniformly random free seat among the models in the mix
  instead of the first seat in list order, so neither the pool seat nor the
  second seat is preferred by configuration order. A bead carrying an
  `agent:<name>` label still draws only among that agent's seats, and a pinned
  bead whose seat is full waits rather than falling back to another model.
  `specdispatch.Budget.Rand` injects the source, so a test's seed decides the
  draw.

- **The seat pool's config keys are renamed** (gt-plk1z) — `polecat_pool`'s
  `overflow_agent` and `max_overflow` are now `agent` and `max_seats`. The
  "overflow" name came from the retired local-model seat the pool was born
  beside, and it outlived the name: every polecat runs on that seat now. A
  settings file that still carries the old pair loads the same values, warns
  once per process, and keeps the old keys as written — gt reads them but
  authors only the new names, so move them by hand. The Go API follows:
  `PolecatPool.Agent`, `.MaxSeats`, `.SeatsCapped()`.

- **One town-root reader** (gt-y3pgh.2, G3-22) — `workspace.TownRootFromEnv`
  is the only code that reads the town root from the environment:
  `GT_TOWN_ROOT`, then `GT_ROOT`. Walking up from the working directory
  still comes first wherever it did. Before, the tmux bindings, `gt done`,
  `gt handoff`, `gt rig quick-add`, the polecat stop hook, the runtime
  session-id lookup and `gt stale` each read one or both names in their own
  order. A `GT_TOWN_ROOT` that names no town no longer falls through to
  `GT_ROOT`.

- **The cost tier is config only** (gt-y3pgh.2) — `GT_COST_TIER` no longer
  overrides an agent's model or effort. The tier lives in
  `settings/config.json` (`cost_tier`, `role_agents`, `role_effort`), written
  by `gt config cost-tier`; nothing in the town set the variable.

- **One Dolt endpoint source in the daemon** (gt-y3pgh.9) — the daemon's
  Dolt server manager, wisp reaper, compactor and maintenance gc take the
  endpoint from `config.ResolveDoltEndpoint` only. `patrols.dolt_server.port`
  and `.host` in `daemon.json` still load but are ignored, the reaper no
  longer falls back to 3307 when the town names no endpoint, and a
  `dolt_server` block in a town without an endpoint leaves the server
  unmanaged. gt no longer exports `GT_DOLT_HOST`/`GT_DOLT_PORT` to its
  children: nothing read them. bd still gets `BEADS_DOLT_*`.

- **The Dolt endpoint is config, never environment** (gt-y3pgh.3, D5 Q3,
  G3-05) — the town's endpoint is `"dolt": {"host", "port"}` in
  `mayor/town.json`, written by `gt install` and `gt config set dolt.port`
  (which wrote `GT_DOLT_PORT` into daemon.json's env before); a town.json
  without it reads the `.dolt-data/config.yaml` listener, as every live town
  does today. One resolver (`config.ResolveDoltEndpoint`, the kernel's
  `Town.DoltEndpoint`) answers for the server and every client: `gt dolt
  start` writes `config.yaml` from it, `gt rig add` stamps it into a new
  rig's `.beads/config.yaml` through `bd config set`, and gt exports it to
  its children. gt no longer reads `GT_DOLT_PORT`, `GT_DOLT_HOST`,
  `GT_DOLT_IGNORE_CONFIG` or daemon.json's `env.GT_DOLT_PORT`, so a stale
  shell variable can no longer be written into `config.yaml` and every rig
  `metadata.json`. A town with no endpoint has none: `gt dolt start`
  refuses, and nothing falls back to 3307. bd's own `BEADS_DOLT_*` pass
  through to bd unread when the town names no endpoint.

- **Parked is one record in `mayor/rigs.json`** (gt-y3pgh.4, D5 Q5, G3-11) —
  `gt rig park [--reason]` writes `{since, by, reason}` onto the rig's registry
  entry and `gt rig unpark` clears it; they are the only writers, and
  `gt rig config` refuses the `status` key. Dispatch (sling, convoys,
  `gt dispatch`, spec), `gt rig list` and the daemon read it through the config
  kernel and fail closed: a town config that does not load, or an unregistered
  rig, reads as parked. The `status:parked` rig-bead label is no longer read.
  Upgrading: a rig parked by an older gt (`"status"` in
  `.beads-wisp/config/<rig>.json`) keeps reading as parked;
  `gt rig park --migrate` moves each such record into `mayor/rigs.json`
  (dated by the wisp file's mtime) and removes it. Any other legacy status
  value is reported and left in place, still reading as parked. Older gt
  binaries reject a `rigs.json` carrying the new field, so install everywhere
  before parking.

- **`gt prime` renders an index of agent memories instead of every value**
  (gt-hp7t) — prime dumped all 38 beads-kv memories in full on every session:
  48.5k chars (~12k tokens), 55% of the gastown witness's prime payload, and
  re-read on every turn of every long-lived witness/refinery/deacon session.
  The `# Agent Memories` section now renders one `key: preview` line per
  memory, the preview being the first sentence capped at 160 chars, and points
  at `gt memories <key>` — which already returned full text — for the rest.
  The section is also capped as a whole and degrades rather than dropping:
  entries fall back to bare keys when the budget runs short, and are only
  omitted, with a count, if even those overflow; a per-entry cap alone would
  just move the problem, since the corpus only grows. Measured against the
  live corpus: memory section 48,495 → 7,291 chars, ~12,123 → ~1,822 tokens,
  saving 10,301 tokens of the 22k-token prime payload. All 38 memories stay
  discoverable and no content is lost.

## [1.2.1] - 2026-06-06

### Fixed

- **Shell integration no longer nags in arbitrary shells** — the
  `gt install --shell` hook prompted `Add '<repo>' to Gas Town? [y/N/never]` in
  any git repo that wasn't a known rig, and on bash it re-prompted before
  *every* command (not just on `cd`). An interrupted prompt (Ctrl-C) never
  recorded the answer and could loop indefinitely across restored terminal
  sessions. The add-offer is now **opt-in** (set `GASTOWN_OFFER_ADD=1`); by
  default the hook stays silent and only exports `GT_TOWN_ROOT`/`GT_RIG` inside
  known rigs. bash now offers only on a real directory change, and the repo is
  recorded before the prompt so an interrupted read can't loop.
- **`bd create` repo aliases route canonically** (gh#4180).
- **Mail reply-to is inferred from the inbox** so reply-reminders clear
  correctly (gt-zzob).
- **`gt doctor` rig-config-sync accepts prefix-named Dolt databases** (gt-5hd2).
- **The daemon's per-tick rigs cache is goroutine-safe** (gt-f18v) — the
  mayor/rigs.json memo was documented as heartbeat-goroutine-only, but the
  main_branch_test cycle moved onto its own goroutine, so its read of the
  cache raced the next heartbeat's invalidation. Both are now behind one
  mutex.

### Changed

- Clarified Gas Town HQ beads routing documentation (gh#4181).
- Internal: added a nix flake update CI workflow.

## [1.2.0] - 2026-05-27

### Fixed

- **Daemon crash-loop vs Claude usage limits** — Stuck-agent-dog now inspects
  the agent's tmux pane for Claude usage-limit / rate-limit signatures before
  killing and restarting. Detected pauses apply a fixed retry delay
  (`PauseBackoff`, default 60s) and don't count toward the crash-loop fault
  budget, letting `quota_dog` rotate accounts instead of burning the budget on
  transient API limits (gh#3398, hq-j6hur.4.1).
- **Rig init no longer creates duplicate Dolt databases** — `gt rig add` was
  leaving an orphan database matching the beads prefix (e.g. `ma` for prefix
  `ma`) alongside the canonical rig database (e.g. `mobile_apps`), because the
  cleanup code only knew the legacy `beads_<prefix>` naming used by bd < 0.62.
  Beads written from the rig could land in the orphan while the mayor read
  from the canonical DB — a silent data split. Cleanup now removes both
  naming forms and `AddRig` fails loudly if an orphan persists (gh#3562,
  hq-j6hur.4.2).
- **Stale hooked mail beads** — `sendHandoffMail()` now closes any `gt:message` beads left in `status=hooked` from previous sessions before creating a new handoff bead, preventing indefinite accumulation across sessions (#3859).

## [1.1.0] - 2026-05-06

### Added

- **Convoy completion + cross-rig dep notifications** — Convoy completion and
  cross-rig dependency resolution now fire notifications, surfacing milestone
  events without polling (#3838, gt-wfs-55hsg).

### Fixed

- **Scheduler guards** — `scheduleBead` now skips closed and tombstone beads,
  preventing wasted dispatch attempts and "no such bead" errors (hq-ki2,
  #3840). Mirrors the existing `runSling` / `executeSling` guards.
- **Mail inbox Dolt churn** — Reduced repeated Dolt commits on inbox reads
  (gt-05ld, #3830).
- **Polish** — Rename `DeliveryAckLabelSequenceIdempotent` to clarify intent
  (gt-ekuh).
- **`jsonl_git_backup` plugin** — Forward `USER`, `LOGNAME`, and `HOME` env to
  git children so the plugin can run under uid-501 wrapper contexts (gt-zt1w).
- **Resilience under Dolt memory pressure** — Subprocess timeout and parallel
  rig scan so `gt status` and related commands degrade gracefully when Dolt is
  under load instead of hanging.
- **`bd` 1.0+ compatibility** — `bd init --prefix <X>` now persists the prefix
  directly (previously relied on the removed `bd config set issue_prefix` call).
- **Cross-rig mail delivery** — Delivery acks routed via bd prefix routing;
  Create routes via BEADS_DIR instead of `--repo` to prevent pthread deadlock;
  zero-copy fix for routed writes.
- **Daemon hardening** — Filter messaging beads, guard cross-rig prefix, fail
  prime fast on bad state. `hasAssignedOpenWork` checked via `--repo` (gt-fcw)
  and before reaping working-bead-lookup-failed polecats. Legacy flat polecat
  layout supported with regression coverage.
- **Polecat / sling lifecycle** — Auto-burn orphan molecules from beads stuck
  in hooked-with-no-assignee (gh-3697); use `IsAgentAlive` in `Start` zombie
  check (hq-k1ot); accept dog pool targets in deferred mode (aa-4yf2);
  CLOSED bead treated as terminal in `check-recovery` (aa-55d8); zombie-scan
  skips restart if polecat branch already merged (aa-apw); persist convoy
  fields for single-bead dispatch.
- **Convoy** — `bdListChildren` falls back to deps table when the primary path
  is unavailable (#3700); cross-rig wave staging regression test (hq-mtc).
- **Doctor** — Role-aware Stop hook check for polecats (#3648); detect and
  recover corrupt `.repo.git` bare repos (gt-61twf).
- **Install / dolt** — Fail fast when Dolt is unavailable during install;
  clamp Dolt idle session `wait_timeout` to prevent connection exhaustion
  (gh-3623); switch remaining DDL call sites to server connection (#3641);
  atomic `settings.json` write to prevent concurrent-spawn corruption (gh-3500).
- **Hooks / agent config** — Pass agent `Args` to `ResolveProcessNames` at all
  call sites; resolve agent process names through wrapper commands; preserve
  built-in opencode preset fields in overrides; sync opencode hooks in nested
  polecat worktrees (gt-hii); reject non-bead args before `bd show` (#3701).
- **Done / safety nets** — Auto-pop orphaned stashes in gt-pvx safety net;
  auto-save uncommitted implementation work (gt-pvx safety net); honor
  explicit target in done contamination check (gt-nmt); verify pushed commits
  before bead closure.
- **Mail / archive** — Tolerate GC'd bead IDs in archive and `archive --stale`
  (aa-6hv); clear satisfied mail reply reminders (gt-niu2); isolate
  `NotifyMergeOutcome` tests from production mail.
- **Plugin runner** — Explicit `gate=manual` skip in `dispatchPlugins`
  (hq-suin); dispatcher skips idle dogs with leaked tmux sessions (gt-o24);
  `stuck-agent-dog` uses `gt hook show` to inspect other agents' hooks.
- **Test infrastructure** — Don't skip non-Dolt daemon tests when Docker is
  unavailable (gt-kw4449); enforce standalone formula singleton at sling
  boundary (gt-3kir); `gt prime` renders formula steps for both town- and
  rig-level formulas; nightly integration test failures fixed for wl-commons
  (closes antns1/fergus#336).
- **Lint** — Correct British spellings to American English; `gt status` no
  longer hangs in `bd` probe.
- **Plugin portability** — `dolt-archive` and `dolt-backup` no longer rely on
  the bash 4 `mapfile` builtin, restoring production DB discovery on macOS
  systems where `/bin/bash` (3.2.57) is invoked.

## [1.0.1] - 2026-04-25

### Fixed

- **`gt dog done` closes accumulated plugin mails** — Plugin dispatch mails sent
  by the daemon to dogs were never closed after execution, causing dog inboxes
  to accumulate hundreds of open "Plugin: X" beads. On every UserPromptSubmit
  hook, `gt mail check --inject` re-injected ALL open mails, ballooning agent
  context to 60-70% and causing compaction/hook conflicts that froze the deacon.
  `gt dog done` now archives all open "Plugin: " mails from the dog's inbox
  before clearing work and terminating the session.

## [1.0.0] - 2026-04-02

### Added

- **Windows platform support** — Cherry-picked Windows support: platform-specific
  signal handling, process management, tmux descendant tracking, and estop split
  into OS-specific files.
- **Workflow formula type** — `gt formula run` now supports `type = "workflow"`
  formulas with interactive step execution.
- **Refinery PR merge strategy** — New `merge_strategy=pr` option uses `gh pr merge`
  instead of direct push, enabling GitHub's native merge queue.
- **`/crew-commit` skill** — Canonical crew commit workflow as a Claude skill.
- **Rate-limit watchdog plugin** — Auto-estop on API 429 rate limit errors.
- **`gt mail send --from` flag** — Relay/bridge use case for mail forwarding.
- **`gt mail mark-read --all`** — Mark all inbox messages as read at once.
- **`RequireTownEnv` test helper** — Integration test guard with documentation
  for GH#2717.
- **Prefix collision checking** — `gt rig add` and `gt rig adopt` now detect
  prefix collisions before creation.
- **Bead description in PR body** — PR body now includes bead description and
  diff stat for richer context.
- **Dolt commit freshness health check** — Dolt health metrics now include commit
  freshness monitoring.
- **Default effort level config** — `CLAUDE_CODE_EFFORT_LEVEL` configurable for
  all agents.
- **`gt dolt pull`** — New command for pulling Dolt remotes.

### Changed

- **CI: Windows smoke tests** — Replaced Windows unit tests with lighter smoke
  tests for faster CI.
- **Refinery requires review** — `require_review=true` now blocks merge until PR
  has an approving review.
- **Mayor approval for scope expansion** — Polecats must get mayor approval
  before expanding molecule scope.
- **Polecat PreToolUse guard** — Blocks `sudo` and system package installs in
  polecat sessions.
- **Patrol formulas use rig-prefixed vars** — Template variables for agent bead
  IDs are now rig-prefixed.
- **Polecat auto-checkout** — Sessions auto-checkout a fresh branch when started
  on the default branch.
- **Makefile OOM fixes** — Strip flags and codesign removal to prevent OOM kills
  during builds.

### Fixed

- **SQL injection in dolt_remotes** — Escaped SQL string in remote name query
  (security fix).
- **ACP integration test flakiness** — Resolved CleanExit and FullLoop test
  races.
- **Witness zombie detection** — Distinguish bead lookup failure from
  closed/reaped beads.
- **Scheduler capacity counting** — Exclude idle polecats from capacity count.
- **Nested town root detection** — `FindTownRoot` now returns outermost town
  root for nested rigs.
- **Convoy +Inf metadata** — Fix detection and flip-flop in convoy metadata.
- **Carry branch builds** — Support `carry/*` branches in build infrastructure.
- **Unsigned binary handling** — Refuse to run unsigned binary instead of just
  warning.
- **Shell hook shebang** — `shell-hook.sh` shebang now matches registered shell.
- **Sling context routing** — Route sling-context wisp to target rig instead of
  HQ.
- **Feed timestamps** — Display feed timestamps in local timezone instead of UTC.
- **Crew status across rigs** — `gt crew status` now shows all rigs.
- **Polecat CLAUDE.md commit guard** — Prevent polecats from committing Gas Town
  overlay CLAUDE.md.
- **PR branch deletion guard** — Guard PR branch deletion and add review approval
  check.
- **Lint fixes** — Resolve unconvert, unparam, and misspell warnings.
- **Git identity in worktrees** — Propagate global git identity into polecat
  worktrees.
- **Sparse-checkout deletions** — Ignore sparse-checkout deletions in git status.
- **Beads config parsing** — Ignore `(not set)` in beads config output.
- **Plugin heartbeat path** — Check `heartbeat.json` instead of legacy
  `.deacon-heartbeat`.
- **Dog mail race condition** — Send dog mail before session start to prevent
  race.
- **Polecat dashboard drops** — Use local prefix registry in dashboard
  FetchWorkers.
- **Dolt TCP ping fallback** — Always TCP-ping dolt port as last resort in
  IsRunning.
- **ENABLED_RIGS unbound variable** — Initialize array to avoid error with
  `set -u`.
- **Claude project dir path encoding** — Encode underscores as hyphens in
  project directory path.
- **Hook template PATH export** — Replace `export PATH` with `{{GT_BIN}}` in all
  hook templates.

## [0.13.0] - 2026-03-29

### Added

- **Directives and overlays** — New `gt prime` directive loader and overlay
  system with CLI commands (`gt directive`, `gt overlay`), formula overlay
  support, and doctor health check for overlay integrity.
- **Gate bead instruction template** — Gate beads now carry structured
  instruction templates with GitHub API client support.
- **Merge queue step dependencies** — `gt mq submit` enforces molecule step
  dependency ordering before submission.
- **Convoy watch/unwatch** — `gt convoy watch` and `gt convoy unwatch` for
  opt-in completion notifications on convoy progress.
- **Convoy merge queue panel** — Feed view now shows merge queue status in
  convoy panels.
- **Patrol scan CLI** — `gt patrol scan` detects zombie and stalled polecats
  from the command line.
- **Checkpoint dog** — New `checkpoint_dog` auto-commits WIP changes in
  polecat worktrees periodically.
- **Crash recovery on startup** — `gt up` detects and recovers orphaned hooked
  beads left by crashed sessions.
- **Post-squash gate phase** — Refinery adds a pre-push validation gate after
  squash merging.
- **Refinery auto\_push config** — New `auto_push` rig setting controls whether
  refinery pushes after merge.
- **PR feedback patrol formula** — `mol-pr-feedback-patrol` formula for
  automated PR review triage.
- **Configurable tmux theming** — Window tint and `window-style` theming with
  resolver; Mayor gets terminal-default theme.
- **`gt changelog` command** — Generate changelogs from the CLI with tests.
- **Wasteland stamps and pilot cohorts** — `gt wl stamp`, `gt wl stamps`
  commands and `pilot_cohort` column for HOP pilot program.
- **Wasteland scorekeeper** — Charsheet, scorekeeper, and stamp loop
  integration tests.
- **`gt wl show <work-id>`** — Structured work-item detail view with
  auto-fetch.
- **`gt default-agent list`** — New subcommand to list available agent presets.
- **Disabled patrols setting** — `disabled_patrols` town config to suppress
  patrols without editing daemon.json.
- **Dolt failover/failback** — Multi-host Dolt setups can failover and
  failback between primary and replica.
- **`.no-sync` marker files** — Drop a `.no-sync` file in a database directory
  to exclude it from sync.
- **`/done` slash command** — Polecats can invoke `/done` with a Stop hook
  safety net for clean lifecycle exit.
- **Sling `--review-only` flag** — Prevent assignee from merging; report back
  only.
- **Copilot agent support** — GitHub Copilot CLI documented and preset updated
  for GA release (Feb 2026).
- **Unique polecat namepool** — Polecat names are now globally unique across
  rigs via shared namepool with auto-assigned themes.
- **Handoff restart prompt** — `gt handoff` now prompts the user before
  restarting the session.
- **Patrol effort tuning** — Idle patrol cycles now run at reduced reasoning
  effort; configurable per-formula with `effort_idle` and `effort_active`.
- **Longer patrol backoff** — Max backoff increased from 5m to 15m for idle
  patrols, reducing cost by ~66% for dormant rigs.
- **Formula/path discoverability** — Reference docs for formulas, beads CLI,
  and Dolt injected into agent context to eliminate discovery tax.

### Changed

- **Beads dependency** upgraded to v0.62.0.
- **Compactor-dog threshold** — Default compaction threshold raised from 500 to
  2000 to reduce unnecessary compactions.
- **Dolt startup timeout** — Scales dynamically by database count (5s per DB)
  instead of fixed timeout.
- **Dolt SIGTERM→SIGKILL timeout** — Increased from 5s to 30s for graceful
  shutdown of large databases.
- **Polecat CLAUDE.md provisioning** — Lifecycle instructions provisioned on
  all spawn paths including worktree reuse, with `gt done` reminders injected
  at startup and after compaction.
- **Boot and dog cost tiers** — Boot and dog roles now tracked in the cost tier
  system.
- **Plugin database discovery** — Plugins auto-discover databases instead of
  using hardcoded lists; reaper uses `DiscoverDatabases` with proper error
  handling.
- **Dolt `dolt_transaction_commit` disabled** — Prevents read-only commit
  storms on busy servers.

### Fixed

- **Daemon beads compatibility guard** — `gt daemon run` now fail-fast checks
  workspace beads schema compatibility before Convoy polling starts, and
  `gt daemon start` surfaces the startup mismatch directly instead of only
  telling operators to inspect logs.
- **Dolt server stability** — Fixed thundering herd in `doltserver.Start()`,
  port-squatter detection and kill on startup, `cmd.Dir` set on all CLI/SQL
  invocations to prevent stray `.doltcfg` directories, and timing race in
  startup sequence.
- **Security hardening** — Bead ID suffix validation enforced, formula
  variables use bead IDs instead of user-supplied titles, and
  `--subject`/`--args` sanitized before tmux pane injection.
- **Tmux reliability** — Replaced timing-based Enter delivery with
  verification-based retry, detect and dismiss Claude Code Rewind menu during
  nudge delivery, restored per-town socket isolation, and added flock-based
  cross-process nudge lock to prevent interleaved delivery.
- **Windows fixes** — Atomic counter in `generateStampID` for timer resolution,
  pipe deadlock prevention in `prime_test`, process group test skips, and
  multiple CI test stabilizations.
- **Polecat lifecycle** — Skip crash/zombie alerts for done/nuked polecats,
  use `IsIdle` instead of `IsAtPrompt` for startup nudge verify, clean dirty
  worktree before reuse, kill session unconditionally when reusing idle
  polecats, and wire operational config into startup nudge loop.
- **Refinery fixes** — Use commit SHA instead of branch name for MR dedup,
  supersede MR on same-branch re-submission, check `no_merge` flag before
  merging, close task beads after successful merge, wait for CI in PR mode,
  and filter MR listings by rig to prevent cross-rig contamination.
- **Convoy fixes** — Use Unix epoch instead of zero time for initial event poll,
  stranded scan checks completion status, create legs in target rig beads,
  and cross-rig dependency routing uses town root.
- **Cross-town safety** — Prevent orphan cleanup from killing agents on other
  towns' sockets, distinguish sibling Gas Town instances from test zombies.
- **Dog and daemon** — Clear agent identity env vars at startup, prevent
  duplicate Mayor spawns during `gt up`, auto-clear hung dogs and orphan
  sessions, include dogs in startup retry loop, prevent daemon restart during
  `gt down`, and respect global default agent for dog spawns.
- **Doctor improvements** — Avoid slow `filepath.Walk` on Docker bind mounts,
  stale `sql-server.info` detection, hooks-sync check detects stale Gemini
  settings, route misclassified wisp fixes by workdir, and repair relocated
  worktree gitdir paths.
- **Mail and communication** — Drain crashed polecat notifications, prefer
  `GT_TOWN_ROOT` env var for town root detection, fall back to explicit agent
  workspaces for mail delivery.
- **Dolt plugins** — `dolt-archive` uses `while-read` loops for bash 3.2
  compatibility (macOS), `dolt-backup` uses `$HOME/gt` as `GT_ROOT` fallback,
  named Docker volume prevents journal corruption on macOS, and `grep -v`
  exit code handled under `pipefail`.
- **Formula and molecule** — Cap backoff before overflow in `await-event` and
  `await-signal`, inject `merge_strategy` from rig settings into formula vars,
  propagate `base_branch` to MR target in `gt done` and `gt mq submit`.
- **Sling** — Serialize concurrent hook writes with per-assignee flock,
  `--dry-run` detects tmux session collision before spawn, guard `sha[:8]`
  slice against short hashes.
- **Config and identity** — Dog sessions inherit env vars from base agent, custom
  agents inherit Session/Tmux from preset, `CLAUDE_CONFIG_DIR` respected in
  `gt costs`, rig prefix pattern refresh when stale, propagate
  `BEADS_DOLT_SERVER_HOST` to subprocesses, and repair PROJECT IDENTITY
  MISMATCH after crash.
- **Guard and compliance** — Block polecats from pushing directly to main.
- **Misc** — `formatPeriod` returns "Week of" on Mondays instead of "Today",
  sync `agent_state` between column and description on transitions, validate
  git URL before crew clone, `--flat` flag on all `bd list --json` calls to
  guarantee JSON output, `gt upgrade` repairs missing identity beads, and
  `CLAUDE.local.md` added to gitignore patterns.

### Removed

- **Session-hygiene plugin** — Removed entirely after causing repeated crew
  session kills.
- **`--no-history` flag** — Removed from identity bead creation in favor of
  proper ephemeral bead support.
- **Hardcoded database lists** — Reaper and plugin database discovery replaced
  with dynamic `DiscoverDatabases`.
- **Legacy `gt` database** — Removed from reaper fallback list.

## [0.12.1] - 2026-03-15

### Added

- **Agent Client Protocol (ACP)** — New protocol for structured agent
  communication with propulsion trigger detection and output suppression.
- **gt mountain** — Stage, label, and launch epic work in one command.
- **gt assign** — One-shot bead creation + hook for direct agent assignment.
- **Convoy --from-epic** — `gt convoy create --from-epic` stages epic children
  into convoy waves with automatic validation bead.
- **Typed memories** — `gt remember --type feedback/project/user/reference` for
  categorized agent memory storage.
- **Repo-sourced rig settings** — `.gastown/settings.json` in repos auto-configures
  rig behavior (test gates, merge strategy).
- **exec-wrapper plugin type** — Plugins can now wrap agent execution.
- **Prior attempt context** — Polecats receive context from previous failed
  attempts when re-dispatched.
- **Spider Protocol** — Fraud detection for Wasteland stamp system.

### Changed

- **Reaper plugin receipt cleanup** — Plugin run receipts now fast-tracked for
  closure (1h) instead of waiting for 7-day stale issue AutoClose.
- **Dog dispatch handler** — Daemon lifecycle defaults include handler for
  direct dog dispatch.
- **Formula v2** — mol-idea-to-plan with iterative review rounds and inline
  eval/smoke-test bead creation.

### Fixed

- **Idle patrol CPU burn** — Patrol agents no longer burn CPU/tokens in handoff
  restart loops.
- **Compactor-dog false positives** — Fixed concurrent write detection and hash
  validation for Dolt base32 format.
- **Dolt server stability** — Fixed stale socket cleanup, server ownership
  detection, rogue process race on restart, idle-monitor orphans on `gt down`.
- **Cross-rig wisp contamination** — MQ list filtered by rig to prevent leaks.
- **Polecat lifecycle** — Fixed idle reuse with live sessions, CRASHED_POLECAT
  alerts for closed beads, spawn storm dedup.
- **Session prefix parsing** — Fixed hq- prefix collision and rig-level fallback.
- **Unicode handling** — Fixed parse errors in `gt compact`.
- **Non-Claude agent support** — Liveness env vars, idle-wait instructions, and
  nudge startup prompts for Gemini/Codex runtimes.
- **Test isolation** — 5 tests isolated from live Dolt server; sleep sessions
  used in cleanup tests to avoid .zshrc interference.
- **Witness completion notifications** — Mayor now notified on polecat completion.
- **Shell quoting** — Agent args properly quoted, model flags respected.
- **Exponential backoff** — Convoy event poller backs off on Dolt errors.
- **Docker** — Added tini for zombie process reaping in containers.

## [0.12.0] - 2026-03-11

### Added

- **Event-driven polecat lifecycle** — Polecats now use FIX_NEEDED feedback loop
  with awaiting_verdict state, replacing polling-based lifecycle (gt-k0h).
- **Cross-database convoy resolution** — CLI-side dep resolution for multi-rig
  towns where bd SQL JOINs fail across databases (GH#2624, GH#2625).
- **Plugin sync** — `gt plugin sync` auto-deploys plugins after build (hq-o9gna).
- **Compactor dog** — Executable `run.sh` for Dolt database compaction with
  DoltHub remote sync, validation, and dry-run support.
- **GitHub sheriff v2** — Single API call PR categorization with structured output.
- **Mail reply reminders** — Deferred nudge delivery for unanswered mail.
- **Git hygiene dog** — Automated repo cleanup plugin (gt-cdm).
- **Crew agent assignment** — Town-level `crew_agents` config for per-crew
  agent runtime selection.
- **Partial clones** — `gt rig add` supports `--reference` for submodule init
  and sparse checkout.
- **Formula composition** — `extends` and `compose/expand` support for formulas.
- **Background nudge poller** — Queue-based nudge delivery for non-Claude agents.
- **Review command** — `/review` with A-F grading and refinery integration (#2636).
- **Escalation channels** — Email, Slack, SMS, and log notification channels.
- **Pressure checks** — Opt-in CPU/memory pressure gating before agent spawns.
- **MVGT integration guide** — Comprehensive Wasteland federation guide for
  non-Gas-Town systems.
- **Crew specialization design** — Capability-based dispatch design doc.

### Changed

- **Refinery merge strategy** — Configurable direct vs PR mode (gt-fln).
- **Polecat lifecycle patrol** — Redesigned formula for event-driven model.
- **Session hygiene** — Converted from plugin.md to deterministic `run.sh`.
- **DND auto-reset** — Muted mode auto-resets on `gt up`.
- **Nudge degradation** — Wait-idle gracefully degrades to queue for agents
  without prompt detection.

### Fixed

- **Install bootstrap** — `gt install` now waits for MySQL readiness and always
  passes `--server-port` to `bd init` (GH#2572, GH#2573).
- **Rig add database creation** — `InitRig` runs CREATE DATABASE on live server
  before schema migration.
- **Boot triage loop** — Removed ZFC-violating decision engine that consumed
  unbounded tokens on failed installs.
- **Polecat spawn storm** — Two-layer circuit breaker caps respawns and total
  active polecats (clown show #22).
- **Standing-order beads** — Protected from AutoClose reaper and polecat
  removal status reset.
- **Tmux socket split-brain** — Prevented nudge failures from socket mismatch
  (GH#2442).
- **Reaper Sprintf bugs** — Fixed format string issues and missing schema guard
  (GH#2469).
- **bd JSON corruption** — Strip bd stdout warnings before JSON parsing.
- **Remote branch deletion** — Restricted to polecat branches only (GH#2669).
- **EnsureAllMetadata** — Uses rig name and correct DB prefix (GH#2668).
- **Ephemeral beads** — Auto-purge closed ephemeral beads on session end.
- **MR back-link** — Source issue linked to MR bead on creation.
- **Convoy routing** — Town root and BEADS_DIR properly stripped for bd
  subprocess calls.
- **CI stability** — Resolved lint warnings (unparam, misspell) and 5 test
  failures on main.

## [0.11.0] - 2026-03-05

### Added

- **Docker support** — docker-compose and Dockerfile for containerized deployment.
- **Cursor hooks** — Polecat agent integration for Cursor IDE sessions.
- **Context-budget guard** — External script to prevent context window overflow (#2008).
- **Cascade close** — `bd close --cascade` closes parent and all children with cycle
  guard and depth limit (#998).
- **Schema evolution** — `gt wl sync` supports Wasteland schema changes (gp-c7e).
- **Dashboard enrichment** — Convoy panel shows progress %, ready/active counts,
  and assignees.
- **Polecat slot env** — `POLECAT_SLOT` environment variable for test isolation (#954).

### Changed

- **Beads dependency** upgraded from v0.57.0 to v0.59.0.
- **Hook installers consolidated** — Per-agent hook installer packages replaced with
  generic declarative system (gt-071h).
- **Agent preset registry** — Hardcoded `isKnownAgent` switch replaced with
  `config.IsKnownPreset` (gt-7r3c).
- **Reaper TTLs shortened** — Auto-close 7d, purge 3d (previously longer).
- **`CreateOptions.Type` deprecated** in favor of Labels.

### Removed

- **`gt swarm` command** — Deprecated command and `internal/swarm` package removed (#1170).
- **Beads Classic legacy code** — Remaining SQLite/JSONL/sync code paths removed.
- **Vestigial `sync.mode` plumbing** — Dead config removed.

### Fixed

- **Serial killer bug** — Removed hung session detection that was killing healthy
  witnesses and refineries (f3d47a96). Stuck agent detection moved to Dog plugin
  (5a5deaac).
- **Sling race condition** — Hook write visibility ensured before polecat startup
  (GH#2389).
- **Refinery** — PostMerge now uses `ForceCloseWithReason` for source issue (GH#2321).
- **Crew mail prefix** — Regression test added for crew mail send prefix mismatch
  (gt-brip).
- **bd JSON guard** — Non-JSON output from bd v0.58.0 handled in remaining parsers
  (gt-ac0i).
- **CI release guards** — Blocks `go.mod` replace directives in releases (gt-qex2).
- **go vet** — Pre-existing failures on main resolved (gt-77xe).
- **Branch contamination** — Preflight check added to `gt done` (#2220).
- **Polecat nuke** — Uses `ClonePath` for best-effort push (hq-9pcb0).
- **Polecat state** — JSON list state reconciled with session liveness.
- **Convoy** — External tracked IDs resolved during launch collection.
- **`gt done`** — Correct rig used when Claude Code resets shell cwd. Tolerates
  Gas Town runtime artifacts in worktrees (#2382).
- **Dolt server** — Server-side timeouts prevent CLOSE_WAIT accumulation (#2287).
- **Daemon** — 5-minute grace period before auto-closing empty convoys (GH#2303).
- **Sling TTL** — Prevents permanent scheduling blocks (GH#2279).
- **Tmux** — Refresh cycle bindings when prefix pattern is stale (#2300).
- **Patrol** — Cap stale cleanup and break early on active patrol found (#2285).
- **Reaper** — Correct database name; O(n*m) correlated EXISTS replaced with LEFT
  JOIN anti-pattern.
- **Hook show** — Normalized targets; prefer hooked bead over stale agent hook.
- **Tmux socket** — Derived from town name instead of defaulting to "default".
- **Gitignore** — Broadened patterns for Cursor runtime artifacts and Gas Town
  infrastructure directories.
- **Rig remove** — Shows actionable guidance for orphaned rig directories.
- **CI** — Lint errors, Windows test failures, proxy log truncation fixed.
- **Mayor clone** — Reuses bare repo as reference for faster cloning (#1059).
- **Prefix registry** — Reloaded on heartbeat to prevent ghost sessions (#2338).
- **Dog molecule** — JSON parsing fix for `bd show --children` output.
- **`--allow-stale`** — Made conditional on bd version support.

## [0.10.0] - 2026-03-03

_Release contained incremental fixes between v0.9.0 and v0.10.0. See git log for details._

## [0.9.0] - 2026-03-01

### Added

- **Batch-then-bisect merge queue** — Bors-style MQ batches MRs, runs tests on
  the tip, and binary-bisects on failure. GatesParallel runs test + lint
  concurrently per MR.
- **Persistent polecats** — Polecat identity and sandbox survive across work
  assignments. Sessions are ephemeral; identity accumulates forever. `gt done`
  transitions to idle instead of nuking.
- **Compactor Dog** — Daily Dolt commit history flattening via `DOLT_RESET --soft`.
  Runs on live server, no downtime. Configurable threshold. Includes surgical
  interactive rebase for advanced use.
- **Doctor Dog** — Automated health monitoring patrol for Dolt server. Detects
  zombies, orphan databases, and stale locks. Reports structured data for agent
  decision-making (ZFC-compliant).
- **JSONL Dog** — Spike detection and pollution firewall for JSONL backup exports.
  Scrubs test artifacts before git commit.
- **Wisp Reaper Dog** — Automated wisp GC with DELETE of closed wisps >7d, auto-close
  of stale issues >30d, and mail purge >7d.
- **Root-only wisps** — Formula steps no longer materialized as individual database
  rows. Single root wisp per formula. Cuts ~6,000 ephemeral rows/day from Dolt.
- **Six-stage data lifecycle** — CREATE, LIVE, CLOSE, DECAY, COMPACT, FLATTEN,
  all automated via Dogs. `EnsureLifecycleDefaults()` auto-populates daemon.json
  on startup.
- **`gt maintain`** — One-command Dolt maintenance (flatten + gc).
- **`gt vitals`** — Unified health dashboard command.
- **`gt upgrade`** — Post-binary migration command for config propagation.
- **`gt convoy stage`** — Stage convoys with `--title` flag and smart defaults.
- **`gt mol await-signal`** — Alias for step-level signal awaiting.
- **`gt daemon clear-backoff`** — Reset exponential backoff on daemon restarts.
- **`gt mq post-merge`** — Branch cleanup after refinery merge.
- **`gt mail drain`** — Drain inbox command.
- **Sandbox sync** — Branch-only polecat reuse with `pool-init`.
- **Per-worker agent selection** — `worker_agents` config for crew members.
- **Dangerous-command guard hook** — Blocks `cp -i`, `mv -i`, `rm -i` in agent sessions.
- **Log rotation** — Daemon and Dolt server logs now rotate with gzip compression.
- **Did-you-mean suggestions** — Unknown subcommands suggest closest match.
- **`gt version --verbose/--short`** — Version display options.
- **Town-root CLAUDE.md version check** — `gt doctor` detects stale CLAUDE.md files.
- **Lifecycle defaults doctor check** — Detects missing daemon.json patrol entries.

### Changed

- **OperationalConfig for config-driven thresholds (ZFC)** — Hardcoded thresholds
  for hung sessions, stale claims, max retries, GUPP violations, and crash-loop
  backoff are now in `operational.json`. Go code reads config; agents set values.
- **Nudge-first communication** — Protocol messages (LIFECYCLE, WORK_DONE,
  merge notifications) changed from permanent mail to ephemeral wisps or nudges.
  Reduces Dolt commit volume by ~80% for patrol traffic.
- **Default Dolt log level** changed from debug to info.
- **Convoy IDs** shortened from 5 chars to 3.
- **Mail purge age** reduced from 30 days to 7 days.
- **Compactor threshold** bumped from 500 to 10,000 commits.
- **Default max Dolt connections** bumped from 200 to 1,000.
- **Dolt flatten runs on live server** — No maintenance window needed.

### Fixed

- **Mail delivery** — Fixed `--id` flag breaking all mail creation paths. Fixed
  recipient validation to include pinned and inactive agents. Added auto-nudge
  on mail delivery to idle agents.
- **Witness patrol** — Stopped nuking idle polecats. Stopped auto-closing permanent
  issues (ZFC violation). Replaced screen-scraping with structured signals for
  stalled polecat detection.
- **Polecat lifecycle** — Prevent sleepwalking completions with zero commits. Normalize
  CWD to git root before beads resolution. Preserve remote branches when MR pending.
  Close orphan step wisps before closing root molecule.
- **Refinery** — Removed dead `findTownRoot` filesystem inference (ZFC). Removed
  hardcoded severity/priority logic. Made stale-claim thresholds config-driven.
  Extracted typed `ConvoyFields` accessor.
- **Boot triage** — Removed ZFC-violating decision engine from degraded boot triage.
- **PID detection** — Replaced PID signal probing with heartbeat-based liveness.
  Replaced ps string matching with nonce-based PID files. Replaced per-PID pgrep
  with single ps-based process tree scan.
- **tmux** — Use default socket instead of per-town socket. Set `window-size=latest`
  on detached sessions. Auto-dismiss workspace trust dialog blocking agent sessions.
- **Convoy** — Prevent auto-close of stuck convoys. Recovery sweep after Dolt
  reconnect. Check parked AND docked rigs in dispatch. Prevent double-spawn from
  stale feed. Idempotent close handling.
- **Doctor** — Fixed silent failure for agent-beads and misclassified-wisps checks.
  Repair beads redirect targets with missing config.yaml. Handle worktree branch
  conflicts. Skip rig dirs whose .beads symlinks to town root.
- **Test isolation** — Migrate test infrastructure to testcontainers. Ephemeral Dolt
  server per test suite. `BEADS_TEST_MODE=1` enforcement. Dropped 45 zombie test
  servers (7GB RAM).
- **Rig lifecycle** — Enforce dock/park across all startup, patrol, and sling paths.
  Dogs correctly use plugin lookup. Formula lookup falls back to embedded for
  non-gastown rigs.
- **Handoff** — Deterministic git state in handoff context. Fix socket confusion
  using caller socket. Preserve conversation context on PreCompact cycle.
- **Windows** — Cross-compilation fixes for `syscall.Flock`, `syscall.SIGUSR2`,
  bash-dependent tests, `GOPATH/bin` creation, batch mock caret escaping.
- **Hardcoded strings** — Replaced ~50 hardcoded state/status string comparisons
  with typed enums across witness, refinery, and beads packages.
- **CI** — Fixed lint errors (errcheck, misspell) and integration test port collision.

## [0.8.0] - 2026-02-23

### Added

#### Work Queue & Dispatch Engine
- **`gt queue` CLI and dispatch engine** — Enqueue work items for daemon-driven dispatch
- **`gt queue epic`** — Bulk enqueue of epic children
- **`gt convoy queue`** — Bulk enqueue of convoy-tracked issues
- **`gt sling --queue`** — Enqueue path for asynchronous dispatch
- **Queue daemon heartbeat step** for reliable dispatch processing
- **Enqueue-time validation** and enhanced metadata on queued items
- **Config-driven capacity scheduler** with sling context beads

#### Telemetry & Observability (OTEL)
- **Full OpenTelemetry instrumentation** across gt, bd, and Claude Code
- **VictoriaMetrics and VictoriaLogs integration** for metrics and log export
- **Lifecycle events, duration histograms, and operation traces**
- **Claude Code tool content and user prompt logging** via OTLP
- **`gt.* OTEL` resource attributes**, prime context events, and session metadata
- **Command usage telemetry** and `gt metrics` reader

#### Dog Subsystem (Deacon Workers)
- **Handler patrol** for Dog lifecycle and plugin dispatch
- **Session-hygiene Dog plugin** for zombie tmux cleanup
- **Idle dog reaping** — Kill stale tmux sessions and trim oversized pools
- **Stale working dog detection** for dogs stuck with idle sessions
- **Wisp compaction formula** for Dogs
- **Shutdown dance molecule** — Death warrant execution state machine for Dogs

#### Wisps & Ephemeral Storage
- **Wisps table migration** for agent beads (ephemeral SQLite store)
- **Agent bead readers updated** to query wisps table
- **Closed wisp GC** added to patrol cycles to prevent accumulation

#### Convoy & Sling Improvements
- **`gt convoy stage` and `gt convoy launch`** commands
- **Auto-resolve rig from bead prefixes** in batch mode
- **Reject deferred/post-launch beads** at sling time
- **Auto-check convoy completion** on `bd close`
- **Deacon feed-stranded command** for auto-feeding stranded convoys
- **Notify deacon of convoy-eligible merges** for immediate feeding

#### Witness & Refinery
- **Configurable quality gates** before merge in refinery
- **MR queue nonempty tracking** in witness check-refinery step
- **Bead respawn count tracking** for spawn storm detection
- **Verify MR bead exists** before sending MERGE_READY
- **Refinery nudges deacon** after merge to check stranded convoys
- **Auto-close completed convoys** after merge

#### Agent Providers & Runtime
- **Pi agent provider** with unit tests
- **Promptfoo model comparison framework** for patrol agents
- **Cost-tier presets** for model selection
- **Ralphcat opt-in loop mode** for multi-step workflows

#### Dashboard & UX
- **Rename Workers panel to Polecats** in dashboard
- **Session terminal preview** in dashboard Sessions panel
- **Mail threading** in dashboard inbox
- **Convoy drill-down** — Expand rows to show tracked issues
- **Date+time timestamps** instead of relative ago format

#### CLI & Workflow
- **`gt handoff --cycle`** — Full session replacement flag
- **`gt handoff --agent`** — Explicit runtime selection
- **`gt crew start --resume`** — Resume flag for crew sessions
- **`gt crew at --reset`** — Branch switch opt-in with reset flag
- **`gt deacon pending`** — AI-based spawn observation command
- **`gt patrol step-drift`** subcommand
- **`gt up --json`** output flag
- **`gt migrate-bead-labels`** command
- **Desire-path fixes** for rig settings, crew list, mail directory
- **Idle-aware notification** in mail router with auto-nudge on send

#### Infrastructure
- **WorktreeCreate/WorktreeRemove hook event support**
- **Remote Dolt server support** (`gt dolt`)
- **Dolt server identity verification and restart command**
- **Orphaned Dolt branch cleanup**
- **Nix flake** and integration with bump-version script
- **Boot block scraper VM deployment script**
- **Beads-redirect-target doctor check**
- **Unified zombie session detection** with 3-level health check
- **Emit-event command** and nudgeRefinery event wiring
- **`gt mol step await-event`** for channel-based event subscription
- **Doctor check** for in_progress beads with NULL assignee
- **PR creation guard** blocking direct pushes to steveyegge/gastown
- **Orphan scan** for polecat worktrees with unmerged branches
- **Wasteland CLI command suite** (`gt wl`)
- **GitHub Sheriff Deacon plugin** for CI failure monitoring

### Changed

- **Removed Dolt branch-per-polecat infrastructure** — Dead code from pre-server-mode era
- **Removed BD_BRANCH from session manager and polecat spawn** — Server mode eliminates branch isolation
- **Removed JSONL fallback code** — Dolt is now the sole backend
- **Removed deprecated role bead TTL layer** from compact
- **Removed deprecated role bead lookups** that blocked witness startup
- **Stale JSONL references** cleaned from documentation and comments
- **Molecule squash `--no-digest`** flag to skip digest creation
- **Dog startup honors role_agents config**
- **Handoff restart honors role_agents config**

### Fixed

#### Dolt & Storage Stability
- **Replace dolthub/dolt with nil-check fork** to fix SEGVs
- **Prevent polecat spawns from creating orphan databases**
- **Drop orphaned `beads_<prefix>` databases** after `bd init`
- **Isolate Dolt integration tests** from production server
- **Dynamic port for test Dolt server** to avoid production collision
- **Restore BEADS_DIR stripping** in `buildRunEnv()` lost in merge
- **Strip BD_BRANCH from wisp creation and cook steps**

#### Agent & Session Management
- **LookupEnv for GT_AGENT** to prevent tmux env contamination
- **KillSession idempotent** + ensureMayorInfra on attach
- **Detect non-polecat CWD** when Claude Code resets shell to mayor/rig
- **Filter getCurrentWork by assignee** to prevent shared rig beads leaking across sessions
- **Clean up stale molecules during polecat nuke** to unblock re-sling
- **Set GT_PROCESS_NAMES in tmux env** for all session types
- **Resolve agent config from --agent override** for Codex polecat startup
- **Tell polecats to close bead explicitly** when nothing to commit
- **Silent costs-record skip** for non-GT sessions

#### Test Infrastructure
- **Flaky TestFindActivePatrol tests** caused by bd daemon contamination
- **Isolated patrol tests** from shared Dolt database
- **Convoy/epic test failures** and TestValidateRecipient resolved
- **Extract requireDoltServer** into shared testutil package
- **gotestsum + JUnit test failure reporting** in CI

#### Patrol & Boot
- **Remove redundant Status.Running field** (ZFC compliance)
- **Prefer gastown repo over crew rigs** in stale binary check
- **Session-name-format doctor check** for outdated session names
- **Handoff warn on uncommitted/unpushed work** before session cycling
- **Helpful error for `gt mail read` with no args** instead of cobra usage

## [0.7.0] - 2026-02-15

### Added

#### Convoy Ownership & Merge Strategies
- **Convoy ownership model** — `--owned` flag for `gt convoy create` and `gt sling`
- **Merge strategy selection** — `--merge` flag with `direct`, `mr`, and `local` strategies
- **`gt convoy land`** — New command for owned convoy cleanup and completion
- **Skip witness/refinery registration** for owned+direct convoys (faster dispatch)
- **Ownership and merge strategy display** in `gt convoy status` and `gt convoy list`

#### Agent Resilience & Lifecycle
- **`gt done` checkpoint-based resilience** — Recovery from session death mid-completion
- **Agent factory** — Data-driven preset registry replaces provider switch statements
- **Gemini CLI integration** — First-class Gemini CLI as runtime adapter
- **GitHub Copilot CLI integration** — Copilot CLI as runtime adapter
- **Non-destructive nudge delivery** — Queue and wait-idle modes prevent message loss
- **Auto-dismiss stalled polecat permission prompts** — Witness detects and clears stuck prompts
- **Dead crew agent detection** — Detect dead crew agents on startup and restart them
- **Remote hook attach** — `gt hook attach` with remote target support

#### Dashboard & Web UI
- **Rich activity timeline** — Chronological view with filtering
- **Mobile-friendly responsive layout** — Dashboard works on small screens
- **Toast notifications and escalation actions** — Interactive escalation UI
- **Escape key closes expanded panels** — Keyboard navigation improvement

#### Witness & Patrol
- **JSON patrol receipts** for stale/orphan verdicts — Structured patrol output
- **Orphaned molecule detection** — Detect and close orphaned `mol-polecat-work` molecules
- **IN_PROGRESS beads assigned to dead polecats** — Automatic detection and recovery
- **Deterministic stale/orphan receipt ordering** — Consistent patrol results

#### Infrastructure
- **Submodule support** — Worktree and refinery merge queue support for git submodules
- **Merge queue `--verify` flag** — Detect orphaned/missing merge queue entries
- **Cost digest aggregate-only payload** — Fixes Dolt column overflow
- **Rig-specific beads prefix for tmux session names** — Better multi-rig session isolation
- **Mayor GT_ROLE Task tool guard** — Block Task tool for Mayor via GT_ROLE check
- **Server-side database creation** during `gt rig add` with issue_prefix setup

### Changed

- **Beads Classic dead code removed** — -924 lines of SQLite/JSONL/sync code eliminated
- **Agent provider consolidated** — Data-driven preset registry replaces switch statements
- **Session prefix renamed** — Registry-based prefixes replace hardcoded `gt-*` patterns
- **Agent config resolution** — Moved mutex to package config for thread safety
- **Molecule step readiness** — Delegated to `bd ready --mol` instead of custom logic

### Fixed

#### Reliability & Race Conditions
- **Options cache and command concurrency** race conditions in web dashboard
- **Feed curator** race conditions with RWMutex protection
- **TUI convoy** concurrent access guarded with RWMutex
- **TUI feed** concurrent access guarded with RWMutex
- **Dolt backoff** — Thread-safe jitter using `math/rand/v2`
- **Concurrent Start()** and feed file access protection
- **Witness manager** race condition fix

#### Agent & Session Management
- **Nudge delivery** — Unique claim suffix prevents Windows race in concurrent Drain
- **Signal stop hook** — Prevent infinite loop with state-based dedup
- **Polecat zero-commit completion** blocked — Must have at least one commit
- **Molecule step instructions** — Use `bd mol current` instead of `bd ready`
- **Role inference** — Don't infer RoleMayor from town root cwd
- **Boot role bead ID** — Add RoleBoot case to buildAgentBeadID and ActorString
- **IsAgentRunning replaced with IsAgentAlive** — More accurate agent status
- **Stale prime help text** updated with town root regression tests
- **Sling validation** — Allow polecat/crew shorthand, validate before dispatch fork

#### Convoy & Workflow
- **Convoy lifecycle guards** — Extended to batch auto-close and synthesis paths
- **Empty convoy handling** — Auto-close and flag in stranded detection
- **Formalized lifecycle transition guards** for convoys

#### Rig & Infrastructure
- **Rig remove kills tmux sessions** — Clean up sessions on rig removal
- **Rig adopt** — Init `.beads/` when no existing database found
- **Revert shared-DB for untracked-beads rigs** — Fixes bead creation breakage
- **Install preserves existing configs** — `town.json` and `rigs.json` kept on re-install
- **Orphaned dolt server** detected and stopped during `gt install`
- **Doctor dolt check** — Uses platform-appropriate mock binaries, adds dolt binary check
- **Doctor dolt-server-reachable** reads host/port from metadata instead of hardcoding
- **IPv6 safety** and accurate rig count in doctor
- **Rig remove** aborts on kill failures, propagates session check errors
- **Spurious `go build` warning** fixed for Homebrew installs

#### Deacon & Dogs
- **Deacon scoped zombie/orphan detection** to Gas Town workspace only
- **Deacon heartbeat** surfaced in `gt deacon status`
- **Deacon loop-or-exit** step updated with squash/create-wisp/hook cycle
- **Dog agent beads** — Added description for mail routing

#### Other Fixes
- **Overflow polecat names** — Remove rig prefix
- **Witness per-label `--set-labels=` pattern** — Improved tests
- **Feed auto-disable follow** when stdout is not a TTY
- **Mail inject** — Improved output wording and test coverage
- **Codex config** — Replace invalid `--yolo` with `--dangerously-bypass-approvals-and-sandbox`
- **Cross-prefix beads routing** via `runWithRouting` for slot ops
- **Tmux `-u` flag** added to remaining client-side callsites
- **JSON output** — Return `[]` instead of `null` for empty slices
- **Windows CI** cut from ~13 min to ~4 min
- **Dolt server auto-start** in `gt start`
- 50+ additional bug fixes from community contributions

## [0.6.0] - 2026-02-15

### Added

#### Dolt-Native Architecture
- **Complete SQLite-to-Dolt migration** - Gas Town is now Dolt-native; all SQLite code removed
- **`gt dolt` command** - Server management (start, stop, status, migrate, rollback, sync, init-rig)
- **`gt install` consolidation** - Folds Dolt identity, HQ database, and server start into single command
- **Branch-per-polecat write isolation** - Each polecat gets its own Dolt branch to prevent write conflicts
- **Proactive Dolt health alerting** - Daemon monitors server health with dedicated 30s ticker
- **Auto-create DoltHub repos and configure remotes** - `gt dolt sync` pushes to DoltHub
- **Dolt remotes patrol** - Periodic push to git remotes for federation readiness
- **Max-connections and admission control** - Prevents connection storms on Dolt server

#### Dashboard & Web UI
- **Comprehensive UX overhaul** - 13 interactive data panels with crew notifications
- **SSE real-time updates** - Replaces 10s polling with server-sent events
- **Interactive command palette** - Autocomplete, recent history, contextual suggestions
- **Interactive convoy management** - Create, close, feed convoys from dashboard
- **Interactive hook management** - View and manage hooks from dashboard
- **Issue management actions** - Work panel detail view with sling buttons
- **Convoy titles alongside IDs** - Better convoy identification

#### Daemon & Supervision
- **launchd/systemd supervision support** - OS-native daemon management
- **Exponential backoff for agent restarts** - Prevents restart storms
- **Mayor daemon supervision** - Daemon manages Mayor session lifecycle
- **Boot watchdog** - Ephemeral dog that triages Deacon state on each daemon tick

#### Molecule & Workflow System
- **DAG visualization** (`gt mol dag`) - Visualize molecule dependency graphs
- **Fan-out/gather pattern** - Parallel steps in patrol workflows
- **Wisp compaction** (`gt compact`) - TTL-based wisp lifecycle management
- **Key Record Chronicle (KRC)** - Forensic value decay model for ephemeral data
- **Wisp promotion criteria** - Helpers for squash-to-persistent decisions
- **Formula variable declarations** - Proper `[vars]` sections in all formulas

#### Hooks Management
- **Centralized hook management** - `gt hooks sync`, `gt hooks diff`, `gt hooks list`
- **Per-matcher merge logic** - Fine-grained hook configuration
- **Hook registry integration** - Hooks wired into `gt rig add` and `gt doctor`

#### Agent Lifecycle
- **Persistent polecat identity model** - Agent beads survive nuke; identity accumulates forever
- **Auto re-dispatch recovered beads** - Deacon recovers work from dead polecats
- **Witness resets abandoned beads** - Dead polecat detection triggers work recovery
- **Auto-respawn hooks** - Mayor sessions survive tmux detach
- **Signal stop handler** (`gt signal stop`) - Turn-boundary messaging for clean stops
- **PID tracking for spawned agents** - Better process management

#### Convoy System
- **Completion notifications** - Push convoy completion to active Mayor session
- **Auto-close empty convoys** - Empty 0/0 convoys auto-closed on create
- **`--merge` and `--owned` flags** for `gt convoy create` and `gt sling`
- **Safety checks on `gt convoy close`** with `--force` override
- **Reactive convoy continuation feeding** - Observer auto-feeds convoys

#### CLI Improvements
- **`--stdin` flag** - Shell-quoting-safe message bodies for mail, nudge, handoff, escalate, sling
- **`--auto` flag for handoff** - PreCompact auto-handoff support
- **`gt hook clear`** - Alias for `gt unhook`
- **`gt dog clear` and `gt warrant`** - Dog management commands
- **`gt rig settings`** - Interactive rig settings management
- **`--adopt` flag for `gt rig add`** - Register existing directories
- **Enhanced `--help` text** - Long descriptions added to 30+ commands
- **Dark mode CLI theme support** - Configurable terminal themes
- **Agent switcher keybinding** - `C-b g` for tmux agent switching
- **`gt prime` compact/resume detection** - Lighter post-compaction priming
- **Command quick-reference in CLAUDE.md** - Auto-generated per role

#### Community Contributions
- **Containerized E2E tests** - Docker-based install and daemon testing
- **Integration branch enhancements** - End-to-end integration branches across the pipeline
- **Stale claim timeout in refinery** - Prevents stuck MRs
- **Serialize main pushes with merge slot** - Prevents push conflicts
- **Agent-agnostic zombie detection** - Works with any AI agent, not just Claude
- **Configurable CLI name** (`GT_COMMAND` env var) - For custom installations
- **Compaction reporting** - Daily digest and weekly rollup

### Changed

- **Dolt is the only backend** - All SQLite code removed; `--no-daemon` flag deprecated
- **Settings moved to `settings.local.json`** - Cleaner separation from repo config
- **`gt status --fast` optimized** - From ~5s to ~2s
- **Refinery squash merge** - Closed MRs excluded from queue output
- **Priority-based mail notifications** - Prevents agent derailment from low-priority mail
- **Compaction reporting** - Automated daily digest and weekly rollup
- **Formula template rendering** - Go text/template for convoy prompts
- **Centralized configuration** - Hardcoded timeouts and thresholds moved to TownSettings

### Fixed

#### Reliability & Race Conditions
- **flock-based locking** across molecule attach, events/feed writes, crew files, and lock acquisition
- **TOCTOU guards** on Dolt server startup, worktree operations, cleanup actions, and FindRigBeadsDir
- **Atomic writes** for catalog, routes, settings, and per-bead files
- **Thread-safe NotificationManager** with mutex protection
- **Deadlock elimination** in daemon restart backoff tests
- **Process group termination** using verified member enumeration instead of blind PGID kill

#### Security Hardening
- **Input validation** for web dashboard handlers, group names, dog names, issue creation
- **Path traversal prevention** in dog names, rig names, and bead operations
- **Shell injection prevention** via session name validation and branch name sanitization
- **Rejected flag-like titles** to prevent garbage bead creation from malformed commands

#### Dolt Backend
- **Read-only state auto-recovery** - Commands detect and recover from Dolt read-only mode
- **Split-brain prevention** when `bd` used before Dolt server starts
- **Exponential backoff with jitter** for Dolt retries (10 attempts)
- **Database verification** after migration and server start
- **Orphaned database detection and cleanup** in `.dolt-data/`

#### Session & Process Management
- **Polecat nuke improvements** - Close open MRs, verify worktree removal, handle cd'd shells
- **Zombie detection** - tmux-alive-but-agent-dead detection, cleanup_status handling
- **Respawn protection** - Prevents destroying unmerged MR work on respawn
- **Nudge backoff** - Correct cap, reduced timeout, transient error retry
- **Session name parsing** - Handles hyphenated rig names correctly
- **NBSP normalization** - Fixes Claude Code readiness detection

#### Cross-Rig Operations
- **Beads routing fixes** - Correct prefix detection, redirect topology verification
- **Cross-rig agent bead operations** routed to correct database
- **Convoy tracking** - Proper external issue status refresh and stranded detection
- **Doctor checks** continue on error in agent/rig bead fix methods

#### Many more fixes
- 200+ bug fixes from community contributions and internal development
- See `git log v0.5.0..v0.6.0` for complete details

## [0.5.0] - 2026-01-22

### Added

#### Mail Improvements
- **Numeric index support for `gt mail read`** - Read messages by inbox position (e.g., `gt mail read 1`)
- **`gt mail hook` alias** - Shortcut for `gt hook attach` from mail context
- **`--body` alias for `--message`** - More intuitive flag in `gt mail send` and `gt mail reply`
- **Multiple message IDs in delete** - `gt mail delete msg1 msg2 msg3`
- **Positional message arg in reply** - `gt mail reply <id> "message"` without --message flag
- **`--all` flag for inbox** - Show all messages including read
- **Parallel inbox queries** - ~6x speedup for mail inbox

#### Command Aliases
- **`gt bd`** - Alias for `gt bead`
- **`gt work`** - Alias for `gt hook`
- **`--comment` alias for `--reason`** - In `gt close`
- **`read` alias for `show`** - In `gt bead`

#### Configuration & Agents
- **OpenCode as built-in agent preset** - Configure with `gt config set agent opencode`
- **Config-based role definition system** - Roles defined in config, not beads
- **Env field in RuntimeConfig** - Custom environment variables for agent presets
- **ShellQuote helper** - Safe env var escaping for shell commands

#### Infrastructure
- **Deacon status line display** - Shows deacon icon in mayor status line
- **Configurable polecat branch naming** - Template-based branch naming
- **Hook registry and install command** - Manage Claude Code hooks via `gt hooks`
- **Doctor auto-fix capability** - SessionHookCheck can auto-repair
- **`gt orphans kill` command** - Clean up orphaned Claude processes
- **Zombie-scan command for deacon** - tmux-verified process cleanup
- **Initial prompt for autonomous patrol startup** - Better agent priming

#### Refinery & Merging
- **Squash merge for cleaner history** - Eliminates redundant merge commits
- **Redundant observers** - Witness and Refinery both watch convoys

### Fixed

#### Crew & Session Stability
- **Don't kill pane processes on new sessions** - Prevents destroying fresh shells
- **Auto-recover from stale tmux pane references** - Recreates sessions automatically
- **Preserve GT_AGENT across session restarts** - Handoff maintains identity

#### Process Management
- **KillPaneProcesses kills pane process itself** - Not just descendants
- **Kill pane processes before all RespawnPane calls** - Prevents orphan leaks
- **Shutdown reliability improvements** - Multiple fixes for clean shutdown
- **Deacon spawns immediately after killing stuck session**

#### Convoy & Routing
- **Pass convoy ID to convoy check command** - Correct ID propagation
- **Multi-repo routing for custom types** - Correct beads routing across repos
- **Normalize agent ID trailing slash** - Consistent ID handling

#### Miscellaneous
- **Sling auto-apply mol-polecat-work** - Auto-attach on open polecat beads
- **Wisp orphan lifecycle bug** - Proper cleanup of abandoned wisps
- **Misclassified wisp detection** - Defense-in-depth filtering
- **Cross-account session access in seance** - Talk to predecessors across accounts
- **Many more bug fixes** - See git log for full details

## [0.4.0] - 2026-01-19

_Changelog not documented at release time. See git log v0.3.1..v0.4.0 for changes._

## [0.3.1] - 2026-01-18

_Changelog not documented at release time. See git log v0.3.0..v0.3.1 for changes._

## [0.3.0] - 2026-01-17

### Added

#### Release Automation
- **`gastown-release` molecule formula** - Workflow for releases with preflight checks, CHANGELOG/info.go updates, local install, and daemon restart

#### New Commands
- **`gt show`** - Inspect bead contents and metadata
- **`gt cat`** - Display bead content directly
- **`gt orphans list/kill`** - Detect and clean up orphaned Claude processes
- **`gt convoy close`** - Manual convoy closure command
- **`gt commit`** - Wrapper for git commit with bead awareness
- **`gt trail`** - View commit trail for current work
- **`gt mail ack`** - Alias for mark-read command

#### Plugin System
- **Plugin discovery and management** - `gt plugin run`, `gt plugin history`
- **`gt dispatch --plugin`** - Execute plugins via dispatch command

#### Messaging Infrastructure (Beads-Native)
- **Queue beads** - New bead type for message queues
- **Channel beads** - Pub/sub messaging with retention
- **Group beads** - Group management for messaging
- **Address resolution** - Resolve agent addresses for mail routing
- **`gt mail claim`** - Claim messages from queues

#### Agent Identity
- **`gt polecat identity show`** - Display CV summary for agents
- **Worktree setup hooks** - Inject local configurations into worktrees

#### Performance & Reliability
- **Parallel agent startup** - Faster boot with concurrency limit
- **Event-driven convoy completion** - Deacon checks convoy status on events
- **Automatic orphan cleanup** - Detect and kill orphaned Claude processes
- **Namepool auto-theming** - Themes selected per rig based on name hash

### Changed

- **MR tracking via beads** - Removed mrqueue package, MRs now stored as beads
- **Desire-path commands** - Added agent ergonomics shortcuts
- **Explicit escalation in templates** - Polecat templates include escalation instructions
- **NamePool state is transient** - InUse state no longer persisted to config

### Fixed

#### Process Management
- **Kill process tree on shutdown** - Prevents orphaned Claude processes
- **Explicit pane process kill** - Prevents setsid orphans in tmux
- **Session survival verification** - Verify session survives startup before returning
- **Batch session queries** - Improved performance in `gt down`
- **Prevent tmux server exit** - `gt down` no longer kills tmux server

#### Beads & Routing
- **Agent bead prefix alignment** - Force multi-hyphen IDs for consistency
- **hq- prefix for town-level beads** - Groups, channels use correct prefix
- **CreatedAt for group/channel beads** - Proper timestamps on creation
- **Routes.jsonl protection** - Doctor check for rig-level routing issues
- **Clear BEADS_DIR in auto-convoys** - Prevent prefix inheritance issues

#### Mail & Communication
- **Channel routing in router.Send()** - Mail correctly routes to channels
- **Filter unread in beads mode** - Correct unread message filtering
- **Town root detection** - Use workspace.Find for consistent detection

#### Session & Lifecycle
- **Idle Polecat Heresy warnings** - Templates warn against idle waiting
- **Direct push prohibition for polecats** - Explicit in templates
- **Handoff working directory** - Use correct witness directory
- **Dead polecat handling in sling** - Detect and handle dead polecats
- **gt done self-cleaning** - Kill tmux session on completion

#### Doctor & Diagnostics
- **Zombie session detection** - Detect dead Claude processes in tmux
- **sqlite3 availability check** - Verify sqlite3 is installed
- **Clone divergence check** - Remove blocking git fetch

#### Build & Platform
- **Windows build support** - Platform-specific process/signal handling
- **macOS codesigning** - Sign binary after install

### Documentation

- **Idle Polecat Heresy** - Document the anti-pattern of waiting for work
- **Bead ID vs Issue ID** - Clarify terminology in README
- **Explicit escalation** - Add escalation guidance to polecat templates
- **Getting Started placement** - Fix README section ordering

## [0.2.6] - 2026-01-12

### Added

#### Escalation System
- **Unified escalation system** - Complete escalation implementation with severity levels, routing, and tracking (gt-i9r20)
- **Escalation config schema alignment** - Configuration now matches design doc specifications

#### Agent Identity & Management
- **`gt polecat identity` subcommand group** - Agent bead management commands for polecat lifecycle
- **AGENTS.md fallback copy** - Polecats automatically copy AGENTS.md from mayor/rig for context bootstrapping
- **`--debug` flag for `gt crew at`** - Debug mode for crew attachment troubleshooting
- **Boot role detection in priming** - Proper context injection for boot role agents (#370)

#### Statusline Improvements
- **Per-agent-type health tracking** - Statusline now shows health status per agent type (#344)
- **Visual rig grouping** - Rigs sorted by activity with visual grouping in tmux statusline (#337)

#### Mail & Communication
- **`gt mail show` alias** - Alternative command for reading mail (#340)

#### Developer Experience
- **`gt stale` command** - Check for stale binaries and version mismatches

### Changed

- **Refactored statusline** - Merged session loops and removed dead code for cleaner implementation
- **Refactored sling.go** - Split 1560-line file into 7 focused modules for maintainability
- **Magic numbers extracted** - Suggest package now uses named constants (#353)

### Fixed

#### Configuration & Environment
- **Empty GT_ROOT/BEADS_DIR not exported** - AgentEnv no longer exports empty environment variables (#385)
- **Inherited BEADS_DIR prefix mismatch** - Prevent inherited BEADS_DIR from causing prefix mismatches (#321)

#### Beads & Routing
- **routes.jsonl corruption prevention** - Added protection against routes.jsonl corruption with doctor check for rig-level issues (#377)
- **Tracked beads init after clone** - Initialize beads database for tracked beads after git clone (#376)
- **Rig root from BeadsPath()** - Correctly return rig root to respect redirect system

#### Sling & Formula
- **Feature and issue vars in formula-on-bead mode** - Pass both variables correctly (#382)
- **Crew member shorthand resolution** - Resolve crew members correctly with shorthand paths
- **Removed obsolete --naked flag** - Cleanup of deprecated sling option

#### Doctor & Diagnostics
- **Role beads check with shared definitions** - Doctor now validates role beads using shared role definitions (#378)
- **Filter bd "Note:" messages** - Custom types check no longer confused by bd informational output (#381)

#### Installation & Setup
- **gt:role label on role beads** - Role beads now properly labeled during creation (#383)
- **Fetch origin after refspec config** - Bare clones now fetch after configuring refspec (#384)
- **Allow --wrappers in existing town** - No longer recreates HQ unnecessarily (#366)

#### Session & Lifecycle
- **Fallback instructions in start/restart beacons** - Session beacons now include fallback instructions
- **Handoff recognizes polecat session pattern** - Correctly handles gt-<rig>-<name> session names (#373)
- **gt done resilient to missing agent beads** - No longer fails when agent beads don't exist
- **MR beads as ephemeral wisps** - Create MR beads as ephemeral wisps for proper cleanup
- **Auto-detect cleanup status** - Prevents premature polecat nuke (#361)
- **Delete remote polecat branches after merge** - Refinery cleans up remote branches (#369)

#### Costs & Events
- **Query all beads locations for session events** - Cost tracking finds events across locations (#374)

#### Linting & Quality
- **errcheck and unparam violations resolved** - Fixed linting errors
- **NudgeSession for all agent notifications** - Mail now uses consistent notification method

### Documentation

- **Polecat three-state model** - Clarified working/stalled/zombie states
- **Name pool vs polecat pool** - Clarified misconception about pools
- **Plugin and escalation system designs** - Added design documentation
- **Documentation reorganization** - Concepts, design, and examples structure
- **gt prime clarification** - Clarified that gt prime is context recovery, not session start (GH #308)
- **Formula package documentation** - Comprehensive package docs
- **Various godoc additions** - GenerateMRIDWithTime, isAutonomousRole, formatInt, nil sentinel pattern
- **Beads issue ID format** - Clarified format in README (gt-uzx2c)
- **Stale polecat identity description** - Fixed outdated documentation

### Tests

- **AGENTS.md worktree tests** - Test coverage for AGENTS.md in worktrees
- **Comprehensive test coverage** - Added tests for 5 packages (#351)
- **Sling test for bd empty output** - Fixed test for empty output handling

### Deprecated

- **`gt polecat add`** - Added migration warning for deprecated command

### Contributors

Thanks to all contributors for this release:
- @JeremyKalmus - Various contributions (#364)
- @boshu2 - Formula package documentation (#343), PR documentation (#352)
- @sauerdaniel - Polecat mail notification fix (#347)
- @abhijit360 - Assign model to role (#368)
- @julianknutsen - Beads path fix (#334)

## [0.2.5] - 2026-01-11

### Added
- **`gt mail mark-read`** - Mark messages as read without opening them (desire path)
- **`gt down --polecats`** - Shut down polecats without affecting other components
- **Self-cleaning polecat model** - Polecats self-nuke on completion, witness tracks leases
- **`gt prime --state` validation** - Flag exclusivity checks for cleaner CLI

### Changed
- **Removed `gt stop`** - Use `gt down --polecats` instead (cleaner semantics)
- **Policy-neutral templates** - crew.md.tmpl checks remote origin for PR policy
- **Refactored prime.go** - Split 1833-line file into logical modules

### Fixed
- **Polecat re-spawn** - CreateOrReopenAgentBead handles polecat lifecycle correctly (#333)
- **Vim mode compatibility** - tmux sends Escape before Enter for vim users
- **Worktree default branch** - Uses rig's configured default branch (#325)
- **Agent bead type** - Sets --type=agent when creating agent beads
- **Bootstrap priming** - Reduced AGENTS.md to bootstrap pointer, fixed CLAUDE.md templates

### Documentation
- Updated witness help text for self-cleaning model
- Updated daemon comments for self-cleaning model
- Policy-aware PR guidance in crew template

## [0.2.4] - 2026-01-10

Priming subsystem overhaul and Zero Framework Cognition (ZFC) improvements.

### Added

#### Priming Subsystem
- **PRIME.md provisioning** - Auto-provision PRIME.md at rig level so all workers inherit Gas Town context (GUPP, hooks, propulsion) (#hq-5z76w)
- **Post-handoff detection** - `gt prime` detects handoff marker and outputs "HANDOFF COMPLETE" warning to prevent handoff loop bug (#hq-ukjrr)
- **Priming health checks** - `gt doctor` validates priming subsystem: SessionStart hook, gt prime command, PRIME.md presence, CLAUDE.md size (#hq-5scnt)
- **`gt prime --dry-run`** - Preview priming without side effects
- **`gt prime --state`** - Output session state (normal, post-handoff, crash-recovery, autonomous)
- **`gt prime --explain`** - Add [EXPLAIN] tags for debugging priming decisions

#### Formula & Configuration
- **Rig-level default formulas** - Configure default formula at rig level (#297)
- **Witness --agent/--env overrides** - Override agent and environment variables for witness (#293, #294)

#### Developer Experience
- **UX system import** - Comprehensive UX system from beads (#311)
- **Explicit handoff instructions** - Clearer nudge message for handoff recipients

### Fixed

#### Zero Framework Cognition (ZFC)
- **Query tmux directly** - Remove marker TTL, query tmux for agent state
- **Remove PID-based detection** - Agent liveness from tmux, not PIDs
- **Agent-controlled thresholds** - Stuck detection moved to agent config
- **Remove pending.json tracking** - Eliminated anti-pattern
- **Derive state from files** - ZFC state from filesystem, not memory cache
- **Remove Go-side computation** - No stderr parsing violations

#### Hooks & Beads
- **Cross-level hook visibility** - Hooked beads visible to mayor/deacon (#aeb4c0d)
- **Warn on closed hooked bead** - Alert when hooked bead already closed (#2f50a59)
- **Correct agent bead ID format** - Fix bd create flags for agent beads (#c4fcdd8)

#### Formula
- **rigPath fallback** - Set rigPath when falling back to gastown default (#afb944f)

#### Doctor
- **Full AgentEnv for env-vars check** - Use complete environment for validation (#ce231a3)

### Changed

- **Refactored beads/mail modules** - Split large files into focused modules for maintainability

## [0.2.3] - 2026-01-09

Worker safety release - prevents accidental termination of active agents.

> **Note**: The Deacon safety improvements are believed to be correct but have not
> yet been extensively tested in production. We recommend running with
> `gt deacon pause` initially and monitoring behavior before enabling full patrol.
> Please report any issues. A 0.3.0 release will follow once these changes are
> battle-tested.

### Critical Safety Improvements

- **Kill authority removed from Deacon** - Deacon patrol now only detects zombies via `--dry-run`, never kills directly. Death warrants are filed for Boot to handle interrogation/execution. This prevents destruction of worker context, mid-task progress, and unsaved state (#gt-vhaej)
- **Bulletproof pause mechanism** - Multi-layer pause for Deacon with file-based state, `gt deacon pause/resume` commands, and guards in `gt prime` and heartbeat (#265)
- **Doctor warns instead of killing** - `gt doctor` now warns about stale town-root settings rather than killing sessions (#243)
- **Orphan process check informational** - Doctor's orphan process detection is now informational only, not actionable (#272)

### Added

- **`gt account switch` command** - Switch between Claude Code accounts with `gt account switch <handle>`. Manages `~/.claude` symlinks and updates default account
- **`gt crew list --all`** - Show all crew members across all rigs (#276)
- **Rig-level custom agent support** - Configure different agents per-rig (#12)
- **Rig identity beads check** - Doctor validates rig identity beads exist
- **GT_ROOT env var** - Set for all agent sessions for consistent environment
- **New agent presets** - Added Cursor, Auggie (Augment Code), and Sourcegraph AMP as built-in agent presets (#247)
- **Context Management docs** - Added to Witness template for better context handling (gt-jjama)

### Fixed

- **`gt prime --hook` recognized** - Doctor now recognizes `gt prime --hook` as valid session hook config (#14)
- **Integration test reliability** - Improved test stability (#13)
- **IsClaudeRunning detection** - Now detects 'claude' and version patterns correctly (#273)
- **Deacon heartbeat restored** - `ensureDeaconRunning` restored to heartbeat using Manager pattern (#271)
- **Deacon session names** - Correct session name references in formulas (#270)
- **Hidden directory scanning** - Ignore `.claude` and other dot directories when enumerating polecats (#258, #279)
- **SetupRedirect tracked beads** - Works correctly with tracked beads architecture where canonical location is `mayor/rig/.beads`
- **Tmux shell ready** - Wait for shell ready before sending keys (#264)
- **Gastown prefix derivation** - Correctly derive `gt-` prefix for gastown compound words (gt-m46bb)
- **Custom beads types** - Register custom beads types during install (#250)

### Changed

- **Refinery Manager pattern** - Replaced `ensureRefinerySession` with `refinery.Manager.Start()` for consistency

### Removed

- **Unused formula JSON** - Removed unused JSON formula file (cleanup)

### Contributors

Thanks to all contributors for this release:
- @julianknutsen - Doctor fixes (#14, #271, #272, #273), formula fixes (#270), GT_ROOT env (#268)
- @joshuavial - Hidden directory scanning (#258, #279), crew list --all (#276)

## [0.2.2] - 2026-01-07

Rig operational state management, unified agent startup, and extensive stability fixes.

### Added

#### Rig Operational State Management
- **`gt rig park/unpark` commands** - Level 1 rig control: pause daemon auto-start while preserving sessions
- **`gt rig dock/undock` commands** - Level 2 rig control: stop all sessions and prevent auto-start (gt-9gm9n)
- **`gt rig config` commands** - Per-rig configuration management (gt-hhmkq)
- **Rig identity beads** - Schema and creation for rig identity tracking (gt-zmznh)
- **Property layer lookup** - Hierarchical configuration resolution (gt-emh1c)
- **Operational state in status** - `gt rig status` shows park/dock state

#### Agent Configuration & Startup
- **`--agent` overrides** - Override agent for start/attach/sling commands
- **Unified agent startup** - Manager pattern for consistent agent initialization
- **Claude settings installation** - Auto-install during rig and HQ creation
- **Runtime-aware tmux checks** - Detect actual agent state from tmux sessions

#### Status & Monitoring
- **`gt status --watch`** - Watch mode with auto-refresh (#231)
- **Compact status output** - One-line-per-worker format as new default
- **LED status indicators** - Visual indicators for rigs in Mayor tmux status line
- **Parked/docked indicators** - Pause emoji (⏸) for inactive rigs in statusline

#### Beads & Workflow
- **Minimum beads version check** - Validates beads CLI compatibility (gt-im3fl)
- **ZFC convoy auto-close** - `bd close` triggers convoy completion (gt-3qw5s)
- **Stale hooked bead cleanup** - Deacon clears orphaned hooks (gt-2yls3)
- **Doctor prefix mismatch detection** - Detect misconfigured rig prefixes (gt-17wdl)
- **Unified beads redirect** - Single redirect system for tracked and local beads (#222)
- **Route from rig to town beads** - Cross-level bead routing

#### Infrastructure
- **Windows-compatible file locking** - Daemon lock works on Windows
- **`--purge` flag for crews** - Full crew obliteration option
- **Debug logging for suppressed errors** - Better visibility into startup issues (gt-6d7eh)
- **hq- prefix in tmux cycle bindings** - Navigate to Mayor/Deacon sessions
- **Wisp config storage layer** - Transient/local settings for ephemeral workflows
- **Sparse checkout** - Exclude Claude context files from source repos

### Changed

- **Daemon respects rig operational state** - Parked/docked rigs not auto-started
- **Agent startup unified** - Manager pattern replaces ad-hoc initialization
- **Mayor files moved** - Reorganized into `mayor/` subdirectory
- **Refinery merges local branches** - No longer fetches from origin (gt-cio03)
- **Polecats start from origin/default-branch** - Consistent recycled state
- **Observable states removed** - Discover agent state from tmux, don't track (gt-zecmc)
- **mol-town-shutdown v3** - Complete cleanup formula (gt-ux23f)
- **Witness delays polecat cleanup** - Wait until MR merges (gt-12hwb)
- **Nudge on divergence** - Daemon nudges agents instead of silent accept
- **README rewritten** - Comprehensive guides and architecture docs (#226)
- **`gt rigs` → `gt rig list`** - Command renamed in templates/docs (#217)

### Fixed

#### Doctor & Lifecycle
- **`--restart-sessions` flag required** - Doctor won't cycle sessions without explicit flag (gt-j44ri)
- **Only cycle patrol roles** - Doctor --fix doesn't restart crew/polecats (hq-qthgye)
- **Session-ended events auto-closed** - Prevent accumulation (gt-8tc1v)
- **GUPP propulsion nudge** - Added to daemon restartSession

#### Sling & Beads
- **Sling uses bd native routing** - No BEADS_DIR override needed
- **Sling parses wisp JSON correctly** - Handle `new_epic_id` field
- **Sling resolves rig path** - Cross-rig bead hooking works
- **Sling waits for Claude ready** - Don't nudge until session responsive (#146)
- **Correct beads database for sling** - Rig-level beads used (gt-n5gga)
- **Close hooked beads before clearing** - Proper cleanup order (gt-vwjz6)
- **Removed dead sling flags** - `--molecule` and `--quality` cleaned up

#### Agent Sessions
- **Witness kills tmux on Stop()** - Clean session termination
- **Deacon uses session package** - Correct hq- session names (gt-r38pj)
- **Honor rig agent for witness/refinery** - Respect per-rig settings
- **Canonical hq role bead IDs** - Consistent naming
- **hq- prefix in status display** - Global agents shown correctly (gt-vcvyd)
- **Restart Claude when dead** - Recover sessions where tmux exists but Claude died
- **Town session cycling** - Works from any directory

#### Polecat & Crew
- **Nuke not blocked by stale hooks** - Closed beads don't prevent cleanup (gt-jc7bq)
- **Crew stop dry-run support** - Preview cleanup before executing (gt-kjcx4)
- **Crew defaults to --all** - `gt crew start <rig>` starts all crew (gt-s8mpt)
- **Polecat cleanup handlers** - `gt witness process` invokes handlers (gt-h3gzj)

#### Daemon & Configuration
- **Create mayor/daemon.json** - `gt start` and `gt doctor --fix` initialize daemon state (#225)
- **Initialize git before beads** - Enable repo fingerprint (#180)
- **Handoff preserves env vars** - Claude Code environment not lost (#216)
- **Agent settings passed correctly** - Witness and daemon respawn use rigPath
- **Log rig discovery errors** - Don't silently swallow (gt-rsnj9)

#### Refinery & Merge Queue
- **Use rig's default_branch** - Not hardcoded 'main'
- **MERGE_FAILED sent to Witness** - Proper failure notification
- **Removed BranchPushedToRemote checks** - Local-only workflow support (gt-dymy5)

#### Misc Fixes
- **BeadsSetupRedirect preserves tracked files** - Don't clobber existing files (gt-fj0ol)
- **PATH export in hooks** - Ensure commands find binaries
- **Replace panic with fallback** - ID generation gracefully degrades (#213)
- **Removed duplicate WorktreeAddFromRef** - Code cleanup
- **Town root beads for Deacon** - Use correct beads location (gt-sstg)

### Refactored

- **AgentStateManager pattern** - Shared state management extracted (gt-gaw8e)
- **CleanupStatus type** - Replace raw strings (gt-77gq7)
- **ExecWithOutput utility** - Common command execution (gt-vurfr)
- **runBdCommand helper** - DRY mail package (gt-8i6bg)
- **Config expansion helper** - Generic DRY config (gt-i85sg)

### Documentation

- **Property layers guide** - Implementation documentation
- **Worktree architecture** - Clarified beads routing
- **Agent config** - Onboarding docs mention --agent overrides
- **Polecat Operations section** - Added to Mayor docs (#140)

### Contributors

Thanks to all contributors for this release:
- @julianknutsen - Claude settings inheritance (#239)
- @joshuavial - Sling wisp JSON parse (#238)
- @michaellady - Unified beads redirect (#222), daemon.json fix (#225)
- @greghughespdx - PATH in hooks fix (#139)

## [0.2.1] - 2026-01-05

Bug fixes, security hardening, and new `gt config` command.

### Added

- **`gt config` command** - Manage agent settings (model, provider) per-rig or globally
- **`hq-` prefix for patrol sessions** - Mayor and Deacon sessions use town-prefixed names
- **Doctor hooks-path check** - Verify Git hooks path is configured correctly
- **Block internal PRs** - Pre-push hook and GitHub Action prevent accidental internal PRs (#117)
- **Dispatcher notifications** - Notify dispatcher when polecat work completes
- **Unit tests** - Added tests for `formatTrackBeadID` helper, done redirect, hook slot E2E

### Fixed

#### Security
- **Command injection prevention** - Validate beads prefix to prevent injection (gt-l1xsa)
- **Path traversal prevention** - Validate crew names to prevent traversal (gt-wzxwm)
- **ReDoS prevention** - Escape user input in mail search (gt-qysj9)
- **Error handling** - Handle crypto/rand.Read errors in ID generation

#### Convoy & Sling
- **Hook slot initialization** - Set hook slot when creating agent beads during sling (#124)
- **Cross-rig bead formatting** - Format cross-rig beads as external refs in convoy tracking (#123)
- **Reliable bd calls** - Add `--no-daemon` and `BEADS_DIR` for reliable beads operations

#### Rig Inference
- **`gt rig status`** - Infer rig name from current working directory
- **`gt crew start --all`** - Infer rig from cwd for batch crew starts
- **`gt prime` in crew start** - Pass as initial prompt in crew start commands
- **Town default_agent** - Honor default agent setting for Mayor and Deacon

#### Session & Lifecycle
- **Hook persistence** - Hook persists across session interruption via `in_progress` lookup (gt-ttn3h)
- **Polecat cleanup** - Clean up stale worktrees and git tracking
- **`gt done` redirect** - Use ResolveBeadsDir for redirect file support

#### Build & CI
- **Embedded formulas** - Sync and commit formulas for `go install @latest`
- **CI lint fixes** - Resolve lint and build errors
- **Flaky test fix** - Sync database before beads integration tests

## [0.2.0] - 2026-01-04

Major release featuring the Convoy Dashboard, two-level beads architecture, and significant multi-agent improvements.

### Added

#### Convoy Dashboard (Web UI)
- **`gt dashboard` command** - Launch web-based monitoring UI for Gas Town (#71)
- **Polecat Workers section** - Real-time activity monitoring with tmux session timestamps
- **Refinery Merge Queue display** - Always-visible MR queue status
- **Dynamic work status** - Convoy status columns with live updates
- **HTMX auto-refresh** - 10-second refresh interval for real-time monitoring

#### Two-Level Beads Architecture
- **Town-level beads** (`~/gt/.beads/`) - `hq-*` prefix for Mayor mail and cross-rig coordination
- **Rig-level beads** - Project-specific issues with rig prefixes (e.g., `gt-*`)
- **`gt migrate-agents` command** - Migration tool for two-level architecture (#nnub1)
- **TownBeadsPrefix constant** - Centralized `hq-` prefix handling
- **Prefix-based routing** - Commands auto-route to correct rig via `routes.jsonl`

#### Multi-Agent Support
- **Pluggable agent registry** - Multi-agent support with configurable providers (#107)
- **Multi-rig management** - `gt rig start/stop/restart/status` for batch operations (#11z8l)
- **`gt crew stop` command** - Stop crew sessions cleanly
- **`spawn` alias** - Alternative to `start` for all role subcommands
- **Batch slinging** - `gt sling` supports multiple beads to a rig in one command (#l9toz)

#### Ephemeral Polecat Model
- **Immediate recycling** - Polecats recycled after each work unit (#81)
- **Updated patrol formula** - Witness formula adapted for ephemeral model
- **`mol-polecat-work` formula** - Updated for ephemeral polecat lifecycle (#si8rq.4)

#### Cost Tracking
- **`gt costs` command** - Session cost tracking and reporting
- **Beads-based storage** - Costs stored in beads instead of JSONL (#f7jxr)
- **Stop hook integration** - Auto-record costs on session end
- **Tmux session auto-detection** - Costs hook finds correct session

#### Conflict Resolution
- **Conflict resolution workflow** - Formula-based conflict handling for polecats (#si8rq.5)
- **Merge-slot gate** - Refinery integration for ordered conflict resolution
- **`gt done --phase-complete`** - Gate-based phase handoffs (#si8rq.7)

#### Communication & Coordination
- **`gt mail archive` multi-ID** - Archive multiple messages at once (#82)
- **`gt mail --all` flag** - Clear all mail for agent ergonomics (#105q3)
- **Convoy stranded detection** - Detect and feed stranded convoys (#8otmd)
- **`gt convoy --tree`** - Show convoy + child status tree
- **`gt convoy check`** - Cross-rig auto-close for completed convoys (#00qjk)

#### Developer Experience
- **Shell completion** - Installation instructions for bash/zsh/fish (#pdrh0)
- **`gt prime --hook`** - LLM runtime session handling flag
- **`gt doctor` enhancements** - Session-hooks check, repo-fingerprint validation (#nrgm5)
- **Binary age detection** - `gt status` shows stale binary warnings (#42whv)
- **Circuit breaker** - Automatic handling for stuck agents (#72cqu)

#### Infrastructure
- **SessionStart hooks** - Deployed during `gt install` for Mayor role
- **`hq-dog-role` beads** - Town-level dog role initialization (#2jjry)
- **Watchdog chain docs** - Boot/Deacon lifecycle documentation (#1847v)
- **Integration tests** - CI workflow for `gt install` and `gt rig add` (#htlmp)
- **Local repo reference clones** - Save disk space with `--reference` cloning

### Changed

- **Handoff migrated to skills** - `gt handoff` now uses skills format (#nqtqp)
- **Crew workers push to main** - Documentation clarifies no PR workflow for crew
- **Session names include town** - Mayor/Deacon sessions use town-prefixed names
- **Formula semantics clarified** - Formulas are templates, not instructions
- **Witness reports stopped** - No more routine Mayor reports (saves tokens)

### Fixed

#### Daemon & Session Stability
- **Thread-safety** - Added locks for agent session resume support
- **Orphan daemon prevention** - File locking prevents duplicate daemons (#108)
- **Zombie tmux cleanup** - Kill zombie sessions before recreating (#vve6k)
- **Tmux exact matching** - `HasSession` uses exact match to prevent prefix collisions
- **Health check fallback** - Prevents killing healthy sessions on tmux errors

#### Beads Integration
- **Mayor/rig path** - Use correct path for beads to prevent prefix mismatch (#38)
- **Agent bead creation** - Fixed during `gt rig add` (#32)
- **bd daemon startup** - Circuit breaker and restart logic (#2f0p3)
- **BEADS_DIR environment** - Correctly set for polecat hooks and cross-rig work

#### Agent Workflows
- **Default branch detection** - `gt done` no longer hardcodes 'main' (#42)
- **Enter key retry** - Reliable Enter key delivery with retry logic (#53)
- **SendKeys debounce** - Increased to 500ms for reliability
- **MR bead closure** - Close beads after successful merge from queue (#52)

#### Installation & Setup
- **Embedded formulas** - Copy formulas to new installations (#86)
- **Vestigial cleanup** - Remove `rigs/` directory and `state.json` files
- **Symlink preservation** - Workspace detection preserves symlink paths (#3, #75)
- **Golangci-lint errors** - Resolved errcheck and gosec issues (#76)

### Contributors

Thanks to all contributors for this release:
- @kiwiupover - README updates (#109)
- @michaellady - Convoy dashboard (#71), ResolveBeadsDir fix (#54)
- @jsamuel1 - Dependency updates (#83)
- @dannomayernotabot - Witness fixes (#87), daemon race condition (#64)
- @markov-kernel - Mayor session hooks (#93), daemon init recommendation (#95)
- @rawwerks - Multi-agent support (#107)
- @jakehemmerle - Daemon orphan race condition (#108)
- @danshapiro - Install role slots (#106), rig beads dir (#61)
- @vessenes - Town session helpers (#91), install copy formulas (#86)
- @kustrun - Init bugs (#34)
- @austeane - README quickstart fix (#44)
- @Avyukth - Patrol roles per-rig check (#26)

## [0.1.1] - 2026-01-02

### Fixed

- **Tmux keybindings scoped to Gas Town sessions** - C-b n/p no longer override default tmux behavior in non-GT sessions (#13)

### Added

- **OSS project files** - CHANGELOG.md, .golangci.yml, RELEASING.md
- **Version bump script** - `scripts/bump-version.sh` for releases
- **Documentation fixes** - Corrected `gt rig add` and `gt crew add` CLI syntax (#6)
- **Rig prefix routing** - Agent beads now use correct rig-specific prefixes (#11)
- **Beads init fix** - Rig beads initialization targets correct database (#9)

## [0.1.0] - 2026-01-02

### Added

Initial public release of Gas Town - a multi-agent workspace manager for Claude Code.

#### Core Architecture
- **Town structure** - Hierarchical workspace with rigs, crews, and polecats
- **Rig management** - `gt rig add/list/remove` for project containers
- **Crew workspaces** - `gt crew add` for persistent developer workspaces
- **Polecat workers** - Transient agent workers managed by Witness

#### Agent Roles
- **Mayor** - Global coordinator for cross-rig work
- **Deacon** - Town-level lifecycle patrol and heartbeat
- **Witness** - Per-rig polecat lifecycle manager
- **Refinery** - Merge queue processor with code review
- **Crew** - Persistent developer workspaces
- **Polecat** - Transient worker agents

#### Work Management
- **Convoy system** - `gt convoy create/list/status` for tracking related work
- **Sling workflow** - `gt sling <bead> <rig>` to assign work to agents
- **Hook mechanism** - Work attached to agent hooks for pickup
- **Molecule workflows** - Formula-based multi-step task execution

#### Communication
- **Mail system** - `gt mail inbox/send/read` for agent messaging
- **Escalation protocol** - `gt escalate` with severity levels
- **Handoff mechanism** - `gt handoff` for context-preserving session cycling

#### Integration
- **Beads integration** - Issue tracking via beads (`bd` commands)
- **Tmux sessions** - Agent sessions in tmux with theming
- **GitHub CLI** - PR creation and merge queue via `gh`

#### Developer Experience
- **Status dashboard** - `gt status` for town overview
- **Session cycling** - `C-b n/p` to navigate between agents
- **Activity feed** - `gt feed` for real-time event stream
- **Nudge system** - `gt nudge` for reliable message delivery to sessions

### Infrastructure
- **Daemon mode** - Background lifecycle management
- **npm package** - Cross-platform binary distribution
- **GitHub Actions** - CI/CD workflows for releases
- **GoReleaser** - Multi-platform binary builds
