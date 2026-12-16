# Gas Town architecture

Gas Town is a system that builds software with a crew of AI agents and a small set of programs that keep them in line. A person writes down work. Agents do it. Programs check it, merge it and publish it. A person watches a few screens and is called in only when a machine cannot decide.

This page explains every moving part as it runs today and how one piece of work travels from an idea to a published commit. It is written for a reader who has never seen the town.

Numbers that change (how many agents may run at once, which versions are installed, how many rigs exist) are not written here. Each place that needs one says where to read it live. See [Reading the live town](#reading-the-live-town).

## Contents

1. [The town in ten lines](#the-town-in-ten-lines)
2. [The idea in one page](#the-idea-in-one-page)
3. [The machines](#the-machines)
4. [The control plane](#the-control-plane)
5. [The data plane](#the-data-plane)
6. [The agents](#the-agents)
7. [Rigs and repositories](#rigs-and-repositories)
8. [The life of a piece of work](#the-life-of-a-piece-of-work)
9. [Attention: how the town asks for a human](#attention-how-the-town-asks-for-a-human)
10. [The security model](#the-security-model)
11. [Future work](#future-work)
12. [Reading the live town](#reading-the-live-town)
13. [Terms](#terms)

## The town in ten lines

1. A piece of work is a bead, a record in Dolt that agents read and write with `bd`.
2. The spec dispatcher slings a shaped bead to a polecat in a sandbox.
3. `gt done` marks the polecat's branch ready to land, and it never pushes `main`.
4. The landing worker builds `land/<bead>`, a merge candidate of `main`.
5. `main` accepts the candidate only when two statuses are green on it: `ci / gate (push)`, from `make gate` run by CI, and `om / review`, from om.
6. The merge is pinned to the candidate commit, and the rig's post-land check then runs on `main`.
7. The operator turns the tier sweep on with `daemon.patrols.tier_sweep.enabled`. It then runs the slow tiers once an hour by default (`daemon.patrols.tier_sweep.interval`). When every tier is green for a commit of a rig named in `daemon.patrols.tier_sweep.image_rigs`, it publishes that commit as `green/<sha12>`; with no rig named, nothing is published. A fully green sweep also promotes to GitHub a rig that names a `merge_queue.forgejo.promote_target` and that the sweep covers. That setting is separate from `image_rigs`, so a rig can promote to GitHub without publishing a green ref, and the reverse.
8. The `images` workflow builds the daemon, polecat and bd gateway images for a published green commit, and a roll Job installs them. GitHub receives a commit by fast-forward: from a green sweep for a rig the sweep covers, and from a green post-land check for another rig that names a promote target. Promotion waits for neither the images nor the roll.
9. The Mac holds no town. Its `gt`, `bd`, `om` and `hm` run in the daemon pod through `gt-wrap`, except the calls its config runs natively on the Mac.
10. What a machine cannot decide goes to the attention queue, where a person looks.

### Where to read more

- [Forgejo-primary landing](design/forgejo-primary-landing.md): the landing path on Forgejo, from the candidate branch to the merge.
- [The daemon pod's container engine](design/pod-engine.md): every Docker call the daemon reaches, and the answer the pod gives to each.
- [Escalation protocol](design/escalation.md): severities, `gt escalate`, and how an escalation becomes an attention item.
- [Scheduler architecture](design/scheduler.md): config-driven, capacity-controlled polecat dispatch.
- [Non-sandbox polecat inventory](design/non-sandbox-polecats.md): the code that can still run a polecat on the host, outside the sandboxes.

## The idea in one page

Four ideas carry the whole design.

1. **Work is a bead.** A bead is a record in a database: a title, a description, a state, links to other beads. Every task, bug, review finding and escalation is a bead. Agents read and write beads with the `bd` command, never by editing files.
2. **A shaped bead can be built by a stranger.** A bead that has a goal, constraints, a gate command and a short list of acceptance boxes can be handed to an agent that knows nothing else. A program (`gt spec lint`) checks the shape. Only shaped beads are handed out automatically.
3. **Nothing reaches `main` except through the landing path.** An agent finishes with `gt done`. The daemon, not the agent, merges the work: it builds a candidate, has a reviewer program read it, runs the gate on a clean machine, and only then merges. An agent never pushes to `main`.
4. **The town watches itself.** A set of patrols and checks turn "something is wrong" into an item in one queue, the attention queue. A person looks at that queue instead of at logs.

```mermaid
flowchart LR
    P["Person<br/>writes and shapes work"] --> B[("Beads<br/>the work database")]
    B --> D["Daemon<br/>hands work to agents"]
    D --> A["Polecats<br/>agents in sandboxes"]
    A -->|"gt done"| L["Landing worker<br/>review, gate, merge"]
    L --> M["main on Forgejo"]
    M -->|"green commit only"| G["GitHub<br/>after a green check"]
    L -.->|"rejection"| B
    D -.->|"patrols"| Q["Attention queue<br/>asks a human"]
    Q -.-> P
```

## The machines

The town runs on one Mac, and almost everything else runs in virtual machines on that Mac.

```mermaid
flowchart TB
    subgraph MAC["The Mac (macOS)"]
        direction TB
        SESS["Agent sessions<br/>overseer, birds, crew<br/>(claude in terminals)"]
        LAUNCHD["launchd jobs<br/>com.gastown.colima-vms,<br/>com.gastown.forward-trackerd,<br/>com.gastown.forward-dashboard,<br/>stats and host watchers"]
        TUN["Colima SSH forwarding<br/>port 3000 to Forgejo"]
        RET["hm retrieval models<br/>embedder and reranker<br/>(ollama, llama-server)"]

        subgraph DD["Docker Desktop containers"]
            DOLT[("gt-dolt<br/>Dolt SQL server :3307")]
            FPG[("forgejo-db<br/>Postgres for Forgejo")]
            HMPG[("hm-postgres<br/>pgvector for history-man")]
            TRK[("tracker-tracker-db-1<br/>Postgres for the tracker")]
        end

        subgraph CTRL["Colima VM gt-control (k3s)"]
            direction TB
            NSGT["namespace gt<br/>daemon, dashboard, bd-gateway"]
            NSFJ["namespace forgejo<br/>Forgejo, Forgejo runner"]
            NSSW["namespace gt-sweeps<br/>tier sweep Jobs"]
        end

        subgraph SBX["Colima VM gt-sbx (kind, 3 nodes)"]
            direction TB
            GW["OpenShell gateway<br/>namespace openshell"]
            POLE["Polecat sandboxes<br/>one pod per polecat"]
        end

        subgraph KIND["Colima VM gt-kind (kind)"]
            APPS["local app deploys"]
        end
    end

    CLOUD["separate Colima profile<br/>owned by the gt-cloud macOS user<br/>patrol and release bot"]

    SESS -->|"through gt-wrap"| NSGT
    NSGT --> DOLT
    NSFJ --> FPG
    POLE -->|"host alias :3000"| TUN
    TUN --> NSFJ
    GW --> POLE
    NSGT -->|"creates sandboxes"| GW
    CLOUD -.->|"deploys apps to cloud"| EXT["Cloud provider"]
```

What each machine does:

- **The Mac.** It hosts the human-facing sessions (the overseer, the birds and any crew session) and the launchd jobs that start the virtual machines at login. Port 3000 on the Mac is Colima's SSH port forward, which publishes Forgejo from the `gt-control` VM; it listens on all interfaces, not only on loopback. It is not a town relay. The Mac's own tools reach Forgejo at `127.0.0.1:3000`, and a sandbox reaches it through the `forgejo` name its cluster points at the Mac. A launchd job, `com.gastown.dolt-stats`, installed from `deploy/launchd/com.gastown.dolt-stats.plist` as [the dolt container guide](guides/dolt-container.md#recording-gt-dolts-memory-and-cpu) says, records gt-dolt's memory and CPU once a minute. Other jobs watch the host: `com.gastown.host-load`, `com.gastown.gateway-mem` (OpenShell gateway memory, read [the gateway memory guide](guides/gateway-memory.md) before you change it), the `com.gastown.mac-watch` family and, as a system daemon, `com.gastown.kalloc-sample`.
- **Docker Desktop.** Four database containers live here because they must survive everything else. `gt-dolt` is the Dolt server that holds every bead. `forgejo-db-1` is the Postgres that holds Forgejo's data. `hm-postgres` is the Postgres with the pgvector extension that holds history-man's index. `tracker-tracker-db-1` is the Postgres for the tracker, defined in `deploy/tracker/docker-compose.yml`. The bd gateway is not here: it runs in the control cluster.
- **The Dolt compose unit.** `gt dolt start`, `stop` and `status` with `--compose-unit` operate that unit. That unit holds Dolt alone; before changing its compose file or its host mounts, read the header of `deploy/data/docker-compose.yml`.
- **Colima VM `gt-control`.** A single-node k3s cluster, the *control cluster*. It runs the daemon, the dashboard, the bd gateway, `trackerd`, Forgejo and its two runners, and the tier sweep Jobs. Section [The control plane](#the-control-plane) covers it.
- **Colima VM `gt-sbx`.** A three-node kind cluster, the *sandbox cluster*. The OpenShell gateway lives here and creates one pod per running polecat. The gateway and the agent-sandbox controller run Guaranteed (requests equal limits), so the kubelet evicts them last under memory pressure. [The sandbox cluster design](design/k8s-sandboxes.md) has the sizes, the inotify limit and the bootstrap rules. The OpenShell render (`deploy/k8s/sbx/openshell.go`) drops the chart's helm hook documents and every Secret from the objects it applies, and names the Secrets for the existence check. A sandbox can reach only what its policy allows.
- **Colima VM `gt-kind`.** It runs the `gt-local` kind cluster where the apps are deployed locally; `gt town vms start` starts it with the others (`internal/vmstart`).
- **VM DNS repair.** When a Mac reboot leaves a Colima VM's resolver stale, the start-up repair rewrites it; [the sandbox cluster design](design/k8s-sandboxes.md#vm-dns-after-a-mac-reboot) says what it changes and what it restarts.
- **The retrieval models.** history-man's embedder and reranker run on the Mac through ollama and llama-server.
- **The gt-cloud deployer.** A separate Colima profile owned by its own macOS user, `gt-cloud`. Its jobs are system LaunchDaemons that run as that user: `local.gt-cloud.colima` starts the profile and keeps it running, `local.gt-cloud.patrol` writes a report under the shared gt-cloud reports directory every 10 minutes, `local.gt-cloud.releasebot`, the release bot, runs every 30 minutes, and the cloud query runner `local.gt-cloud.cloudquery` runs when a request file lands in the shared queries directory and every 5 minutes, writing its answer under the shared reports directory: it is how the town reads cloud state without holding a cloud key. The same user also runs `local.gt-cloud.ledgerdump`, which dumps a ledger once a day, and `local.gt-cloud.backup-upload`, which copies the spooled backups to a cloud bucket. The deployer holds the cloud-side keys, and its home is unreadable to the operator's account on purpose. See [Future work](#future-work).
- **Other system users.** `gt-deployer` runs the jobs that apply approved cluster manifests, and `gt-forge` runs the jobs that publish Go modules to the Forgejo registry.

## The control plane

The control plane is what decides, schedules and merges. It runs as ordinary Kubernetes workloads in the control cluster.

```mermaid
flowchart TB
    subgraph GT["namespace gt"]
        DAEMON["Deployment: daemon<br/>1 replica, strategy Recreate"]
        SOCAT["two socat relays<br/>(registry, OpenShell gateway)"]
        DASH["Deployment: dashboard<br/>same image, serves a read-only page"]
        TRK["Deployment: trackerd"]
        BDG["Deployment: bd-gateway<br/>serves bd calls over HTTP"]
        UPD["Job: update<br/>rolls the images, started by the daemon"]
        PRUNE["CronJob: gt-registry-prune<br/>hourly"]
        TBK["CronJob: tracker-backup<br/>nightly"]
        GUP["CronJob: gt-update<br/>suspended, the template the roll Job is made from"]
        TS[("PVC town-state<br/>the one copy of the town")]
        LW[("PVC landing-work<br/>scratch for landings")]
        DB[("host directories<br/>Dolt backups and town-state backups")]
        SECRETS["Secrets<br/>one per credential file"]
    end

    subgraph FJ["namespace forgejo"]
        FORGEJO["Deployment: forgejo<br/>git, PRs, Actions, registry"]
        RUNNER["Deployment: forgejo-runner<br/>with a docker-in-docker sidecar"]
        RUNNERAUX["Deployment: forgejo-runner-aux<br/>with a docker-in-docker sidecar"]
        FDATA[("PVC data")]
    end

    subgraph SW["namespace gt-sweeps"]
        JOBS["tier sweep Jobs<br/>(started by the daemon)"]
    end

    DAEMON --- SOCAT
    DAEMON --> TS
    DAEMON --> LW
    DAEMON --> DB
    DAEMON --> SECRETS
    DASH --> TS
    DAEMON -->|"bd calls"| BDG
    DASH -->|"bd calls"| BDG
    DAEMON -->|"creates"| UPD
    DAEMON -->|"git push, PR merge, status"| FORGEJO
    RUNNER -->|"runs CI workflows"| FORGEJO
    RUNNERAUX -->|"runs CI workflows"| FORGEJO
    DAEMON -->|"creates"| JOBS
    JOBS -->|"report a summary line"| DAEMON
```

### The daemon

The daemon is one long-running program. It does not think about code. It keeps the town moving by running a fixed set of jobs on timers, called ticks or patrols. Some jobs have their own ticker, and many run as steps of the daemon's heartbeat, every 3 minutes. A set of patrols and checks turn what goes wrong into an item in the attention queue. The dog steps are daemon jobs; the dog role is retired. In the table, On means the patrol runs in a town that has not configured it: the daemon fills in the lifecycle defaults (`internal/daemon/lifecycle_defaults.go`), or a missing key counts as on (`IsPatrolEnabled` in `internal/daemon/types.go`).

| Job | What it does | On by default | Settings key |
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

The table leaves out the detail that does not fit a row. These notes keep it, one job each.

- **Landing worker.** Each rig lands one bead at a time. Rigs land in parallel.
- **Spec split.** A tick reads each known rig's open, unassigned beads that carry the label and splits at most two of them (`specSplitMaxPerTick` in `internal/daemon/spec_split_step.go`). It skips a bead that wears a rework label or a hold. It runs on its own goroutine, one tick at a time, so an apply's estimate and lint never hold the heartbeat. A refused apply is logged with its reason and its bead stays open. A refused bead is also labeled `split-manual` and is not applied again.
- **Overrun guard.** The nudge only marks a seat past `daemon.patrols.overrun_guard.nudge_after` as nudged and queues the progress battery's pass; the guard sends the seat no message. A sandbox seat's clone is inside its sandbox, so the stop commits uncommitted work as a work-in-progress commit, pushes the branch through the sandbox's git, removes the sandbox and hands the bead back labeled `needs-split`. If the sandbox is gone and origin holds the branch, the stop proceeds. If origin does not hold it, the stop logs a warning naming the seat and the branch, raises an attention item and hands the bead back. If origin cannot be read, the stop keeps the bead and retries up to a bound, then hands it back with a high-severity item (`internal/daemon/overrun_guard_stop.go`; the design is `docs/plans/2026-11-14-overrun-sandbox-save-design.md`). Time a seat spends in its own gate or waiting on an open escalation is not charged (`daemon.patrols.overrun_guard.gate_allowance`). With `daemon.patrols.overrun_guard.split_added_lines` above 0, a seat that has already added that many lines when it is marked is stopped then and handed back for a split. The hand-back is labeled `needs-split`, except that a committed head already on origin is labeled `rework`, and a branch with nothing beyond the target gets no label.
- **Seat checks.** The `seat-unreachable` item names its bead and its last error. A seat with no hooked bead raises nothing. One good read clears the item (`internal/daemon/seat_unreachable_patrol.go`).
- **Tier sweeps.** The sweep covers the rigs in `daemon.patrols.tier_sweep.rigs`, which defaults to `gastown`. A pending upgrade restart defers the next sweep. The deferral ends once the last sweep is older than `daemon.patrols.tier_sweep.restart_stale_after`, which defaults to 90 minutes. Past that bound the sweep runs. The restart then waits for it (`internal/daemon/tier_sweep.go`).
- **Update.** `daemon.patrols.update.min_interval` is 3 hours by default. `daemon.patrols.update.max_runtime` is 2 hours by default. The long detail is in [the update guide](guides/gt-update.md).
- **Cloud check.** Its service-account key file defaults to the path the daemon pod mounts it at (`daemon.patrols.cloud_check.key_file`). The key is optional: with `key_file` unset and no file at the default path, the check runs without a key and says so once; a `key_file` that names a missing or unreadable file runs nothing.
- **Sandbox sampler.** It is opt-in because each tick pays one exec per live seat through the gateway. A shorter interval is raised to 5 seconds (`minSandboxSamplerInterval` in `internal/daemon/sandbox_sampler.go`). A tick that cannot read the seats, or that reaches its own bound first, writes nothing and logs one line, so a failed tick never reads as a cluster with no seat.
- **Outbox poll.** It gives a running sandbox seat's escalation request a second route to the host, so the request need not wait for the seat-end copy-out. Each request goes through the same validation, escalation path and filing seam (`outboxPollFiling` in `internal/daemon/outbox_poll.go`) as the copy-out. It is opt-in because each tick reads every running seat's `result.json` and `notes.md` through the in-sandbox exec, capping each file's bytes. The interval has no settings key. A seat whose outbox cannot be read is logged and skipped, and one failure does not stop the others. The content hash of each request it filed is kept under `.runtime/outbox-poll/`, so a restarted daemon does not file the same request again. A seat whose filing keeps failing raises an `outbox-unfiled` attention item.
- **Image pins.** It is opt-in because each tick reads four source tips over the network. `daemon.patrols.image_pins.interval` is no shorter than a minute. The tick reads the pins file from the gt build checkout. It asks each pin's source over `git ls-remote` and the town's Forgejo how far it trails. It writes neither pins file, so the refresh is a polecat's landing. A failed tick raises `image-pins-unreadable`. A pin at the stale bound raises `image-pins-stale`. A refresh bead left unlanded raises `image-pins-refresh-stuck` (`internal/daemon/image_pins_patrol.go`).
- **Image pin layers.** Its ticker checks once an hour whether today's run has happened (`imagePinLayersCheckTick` in `internal/daemon/image_pin_layers.go`), and the daemon also asks once at start. A run writes a record under `.runtime/image-pin-layers/`, so later ticks that day and a restart inside the day run nothing. The check asks each pin's registry for its layers at `linux/arm64`; a layer the registry no longer serves goes to `dead-layers.json` in that directory, and each dead pin is logged. A pin the registry cannot answer for fails the run, naming that pin, so the day is not recorded. A record that cannot be read makes the day due, with one log line.
- **DeepSeek balance.** It is opt-in because each tick spends a request against the account's key. `daemon.patrols.deepseek_balance.interval` is no shorter than a minute. A tick fetches the balance, writes one `deepseek_balance` cost sample, files each balance alert as an escalation under one key per condition and closes it when the condition ends. A failed fetch writes no sample and judges only the unreachable alert. The key is read from the file `daemon.patrols.deepseek_balance.key_file` names, by default the path the daemon pod's key Secret mounts at. A town with no key file is unconfigured: one log line, no fetch. A key file that sets no key, or cannot be read, is an error line. The key never reaches a log line or an error (`internal/daemon/deepseek_balance_patrol.go`).
- **om-lessons.** `daemon.patrols.om_lessons.interval` is no shorter than an hour. The ticker only asks whether the week is due, at most every five minutes (`shortPatrolCheckTick` in `internal/daemon/patrol_last_run.go`). Each pass files one bead for each rejection class with enough findings, labeled `overseer-only` and `hold:decision` so no dispatcher slings it, at most once per ISO week. The last-run record decides, so a restart inside the week runs nothing (`internal/daemon/om_lessons_patrol.go`; the program is in `docs/design/rework-program.md`).
- **Rework numbers.** It is opt-in because the document it writes is the rework program's own feed. Its ticker checks once an hour whether this week's run has happened (`reworkNumbersCheckTick` in `internal/daemon/rework_numbers.go`), and once at start. The run folds the landing ledgers and the review log into the program's two numbers and each lever's deltas, writes `.runtime/rework-numbers/latest.json` and records the run, so later ticks that week and a restart write nothing. A record that cannot be read makes the week due, with one log line.
- **Workspace reconcile.** With `BD_GATEWAY_URL` set, the daemon pushes the workspace once at start and again every `daemon.patrols.workspace_reconcile.interval`. A daemon start first writes the image's formulas into the town, and the reconcile carries them to the gateway. `BD_GATEWAY_PUSH_URL`, when set, takes the push and its probe. A failed push is logged and retried at the next tick; a refused interval is logged by name and the five-minute default is used. With no gateway named, nothing is pushed (`internal/daemon/workspace_reconcile.go`; the design is in `docs/design/bd-container.md`).
- **CI engine prune.** It runs under `disk_maintenance` on its own interval. It plans only until `daemon.patrols.disk_maintenance.mode` is `apply`, with the same dry-run default as the cache trim. Each run lists the engine. It removes at most 50 of each kind by default (`daemon.patrols.disk_maintenance.ci_engine_prune_max_per_kind`). Images in `daemon.patrols.disk_maintenance.ci_engine_keep_repos` (default `ci-base`, `dolthub/dolt-sql-server` and `testcontainers/ryuk`) are never removed. The keep rule is in `docs/guides/disk-maintenance.md` (`internal/daemon/ci_engine_prune.go`). `disk_maintenance` also plans the registry prune, the CI and local cache trims, the sweep-runs prune and Actions retention.
- **Jev readers.** Each reader is opt-in, and each pass pays for Jev calls. Each reader logs what Jev answers and acts on none of it. `jev_scorecard` refreshes its cached scorecard instead. The `jev_dispatch` pass checks the day's spend before each Jev call, and it stops once the cap is spent (`internal/jev/dispatch/dispatch.go`).
- **hm sync.** The program it runs is named by `daemon.patrols.hm_sync.command`, `hm` by default. A sync that fails is logged, and the next interval tries again (`internal/daemon/hm_sync.go`).
- **Red hold.** Each heartbeat the daemon publishes `daemon/red-hold`, which holds automatic dispatch while main is red, a rig's sweep is red two cycles in a row, a swept rig has had no fully green cycle for 3 hours, the installed build is 100 or more landings behind main, a roll or an images build failed, or an image pair is stuck (`internal/daemon/redhold.go`).
- **Dolt squash.** Once a day the maintenance tick checks each database that the `squash` block of `daemon.patrols.scheduled_maintenance` enables. For one that is due, it archives the history and then squashes the commits older than the keep window (`internal/daemon/maintenance_squash.go`; read `docs/design/dolt-rolling-squash.md` before you change it). It is off unless enabled. A squash run holds the maintenance flag, as a gc cycle and the backup do: the update patrol starts no roll while the flag is held, and a shutdown signal waits up to two minutes for it.
- **With the landing worker.** The daemon also starts a deploy watch, which polls the rigs' post-release workflows every 5 minutes and escalates a failed one, and hourly om and hm version-skew monitors.

The Deployment runs one replica with the `Recreate` strategy, so two daemons never write the same town. When the render names a bd gateway, the daemon reaches bd through it. The pod update runs as a Job that outlives the pod it replaces. The render detail is in [the daemon container doc](daemon-container.md#the-daemon-deployment).

The render also emits the `bd-gateway-push` Service, which publishes the gateway pod before it is ready. A push URL is refused unless the Service's admission policy is in the same render, through `Values.IncludeStatic`, or the values file attests it is applied, through `Values.BdGatewayServicePolicyApplied`.

### The town-state claim

The *town-state claim* is a persistent volume that holds the town's files: settings, runtime state, the rigs' bare repositories, locks, the dispatch hold. It is the one town copy. The daemon owns it and runs against it; the dashboard mounts the same state to read it. The Mac holds no town, so it shows only the rigs the pod's town holds. The Mac's `gt`, `bd`, `om` and `hm` are one thin wrapper (`gt-wrap`, in `cmd/gt-wrap`) that runs the command in the daemon pod with `kubectl exec`, under a kubeconfig for the narrow `gt-deployer-ops` account, except a call its config covers as native, which runs on the Mac (below). The Mac keeps `~/.claude` and plain git clones. The pod mounts the claim at the same `~/gt` path the Mac used, so the two are easy to confuse: a town edit is made in the pod, and a file under the Mac's `~/gt` is not one the pod reads. When the pod's town root differs from the Mac's, the wrapper rewrites the pod root to the Mac root in the tool's stdout and stderr, so a printed path still works on the Mac. A bd write whose exec stream breaks before its reply (stderr ends in kubectl's stream error) gets a one-line note that the call may have run. The wrapper never lets a failing caller stream stop that copy of stderr. A call whose tool runs records the wrapper's build revision in the town, at `.runtime/gt-wrap/revision` under the pod town root, when it differs from the one on file. Before editing that rewriter, read `docs/design/gt-in-container.md`, which holds its rules.

A call the wrapper's config covers under its `native` key runs on the Mac with that tool's own binary, not in the pod. Before editing which calls run natively, read [Native calls](design/gt-in-container.md#native-calls), which holds the set and why each call is on it.

The daemon image's `bd` is the `gt-wrap` forwarder, and the real bd sits beside it as `/usr/local/bin/bd.real`: a bd call in the pod goes to the bd gateway when `BD_GATEWAY_URL` is set and to the local bd when it is not. The bd gateway image's `bd` is the real binary with no wrapper in front of it: `deploy/bd/Dockerfile.bd` copies the real bd into the image as `/usr/local/bin/bd.real` and links `/usr/local/bin/bd` to it. The bd shim that routes tracker rigs is deferred with the tracker program and ships in neither image.

Before changing a row or a backup tag in the claim's manifest, read [the claim manifest](design/gt-in-container.md#the-claim-manifest), which lists the paths the claim holds, the rows a backup carries and the bare repositories it keeps.

### Secrets

The credentials the daemon mounts are Kubernetes Secrets. The kinds are:

- the Forgejo bot tokens for landing and viewing;
- one promote key for each rig that publishes to GitHub;
- the om daemon token;
- the daemon's bd gateway token and the derived hm config;
- the OpenShell gateway config;
- the jev key, the ledger reader DSN and the Dolt archive key;
- the read-only cloud auditor key for the cloud check, mounted only when the operator's config directory holds it;
- the DeepSeek balance key the `deepseek_balance` patrol reads;
- the SMTP password for escalation email, mounted only when the operator's config directory holds it.

`deploy/daemon/secrets.yaml` lists the file-mount credentials only. A credential the render mounts from a Secret the operator creates, such as the SMTP password and the DeepSeek balance key above, is not in that list.

The registry tokens are not in the daemon or dashboard pod. The registry bot can write the registry's packages where the viewer cannot, so one compromise of the daemon pod must not be enough to roll images. The hourly CronJob `gt-registry-prune` (`deploy/k8s/registry-prune.yaml`) alone mounts the delete token, from the Secret `gt-registry-delete`.

The Claude seats (`sbx-haiku`), the om reviews, the overseer and the birds run on the Claude Pro Max plan's OAuth sign-in. The DeepSeek seat uses the DeepSeek key, held as a Secret. No raw Anthropic API key exists anywhere in the town.

### Forgejo and its runner

Forgejo is the town's own git forge. It stores the repositories, runs pull requests, runs Actions workflows, and hosts a container registry. Its data is a claim in the control cluster; its database is a Postgres on the host, in a Docker Desktop container (see [The machines](#the-machines)).

A *Forgejo runner* executes workflows. It runs beside a docker-in-docker container so a workflow can build images. The town runs two. The *gate runner* takes the label `ci-base`, an image with Go and the tools the gate needs, and runs one job at a time; the `ci` workflow asks for it. The *aux runner* takes the label `ci-aux`, which names the same job image, and runs two jobs at a time; the `post-land`, `post-land-integration` and `images` workflows ask for it, so they never queue behind a landing gate, and at most two of them run at once. Jobs run as uid 1000. Both runners' jobs mount the cache volumes `ci-gomod`, `ci-gocache` and `ci-npm`, and the gate runner's also `ci-gocacheprog`. The job image creates those directories owned by the job user, so a new volume needs no manual step. The job image `ci-base:latest` is in no registry: it is built on the Mac in two layers (a host base image, then `make ci-base-image` over it, `deploy/ci-base/Dockerfile`) and loaded by hand into each runner's own engine, and an engine that loses it can run no job. The gate runner also takes the labels `docker-cli` and `node`, which name upstream images. Each runner's capacity and sizes are in `deploy/k8s/forgejo-runner/` (`values.control.yaml` and `values.aux.yaml`). Four workflow files matter:

| Workflow | Runs on | What it does |
|---|---|---|
| `ci` (`gate.yml`) | a push to `land/**` | Runs `make gate` on the merge candidate. Its result is one of the two required statuses, `ci / gate (push)`. The landing bot posts the other, `om / review`, on the candidate commit. |
| `post-land` | a push to `main` | Runs the shell tier on the landed commit, on `ci-aux`. The landing worker reads its result as the rig's verdict on `main`. |
| `post-land-integration` | a push to `main` | Runs the integration tests of the landed change, on `ci-aux`, as its own status, so a newer push does not cancel it and a green `post-land` run does not clear its red. Where the rig's settings name that status, a red one files a bead and never reverts. |
| `images` | a push to `green/**` | Builds the daemon, polecat and bd gateway images at the same commit and labels each, on `ci-aux`. |

The workflow files in Forgejo are protected: only named accounts may change them (see [The security model](#the-security-model)). The reviewed text of the `images` workflow lives in `deploy/ci/` and a person copies it into place.

Each runner pod has its own container engine, a docker-in-docker sidecar, so a workflow can build images without the daemon's engine. `gt town runner roll` rolls the gate runner (`--runner aux` names the other) and holds landings while it runs: it takes the landing hold, `landing.hold`, and releases it on every exit, so no landing pass starts during the roll. It also waits for the running gate and post-land runs, and it is run with a `gt` built on the Mac: through the wrapper only `--dry-run` works. The rendered pod template carries a digest of `config.yml` as an annotation, so a config.yml change alone recreates the pod. The daemon pod has no container engine, and [the pod engine design](design/pod-engine.md) lists every Docker call the daemon reaches and the answer the pod gives to each.

### Tier sweep Jobs

`make gate` is the fast gate every landing runs (step 7 of [The life of a piece of work](#the-life-of-a-piece-of-work) says what it holds). The integration tests themselves, the shell tests and the race detector are too slow or too heavy for it. The *tier sweep* runs them as Kubernetes Jobs in the `gt-sweeps` namespace, one cycle an hour by default (`daemon.patrols.tier_sweep.interval`). Each cycle has two stages, the shell tier and then integration with race, each a Job that reports one summary line per tier. The Jobs run in the polecat image, not in `ci-base`, so a tool a test needs must be in the polecat image. A cycle runs nothing when `origin/main` has not changed since it was last judged. A container-backed package (listed in `internal/testpolicy/docker.txt`) runs only when the change touched one of its trigger paths or the daily run is due; the other tiers run in every cycle that sweeps. A fully green cycle does two separate things: it promotes the commit to GitHub for a rig that publishes and that the sweep covers, and, for a rig named in `daemon.patrols.tier_sweep.image_rigs`, it publishes the commit as a `green/<sha12>` branch, which starts the `images` workflow.

### The dashboard

The dashboard is a second Deployment of the same image. It serves a read-only page, its state feed, the bird report pages and a bead view. A single hub polls the town's files on its own clock and pushes the result to every open browser tab, so a second tab costs nothing and a page nobody has open costs nothing. Nothing publishes it. The operator reaches it through a port-forward to the dashboard Service. The page opens at `http://127.0.0.1:8787/`, and the same address serves the page's state feed, `/api/state`. When the render lists `ledger-reader.dsn`, the dashboard mounts that Secret read-only at `/run/gt/xdg/gt/ledger-reader.dsn`, the SELECT-only reader's DSN the Cloud pane reads from Postgres. With `--bd-gateway-url` the dashboard's bd forwarder points at the bd gateway, and the dashboard mounts its own read-class token Secret (`bd-gateway-dashboard`) read-only. The Secret holds the read-class token only, and no dashboard manifest mounts the daemon's Secret (`bd-gateway-daemon`).

### The tracker

The tracker is an issue service the town owns. `trackerd` runs as its own Deployment beside the daemon and the dashboard, with its own Postgres. The render names the Secret that holds the connection string and never reads the DSN. It gives `trackerd` its own CPU and memory request and limit, not the daemon's. A render can hold `TRACKER_URL` back (`Values.NoTrackerURL`); the tracker program is deferred, and no rig is routed to the tracker. Where a render sets `--tracker-backup`, it adds a nightly dump and a reader Pod. The bd shim that would route tracker rigs is deferred with the tracker program and ships in no image. [Restoring the tracker database from a nightly dump](tracker-restore.md) copies one out and restores it.

## The data plane

The data plane is where facts live. Several stores matter.

```mermaid
flowchart LR
    BD["bd command<br/>(every agent)"] --> BDGW["bd gateway<br/>serves bd calls over HTTP"]
    DAEMON["daemon"] -->|"bd calls, when BD_GATEWAY_URL is set"| BDGW
    DAEMON -->|"maintenance, such as gc and backup"| DOLT
    BDGW --> DOLT[("Dolt server :3307<br/>one database per rig<br/>plus a town database")]
    DOLT -->|"nightly"| BK[("Dolt backups<br/>one dated directory per night")]
    DAEMON -->|"ticker, if configured"| JSONL[("JSONL export<br/>in a git repository")]
    HMSYNC["hm sync"] --> DOLT
    HMSYNC --> HMPG[("hm Postgres<br/>search index")]
    FJ["Forgejo"] --> FPG[("Forgejo Postgres")]
```

- **Dolt on port 3307.** Dolt is a SQL database with git-like history. One server holds a database for each rig's beads and one for the town and one for the `claude-` beads. Agents read and write beads only through `bd` (a few programs, the daemon's export and maintenance and `hm sync`, read Dolt by SQL). `bd` reaches this server through the bd gateway (`BD_GATEWAY_URL`) and talks to it directly only when that variable is unset. A rig's beads directory holds small configuration files; the beads themselves are held by the server. If Dolt is down, the town cannot read its work, so Dolt is the single most important process to keep healthy.
- **Dolt backups.** When the reconciler starts a maintenance cycle (a duty is due), the daemon writes a backup of each database into a dated directory, keeps the newest 14 (`internal/doltbackup`), and renames a directory to its date only when every database is in it, so a directory with a date is always complete. To restore a database from one, read `docs/dolt-restore.md`. A host job spools the newest backup, and the gt-cloud user uploads it to a cloud bucket, so a copy also exists off the Mac.
- **History upkeep.** After the backup the maintenance cycle runs `dolt_gc --full` and archives each database's commit log. The daemon can also squash history older than a keep window ([The daemon](#the-daemon)).
- **The JSONL export.** On a timer the daemon can export beads as plain text into a git repository. It is a passive copy for recovery and inspection, not a sync channel.
- **history-man's Postgres.** `hm` indexes beads, docs, review verdicts and commit messages into a Postgres with vector search, so an agent can ask "what did we decide about this" and get ranked sources.
- **Forgejo's Postgres.** Holds Forgejo's own data: users, pull requests, Actions runs.
- **The tracker's Postgres.** `trackerd` keeps its own database in a container on the host, in Docker Desktop. The tracker program is deferred, and Dolt remains the bead store.

The bd gateway runs `bd` calls for its callers over HTTP, so the daemon sends its calls there when `BD_GATEWAY_URL` is set. The gateway checks each call's token class and verb, and it writes each call to a call log. Its design, including the cutover from the Mac's container to the cluster Deployment, is in [the bd container design](design/bd-container.md).

Git history itself lives in each rig's bare repository (`<rig>/.repo.git`) on the town-state claim, and on Forgejo.

## The agents

An *agent* is a Claude Code session or a similar model session with a name and a job. The town has several kinds. They differ in where they run and what they may touch.

```mermaid
flowchart TB
    subgraph MAC["On the Mac, started by a person"]
        OV["overseer<br/>runs the town day to day"]
        BIRDS["birds<br/>long-lived named sessions<br/>research, design, shape beads, review"]
        CREW["crew sessions<br/>a person's own work"]
    end
    subgraph SBX["In OpenShell sandboxes"]
        POL["polecats<br/>build one bead each"]
    end
    subgraph PROG["Programs, not agents"]
        LW["landing worker<br/>review, gate, merge"]
        OM["om<br/>code reviewer"]
        HM["hm<br/>history search"]
    end
    BEADS[("beads<br/>shaped work beads")]
    OV -->|"directs, reviews, releases"| BIRDS
    BIRDS -->|"file shaped beads"| BEADS
    BEADS -->|"spec dispatcher slings"| POL
    POL -->|"gt done"| LW
    CREW -->|"gt done"| LW
    LW -->|"review"| OM
    BIRDS --> HM
    OV --> HM
```

- **Polecats** do the building. A polecat is created for one bead, works in a sandbox pod, finishes with `gt done` and is removed. Polecats run on *seats*: a seat class names a backend, a sandbox profile, its seat names and how many may run at once; the model comes from the agent definition of the same name, and `max_total` caps the pool. The seat classes are defined in `settings/config.json` under `polecat_pool`. Today the classes are a DeepSeek-model class (`sbx-flash`) and a Claude Haiku class (`sbx-haiku`). Read the file for the current classes and caps.
- **The overseer** is a Claude session that runs the town: it releases held beads, reads rejections, decides what a hold or a freeze means, and keeps the dispatch hold file. The emergency stop files are the operator's alone. It is a role, not a supervised process: nothing restarts it. A heartbeat file says whether it is alive, and a patrol raises an attention item if it falls silent.
- **Birds** are long-lived named sessions that work for the operator under the overseer. Each has a handoff bead that holds its mission and where it stopped. Birds research, write designs and docs, shape beads, review work and build work in their own worktrees. A bird follows the same landing path as everyone else and never pushes to `main`.
- **Crew sessions** are a person's own working sessions, each in its own worktree under a rig.
- **om** is the reviewer. It reads a branch or a diff and returns a structured verdict: a score, findings, approve or request changes. The landing path calls it, and the directives it enforces are the same text a polecat reads when it starts.
- **hm** (history-man) is the town's memory search described under [The data plane](#the-data-plane).

Several older roles (mayor, deacon, witness, refinery, boot, dog, steward) are retired. Their files and names remain in old records. Nothing runs them. The `<rig>/mayor/rig` directory still exists on disk (for how rigs sit on disk, see [Rigs and repositories](#rigs-and-repositories)).

### Models

Agent definitions in `settings/config.json` name a command, a model and an environment. The polecat seats use the model their definition names through a provider the sandbox policy allows. Sessions of the overseer, birds and crew run Claude Code on the Mac against the plan sign-in kept in the town's own Claude config directory. The `sbx-haiku` profile attaches the plan sign-in and the `sbx-flash` profile the DeepSeek key.

### Bead access

A sandbox seat is always in `files` mode: the seat reads its task from `TASK.md`, which the spawn stages, and it writes its bead changes to an outbox. The host applies the outbox when the seat ends, and, with `daemon.patrols.outbox_poll.enabled` on, it applies an escalation sooner, while the seat still runs. A seat's settings drop the hooks that read beads. The sandbox policy holds no route to Dolt (gt-cgtvb8). A profile's `bead_access` may name `files` or name nothing; the config refuses any other value when it loads (`internal/config/types.go`, `internal/session/sandbox_runtime.go`). A running seat's `TASK.md` can be rewritten with the bead's current text, and a changed acceptance box loses its tick. A seat that escalated keeps its sandbox until its bead is open, closed or another seat's.

### How a polecat is isolated

A sandbox is a pod created by the OpenShell gateway from a profile (image, cpu and memory limits, a node selector, a cache claim, a network policy and a list of providers). The policy denies by default. A polecat reaches Forgejo only through a named Service in the sandbox cluster, which points at the control-plane host by address, and reaches the model through the provider attached to its seat. A sandbox's town carries the town's formulas, so a seat cooks its own checklist. The policy also allows read-only access to the Go module proxy and checksum database and `storage.googleapis.com`, the npm registry and Google Fonts.

## Rigs and repositories

A *rig* is one project the town works on: a git repository plus the town's bookkeeping for it (a bare repository, a beads database, settings, worktrees). The town has rigs for itself, for its helper tools, for the apps it builds and for its operations code.

| Rig | What it holds |
|---|---|
| `gastown` | This system: the `gt` command, the daemon, the landing path, the deploy manifests. |
| `rehearsal` | A copy of gastown for load rehearsals. |
| `beads` | `bd`, the bead tracker. |
| `om` | The reviewer. |
| `testpolicy` | The shared test-policy Go module. |
| `hm` | history-man, the search index. |
| `mango` | A data analysis tool. |
| `devops` | Cloud deploy code and release scripts. |
| `fractals`, `beaver` | Applications the town builds and deploys. |
| `agentlab` | A library and tools for agentic capabilities. |
| `toolbox` | Machine-local tools for the operator. |

### Forgejo first, GitHub second

The town's *primary* remote is its own Forgejo. Landing, review and CI all happen there. GitHub is a published mirror: a rig's `main` is pushed to GitHub only after the town decides the commit is good. The daemon holds one deploy key for each rig that publishes. A rig publishes when its settings name both `merge_queue.forgejo.promote_target` and `promote_key_file`; `deploy/daemon/secrets.yaml` lists the key files the daemon may mount. The other rigs stay on Forgejo. The file also lists keys for agentlab, beaver and devops, added ahead of their settings, so those rigs do not publish until their settings name a key.

### A rig on disk

For each rig the town keeps a bare repository, the rig's beads directory and its settings. Agents work in worktrees cut from the bare repository: polecats in sandboxes, crew and birds under `<rig>/crew/<name>`. The rig itself is not a checkout, and no agent works in the rig root. A rig may also hold `mayor/rig`, an older clone that `routes.jsonl` names, and for some rigs `<rig>/.beads` redirects into it. The name is historic: no mayor runs.

```mermaid
flowchart TB
    R["rig/"] --> RG[".repo.git<br/>the shared bare repository"]
    R --> RB[".beads/<br/>config and metadata for bd"]
    R --> RS["settings/<br/>rig settings"]
    RS --> RJ["config.json"]
    R --> RD[".gastown/directives/<br/>role directives for this rig"]
    R --> RC["crew/name/<br/>worktrees for people and birds"]
    R --> RP["polecats/name/<br/>sandbox worktree; the live clone is inside the sandbox"]
```

## The life of a piece of work

This is the path of one bead from "someone had an idea" to "the commit is on GitHub and running".

```mermaid
sequenceDiagram
    autonumber
    actor H as Person or bird
    participant B as Beads (Dolt)
    participant S as Spec dispatcher (daemon)
    participant P as Polecat (sandbox)
    participant F as Forgejo
    participant R as Forgejo runner
    participant O as om (reviewer)
    participant L as Landing worker (daemon)
    participant T as Tier sweep (Jobs)
    participant U as Update patrol (daemon)
    participant G as GitHub

    H->>B: file a shaped bead (goal, constraints, gate, acceptance)
    H->>B: gt spec lint passes
    S->>B: each tick: list ready beads
    S->>S: lint again, check hold, estop, seat free
    S->>P: sling the bead to a free seat (create sandbox)
    P->>B: read the bead, work in a worktree
    P->>F: push branch polecat/name/bead
    P->>B: gt done (rebase, pre-submit check if set, mark ready to land)
    L->>B: pick the next ready bead (P0, earliest submitted, priority, id)
    L->>L: merge the branch into a throwaway worktree of main
    L->>O: review the merge candidate
    O-->>L: verdict (score, findings)
    alt review rejects
        L->>B: write the rejection on the bead, hand it back
    else review approves
        L->>F: push the merge candidate as land/bead
        F->>R: ci workflow on land/**
        R->>R: make gate
        R-->>F: status ci / gate (push)
        alt gate red
            L->>B: write the rejection on the bead, hand it back
        else gate green
            L->>F: status om / review
            L->>F: open PR land/bead to main, merge pinned to the candidate commit
            L->>B: record the landing, close the bead
        end
    end
    F->>R: post-land workflows on main
    R-->>F: post-land statuses
    L->>L: read the post-land verdict (red main raises attention)
    T->>T: tier cycle (shell, integration, race)
    T->>F: publish green/sha12
    T->>G: fast-forward GitHub main (a rig the sweep covers)
    F->>R: images workflow builds daemon, polecat and bd gateway images
    U->>U: roll the cluster to the new image pair
```

### The steps in words

**1. Shape.** A bead is *shaped* when it has these sections: Goal, Constraints, Out of scope, Gate, Size and Acceptance (one to six checkboxes). `gt spec lint` checks the shape and also checks claims the text makes, such as whether the files it names exist. The spec dispatcher only takes beads that pass.

**2. Dispatch.** Each tick the dispatcher looks for ready beads, lints them, and slings the clean ones to a free seat of the right class. It refuses when a dispatch hold file exists or when an emergency stop file exists for the town or the rig. The daemon's red hold ([The daemon](#the-daemon)) and boot gate also stop automatic dispatch. A fixed list of labels keeps a bead off the dispatcher, such as `overseer-only` and `needs-overseer`; the full list is `excludedLabels` in `internal/specdispatch/dispatch.go`. The dispatcher also skips an unshaped bead (lint refuses it), a deferred bead, and every bead while the dispatch hold is set. So a person can hold a bead until it is released. Three more holds apply before a sling. The story-point estimator's answer: an estimate at or over `story_points.split_over_minutes` labels the bead `split` and holds it for a person to split into smaller beads, except a bead that carries both `rework` and `size-ok`, whose work already sits on a branch and whose size was waived. A bead whose spec names a test file that another in-flight bead names waits until that bead closes. And the dispatcher refuses to sling when the pool's total of live seats is full.

**3. Work.** A polecat in a sandbox reads its task, edits files in its worktree, and writes tests. A seat whose directive says `you write code, the gate runs it` builds, lints and tests nothing; any other seat runs the checks its directive names. The task is `TASK.md`. It talks to the town only through git and its bead access ([Bead access](#bead-access)).

**4. `gt done`.** The polecat rebases onto the current `main`, runs the seat's pre-submit command where the rig's settings name one, pushes its branch, and marks the bead ready to land. It does not merge. The polecat's part of the work is finished. The branch push is leased. When origin's tip is not an ancestor of the local head — an earlier dispatch pushed the branch and the seat then rebased or reworked it — `gt done` compares the two change-sets first. The same work rebased, a rework on top of origin's commits, and a rebase whose conflict resolution kept origin's own lines in the files `main` rewrote are pushed over the lease. Origin work absent locally is real divergence: `gt done` refuses, pushes nothing, and prints both tips. It also refuses, before pushing, a branch that adds an executable file (ELF, Mach-O or PE), naming each path, since a later commit that deletes the binary leaves it in the branch history and the branch must be rebuilt from the base with only the source changes.

**5. Landing.** The landing worker takes the first ready bead of its rig in queue order and builds a *merge candidate*: it merges the branch into a throwaway worktree of `main`. The queue puts a P0 first, then the earliest submission, then the lower priority number, then the bead id. om reviews the candidate first (step 6); an approved candidate is pushed as `land/<bead>`, and that is what the gate runs on, so the gate sees exactly what would become `main`, not the polecat's pre-rebase view. The landing is a `--no-ff` merge commit, one per bead on `main`'s first-parent line; it is a squash only when the range still holds auto-save commits. Reviews made ahead and stored are applied before the next bead is chosen, and the ready list is read again after each landing. Before it lands a bead, it waits for that bead's own ahead review of the head it is about to land, and reuses that verdict instead of starting a second om run. Its range checks also refuse a branch that adds an executable file, so a built binary never reaches a review, and a commit message that carries tool attribution. A landing that fails on infrastructure, not on the work, escalates at the first failure and parks the bead until the daemon restarts or someone labels it `gt:landing-retry`.
The candidate push runs with every repository hook off, a push's pre-push included; the header of `.githooks/pre-push` says why the fence does not apply to the worker's own pushes (`land.Lander.openLanding`).

**6. Review.** This happens before the candidate is pushed, so before the gate of step 7: om reads the merge candidate and returns a verdict, and a rejected candidate never reaches the gate. After the gate passes, the landing bot posts that verdict to the candidate commit as the status `om / review`. The merge goes through only for an approval. An approval that carries a major or critical finding, or more than five minor ones, is still refused. A change to a path on the risk list carries a risk-path label. It is never a hold: the landing proceeds, and the item stays in the attention queue until a human has reviewed it. A landing from a `crew/` branch that carries the `gt:overseer-reviewed` label and an `OVERSEER REVIEWED <head>` note for the exact head skips om and records `om skipped (overseer-reviewed)`; `gt land takeover` writes both and refuses any other branch. Before om runs, a head that edits `.om.json` or the context file it names, or changes `.forgejo/` from a branch outside `crew/`, waits for a human.

**7. The gate.** It runs on the pushed candidate, after the review of step 6. The `ci` workflow runs on `land/**` on a clean runner and runs `make gate`: lint and its branch checks, the build, the unit tier with the check for untested new error returns, the integration vet and the red-on-base check. The integration tests and the shell tests are not in it. The gate's status is the required `ci / gate (push)`, one of the two statuses branch protection requires. The other is `om / review`. A red gate is a rejection. Nothing lands on a red candidate.

**8. Merge.** The landing worker opens a pull request from `land/<bead>` to `main` and merges it pinned to the candidate commit, so a push that arrives meanwhile cannot slip in. The merge needs both required statuses green on that commit, `ci / gate (push)` and `om / review`. The worker reads `main`'s tip back. It also keeps the landed head at `refs/landed/<bead>`, in the rig's repository and on origin; the push to origin runs with every git hook off, a tracked `pre-push` included. Before changing any push a landing makes, read the header of `.githooks/pre-push`, which says why the worker's pushes run hook-free. It deletes the bead's stored ahead review, which nothing else removes. It records the landing three ways: a block on the bead, a line in the rig's append-only landings file, and the bead's close. A failed delete is logged and changes nothing else. A record the write cannot finish is finished by a later pass. If the target moved while the gate ran, the worker rebuilds the candidate and retries. A merge refused with a 405 is for a human. The fields the record carries are in [the landing record](design/forgejo-primary-landing.md#the-landing-record).

**9. Rejection.** The landing worker writes a rejection on the bead with the findings. For a polecat's landing the daemon ends the rejected seat's held sandbox and releases its claim. A crew or overseer submission keeps its bead and hears of it from a `rejected:<bead>` attention item. The bead goes back for rework. A bead rejected twice raises a *rejected twice* item in the attention queue. The overseer decides what the seat does next. A landing refused `land.MaxReworkAttempts` times for one kind of reason is escalated instead of reworked again. The overseer takes the bead over. The minor findings of an approved landing become follow-up beads labeled `om-followup`, unless the skip policy drops them. The queue for a note the bead write could not take, the follow-up bundling and the skip policy are in [the rejection record](design/forgejo-primary-landing.md#a-rejection).

**10. Post-land.** After the merge, two workflows run on `main`, `post-land` (the shell tier) and `post-land-integration`, and each posts a status. A green verdict also promotes GitHub `main` for a rig the tier sweep does not cover. The landing worker reads it as the rig's verdict on its own `main`. A red verdict raises a *red main* item in the attention queue, and a red run whose sole landing since the last green commit can have moved what failed is reverted through the landing worker. That revert's commit and its push of `revert/<bead>-<sha>` run with every git hook off, a push's pre-push included, since the pod refuses the tracked pre-push's `bd` call and the hook can never pass there (`land.RevertGit`). A landing whose bookkeeping is deferred stores its revert call to run at the next pass, on the worker's own goroutine.

**11. The tier sweep and the green ref.** The tier sweep runs the slow tiers one cycle an hour by default (`daemon.patrols.tier_sweep.interval`). When one cycle shows every tier green for a commit of a rig named in `daemon.patrols.tier_sweep.image_rigs`, the daemon publishes `green/<sha12>` on Forgejo.

**12. Images and promotion.** The `images` workflow runs on `green/**` and builds the daemon, polecat and bd gateway images at the same commit, then checks that each carries that commit's label, because a daemon and a polecat image from different commits cannot run together. For a rig the sweep covers, promotion happens at the sweep's all-green verdict, beside publishing the green ref, and does not wait for the images; a rig with `promote_via` set is left to `gt promote`. Promotion is a fast-forward push of the green commit to the rig's `main` on GitHub. It is exactly `<commit>:refs/heads/main`: never a force, never another branch or a tag. A failed promotion is recorded and retried by later sweep cycles and green verdicts; it never blocks the landing.

**13. The roll.** A new image pair reaches the cluster through the `gt-update-<sha12>` Job, which the update patrol or an operator starts. The Job records the pair. The daemon starts no roll while another `gt-update` Job is active or main is red or unread, and it does not roll a commit again while that commit's Job exists. It moves the bd gateway, the daemon, the dashboard and `trackerd` in that order, and waits for each rollout. A step that fails puts the previous pair back. A pair whose bd schema level does not match the live database raises an attention item instead of a roll. So does a pair whose level cannot be read. After an ok run the town's values file names the new pair. The mechanics are in [the gt update runbook](guides/gt-update.md#what-the-job-does).

What the Job does not do is change a Deployment's spec: an environment variable, a probe, a mount or a resource. That path is the deployer's, and these are the commands on main that carry it:

- **Drift.** `gt town cluster drift` renders the daemon's Deployment, and the dashboard's, trackerd's and the bd gateway's when the recorded flags name each, from the flags a live render recorded (`gt town cluster render --record-flags`) and the image values file, and each runner's Deployment and ConfigMap from the checked-in control values. It compares the Services, the claims, the ServiceAccount and the tracker backup CronJob beside them, and the static control-cluster set — the admission policies and their bindings, the priority classes, the Roles and bindings, and the reviewed Secret among them — with the documents embedded from `deploy/k8s` at the commit the binary was built from. Each live object is read through kubectl, and every field the render names and the live object carries differently is printed. An image roll is not a difference: container images, the polecat-image and restartedAt annotations, and the fields the API server fills are skipped. The exit status is the answer: 0 for a cluster in step, 1 for a difference, 2 for an input it could not read, since an unread object is never one in step. A difference listed in the drift exceptions file prints as explained and does not set exit 1. Each difference prints one line with a JSON path and a fingerprint of each side, never a value, because a spec can hold a secret; a Secret is never read and prints one line saying it is not compared, since the cluster fills its data.
- **The drift patrol.** Off until `daemon.patrols.cluster_drift.enabled` is set, it runs `gt town cluster drift` as a bounded child of the daemon's own binary (`wireClusterDriftCompare` in `internal/daemon/daemon.go`, `internal/daemon/cluster_drift_compare.go`) once per 15 minutes and retries nothing. An answer with a difference raises `cluster.drift`; a read that failed raises `cluster.drift_unreadable`, and a failed read keeps the last readable difference rather than clearing it; a clean answer raises neither and clears both. Inside the 3 minutes after the daemon starts it holds the previous heartbeat's items, so a roll raises nothing new.
- **Plan.** `gt town cluster plan` renders the desired set, the static set included, from the flags the last live render recorded into an empty `--out`, reads the cluster with get only, and sends each file as a server-side dry run; nothing is applied. It prints the short form of the plan's id and writes `plan.json` with the full id, each file's phase and SHA-256, the dry run's output, and the revision the cluster holds for each Deployment and StatefulSet. Phase P holds the static set except the Secret and the ServiceAccounts and every admission, RBAC, priority class and Namespace document the render writes itself, each compared with its live object the way a static object is, when a document other than the Secret or a ServiceAccount differs; phase W holds the workloads and the static ServiceAccounts in the render's namespace, which the apply certificate writes; a rendered Secret or Pod, and a static ServiceAccount outside the render's namespace, are left out of `plan.json`, the id, the phase counts and the dry runs, and printed as not planned and applied by hand; phase P takes `--policy-kubeconfig` and phase W `--apply-kubeconfig`, and a phase with files and no kubeconfig flag is refused. A plan whose only differences are image digests and the `gastown.dev/polecat-image` annotation is refused, naming the gt-update Job that owns an image roll, unless the server-side dry run reports a listed file that is not a Deployment created: a plan that creates an object is not refused as an image roll.
- **Apply.** `gt town cluster apply` checks that the approval record authorizes this plan id, for this cluster, inside its window, re-reads the Deployments, then applies phase P before phase W, the bd gateway ahead of the daemon, the dashboard and trackerd, and waits for each Deployment's rollout and Available condition before the next object. Phase W refuses, on every cluster, the admission policies and their bindings (validating and mutating), and the ClusterRoles and ClusterRoleBindings; it refuses a Role or RoleBinding on every cluster but gt-sbx. Which cluster applies is the plan record's, never a flag's, and an empty one is judged as the control cluster. Before the first apply it prints a `kubectl rollout undo` line for every Deployment it writes, with the revision `plan.json` records, and never runs one; a Deployment with no recorded revision refuses with nothing applied.
- **The ledger.** Whatever the outcome, an apply appends one line to `apply-ledger.jsonl`, beside the approval record for a run by hand and in the deployer's `--state` directory for a deployer apply (the broker owns the approvals directory): the time, the plan, the objects in apply order, and the result — `applied`, `refused` or `partial`. A ledger line that cannot be written fails the run rather than being dropped.
- **Policies, RBAC and Secrets.** The admission policies and their bindings, the priority classes, and the Roles and bindings beside them reach the cluster through plan's phase P, which carries the static set when one of its documents differs; apply sends phase P under `--policy-kubeconfig` only after the approval, and none of them is applied by hand. Neither plan nor apply ever applies a Secret: Secrets stay operator-created, the render prints, for each Secret a Deployment mounts, the kubectl line that creates it from the operator's own file (a note in place of a line for the bd gateway's token Secrets), plan compares only the fields a Secret document declares and never its data, and apply refuses a plan file that holds one, in either phase.
- **The roll.** `gt town cluster roll` is the attended path for the daemon namespace's render: it applies the claims, the ServiceAccount and the Services, then the bd gateway, the daemon, the dashboard and trackerd, waiting for each Deployment's rollout and Available condition, prints the same undo lines from the revisions the live cluster records, and refuses a render that holds a static document or a Secret before it takes the landing hold. It compares only the Deployments, so a Service or claim change alone is applied only beside a Deployment that differs, and a cluster whose Deployments already match is not restarted. A dry run outside a pod runs true in the daemon pod and says whether a real roll can take the landing hold.
- **Rollback.** `gt town cluster rollback --plan <dir> --kubeconfig <file>` returns a plan's Deployments to their recorded revisions.

### Human gates inside the path

The path is automatic except at these places:

- a person shapes or approves what enters it (see Dispatch for what keeps a bead off the dispatcher);
- a landing that touches a risk path is reviewed by a human afterwards, through the attention queue;
- a head that changes `.om.json`, the context file it names or, from a branch outside `crew/`, `.forgejo/` waits for a human before om runs;
- changing a CI workflow file is a human act (see [The security model](#the-security-model));
- a change to a Deployment's spec is a person's step (an image roll is the update patrol's).

## Attention: how the town asks for a human

The town has far more signals than a person can read. The *attention queue* turns them into one list.

```mermaid
flowchart LR
    subgraph COLLECT["Collectors (each heartbeat)"]
        C1["landing stuck,<br/>red main,<br/>rejected twice"]
        C2["polecat stalls,<br/>queue stuck,<br/>direct push,<br/>sandbox pods the scheduler cannot place"]
        C3["tier sweep red,<br/>host disk and memory,<br/>slow database"]
        C4["overseer silent,<br/>dispatch idle,<br/>questions,<br/>stale holds"]
        C5["escalations<br/>filed by agents"]
        C6["a green commit's image pair<br/>ready to roll"]
    end
    COLLECT --> REC["Reconcile<br/>keep first_seen,<br/>drop what cleared"]
    REC --> Q[("Attention queue")]
    Q --> DASH["Dashboard pane"]
    Q --> OVS["Overseer check"]
    ESC["An escalation<br/>as it is filed"] -.->|"at filing, any owner"| NOTIFY["Email, if the route has an<br/>email action and contacts are set"]
```

- **Derived, not logged.** Every heartbeat each collector returns the items whose condition is true now. The reconcile step keeps the first time an item was seen, drops items nothing returned any more, and records each change. A condition that stops being true clears by itself.
- **Acknowledgement.** A person or the overseer acknowledges an item with a disposition (what was done). An acknowledged item stays in the state but `gt attention` hides it, unless `--all` is given, until the condition clears.
- **Escalations.** Any agent can run `gt escalate` with a severity. Every escalation files a bead. What a route sends is set in the escalation settings; by default the high and critical routes carry an `email:` action and the low and medium routes do not; the default critical route also carries `sms:human`, which sends only when an SMS contact and webhook are set and the escalation is the human's own. At filing, an `email:` action on the route runs whoever owns the escalation, and sends only when the email contacts are set; the `exec:`, `sms:` and `slack` actions run only for one filed by the human's own session. One filed by an agent or the daemon that is still open after `escalation.unhandled_after` (30 minutes by default) also gets one push through the configured notify command, when one is set. There is no mayor to route them; the overseer and operator sessions triage the beads.
- **Questions.** An agent that needs a decision from the operator files a question item rather than a chat message, so the question survives the session that asked it.
- **The overseer beat.** The overseer's heartbeat command reads the list of unacknowledged items and refuses to run when it cannot read the acknowledgements, rather than guess. A working beat is also refused while any attention item is unacknowledged or any escalation is open, and, once none are, while the town is stalled: no polecat seat is running and the ready backlog is not empty.

## The security model

The town runs agents that write and run code, so it assumes an agent can be wrong or compromised and limits what any one agent can do.

```mermaid
flowchart TB
    subgraph AGENT["Agent trust domain"]
        POL["Polecat<br/>sandbox, deny-by-default network"]
        BIRD["Bird or crew<br/>Mac user session"]
    end
    subgraph TOWN["Town services"]
        BOT["Bot identities<br/>landing, viewer, polecat, registry"]
        HOOK["Forgejo pre-receive hook<br/>protects workflow files"]
        PROT["Branch protection<br/>ci / gate (push) and om / review,<br/>pinned merge"]
    end
    subgraph HUMAN["Human-only"]
        WF["Change a CI workflow"]
        TAG["Release and teardown tags"]
        ADMIN["Forgejo admin and cloud admin"]
    end
    POL -->|"limited token"| BOT
    BIRD --> BOT
    BOT --> PROT
    BOT -->|"posts om / review"| PROT
    BOT -. "blocked" .-> WF
    HOOK --> WF
    BIRD -. "no access" .-> ADMIN
```

**Sandboxes.** A polecat runs in a pod whose policy denies everything by default. Its network reaches only the named Services (Forgejo, the tracker, the control-plane host), the model provider attached to its seat and, read only, the Go module proxy and checksum database and `storage.googleapis.com`, the npm registry and Google Fonts. A seat's result leaves as an outbox: the seat writes `result.json` and `notes.md`. The host validates the outbox and applies it to the bead when the seat ends. An escalation in the outbox is applied sooner, while the seat still runs.

**Bot identities.** Each automated actor has its own Forgejo account with the narrowest token that works: the landing bot pushes `land/**` and merges; polecats push work branches; a viewer reads; a registry bot pushes images (the hourly `gt-registry-prune` CronJob removes old tags with a separate delete token). The daemon holds the bot tokens and the per-rig GitHub deploy keys as Secrets, and agents never see a raw secret in their prompts or files.

**The workflow-protect hook.** Forgejo's branch rules do not cover a new branch that adds a workflow file, so the town installs a pre-receive hook in Forgejo to protect them. The hook refuses any change to a workflow file except the human's, a landing bot's carry of a reviewed change onto `main`, a polecat account's push to its `polecat/` and `land/` refs (the landing worker then refuses a `.forgejo/` change from a branch outside `crew/`) and the green ref publisher. [The Forgejo landing design](design/forgejo-primary-landing.md#what-protects-the-workflow-files) has the hook's name, the lists it reads and the paths it refuses.

**Branch protection.** `main` accepts a change only through a pull request from `land/<bead>` with both required statuses green, `ci / gate (push)` and `om / review`. The merge is pinned to the candidate commit. An agent's direct push to `main` is detected and raises a *direct push* item.

**Guards against silent failure.** Safety checks return one of three answers: pass, fail or unknown. A check that could not read its input never reports pass. This rule closes the old class of defects where "could not check" looked the same as "checked and fine".

**Stop switches.** The *dispatch hold* file stops new work from being handed out. The *landing hold* file, `landing.hold` at the town root, stops new landing passes while polecats keep working and submitting: the pass in flight finishes. The daemon reads it each heartbeat, and its first line is the reason the health line and the Landings pane show as `landings paused`. A file that exists but cannot be read holds. The scheduled maintenance gc takes its own in-process landing hold once a database is due: new landing passes do not start from the moment it is taken, the passes in flight finish (its wait for them is bounded at 15 minutes, `maintenanceGCHoldBound`, and a pass that outlasts it defers the gc to a later tick), and the hold lasts through the Dolt lock wait, the quiet guard and each database's gc run and is released on every exit, including a deferral; it is not a file and `landing.hold` does not show it. The *ESTOP* files stop dispatch and restarts for the whole town or for one rig. Neither signals a running session. The overseer owns the dispatch hold and the landing hold, and the operator alone owns the ESTOP files. A roll takes the landing hold for the length of its apply: `gt town runner roll` and `gt town cluster roll` each release it on every exit, a failed step and a signal included. The daemon also holds dispatch by itself, by the red hold and the boot gate, and takes its own landing holds for an upgrade restart, an om rebuild and a shutdown drain.

**What humans do by hand.** Some acts are reserved for a person on purpose: changing a CI workflow file, pushing release and teardown tags, holding and rotating the Forgejo admin and cloud admin credentials, copying the reviewed `images` workflow into place, and applying new cluster manifests. Some of these run through the *auth broker*, `gt-approve`, one named rule per run. An agent never holds the admin credential. A workflow change reaches `main` when the human pushes a branch under their own account and the overseer lands it. A direct push to `main` is refused for every account. [The Forgejo landing design](design/forgejo-primary-landing.md#operator-only-acts) has the broker's mechanics and the rules in use.

**What stays in the daemon pod.** The registry write token has left the pod: the registry bot's token is not mounted there, so the pod cannot write the registry's packages. The pod still holds the landing bot's token and the promote keys, because the daemon is the landing worker and promotes by those keys. That trust stays until the landing worker is split out of the daemon. The registry token is kept out because one compromise of the daemon pod must not be enough to roll images of the attacker's choosing. The pod creates the update Jobs and can write `images.yaml`, so the registry write token stays out of it. The hourly `gt-registry-prune` CronJob prunes old tags with its own delete token, which the daemon pod does not mount.

## Future work

These are stated plans and open questions, not running systems.

- **What the gt-cloud deployer becomes.** The deployer is still a Colima profile on the Mac with its own macOS account and launchd jobs, while the rest of the town now runs in the control cluster. What it becomes is undecided: its own Kubernetes cluster, an isolated namespace in the control cluster with its credentials kept apart, or a cloud-side runner. The answer decides where the release bot and the per-app deploy runners live. Nobody owns the decision and no plan exists; it is made when the Kubernetes-era work starts.
- **Retiring `<rig>/mayor/rig`.** Each rig used to keep a working clone under `mayor/rig` that held its beads directory, directives and plugin source. These are moving to the bare repository, `<rig>/.beads`, `<town>/directives` and a build checkout under `.runtime/`. Until the work is complete a rig may still hold the old directory. An agent never fetches or commits in it and works in its own crew clone instead.

- **Rolling Deployment specs.** The update Job moves images but not Deployment specs. Recording the render flags and reporting drift are built (see [The life of a piece of work](#the-life-of-a-piece-of-work)); letting the Job apply a render is not, and no bead carries it.

Dolt, the Postgres databases and the retrieval models run on the Mac today: Dolt as the `gt-dolt` container of the Compose project in `deploy/data/docker-compose.yml`, and the daemon pod reaches the host's Ollama (`deploy/k8s/daemon/daemon.go`). Open question, not a plan: when the town moves to the cloud, where they live is undecided (deferred bead `claude-q3f.12`, in the town's `claude-beads` rig). The deploy values already separate a `cloud` environment from the local one (`deploy/k8s/values/cloud`), so the manifests name an environment in one place.

## Reading the live town

Facts that change are read, not written down.

| Question | Where to read it |
|---|---|
| Which rigs exist and their sessions | `gt rig list` |
| How many polecats may run, and of which kind | `polecat_pool` in `settings/config.json` |
| Is dispatch held or stopped | `seat-refill.hold`, `ESTOP` and `ESTOP.<rig>` in the pod's town root, which is the town-state claim (presence is the signal): the dashboard's header chip shows the dispatch hold, and `gt estop status` reports an ESTOP. A copy in the Mac town directory has no effect on the pod |
| Are new landing passes paused | `landing.hold` in the pod's town root, which is the town-state claim (presence is the signal): the health line and the Landings pane show `landings paused` and the file's first line. A copy in the Mac town directory has no effect on the pod |
| What the daemon runs in the cluster | `kubectl --kubeconfig <kubeconfig of the read-only identity> --context gt-bird-read -n gt get deploy,pvc` (the `bird-read` Role holds get and list on those kinds and has no Secrets) |
| The sandboxes in use | `kubectl --kubeconfig <town>/.runtime/sbx-k8s/kubeconfig -n openshell get pods` |
| What needs a human | the dashboard's Attention pane, or `gt attention` |
| Is the town healthy | `gt doctor` |
| Which image the pod runs | the daemon Deployment's image (`kubectl --kubeconfig <kubeconfig of the read-only identity> --context gt-bird-read -n gt get deploy daemon -o jsonpath='{.spec.template.spec.containers[?(@.name=="daemon")].image}'`) or `gt version`; the recorded pair is `deploy/values/images.yaml` in the town's gastown rig, which the roll writes and the repository does not carry |
| Is a roll due | the *deploy-pair-ready* item in `gt attention`, and the `update:` lines in the daemon log |
| What a bead says | `bd show <id>` from the rig that owns its prefix |

## Terms

- **Bead.** A tracked unit of work in the Dolt database, read and written with `bd`.
- **bd gateway.** The service that runs `bd` calls for callers over HTTP, checking each call's token class and verb.
- **gt-wrap.** The Mac's wrapper for `gt`, `bd`, `om` and `hm` (`cmd/gt-wrap`). It runs each call in the daemon pod with `kubectl exec`, except the calls its config runs natively.
- **Shaped bead.** A bead with the sections that let an agent build it alone.
- **Rig.** A project the town works on, with its own bare repository and beads database.
- **Polecat.** An agent that builds one bead in a sandbox and ends with `gt done`.
- **Seat.** A slot a polecat runs in. A seat class fixes the model, the sandbox profile and the cap.
- **Overseer.** The Claude session that runs the town day to day.
- **Bird.** A long-lived named Claude session with a handoff bead.
- **Landing.** The daemon's merge of finished work onto `main`.
- **Merge candidate.** The merged tree pushed as `land/<bead>` for the gate to judge.
- **Landing hold.** The `landing.hold` file at the town root. While it exists, no new landing pass starts, and the pass in flight finishes.
- **Gate.** The fast test, integration-vet and lint run (`make gate`) that every candidate must pass.
- **Tier sweep.** The run of the slow test tiers, one cycle an hour by default. `daemon.patrols.tier_sweep.interval` sets another interval.
- **Green ref.** The `green/<sha12>` branch published when a whole sweep cycle is green.
- **Promotion.** The fast-forward push of a green commit to GitHub.
- **Deploy pair.** The daemon and polecat image digests built from one green commit, plus the bd gateway's digest when one was built. `deploy/values/images.yaml` in the town's gastown rig records them (the repository does not carry the file). An ok roll also writes `deploy/daemon/secrets.yaml` into that checkout, read from the commit the pair pins, so the drift compare reads the manifest those images were built with.
- **Roll.** The move of the cluster to a deploy pair. The `gt-update-<sha12>` Job moves the bd gateway, the daemon, the dashboard and `trackerd` in that order. `gt town cluster roll` and `gt town runner roll` are the attended commands for the daemon namespace and the gate runner.
- **Attention queue.** The derived list of conditions that need a human.
- **Hold and ESTOP.** The files that stop dispatch. Owned by the overseer (hold) and the operator (ESTOP). The daemon's red hold also stops automatic dispatch by itself.
