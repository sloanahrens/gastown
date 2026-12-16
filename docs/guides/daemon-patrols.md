> Status: current (2026-12). Every daemon patrol: what it does, its settings key and its default.

# Daemon patrols

The daemon is one long-running program that keeps the town moving by running a fixed set of jobs on timers. A job on its own timer is a *patrol*, and one timer firing is a *tick*. Many jobs instead run as steps of the daemon's *heartbeat*, a general pass every 3 minutes. Some of these jobs turn what goes wrong into an item in the attention queue. The dog steps are daemon jobs; the dog role is retired.

The Default column says whether a patrol runs in a town that has not configured it. On means the daemon fills in the lifecycle defaults (`internal/daemon/lifecycle_defaults.go`), or a missing key counts as on (`IsPatrolEnabled` in `internal/daemon/types.go`).

| Job | What it does | Default | Settings key |
|-----|--------------|---------------|--------------|
| Spec dispatch | Lints ready beads with the spec dispatcher and hands the clean ones to free seats, on a tick of 60 seconds (`daemon.patrols.spec_dispatch.interval`). | On | `daemon.patrols.spec_dispatch.enabled` |
| Spec split | Splits at most two beads labeled `split` on each tick, with the apply that `gt spec split --apply` runs. | Off | `daemon.patrols.spec_split.enabled` |
| Landing worker (`landing_worker`) | Lands beads labeled `gt:ready-to-land`, one at a time in each rig, on a tick of 60 seconds (`daemon.patrols.landing_worker.interval`). | Off | `daemon.patrols.landing_worker.enabled` |
| Overrun guard | Marks a seat once, 12 minutes after its bead was dispatched (`daemon.patrols.overrun_guard.nudge_after`), and stops it at 20 minutes (`daemon.patrols.overrun_guard.stop_after`), or at 60 for a scheduled sling, checked every minute (`daemon.patrols.overrun_guard.interval`). | Off | `daemon.patrols.overrun_guard.enabled` |
| Seat checks (`polecat-health`) | Reads each seat's session every few minutes and raises `seat-unreachable:<rig>/<name>` for a hooked seat whose session cannot be read for five minutes (`seatUnreachableAfter` in `internal/daemon/seat_unreachable.go`). The same pass restarts a crashed polecat that holds unfinished work. | On | None: held while the town is in standby (ESTOP, waning or the boot gate) |
| Scheduled maintenance (`scheduled_maintenance`) | Runs the backup, archive and gc cycle when the reconciler finds a duty due. | On | `daemon.patrols.scheduled_maintenance.enabled` |
| Escalation close nudge | While patrol scan is active, nudges an idle seat whose escalation was closed, and resumes one that has no session, on a one-minute ticker. A live sandbox seat's `TASK.md` is refreshed first. | With patrol scan | `daemon.patrols.patrol_scan.enabled` |
| Question hold release | Each heartbeat, removes the `question-held` label from every open bead that no open question lists. | On | None |
| Reconciler (`reconciler`) | Judges the backup, archive, gc and town-state duties every 5 minutes and starts the maintenance cycle. In shadow (`daemon.patrols.reconciler.shadow`), the default, it starts none. | Off | `daemon.patrols.reconciler.enabled` |
| Tier sweeps (`tier_sweep`) | Runs the shell, integration and race tiers on origin/main, which `make gate` does not run, once an hour (`daemon.patrols.tier_sweep.interval`). | Off | `daemon.patrols.tier_sweep.enabled` |
| Update (`update`) | Decides when `gt update` is due, and in a pod starts the roll as a Kubernetes Job when it is due; the `daemon.patrols.update.window` key is retired and ignored. | Off | `daemon.patrols.update.enabled` |
| Cloud check (`cloud_check`) | Runs the `cloudcheck` binary every 10 minutes (`daemon.patrols.cloud_check.interval`) and writes the status file the dashboard's Cloud pane reads. | Off | `daemon.patrols.cloud_check.enabled` |
| Sandbox sampler (`sandbox_sampler`) | Appends one metrics row per live sandbox seat every 60 seconds (`daemon.patrols.sandbox_sampler.interval`). | Off | `daemon.patrols.sandbox_sampler.enabled` |
| Outbox poll (`outbox_poll`) | Reads each running sandbox seat's outbox every 10 minutes (`defaultOutboxPollInterval` in `internal/daemon/outbox_poll.go`) and files the escalations it finds. | Off | `daemon.patrols.outbox_poll.enabled` |
| Image pins (`image_pins`) | Files one refresh bead when a pinned image's source trails its tip, on a tick of 30 minutes (`daemon.patrols.image_pins.interval`). | Off | `daemon.patrols.image_pins.enabled` |
| Image pin layers (`image_pin_layers`) | Checks every digest-pinned image's layers against its registry once a day. | Off | `daemon.patrols.image_pin_layers.enabled` |
| DeepSeek balance (`deepseek_balance`) | Reads the DeepSeek account balance every 10 minutes (`daemon.patrols.deepseek_balance.interval`) and files its balance alerts. | Off | `daemon.patrols.deepseek_balance.enabled` |
| om-lessons (`om_lessons`) | Files draft directive-edit beads from a week of om review records, once a week (`daemon.patrols.om_lessons.interval`, 168 hours). | Off | `daemon.patrols.om_lessons.enabled` |
| Rework numbers (`rework_numbers`) | Writes the rework program's weekly numbers document. | Off | `daemon.patrols.rework_numbers.enabled` |
| Workspace reconcile (`workspace_reconcile`) | Pushes the town's workspace to the bd gateway when `BD_GATEWAY_URL` names one, every 5 minutes (`daemon.patrols.workspace_reconcile.interval`). | On | `daemon.patrols.workspace_reconcile.enabled` |
| Wisp reaper (`wisp_reaper`) | Closes wisps older than 24 hours (`daemon.patrols.wisp_reaper.max_age`), deletes closed wisps older than 7 days (`daemon.patrols.wisp_reaper.delete_age`) and auto-closes issues untouched for 30 days (`daemon.patrols.wisp_reaper.stale_issue_age`), every 30 minutes (`daemon.patrols.wisp_reaper.interval`). | On | `daemon.patrols.wisp_reaper.enabled` |
| Doctor dog (`doctor_dog`) | Checks the production databases for latency, connections, orphan databases and a stale nightly backup, and reports its advice, every 5 minutes (`daemon.patrols.doctor_dog.interval`). | On | `daemon.patrols.doctor_dog.enabled` |
| Compactor dog (`compactor_dog`) | Escalates a database of 1 GiB or more on disk, and reports a commit count at or over 2000 (`daemon.patrols.compactor_dog.threshold`) as an advisory line in `gt status`, on a tick of 24 hours (`daemon.patrols.compactor_dog.interval`); it does not compact. | On | `daemon.patrols.compactor_dog.enabled` |
| Checkpoint dog (`checkpoint_dog`) | Auto-commits dirty polecat worktrees every 10 minutes (`daemon.patrols.checkpoint_dog.interval`). | On | `daemon.patrols.checkpoint_dog.enabled` |
| hm sync (`hm_sync`) | Runs `hm sync` every 30 minutes (`daemon.patrols.hm_sync.interval`) so history-man's index stays current. | Off | `daemon.patrols.hm_sync.enabled` |
| CI engine prune (`disk_maintenance`) | Removes unused images, stopped containers, anonymous volumes and build cache from the CI runner's Docker engine, once an hour (`daemon.patrols.disk_maintenance.ci_engine_prune_interval`). | Off | `daemon.patrols.disk_maintenance.enabled`; the other `ci_engine_*` keys tune it |
| Jev readers (`jev_*`) | Nineteen readers ask Jev a question about the town and log what it answers: `jev_dedupe`, `jev_attention`, `jev_landing`, `jev_submission`, `jev_drift`, `jev_testsel`, `jev_failcause`, `jev_targets`, `jev_dispatch`, `jev_conflict`, `jev_progress`, `jev_stale`, `jev_notes`, `jev_scorecard`, `jev_logtriage`, `jev_rework`, `jev_omclass`, `jev_thrash` and `jev_rules`. | Off | `daemon.patrols.jev_<name>.enabled` |
| JSONL git backup (`jsonl_git_backup`) | Exports issues to JSONL, scrubs ephemeral data and pushes them to a git repository, every 15 minutes. | On | `daemon.patrols.jsonl_git_backup.enabled` |
| Patrol scan (`patrol_scan`) | Restarts confirmed-dead polecats that hold unfinished work, closes orphaned work molecules and reports stranded work once per window. | Off in code; a new town's generated config turns it on (`NewDaemonPatrolConfig` in `internal/config/types.go`) | `daemon.patrols.patrol_scan.enabled` |
| Events prune (`events_prune`) | Bounds the raw event log `.events.jsonl`. | On | `daemon.patrols.events_prune.enabled` |
| Town-state backup (`town_state_backup`) | Copies the town's configuration files into the JSONL backup repository. | Off | `daemon.patrols.town_state_backup.enabled` |
| Overseer report (`overseer_report`) | Writes the overseer's digest under `<town>/.runtime/overseer/reports/`. | Off | `daemon.patrols.overseer_report.enabled` |
| Bird reports (`bird_reports`) | Raises `bird-report-stale:<name>` while a bird's `daily.json` is missing, unreadable or too old. | Off | `daemon.patrols.bird_reports.enabled` |
| Findings filer (`findings_filer`) | Files one Found bead per `FINDING:` comment that `gt done` recorded, every 10 minutes. | Off | `daemon.patrols.findings_filer.enabled` |
| Resource sampler (`resource_sampler`) | Appends the host's CPU and memory rows the metrics snapshot reads. | On | `daemon.patrols.resource_sampler.enabled` |
| Git hygiene (`git_hygiene`) | Cleans merged and orphaned branches and runs `git gc` in each rig's repository. | On | `daemon.patrols.git_hygiene.enabled` |
| Rebuild gt (`rebuild_gt`) | Rebuilds the installed `gt` from main when it falls behind. While `daemon.patrols.update.enabled` is on, the update job owns installs and this patrol makes no install decision. | On | `daemon.patrols.rebuild_gt.enabled` |
| Rebuild om, rebuild hm (`rebuild_om`, `rebuild_hm`) | Keep the installed `om` and `hm` at their origins' main. | Off | `daemon.patrols.rebuild_om.enabled`, `daemon.patrols.rebuild_hm.enabled` |
| Cluster drift (`cluster_drift`) | Compares the live control cluster with a render of the green commit and raises `cluster.drift` when they differ. | Off | `daemon.patrols.cluster_drift.enabled` |
| Scheduled slings (`scheduled_slings`) | Dispatches a formula onto a rig on an interval, one bead per run. | Off | `daemon.patrols.scheduled_slings.enabled` |
| Landing infra (`landing_infra`) | Probes the Forgejo instance and the CI runners a rig lands through, so an outage shows on the town health line. | On | `daemon.patrols.landing_infra.enabled` |
