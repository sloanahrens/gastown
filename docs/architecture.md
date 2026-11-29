# Gas Town architecture

Gas Town is a system that builds software with a crew of AI agents and a small set of programs that keep them in line. A person writes down work. Agents do it. Programs check it, merge it and publish it. A person watches a few screens and is called in only when a machine cannot decide.

This page explains every moving part as it runs today and how one piece of work travels from an idea to a published commit. It is written for a reader who has never seen the town. Each section starts with a picture and then explains it.

Numbers that change (how many agents may run at once, which versions are installed, how many rigs exist) are not written here. Each place that needs one says where to read it live. See [Reading the live town](#reading-the-live-town).

## Contents

1. [The idea in one page](#the-idea-in-one-page)
2. [The machines](#the-machines)
3. [The control plane](#the-control-plane)
4. [The data plane](#the-data-plane)
5. [The agents](#the-agents)
6. [Rigs and repositories](#rigs-and-repositories)
7. [The life of a piece of work](#the-life-of-a-piece-of-work)
8. [Attention: how the town asks for a human](#attention-how-the-town-asks-for-a-human)
9. [The security model](#the-security-model)
10. [Future work](#future-work)
11. [Reading the live town](#reading-the-live-town)
12. [Terms](#terms)

## The idea in one page

Four ideas carry the whole design.

1. **Work is a bead.** A bead is a record in a database: a title, a description, a state, links to other beads. Every task, bug, review finding and escalation is a bead. Agents read and write beads with the `bd` command, never by editing files.
2. **A shaped bead can be built by a stranger.** A bead that has a goal, constraints, a gate command and a short list of acceptance boxes can be handed to an agent that knows nothing else. A program (`gt spec lint`) checks the shape. Only shaped beads are handed out automatically.
3. **Nothing reaches `main` except through the landing path.** An agent finishes with `gt done`. The daemon, not the agent, merges the work: it builds a candidate, runs the gate on a clean machine, has a reviewer program read it, and only then merges. An agent never pushes to `main`.
4. **The town watches itself.** A set of patrols and checks turn "something is wrong" into an item in one queue, the attention queue. A person looks at that queue instead of at logs.

```mermaid
flowchart LR
    P["Person<br/>writes and shapes work"] --> B[("Beads<br/>the work database")]
    B --> D["Daemon<br/>hands work to agents"]
    D --> A["Polecats<br/>agents in sandboxes"]
    A -->|"gt done"| L["Landing worker<br/>gate, review, merge"]
    L --> M["main on Forgejo"]
    M -->|"green commit only"| G["GitHub<br/>after a green sweep"]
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
        LAUNCHD["launchd jobs<br/>com.gastown.colima-vms,<br/>com.gastown.forward-bd-gateway,<br/>com.gastown.forward-trackerd,<br/>com.gastown.openshell-gateway (retired),<br/>stats and spend watchers"]
        TUN["Colima SSH forwarding<br/>port 3000 to Forgejo"]
        RET["hm retrieval models<br/>embedder and reranker<br/>(ollama, llama-server)"]

        subgraph DD["Docker Desktop containers"]
            DOLT[("gt-dolt<br/>Dolt SQL server :3307")]
            BD["gt-bd<br/>bd gateway at 127.0.0.1:7440"]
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
    end

    CLOUD["Colima profile cloud<br/>owned by the gt-cloud macOS user<br/>patrol and release bot"]

    SESS -->|"through gt-wrap"| BD
    NSGT -->|"through gt-wrap"| BD
    BD --> DOLT
    NSFJ --> FPG
    POLE -->|"host alias"| DOLT
    POLE -->|"host alias :3000"| TUN
    TUN --> NSFJ
    GW --> POLE
    NSGT -->|"creates sandboxes"| GW
    CLOUD -.->|"deploys apps to cloud"| EXT["Cloud provider"]
```

What each machine does:

- **The Mac.** It hosts the human-facing sessions (the overseer, the birds and any crew session) and the launchd jobs that start the virtual machines at login. Port 3000 on the Mac is Colima's SSH port forward, which publishes Forgejo from the `gt-control` VM. It is not a town relay. The Mac's own tools reach Forgejo at `127.0.0.1:3000`, and a sandbox reaches it through the `forgejo` name its cluster points at the Mac. A launchd job, `com.gastown.dolt-stats`, installed by hand as [the dolt container guide](guides/dolt-container.md#recording-gt-dolts-memory-and-cpu) says, records gt-dolt's memory and CPU once a minute.
- **Docker Desktop.** Four database containers live here because they must survive everything else. `gt-dolt` is the Dolt server that holds every bead. `forgejo-db-1` is the Postgres that holds Forgejo's data. `hm-postgres` is the Postgres with the pgvector extension that holds history-man's index. `tracker-tracker-db-1` is the Postgres for the tracker, defined in `deploy/tracker/docker-compose.yml`. The bd gateway `gt-bd` is not a database but a front for `bd`; it is defined beside `gt-dolt` in the compose unit `deploy/data/docker-compose.yml` (project `gt-data`), and its image is named by the `BD_IMAGE` digest reference, never a tag.
- **The Dolt compose unit.** `gt dolt start`, `stop` and `status` with `--compose-unit` operate that unit, and it bind-mounts host paths into its containers: the Dolt data and backup directories, the Dolt config file and the gateway token directory. Before changing the compose file or any of those mounts, read [the compose unit](design/bd-container.md#the-compose-unit) in the bd container design.
- **Colima VM `gt-control`.** A single-node k3s cluster, the *control cluster*. It runs the daemon, the dashboard, Forgejo and its runner, and the tier sweep Jobs. Section [The control plane](#the-control-plane) covers it.
- **Colima VM `gt-sbx`.** A three-node kind cluster, the *sandbox cluster*. The OpenShell gateway lives here and creates one pod per running polecat. The gateway and the agent-sandbox controller run Guaranteed (requests equal limits), so the kubelet evicts them last under memory pressure; [the sandbox cluster design](design/k8s-sandboxes.md) has the sizes. `up.sh` raises the VM's `fs.inotify.max_user_instances` to 1024 on every run: a rebuilt VM starts at the kernel's 128, which containerd's OOM watches exhaust, and a seat's OOM kill then has no exit code (gt-sr6ubn). On a cluster with a deployed openshell release a rerun of `up.sh` leaves the priority classes, the agent-sandbox manifest with its patches, the gateway NodePort and the control-plane Services to the deployer (`gt town cluster apply --cluster gt-sbx`); it applies the priority classes and the agent-sandbox manifest only on a first install, and the NodePort and control-plane Services only while the install is unfinished (no deployed release, or no `gt-bootstrap` marker). `up.sh --register-town` also creates the gateway's providers (`cmd/openshell-providers`) on every `--register-town` run, leaving an existing provider alone. A sandbox can reach only what its policy allows.
- **VM DNS repair.** A Mac reboot can leave a Colima VM's resolver pointing at an address that no longer answers. `internal/vmstart` reads `/etc/resolv.conf` and a bounded lookup, and when the lookup fails it backs the file up, points it at the Lima gateway `192.168.5.2`, and restarts what reads the resolver once at start-up: `coredns` in the `kube-system` namespace on `gt-control`, and the kind node containers on `gt-sbx`.
- **The retrieval models.** history-man's embedder and reranker run on the Mac through ollama and llama-server. By the operator's rule they stay local, like Dolt and the Postgres databases.
- **The gt-cloud deployer.** A separate Colima profile, `cloud`, owned by its own macOS user, `gt-cloud`, and started by the launchd job `local.gt-cloud.colima`. Two more launchd jobs run as that user on a schedule: `local.gt-cloud.patrol`, which writes a report and a heartbeat under the shared gt-cloud reports directory, and `local.gt-cloud.releasebot`, the release bot. A third job, the cloud query runner `local.gt-cloud.cloudquery`, starts when a request file lands in the shared queries directory and writes its answer under the shared reports directory: it is how the town reads cloud state without holding a cloud key. It holds the cloud-side keys and is kept apart from the rest on purpose. See [Future work](#future-work).

## The control plane

The control plane is what decides, schedules and merges. It runs as ordinary Kubernetes workloads in the control cluster.

```mermaid
flowchart TB
    subgraph GT["namespace gt"]
        DAEMON["Deployment: daemon<br/>1 replica, strategy Recreate"]
        SOCAT["two socat relays<br/>(registry, OpenShell gateway)"]
        DASH["Deployment: dashboard<br/>same image, read-only page"]
        BDG["Deployment: bd-gateway<br/>serves bd calls over HTTP"]
        UPD["Job: update<br/>rolls the images, started by the daemon"]
        TS[("PVC town-state<br/>the one copy of the town")]
        LW[("PVC landing-work<br/>scratch for landings")]
        DB[("PVC dolt-backup")]
        SECRETS["Secrets<br/>one per credential file"]
    end

    subgraph FJ["namespace forgejo"]
        FORGEJO["Deployment: forgejo<br/>git, PRs, Actions, registry"]
        RUNNER["Deployment: forgejo-runner<br/>with a docker-in-docker sidecar"]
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
    DAEMON -->|"creates"| JOBS
    JOBS -->|"report a summary line"| DAEMON
```

### The daemon

The daemon is one long-running program. It does not think about code. It keeps the town moving by running a fixed set of jobs on timers, called ticks or patrols. A set of patrols and checks turn what goes wrong into an item in the attention queue. The dog steps are daemon jobs; the dog role is retired.

| Job | What it does | On by default | Settings key |
|-----|--------------|---------------|--------------|
| Spec dispatch | Lints ready beads with the spec dispatcher and hands the clean ones to free seats, on a tick of 60 seconds (`daemon.patrols.spec_dispatch.interval`). | On | `daemon.patrols.spec_dispatch.enabled` |
| Spec split | Splits at most two beads labelled `split` on each tick, with the apply that `gt spec split --apply` runs. | Off | `daemon.patrols.spec_split.enabled` |
| Landing worker (`landing_worker`) | Lands beads labelled `gt:ready-to-land`, one at a time in each rig, on a tick of 60 seconds (`daemon.patrols.landing_worker.interval`). | Off | `daemon.patrols.landing_worker.enabled` |
| Overrun guard | Nudges a seat once 12 minutes after the sling (`daemon.patrols.overrun_guard.nudge_after`) and stops it after 20 minutes (`daemon.patrols.overrun_guard.stop_after`), checked every minute (`daemon.patrols.overrun_guard.interval`). | Off | `daemon.patrols.overrun_guard.enabled` |
| Seat checks (`polecat-health`) | Reads each seat's session every few minutes and raises `seat-unreachable:<rig>/<name>` for a hooked seat whose session cannot be read for five minutes (`seatUnreachableAfter` in `internal/daemon/seat_unreachable.go`). | On | None: it runs unless the town is ESTOP |
| Scheduled maintenance (`scheduled_maintenance`) | Runs the nightly Dolt backup and other housekeeping in a window that opens at 03:00 (`daemon.patrols.scheduled_maintenance.window`). | On | `daemon.patrols.scheduled_maintenance.enabled` |
| Tier sweeps (`tier_sweep`) | Runs the shell, integration and race tiers on origin/main, which `make gate` does not run, once an hour (`daemon.patrols.tier_sweep.interval`). | Off | `daemon.patrols.tier_sweep.enabled` |
| Update (`update`) | Decides when `gt update` is due, and in a pod starts the roll as a Kubernetes Job inside the window that opens at 03:00 (`daemon.patrols.update.window`). | Off | `daemon.patrols.update.enabled` |
| Cloud check (`cloud_check`) | Runs the `cloudcheck` binary every 10 minutes (`daemon.patrols.cloud_check.interval`) and writes the status file the dashboard's Cloud pane reads. | Off | `daemon.patrols.cloud_check.enabled` |
| Sandbox sampler (`sandbox_sampler`) | Appends one metrics row per live sandbox seat every 60 seconds (`daemon.patrols.sandbox_sampler.interval`). | Off | `daemon.patrols.sandbox_sampler.enabled` |
| Outbox poll (`outbox_poll`) | Reads each running sandbox seat's outbox every 10 minutes (`defaultOutboxPollInterval` in `internal/daemon/outbox_poll.go`) and files the escalations it finds. | Off | `daemon.patrols.outbox_poll.enabled` |
| Image pins (`image_pins`) | Files one refresh bead when a pinned image's source trails its tip, on a tick of 30 minutes (`daemon.patrols.image_pins.interval`). | Off | `daemon.patrols.image_pins.enabled` |
| Image pin layers (`image_pin_layers`) | Checks every digest-pinned image's layers against its registry once a day. | Off | `daemon.patrols.image_pin_layers.enabled` |
| DeepSeek balance (`deepseek_balance`) | Reads the DeepSeek account balance every 10 minutes (`daemon.patrols.deepseek_balance.interval`) and files its balance alerts. | Off | `daemon.patrols.deepseek_balance.enabled` |
| om-lessons (`om_lessons`) | Files draft directive-edit beads from a week of om review records, once a week (`daemon.patrols.om_lessons.interval`, 168 hours). | Off | `daemon.patrols.om_lessons.enabled` |
| Rework numbers (`rework_numbers`) | Writes the rework program's weekly numbers document. | Off | `daemon.patrols.rework_numbers.enabled` |
| Workspace reconcile (`workspace_reconcile`) | Pushes the town's workspace to the bd gateway when `BD_GATEWAY_URL` names one, every 5 minutes (`daemon.patrols.workspace_reconcile.interval`). | On | `daemon.patrols.workspace_reconcile.enabled` |
| Wisp reaper (`wisp_reaper`) | Closes wisps older than 24 hours (`daemon.patrols.wisp_reaper.max_age`), deletes closed wisps older than 7 days (`daemon.patrols.wisp_reaper.delete_age`) and auto-closes issues untouched for 30 days (`daemon.patrols.wisp_reaper.stale_issue_age`), on an hourly tick (`daemon.patrols.wisp_reaper.interval`). | On | `daemon.patrols.wisp_reaper.enabled` |
| Doctor dog (`doctor_dog`) | Checks the production databases for latency, connections, orphan databases and a stale nightly backup, and reports its advice, every 5 minutes (`daemon.patrols.doctor_dog.interval`). | On | `daemon.patrols.doctor_dog.enabled` |
| Compactor dog (`compactor_dog`) | Escalates once a database's commit count reaches 2000 (`daemon.patrols.compactor_dog.threshold`) on a tick of 24 hours (`daemon.patrols.compactor_dog.interval`), and does not compact. | On | `daemon.patrols.compactor_dog.enabled` |
| Checkpoint dog (`checkpoint_dog`) | Auto-commits dirty polecat worktrees every 10 minutes (`daemon.patrols.checkpoint_dog.interval`). | On | `daemon.patrols.checkpoint_dog.enabled` |
| hm sync (`hm_sync`) | Runs `hm sync` every 30 minutes (`daemon.patrols.hm_sync.interval`) so history-man's index stays current. | Off | `daemon.patrols.hm_sync.enabled` |
| CI engine prune (`disk_maintenance`) | Removes unused images, stopped containers, anonymous volumes and build cache from the CI runner's Docker engine, once an hour (`daemon.patrols.disk_maintenance.ci_engine_prune_interval`). | Off | `daemon.patrols.disk_maintenance.enabled`; the other `ci_engine_*` keys tune it |
| Jev readers (`jev_*`) | Nineteen readers ask Jev a question about the town and log what it answers: `jev_dedupe`, `jev_attention`, `jev_landing`, `jev_submission`, `jev_drift`, `jev_testsel`, `jev_failcause`, `jev_targets`, `jev_dispatch`, `jev_conflict`, `jev_progress`, `jev_stale`, `jev_notes`, `jev_scorecard`, `jev_logtriage`, `jev_rework`, `jev_omclass`, `jev_thrash` and `jev_rules`. | Off | `daemon.patrols.jev_<name>.enabled` |

The table leaves out the detail that does not fit a row. These notes keep it, one job each.

- **Landing worker.** Each rig lands one bead at a time. Rigs land in parallel.
- **Spec split.** A tick reads each known rig's open, unassigned beads that carry the label, and splits at most two of them (`specSplitMaxPerTick` in `internal/daemon/spec_split_step.go`). It skips a bead that wears a rework label or a hold. It runs on its own goroutine, one tick at a time, so an apply's estimate and lint never hold the heartbeat. A refused apply is logged with its reason, and its bead stays open (`internal/daemon/spec_split_step.go`).
- **Overrun guard.** It marks a seat past `daemon.patrols.overrun_guard.nudge_after` as nudged. It queues the progress battery's pass. Only the stop acts. The guard sends the seat no message. A sandbox seat's clone is inside its sandbox. The stop first commits uncommitted work as a work-in-progress commit. It pushes the branch through the sandbox's git. Then it removes the sandbox. It hands the bead back labelled `needs-split`. If the sandbox is gone and origin holds the branch, the stop proceeds. If origin does not hold it, the stop logs a warning that names the seat and the branch. It raises an attention item. It hands the bead back. If origin cannot be read, the stop keeps the bead and retries up to a bound. Then it hands it back with a high-severity item (`internal/daemon/overrun_guard_stop.go`; the design is `docs/plans/2026-11-14-overrun-sandbox-save-design.md`).
- **Seat checks.** The `seat-unreachable` item names its bead and its last error. A seat with no hooked bead raises nothing. One good read clears the item (`internal/daemon/seat_unreachable_patrol.go`).
- **Tier sweeps.** The sweep covers the rigs in `daemon.patrols.tier_sweep.rigs`, which defaults to `gastown`. A pending upgrade restart defers the next sweep. The deferral ends once the last sweep is older than `daemon.patrols.tier_sweep.restart_stale_after`, which defaults to 90 minutes. Past that bound the sweep runs. The restart then waits for it (`internal/daemon/tier_sweep.go`).
- **Update.** `daemon.patrols.update.min_interval` is 3 hours by default. `daemon.patrols.update.max_runtime` is 2 hours by default. The long detail is in [the update guide](guides/gt-update.md).
- **Cloud check.** Its service-account key file defaults to the path the daemon pod mounts it at (`daemon.patrols.cloud_check.key_file`). A run without its key does nothing.
- **Sandbox sampler.** It is opt-in because each tick pays one exec per live seat through the gateway. A shorter interval is raised to 5 seconds (`minSandboxSamplerInterval` in `internal/daemon/sandbox_sampler.go`). A tick that cannot read the seats writes nothing and logs one line. A tick that reaches its own bound first does the same. A failed tick therefore never reads as a cluster with no seat.
- **Outbox poll.** The `outbox_poll` patrol gives a running sandbox seat's escalation request a second route to the host, rather than waiting for the seat-end copy-out. Each escalation it reads goes to the filing seam (`outboxPollFiling` in `internal/daemon/outbox_poll.go`), with the same validation and escalation path the seat-end copy-out uses. It is opt-in and off by default, turned on only by `daemon.patrols.outbox_poll.enabled`, because each tick reads every running seat. The interval has no settings key. A tick reads each running seat's `result.json` and `notes.md` through the same in-sandbox exec the seat-end copy-out uses. A tick caps each file's bytes inside that read. A seat whose outbox cannot be read is logged and skipped. A failure on one seat does not stop the others. The content hash of each request it filed is kept under `.runtime/outbox-poll/`, so a restarted daemon does not file the same request again.
- **Image pins.** It is opt-in because each tick reads four source tips over the network. `daemon.patrols.image_pins.interval` is no shorter than a minute. The tick reads the pins file from the gt build checkout. It asks each pin's source over `git ls-remote` and the town's Forgejo how far it trails. It writes neither pins file, so the refresh is a polecat's landing. A failed tick raises `image-pins-unreadable`. A pin at the stale bound raises `image-pins-stale`. A refresh bead left unlanded raises `image-pins-refresh-stuck` (`internal/daemon/image_pins_patrol.go`).
- **Image pin layers.** Its ticker checks once an hour whether today's run has happened (`imagePinLayersCheckTick` in `internal/daemon/image_pin_layers.go`). The daemon also asks once at start, so a day that is due runs without waiting for the first tick. A run writes a record under `.runtime/image-pin-layers/`. Later ticks that day do nothing. A daemon restart inside the day reruns nothing. The check asks each pin's registry for its layers at `linux/arm64`. A layer the registry no longer serves goes to `dead-layers.json` under the same directory. The daemon logs each dead pin after a run. A pin the registry cannot answer for keeps its finding. The run fails naming that pin, so the day is not recorded. A record that cannot be read makes the day due, and the daemon says so in one line (`internal/daemon/image_pin_layers.go`).
- **DeepSeek balance.** It is opt-in because each tick spends a request against the account's key. `daemon.patrols.deepseek_balance.interval` is no shorter than a minute. A configured tick fetches the balance with the key. It writes one `deepseek_balance` cost sample. It files each balance alert as an escalation under one key per condition. It closes that escalation when the condition ends. A failed fetch writes no sample. The only alert a failed fetch judges is the unreachable one. The key is read from the file `daemon.patrols.deepseek_balance.key_file` names, by default the path the daemon pod's key Secret mounts at. A town with no key file is unconfigured. The tick logs one line once per absence and fetches nothing. A key file that sets no key, or cannot be read, is an error line, never the unconfigured line. The key never reaches a log line or an error (`internal/daemon/deepseek_balance_patrol.go`).
- **om-lessons.** `daemon.patrols.om_lessons.interval` is no shorter than an hour. The ticker only asks whether the week is due, and it checks every five minutes at most (`shortPatrolCheckTick` in `internal/daemon/patrol_last_run.go`). Each pass files one bead for each rejection class with enough findings. The bead carries the `overseer-only` and `hold:decision` labels, so no dispatcher slings it. A class is filed at most once per ISO week. The last-run record decides, so a restart inside the week runs nothing (`internal/daemon/om_lessons_patrol.go`; the program is in `docs/design/rework-program.md`).
- **Rework numbers.** It is opt-in because the document it writes is the rework program's own feed. Its ticker checks once an hour whether this week's run has happened (`reworkNumbersCheckTick` in `internal/daemon/rework_numbers.go`). The check also runs once when the daemon starts, so a restart does not wait for the first hourly tick. The last-run record still decides whether the week is due. The week's run folds the landing ledgers and the review log into the program's two numbers and each lever's deltas. The run writes `.runtime/rework-numbers/latest.json`. Then it records the run. Later ticks that week write nothing, so a daemon restart inside the week reruns nothing. A record that cannot be read makes the week due, and the daemon says so in one line (`internal/daemon/rework_numbers.go`).
- **Workspace reconcile.** With `BD_GATEWAY_URL` set, the daemon pushes the workspace once at start. It pushes again on every `daemon.patrols.workspace_reconcile.interval`. A daemon start first writes the image's formulas into the town. The reconcile carries them to the gateway. `BD_GATEWAY_PUSH_URL`, when set, takes the push and its probe. A failed push is logged and retried at the next tick. A refused interval is logged by name. The five-minute default is used. With no gateway named, the daemon pushes nothing (`internal/daemon/workspace_reconcile.go`; the design is in `docs/design/bd-container.md`).
- **CI engine prune.** It runs under `disk_maintenance` on its own interval. It plans only until `daemon.patrols.disk_maintenance.mode` is `apply`, with the same dry-run default as the cache trim. Each run lists the engine. It removes at most 50 of each kind by default (`daemon.patrols.disk_maintenance.ci_engine_prune_max_per_kind`). Images in `daemon.patrols.disk_maintenance.ci_engine_keep_repos` (default `ci-base`) are never removed. The keep rule is in `docs/guides/disk-maintenance.md` (`internal/daemon/ci_engine_prune.go`).
- **Jev readers.** Each reader is opt-in, and each pass pays for Jev calls. Each reader logs what Jev answers and acts on none of it. `jev_scorecard` refreshes its cached scorecard instead. The `jev_dispatch` pass checks the day's spend before each Jev call, and it stops once the cap is spent (`internal/jev/dispatch/dispatch.go`).
- **hm sync.** The program it runs is named by `daemon.patrols.hm_sync.command`, `hm` by default. A sync that fails is logged, and the next interval tries again (`internal/daemon/hm_sync.go`).

The Deployment runs exactly one replica with the `Recreate` strategy, because two daemons must never write the same town at once. It has no shutdown hook. On `SIGTERM` it gets a grace period long enough to finish the landing it is in.

Two host directories can replace volumes the pod would otherwise carry (`Values` in `deploy/k8s/daemon/daemon.go`). `DoltBackupHostPath` mounts the host's Dolt backup directory read-write in place of the `dolt-backup` claim, and must be the path the Dolt container writes. `TownStateBackupHostPath` mounts the host's town-state archive directory read-write at that same path, so a copy the daemon writes under it lands in the host's directory. A rehearsal, the pod that proves a restore, refuses `DoltBackupHostPath` and mounts the town-state directory read-only: it reads the archives and never writes them. A path that is not absolute or not clean, or that is another mount's path, is refused.

With `--daemon-bd-gateway-url` the daemon's bd forwarder points at the bd gateway: the Deployment carries `BD_GATEWAY_URL` and `BD_GATEWAY_TOKEN_FILE`, and mounts the daemon-class token Secret (`bd-gateway-daemon`) read-only at `/run/gt/bd-gateway`. The render names that Secret and never creates it, and no token value reaches a manifest; the operator creates the Secret before the apply. The dashboard's read-class Secret is its own, as [the dashboard](#the-dashboard) describes. Without the flag the Deployment is unchanged.

A values file that names a bd image also renders the gateway's push Service, `bd-gateway-push` on port 7441, which publishes the gateway pod before it is ready, and points the daemon and the dashboard at it with `BD_GATEWAY_PUSH_URL`. The `bd-gateway` Service keeps publishing ready pods only, so a `bd` exec never reaches a gateway whose workspace is not ready; the update Job carries neither the push URL nor a seventh environment name, since the admission policy pins six. The Service admission policy (`deploy/k8s/bd-gateway-service-admission.yaml`) admits exactly `bd-gateway-push` on port 7441 and nothing else that selects the gateway pods. A push URL is refused at render unless the policy is in the same render or the values file attests it is applied, through `Values.IncludeStatic` or `Values.BdGatewayServicePolicyApplied`. With `Values.BdGatewayDoltCredentialSecret` set, the gateway Deployment copies that Secret's `credentials` key at 0600 into a pod-owned emptyDir, mounts the copy read-only at `/run/bdgw/dolt`, and runs `bdgw serve` and its readiness probe with `--dolt-credential-file=/run/bdgw/dolt/credentials`; unset, the Deployment renders as before. The render names that Secret and never creates it, as with the gateway tokens ([Secrets](#secrets), gt-3q8f70). The gateway container takes a CPU request and no CPU limit from `--bd-gateway-cpu-request`, which defaults to 1 core (`bdGatewayResources` in `deploy/k8s/daemon/bdgateway_workload.go`), so it is Burstable and is not throttled under contention; an explicit empty value renders no resources block, and a value that is not whole cores or millicores is refused (gt-jwmhst, gt-f9pens, gt-z9c7oe).

The daemon container also carries `STORYPOINTS_EMBED_URL`, the host's Ollama at the name the pod reaches the host by (`StorypointsEmbedURL` in `deploy/k8s/daemon/daemon.go`), which the weekly story-points retrain embeds through: without it the retrain reads its own default, the process loopback, which in the pod is the pod itself, so the run fails. The dashboard carries none, as it runs no retrain, and a pod with no hostAlias carries none, since that name resolves in the pod only through the alias.

The render writes the eight static control-cluster manifests `deploy/k8s` embeds when `Values.IncludeStatic` is set (`deploy/k8s/daemon/daemon.go`): right after the ServiceAccount, the cluster-scoped objects first, so the admission policies exist before the Services they judge. A namespaced document outside the render's own namespace, the sweep's or Forgejo's is refused, and every decision reads the document's bytes rather than the metadata struct beside them, because those bytes are what an apply sends (gt-o8per2). Two deployer credentials, `deployer-apply` and `deployer-policy`, and a read supplement are defined in `deploy/k8s/deployer-rbac.yaml`, whose header says what each reaches; the certificates of both carry the group `gt-deployers`, and that group (not either role) is what the supplement binds. The gt-sbx cluster applies its own static set, which `SbxStatic` in `deploy/k8s` returns in apply order: the same four priority classes first, then the four control-plane Services, the gateway's NodePort Service and the shared cache claim. The gt-sbx render names the objects the cluster creates itself (`Set.Runtime`, the system namespaces and the `system:` and `kubeadm:` prefixes), so the compare does not report them as extra.

The gt-sbx cluster's desired set is `deploy/k8s/sbx.Render`'s: that static set, the pinned OpenShell chart, and the agent-sandbox release, whose v1.0.7 manifest is refused unless its bytes hash to `AgentSandboxSHA256`; the render applies `up.sh`'s two patches to the controller Deployment, the core-pool nodeSelector and requests equal to limits on every container and init container (`deploy/k8s/sbx/agentsandbox.go`). The apply order, the ignored runtime objects, the Secrets and the bootstrap boundary are in [the gt-sbx desired set](design/k8s-sandboxes.md#the-gt-sbx-desired-set). On a cluster with a deployed openshell release, a rerun of `up.sh` leaves the priority classes, the agent-sandbox manifest with its patches, the gateway NodePort and the control-plane Services to the deployer, which applies them from an approved plan; `up.sh` applies the priority classes and the agent-sandbox manifest only on the first install, and the NodePort and control-plane Services only while the install is unfinished (no deployed release, or no `gt-bootstrap` marker).

The deployer user makes its client certificate on the host, not from a Secret: `gt town deployer csr` writes the key into a directory the deployer user owns at 0700 and prints the request an operator signs, and `gt town deployer kubeconfig` stores the signed certificate beside the key and writes a kubeconfig that names the certificate and key by path with the cluster CA embedded, so the private key is never copied into a second file; both commands refuse inside a pod or as a user other than `--as-user`, and the kubeconfig refuses the admin context name so it never shadows the operator's (`internal/cmd/town_deployer.go`).

The daemon is granted the right to start the pod update's Job, so the roll outlives the pod it replaces. Through that Job it reaches the update ServiceAccount's grants and every Secret in `gt`, and it can run any image the nodes pull. The reason it is accepted is in the header of `deploy/k8s/update-rbac.yaml`, and what bounds it is in the header of `deploy/k8s/update-admission.yaml`.

### The town-state claim

The *town-state claim* is a persistent volume that holds the town's files: settings, runtime state, the rigs' bare repositories, locks, the dispatch hold. It is the one town copy. The daemon owns it and runs against it; the dashboard mounts the same state to read it. The Mac is not a town: its `gt`, `bd`, `om` and `hm` are one thin wrapper (`gt-wrap`, in `cmd/gt-wrap`) that runs the command in the daemon pod with `kubectl exec`, except a call its config covers as native, which runs on the Mac (below), and the Mac keeps `~/.claude` and plain git clones. The pod mounts the claim at the same `~/gt` path the Mac used, so the two are easy to confuse: a town edit is made in the pod, and a file under the Mac's `~/gt` is not one the pod reads. The pod's town root may differ from the Mac's; when it does, the wrapper rewrites the pod root to the Mac root in the tool's stdout and stderr so a path the tool prints still works on the Mac. A bd write whose exec stream breaks before its reply (stderr ends in kubectl's stream error) gets a one-line note that the call may have run, printed from a tail of the call's stderr; the wrapper never lets a failing caller stream stop the copy of that stderr. A call whose tool runs records the wrapper's build revision in the town, at `.runtime/gt-wrap/revision` under the pod town root, when it differs from the one on file. Before editing that rewriter, read `docs/design/gt-in-container.md`, which holds its rules.

A call the wrapper's config covers under its `native` key runs on the Mac with that tool's own binary, not in the pod. Before editing which calls run natively, read [Native calls](design/gt-in-container.md#native-calls), which holds the set and why each call is on it.

The wrapper's `bddocker` target runs a Mac `bd` call inside the local bd container (`gt-bd` in the compose unit), through the gateway's `exec` mode, so the call is checked and logged as it is over HTTP. It refuses when that container is absent, stopped or unhealthy. The target and its config are in `docs/design/bd-container.md`.

The daemon image's `bd` is the `gt-wrap` forwarder, and the real bd sits beside it as `/usr/local/bin/bd.real`: a bd call in the pod goes to the bd gateway when `BD_GATEWAY_URL` is set and to the local bd when it is not. The bd gateway image's `bd` is the real binary with no wrapper in front of it: `deploy/bd/Dockerfile.bd` copies the real bd into the image as `/usr/local/bin/bd.real` and links `/usr/local/bin/bd` to it. The bd shim that routes tracker rigs is deferred with the tracker program and ships in neither image.

The list of which paths belong to the daemon, which to other owners and which are never copied is a manifest in the repository (`deploy/daemon/town-state.yaml`). Tests hold the render of the cluster objects to that manifest, so the volume and the code cannot disagree about what is in it.

The same manifest tags the rows a backup export carries (`backup: true`, beside the `rollback: true` rows): the small, named set a restore needs, in place of the whole daemon-owned set. A row may carry the tag whatever its owner, because the shared `settings`, `<rig>/settings` and `<rig>/directives` rows are part of a restore. Before changing a tag, read `Entry.Backup` and `Manifest.Backup()` in `internal/manifestdata/manifest.go`, which hold the set's one definition; an export takes it from there rather than restating it.

The claim carries each rig's bare repository (`<rig>/.repo.git`), not a canonical clone: `<rig>/mayor/rig` is retired, so the manifest has no row for it, the seed and export carry none, and `gt town state verify` reports a clone a tree still holds as information until the operator removes it (`gt rig retire-mayor`).

### Secrets

Each credential is a Kubernetes Secret created from a file named in a manifest (`deploy/daemon/secrets.yaml`). The kinds of credential are:

- the Forgejo bot tokens (landing and viewer; the registry bot's token is not a pod Secret);
- one deploy key per rig that publishes to GitHub;
- the review (om) daemon token;
- the OpenShell gateway material;
- the jev environment, a ledger reader connection string and a Dolt archive key;
- the read-only cloud auditor key used by the cloud check;
- the DeepSeek balance key the `deepseek_balance` patrol reads.

The registry bot's token is not mounted in the daemon pod: it can write the registry's packages where the viewer's cannot, so one compromise of the pod must not be enough to roll images. The manifest records it as unclaimed, and its only planned reader is the by-hand `gt update images prune --apply`, run on the host.

The DeepSeek balance key is created from `deepseek.env` in the operator's config directory rather than from a `deploy/daemon/secrets.yaml` entry: `gt town cluster render` mounts it at the patrol's default key file, and prints its create line, only when that file is present, so a town without the key runs the patrol unconfigured.

The bd gateway tokens are the exception to "created from a file named in a manifest": the operator creates each token's Secret before the apply, and the render only names it. The dashboard's read-class token is one of them (see [The dashboard](#the-dashboard)).

Model access is concrete. The Claude seats (`sbx-haiku`), the om reviews, the overseer and the birds run on the Claude Pro Max plan's OAuth sign-in. The DeepSeek seat uses the DeepSeek key, held as a Secret. No raw Anthropic API key exists anywhere in the town.

### Forgejo and its runner

Forgejo is the town's own git forge. It stores the repositories, runs pull requests, runs Actions workflows, and hosts a container registry. Its data is a claim in the control cluster; its database is the Postgres on Docker Desktop.

The *Forgejo runner* executes workflows. It runs beside a docker-in-docker container so a workflow can build images. Workflows ask for the runner label `ci-base`, an image with Go and the tools the gate needs. Three workflow files matter:

| Workflow | Runs on | What it does |
|---|---|---|
| `ci` (`gate.yml`) | a push to `land/**` | Runs `make gate` on the merge candidate. Its result is one of the two required statuses, `ci / gate (push)`. The landing bot posts the other, `om / review`, on the candidate commit. |
| `post-land` | a push to `main` | Runs the post-land check on the landed commit. The landing worker reads its result as the rig's verdict on `main`. |
| `images` | a push to `green/**` | Builds the daemon, polecat and bd gateway images at the same commit and labels each. |

The workflow files in Forgejo are protected: only a human account may change them (see [The security model](#the-security-model)). The reviewed text of the `images` workflow lives in `deploy/ci/` and a person copies it into place.

### Tier sweep Jobs

`make gate` is the fast gate every landing runs: lint, the build, the unit tier, and the integration vet that type-checks the packages the integration tag adds files to. The integration tests themselves, the shell tests and the race detector are too slow or too heavy for it. The *tier sweep* runs them as Kubernetes Jobs in the `gt-sweeps` namespace, one cycle an hour by default. The setting `daemon.patrols.tier_sweep.interval` sets another interval; the code default is one hour (`internal/daemon/tier_sweep.go`). Each Job reports one summary line that the daemon parses. A package runs in a tier sweep when the change touched one of its trigger paths or when the daily run is due. When one sweep cycle covers every tier green, the daemon publishes that commit as a `green/<sha12>` branch, which starts the `images` workflow and enables promotion to GitHub.

### The dashboard

The dashboard is a second Deployment of the same image. It serves one read-only page. A single hub polls the town's files on its own clock and pushes the result to every open browser tab, so a second tab costs nothing and a page nobody has open costs nothing. Nothing publishes it. The operator reaches it through the launchd job `com.gastown.forward-dashboard`, a `kubectl port-forward` from the Mac to the dashboard Service (local port 8787 to the pod's 8787) that launchd restarts when a roll replaces the pod; `gt town forward plist` prints the job. The page opens at `http://127.0.0.1:8787/`, and the same address serves the page's state feed, `/api/state`. With `--bd-gateway-url` the dashboard's bd forwarder points at the bd gateway, and the dashboard mounts its own read-class token Secret (`bd-gateway-dashboard`) read-only. The Secret holds the read-class token only, and no dashboard manifest mounts the daemon's Secret (`bd-gateway-daemon`). The panes include: Birds, Attention, Events, Cost, Rigs, Maintenance jobs, System updates, Beads, Machine, Cloud, Forgejo, om review, Landings and Polecats, plus the JEV and Mango panes and a Hacker News pane.

### The tracker

The tracker is an issue service the town owns: `trackerd`, a Postgres-backed program rendered beside the daemon and the dashboard when `gt town cluster render --tracker` runs in a live render. The render names the Secret whose `dsn` key holds the connection string and never reads the DSN. `--tracker-backup` adds the nightly dump: a CronJob whose pod runs `trackerbackup` in the postgres image the caller names, writes the dumps into the `tracker-backup` claim, keeps the newest few, and forbids a run that starts while one is still going. It also writes a reader Pod that mounts the claim read-only: the CronJob's pods exit when a run ends, so nothing else holds the claim for a copy. Before relying on a dump, read [Restoring the tracker database from a nightly dump](tracker-restore.md), which copies one out and restores it.

When the tracker is rendered, the daemon container carries `TRACKER_URL`, the trackerd Service's address, so the daemon and every `gt` and `bd` it starts reach the tracker without a per-process file. The render refuses a `Values.Env` entry that sets `TRACKER_URL`, since the pod sets it from `Values.Tracker` itself.

trackerd's requests and limits come from its own pair in `deploy/k8s/daemon/daemon.go` (`trackerResourceRequests` and `trackerResourceLimits`), not from the daemon's `Values.CPU` and `Values.Memory`. Those are sized for the whole town, and a tracker pod that asked for them left the control node too little room for a tier-sweep Job (gt-pau2nv).

## The data plane

The data plane is where facts live. Five stores matter.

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

- **Dolt on port 3307.** Dolt is a SQL database with git-like history. One server holds a database for each rig's beads and one for the town. Everything that reads or writes a bead goes through `bd`, which talks to this server. A rig's beads directory holds small configuration files; the beads themselves are held by the server. If Dolt is down, the town cannot read its work, so Dolt is the single most important process to keep healthy.
- **Dolt backups.** In a nightly maintenance window the daemon writes a backup of each database into a dated directory, keeps the newest few, and renames a directory to its date only when every database is in it, so a directory with a date is always complete.
- **The JSONL export.** On a timer the daemon can export beads as plain text into a git repository. It is a passive copy for recovery and inspection, not a sync channel.
- **history-man's Postgres.** `hm` indexes beads, docs, review verdicts and commit messages into a Postgres with vector search, so an agent can ask "what did we decide about this" and get ranked sources.
- **Forgejo's Postgres.** Holds Forgejo's own data: users, pull requests, Actions runs.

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
        LW["landing worker<br/>gate, review, merge"]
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

- **Polecats** do the building. A polecat is created for one bead, works in a sandbox pod, finishes with `gt done` and is removed. Polecats run on *seats*: a seat class names a model, a sandbox profile and how many may run at once. The seat classes are defined in `settings/config.json` under `polecat_pool`. Today the classes are a DeepSeek-model class (`sbx-flash`) and a Claude Haiku class (`sbx-haiku`). Read the file for the current classes and caps.
- **The overseer** is a Claude session that runs the town: it releases held beads, reads rejections, decides what a hold or a freeze means, and keeps the dispatch hold file. The emergency stop files are the operator's alone. It is a role, not a supervised process: nothing restarts it. A heartbeat file says whether it is alive, and a patrol raises an attention item if it falls silent.
- **Birds** are long-lived named sessions that work for the operator under the overseer. Each has a handoff bead that holds its mission and where it stopped. Birds research, write designs and docs, shape beads, review work and build work in their own worktrees. A bird follows the same landing path as everyone else and never pushes to `main`.
- **Crew sessions** are a person's own working sessions, each in its own worktree under a rig.
- **om** is the reviewer. It reads a branch or a diff and returns a structured verdict: a score, findings, approve or request changes. The landing path calls it, and the directives it enforces are the same text a polecat reads when it starts.
- **hm** (history-man) is the town's memory search described under [The data plane](#the-data-plane).

Several older roles (mayor, deacon, witness, refinery, boot, dog, steward) are retired. Their files and names remain in old records. Nothing runs them and no current document treats them as live.

### Models

Agent definitions in `settings/config.json` name a command, a model and an environment. The polecat seats use the model their definition names through a provider the sandbox policy allows. Sessions of the overseer, birds and crew run Claude Code on the Mac against the plan sign-in kept in the town's own Claude config directory.

### Bead access

A sandbox profile's `bead_access` says where the seat's task lives, and its default is `dolt`. In `dolt` mode the seat calls `bd` and reaches Dolt through the sandbox policy. In `files` mode the seat reads its task from `TASK.md`, which the spawn stages, and it writes its bead changes to an outbox. The host applies the outbox when the seat ends, and it applies an escalation in the outbox sooner, while the seat still runs. A `files` seat's settings drop the hooks that read beads. The network policy is the same in both modes, so a `files` seat can still reach Dolt today. Removing that route is the planned end state, which [Future work](#future-work) describes (`internal/config/types.go`, `internal/session/sandbox_runtime.go`).

### How a polecat is isolated

A sandbox is a pod created by the OpenShell gateway from a profile (image, cpu and memory limits, a node selector, a cache claim, a network policy and a list of providers). The policy denies by default. In either bead access mode, a polecat reaches Dolt, Forgejo and a tracker only through named Services in the sandbox cluster, which point at the Mac, and reaches the model through the provider attached to its seat. A sandbox's town carries the town's formulas, so a seat cooks its own checklist.

## Rigs and repositories

A *rig* is one project the town works on: a git repository plus the town's bookkeeping for it (a bare repository, a beads database, settings, worktrees). The town has rigs for itself, for its helper tools, for the apps it builds and for its operations code.

| Rig | What it holds |
|---|---|
| `gastown` | This system: the `gt` command, the daemon, the landing path, the deploy manifests. |
| `beads` | `bd`, the bead tracker. |
| `om` | The reviewer. |
| `hm` | history-man, the search index. |
| `mango` | A data analysis tool. |
| `devops` | Cloud deploy code and release scripts. |
| `fractals`, `beaver` | Applications the town builds and deploys. |
| `agentlab` | A library and tools for agentic capabilities. |
| `toolbox` | Machine-local tools for the operator. |

### Forgejo first, GitHub second

The town's *primary* remote is its own Forgejo. Landing, review and CI all happen there. GitHub is a published mirror: a rig's `main` is pushed to GitHub only after the town decides the commit is good. The daemon holds one deploy key for each rig that publishes. The rigs that carry a key are listed in `deploy/daemon/secrets.yaml`; the other rigs have no key and stay on Forgejo.

### A rig on disk

For each rig the town keeps a bare repository, the rig's beads directory and its settings. Agents work in worktrees cut from the bare repository: polecats in sandboxes, crew and birds under `<rig>/crew/<name>`. The rig itself is not a checkout, and no agent works in the rig root.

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
    participant G as GitHub

    H->>B: file a shaped bead (goal, constraints, gate, acceptance)
    H->>B: gt spec lint passes
    S->>B: each tick: list ready beads
    S->>S: lint again, check hold, estop, seat free
    S->>P: sling the bead to a free seat (create sandbox)
    P->>B: read the bead, work in a worktree
    P->>F: push branch polecat/name/bead
    P->>B: gt done (rebase, local gate, mark ready to land)
    L->>B: pick the first ready bead: P0 first, then earliest submitted, then priority, then id
    L->>L: merge the branch into a throwaway worktree of main
    L->>F: push the merge candidate as land/bead
    F->>R: ci workflow on land/**
    R->>R: make gate (lint, tests, integration vet)
    R-->>F: status ci / gate (push)
    L->>O: review the same range
    O-->>L: verdict (score, findings)
    alt gate red or review rejects
        L->>B: write the rejection on the bead, hand it back
        B-->>P: rework (a polecat picks it up again)
    else gate green and review approves
        L->>F: status om / review
        L->>F: open PR land/bead to main, merge pinned to the candidate commit
        L->>B: record the landing, close the bead
    end
    F->>R: post-land workflow on main
    R-->>F: status post-land / check (push)
    L->>L: read the post-land verdict (red main raises attention)
    T->>T: tier cycle (shell, integration, race)
    T-->>L: summary lines, all tiers green
    L->>F: publish green/sha12
    F->>R: images workflow builds daemon, polecat and bd gateway images at that commit
    L->>G: fast-forward GitHub main to the green commit
    L->>L: roll the cluster to the new image pair
```

### The steps in words

**1. Shape.** A bead is *shaped* when it has these sections: Goal, Constraints, Out of scope, Gate, Size and Acceptance (one to six checkboxes). `gt spec lint` checks the shape and also checks claims the text makes, such as whether the files it names exist. The spec dispatcher only takes beads that pass.

**2. Dispatch.** Each tick the dispatcher looks for ready beads, lints them, and slings the clean ones to a free seat of the right class. It refuses when a dispatch hold file exists or when an emergency stop file exists for the town or the rig. A fixed list of labels keeps a bead off the dispatcher, such as `overseer-only` and `needs-overseer`; the full list is `excludedLabels` in `internal/specdispatch/dispatch.go`. The dispatcher also skips an unshaped bead (lint refuses it), a deferred bead, and every bead while the dispatch hold is set. So a person can hold a bead until it is released. Three more holds apply before a sling. The story-point estimator's answer: an estimate at or over `story_points.split_over_minutes` labels the bead `split` and holds it for a person to split into smaller beads, except a bead that carries the `rework` label, whose work already sits on a branch. A bead whose spec names a test file that another in-flight bead names waits until that bead closes. And the dispatcher refuses to sling when the pool's total of live seats is full.

**3. Work.** A polecat in a sandbox reads its task, edits files in its worktree, runs the gate commands the task names and writes tests. The task is the bead in `dolt` mode and `TASK.md` in `files` mode. It talks to the town only through git and its bead access ([Bead access](#bead-access)).

**4. `gt done`.** The polecat rebases onto the current `main`, runs the gate locally, pushes its branch, and marks the bead ready to land. It does not merge. The polecat's part of the work is finished. The branch push is leased. When origin's tip is not an ancestor of the local head — an earlier dispatch pushed the branch and the seat then rebased or reworked it — `gt done` compares the two change-sets first. The same work rebased, a rework on top of origin's commits, and a rebase whose conflict resolution kept origin's own lines in the files `main` rewrote are pushed over the lease. Origin work absent locally is real divergence: `gt done` refuses, pushes nothing, and prints both tips (gt-bf5x, gt-d8rpw0). It also refuses, before pushing, a branch that adds an executable file (ELF, Mach-O or PE), naming each path, since a later commit that deletes the binary leaves it in the branch history and the branch must be rebuilt from the base with only the source changes (gt-a2g6rq).

**5. Landing.** The landing worker takes the first ready bead of its rig in queue order and builds a *merge candidate*: it merges the branch into a throwaway worktree of `main`. The queue puts a P0 first, then the earliest submission, then the lower priority number, then the bead id. The result is pushed as `land/<bead>`. This is what the gate runs on, so the gate sees exactly what would become `main`, not the polecat's pre-rebase view. The landing is a squash: one commit on `main` per bead. Before it lands a bead, it waits for that bead's own ahead review of the head it is about to land, and reuses that verdict instead of starting a second om run (gt-m9gfv9). Its range checks also refuse a branch that adds an executable file, so a built binary never reaches a review (gt-rbhdsc).

**6. The gate.** The `ci` workflow runs on `land/**` on a clean runner and runs `make gate` (lint, then the fast tests and the integration vet). The gate's status is the required `ci / gate (push)`, one of the two statuses branch protection requires. The other is `om / review`. A red gate is a rejection. Nothing lands on a red candidate.

**7. Review.** om reads the same range and returns a verdict. After the gate passes, the landing bot posts that verdict to the candidate commit as the status `om / review`. The merge goes through only for an approval. A change to a path on the risk list carries a risk-path label. It is never a hold: the landing proceeds, and the item stays in the attention queue until a human has reviewed it. When the overseer has reviewed the exact head in place of om, a note on the bead names that head, om is skipped for it and the landing records `om skipped (overseer-reviewed)`.

**8. Merge.** The landing worker opens a pull request from `land/<bead>` to `main` and merges it pinned to the candidate commit, so a push that arrives meanwhile cannot slip in. The merge needs both required statuses green on that commit, `ci / gate (push)` and `om / review`. It reads the tip of `main` back, deletes the bead's stored ahead review (nothing else ever removes it, gt-eq5nky), and then records the landing three ways: a block on the bead, a line in the rig's append-only landings file, and the bead's close. A delete that fails is logged with the bead and the error, and the landing stands. The landings-file line carries the bead's `sp:` estimate, read from the bead as it lands; an estimate the bead lacks, or a read that fails, leaves the field out of the line and the landing stands. The line also carries the landed diff's added lines and file count, summed from `git diff --numstat --no-renames` over base..landed; a diff that cannot be read leaves both zero and is logged, and the landing stands (gt-8ldz1g). It also carries the om review rounds the bead took: the highest attempt `reviews.jsonl` holds for the bead when the record is written, read through the ledger's own reader; a ledger that cannot be read logs one line and leaves the field out, and the landing stands (gt-hx18i9). When the bead carries an `sp:` estimate and the landing's polecat time is exact, it also writes an `sp-actual:N` label from that time; a skip or a failed label write is logged and leaves the landing as it is. If the target moved while the gate ran, the candidate is rebuilt and the landing retried. A merge refused with a 405 is for a human, never retried.

**9. Rejection.** A rejection is written on the bead with the findings and the bead goes back for rework. A rejection note the bead write still cannot make after its retries is kept in `<town>/.runtime/landings/records.jsonl` (gt-r2rmz6). Each landing pass writes the kept records once bd answers, dropping one the bead already carries and leaving one that still fails (gt-qa5ge8). A bead rejected twice raises a *rejected twice* item in the attention queue, and the overseer decides what the seat does next. A landing refused `land.MaxReworkAttempts` times for one kind of reason is not reworked again: it is escalated, and the overseer takes the bead over. The minor findings of a landing om approved become *follow-up* beads (label `om-followup`): a comment or test-style minor becomes one note on the landing's bead instead, and the rest go in one bead per package and UTC day, appended to while that bead is open, de-duplicated against earlier ones and paused while too many are open; a follow-up's own landing files none. Before a minor finding becomes a bead it meets the skip policy: a finding whose title names a comment that the lessons table classes as a comment claim, or whose title asks for a typo, spelling, grammar or wording fix, is skipped as `doc-nit`; one under `.forgejo/workflows/` is skipped as `protected-path`, because an agent push may not change a workflow file; the feed logs each skip and its reason (gt-4qbe1w).

**10. Post-land.** After the merge, the `post-land` workflow runs on `main` and posts a status. The landing worker reads it as the rig's verdict on its own `main`. A red verdict raises a *red main* item in the attention queue, and a red run whose sole landing since the last green commit can have moved what failed is reverted through the landing worker. That revert's commit and its push of `revert/<bead>-<sha>` run with every git hook off, a push's pre-push included, since the pod refuses the tracked pre-push's `bd` call and the hook can never pass there (`land.RevertGit`, gt-gd5egc). A landing whose bookkeeping is deferred stores its revert call to run at the next pass, on the worker's own goroutine (gt-dci9k8).

**11. The tier sweep and the green ref.** The tier sweep runs the slow tiers one cycle an hour by default; `daemon.patrols.tier_sweep.interval` sets another interval. When one cycle shows every tier green for a commit, the daemon publishes `green/<sha12>` on Forgejo.

**12. Images and promotion.** The `images` workflow runs on `green/**` and builds the daemon, polecat and bd gateway images at the same commit, then checks that each carries that commit's label, because a daemon and a polecat image from different commits cannot run together. Promotion is a fast-forward push of the green commit to the rig's `main` on GitHub. It is exactly `<commit>:refs/heads/main`: never a force, never another branch or a tag. A failed promotion is recorded and retried at the next green verdict; it never blocks the landing.

**13. The roll.** A new daemon image reaches the cluster by a Job. When the image pair of a green commit is published and newer than the running commit, a *deploy-pair-ready* item appears in the attention queue; when the update patrol is on, it starts the roll as the Kubernetes Job `gt-update-<sha12>` inside its window and minimum interval (see [The daemon](#the-daemon)). Before a pair is called ready, the check reads the bd commit the green commit's `deploy/daemon/image-pins` names and compares the schema level that commit carries with the level the live database has migrated to; a pair whose pin carries another level raises a *deploy-pair-skew* item naming the pin and both levels instead, since the daemon the roll would start is refused at its startup handshake. A level the check cannot read raises a *deploy-pair-unreadable* item in place of *deploy-pair-ready*, naming the commit and the read error, so a pair whose levels were not verified is never taken for one whose levels agree; that item clears when the level reads again. The Job's init container records the pair's digests in `.runtime/update/images.yaml`. Its `update` container moves up to three Deployments: the bd gateway's first, when the cluster has one and the pair names its image, since a gateway change runs with the previous daemon for one roll; then the daemon's, whose container takes the daemon image and whose pod template takes the polecat image annotation; then the dashboard's, when the cluster has one. It waits for each rollout, so the daemon is not patched until the gateway is new and Ready; a step that fails, the gateway's included, puts the recorded previous pair back on all three, and the run then verifies the installed build and the town's health. After an ok run on a pod it writes the pair, with its commit line, into the town's own `<town>/gastown/deploy/values/images.yaml`, the running values file the pair-ready check reads. The values file holds digests, never tags, so the pod runs exactly the commit the file names; `gt update images --bd` also records the digest of the bd gateway image built for that commit under a `bd:` key, and a pod roll refuses a values file without it, because the town's copy of that file names the compose unit's bd image; the pair check compares the gateway image too when both pairs name one. The daemon publishes the polecat image to the sandbox cluster's registry as `localhost:5001/gastown-polecat:dev` when it starts.

What the Job does not do is change a Deployment's spec: an environment variable, a probe, a mount or a resource. That path is the deployer's, and these are the commands on main that carry it:

- **Drift.** `gt town cluster drift` renders the daemon's Deployment, and the dashboard's, trackerd's and the bd gateway's when the recorded flags name each, from the flags a live render recorded (`gt town cluster render --record-flags`) and the image values file, and the gate runner's Deployment and its ConfigMap from the checked-in control values. It compares the Services, the claims, the ServiceAccount and the tracker backup CronJob beside them, and the static control-cluster set — the admission policies and their bindings, the priority classes, the Roles and bindings, and the reviewed Secret among them — with the documents embedded from `deploy/k8s` at the commit the binary was built from. Each live object is read through kubectl, and every field the render names and the live object carries differently is printed. An image roll is not a difference: container images, the polecat-image and restartedAt annotations, and the fields the API server fills are skipped. The exit status is the answer: 0 for a cluster in step, 1 for a difference, 2 for an input it could not read, since an unread object is never one in step. Each difference prints one line with a JSON path and a fingerprint of each side, never a value, because a spec can hold a secret; a Secret is never read and prints one line saying it is not compared, since the cluster fills its data.
- **The drift patrol.** Off until `daemon.patrols.cluster_drift.enabled` is set, the patrol runs that compare once per 15 minutes and retries nothing. An answer with a difference raises `cluster.drift`; a read that failed raises `cluster.drift_unreadable`, and a failed read keeps the last readable difference rather than clearing it; a clean answer raises neither and clears both. Inside the 3 minutes after the daemon starts it holds the previous heartbeat's items, so a roll raises nothing new. On main no code outside tests assigns the daemon's compare — `clusterDriftRun` in `internal/daemon/cluster_drift_patrol.go` answers that none is wired — so an enabled patrol raises only `cluster.drift_unreadable`, and wiring the compare is bead gt-v49mtr. Until it lands the collector raises no `cluster.drift`; a wired compare's answer is what the collector would turn into `cluster.drift`, naming the objects whose lines differ, or into `cluster.drift_unreadable` for a failed read.
- **Plan.** `gt town cluster plan` renders the desired set, the static set included, from the flags the last live render recorded into an empty `--out`, reads the cluster with get only, and sends each file as a server-side dry run; nothing is applied. It prints the short form of the plan's id and writes `plan.json` with the full id, each file's phase and SHA-256, the dry run's output, and the revision the cluster holds for each Deployment and StatefulSet. Phase P holds the static set except the Secret and the ServiceAccounts and every admission, RBAC, priority class and Namespace document the render writes itself, each compared with its live object the way a static object is, when a document other than the Secret or a ServiceAccount differs; phase W holds the workloads and the static ServiceAccounts in the render's namespace, which the apply certificate writes; a rendered Secret or Pod, and a static ServiceAccount outside the render's namespace, are left out of `plan.json`, the id, the phase counts and the dry runs, and printed as not planned and applied by hand; phase P takes `--policy-kubeconfig` and phase W `--apply-kubeconfig`, and a phase with files and no kubeconfig flag is refused. A plan whose only differences are image digests and the `gastown.dev/polecat-image` annotation is refused, naming the gt-update Job that owns an image roll.
- **Apply.** `gt town cluster apply` checks that the approval record authorizes this plan id, for this cluster, inside its window, re-reads the Deployments, then applies phase P before phase W, the bd gateway ahead of the daemon, the dashboard and trackerd, and waits for each Deployment's rollout and Available condition before the next object. Phase W refuses, on every cluster, the admission policies and their bindings (validating and mutating), and the ClusterRoles and ClusterRoleBindings; it refuses a Role or RoleBinding on every cluster but gt-sbx. Which cluster applies is the plan record's, never a flag's, and an empty one is judged as the control cluster. Before the first apply it prints a `kubectl rollout undo` line for every Deployment it writes, with the revision `plan.json` records, and never runs one; a Deployment with no recorded revision refuses with nothing applied.
- **The ledger.** Whatever the outcome, an apply appends one line to `apply-ledger.jsonl` beside the approval record: the time, the plan, the objects in apply order, and the result — `applied`, `refused` or `partial`. A ledger line that cannot be written fails the run rather than being dropped.
- **Policies, RBAC and Secrets.** The admission policies and their bindings, the priority classes, and the Roles and bindings beside them are applied by hand, except where plan's phase P carries the static set because one document differs; apply sends phase P under `--policy-kubeconfig` only after the approval. Neither plan nor apply ever applies a Secret: Secrets stay operator-created, the render prints, for each Secret a Deployment mounts, the kubectl line that creates it from the operator's own file (a note in place of a line for the bd gateway's token Secrets), plan compares only the fields a Secret document declares and never its data, and apply refuses a plan file that holds one, in either phase.
- **The roll.** `gt town cluster roll` is the attended path for the daemon namespace's render: it applies the claims, the ServiceAccount and the Services, then the bd gateway, the daemon, the dashboard and trackerd, waiting for each Deployment's rollout and Available condition, prints the same undo lines from the revisions the live cluster records, and refuses a render that holds a static document or a Secret before it takes the landing hold. It compares only the Deployments, so a Service or claim change alone is applied only beside a Deployment that differs, and a cluster whose Deployments already match is not restarted. `clusterRollDepsFor` (`internal/cmd/town_cluster_roll.go`) wires no landing hold store and neither wait read, so a real roll refuses before it takes the hold and only `--dry-run` goes through.

Not verified at the time of writing: no live cluster was read, no drift, plan, apply or roll ran, and no plan was approved or applied. The section is read from the commands' code and help text on main, and the patrol's compare is unwired, so a patrol that reads the cluster was not observed.

### Human gates inside the path

The path is automatic except at four places:

- a person shapes or approves what enters it (see Dispatch for what keeps a bead off the dispatcher);
- a landing that touches a risk path is reviewed by a human afterwards, through the attention queue;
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
    Q -.-> NOTIFY["Email or text<br/>for high and critical"]
```

- **Derived, not logged.** Every heartbeat each collector returns the items whose condition is true now. The reconcile step keeps the first time an item was seen, drops items nothing returned any more, and records each change. A condition that stops being true clears by itself.
- **Acknowledgement.** A person or the overseer acknowledges an item with a disposition (what was done). An acknowledged item still counts as open until the condition clears or the item is closed.
- **Escalations.** Any agent can run `gt escalate` with a severity. Every escalation files a bead. High and critical also send email, and critical also sends a text. There is no mayor to route them; the overseer and operator sessions triage the beads.
- **Questions.** An agent that needs a decision from the operator files a question item rather than a chat message, so the question survives the session that asked it.
- **The overseer beat.** The overseer's heartbeat command reads the list of unacknowledged items and refuses to run when it cannot read the acknowledgements, rather than guess.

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

**Sandboxes.** A polecat runs in a pod whose policy denies everything by default. Its system paths are read-only and its working directory is writable. In either bead access mode, its network reaches only the named Services (Dolt, Forgejo, the tracker, the control-plane host) and the model provider attached to its seat. The policy file says plainly what is still wide: a polecat's Forgejo access reaches any repository, and the Dolt user it holds can open any database. Narrowing those (a Dolt user per polecat, a push rule limited to the polecat's own branch) is open hardening work. The patrol deletes a sandbox the gateway reports Stopped only when its seat's landing record proves the work landed and the seat still holds that bead and branch, and it asks a silent gateway again on each tick, raising the seat to the overseer after six silent ticks (gt-7h38pd). The patrol copies an ended held sandbox's outbox to the host before it deletes the sandbox, from the record it holds, and keeps the sandbox with the copy's reason when the copy fails (gt-qem69c). A seat that ends having posted its record as a SEAT-END comment on its bead has that record stored and both pulls skipped; a comment whose usage ends before the seat started is a predecessor's on the same bead, and a seat with no comment, an unreadable bead, or a predecessor's comment takes the pulls the end always ran (gt-g73e2q). A seat's result leaves as an outbox: it writes `result.json` and `notes.md`, and after the seat ends the host validates them and applies the title, notes, ticks, findings, escalation and submission to the bead through its own bead store. A `result.json` that reports a submission also names the branch, head and target, and the host writes the READY TO LAND block and the ready label from it, naming the seat — never the outbox — as the worker, so the landing worker finds the bead (gt-qk3ppr).

**Bot identities.** Each automated actor has its own Forgejo account with the narrowest token that works: the landing bot pushes `land/**` and merges; polecats push work branches; a viewer reads; a registry bot pushes images (the prune of old tags, which needs its write token, runs by hand outside the daemon pod). The daemon holds the bot tokens and the per-rig GitHub deploy keys as Secrets, and agents never see a raw secret in their prompts or files.

**The workflow-protect hook.** A workflow file decides what runs on a runner, and some runners hold powerful keys. Forgejo's branch rules do not cover a new branch that adds a workflow file, so the town installs a pre-receive hook, `20-gt-protect-workflows`, in Forgejo itself. It reads lists that sit beside it: the repositories it protects, the accounts allowed to change workflow files (the human), the landing bot (which may fast-forward `main` with a workflow change, so a reviewed branch can land), the account that publishes `green/**` refs, and the polecat account (which may push workflow edits only to `polecat/` and `land/` refs). For any other pusher, it refuses any push that touches `.forgejo/workflows/`, `.gitea/workflows/` or `.github/workflows/` in a protected repository. A pusher it cannot identify counts as not on the list.

**Branch protection.** `main` accepts a change only through a pull request from `land/<bead>` with both required statuses green, `ci / gate (push)` and `om / review`. The merge is pinned to the candidate commit. An agent's direct push to `main` is detected and raises a *direct push* item.

**Guards against silent failure.** Safety checks return one of three answers: pass, fail or unknown. A check that could not read its input never reports pass. This rule closes the old class of defects where "could not check" looked the same as "checked and fine".

**Stop switches.** The *dispatch hold* file stops new work from being handed out. The *landing hold* file, `landing.hold` at the town root, stops new landing passes while polecats keep working and submitting: the pass in flight finishes. The daemon reads it each heartbeat, and its first line is the reason the health line and the Landings pane show as `landings paused`. A file that exists but cannot be read holds. The *ESTOP* files stop dispatch and restarts for the whole town or for one rig. Neither signals a running session. The overseer owns the dispatch hold and the landing hold, and the operator alone owns the ESTOP files. A roll takes the landing hold for the length of its apply: `gt town runner roll` and `gt town cluster roll` each release it on every exit, a failed step and a signal included.

**What humans do by hand.** Some acts are reserved for a person on purpose: changing a CI workflow file, pushing release and teardown tags, holding and rotating the Forgejo admin and cloud admin credentials, copying the reviewed `images` workflow into place, and applying new cluster manifests. Some of these acts go through the *auth broker*, `gt-approve`, which runs as its own macOS user, `gt-forge`. Each run is for one named rule: the broker mints one token for it, the operator types the confirmation, the broker revokes the token when the run ends, and the run is logged. The rules in use cover Forgejo provisioning and resync, the cutover and probe programs, and the sources secret. An agent never holds the admin credential. A workflow change reaches `main` this way: the human pushes a branch under their own account (the Mac's default Forgejo credential is the landing bot's, which the hook refuses), and the overseer lands that branch through the landing path; a direct push to `main` is refused for every account.

**What stays in the daemon pod.** The registry write token has left the pod: the registry bot's token is not mounted there, so the pod cannot write the registry's packages. The pod still holds the landing bot's token and the promote keys, because the daemon is the landing worker and promotes by those keys. That is the town's inherent trust until the landing worker is split out, which is folded into crow's redesign. The reason is the operator's (2026-11-25, the update-path design): one compromise of the daemon pod must not be enough to roll images of the attacker's choosing. The pod creates the update Jobs and can write `images.yaml`, so the registry write token stays out of it. The registry tag prune apply is by hand: `gt update images prune --apply`, run on the host and not in the pod.

## Future work

These are stated plans and open questions, not running systems.

- **What the gt-cloud deployer becomes.** The deployer is still a Colima profile on the Mac with its own macOS account and launchd jobs, while the rest of the town now runs in the control cluster. What it becomes is undecided: its own Kubernetes cluster, an isolated namespace in the control cluster with its credentials kept apart, or a cloud-side runner. The answer decides where the release bot and the per-app deploy runners live. It is tracked as devops bead `dv-8qse`.
- **Retiring `<rig>/mayor/rig`.** Each rig used to keep a working clone under `mayor/rig` that held its beads directory, directives and plugin source. These are moving to the bare repository, `<rig>/.beads`, `<town>/directives` and a build checkout under `.runtime/`. Until the work is complete a rig may still hold the old directory.

- **Rolling Deployment specs.** The update Job moves images but not specs. The plan: record the render flags in a town file beside `images.yaml`, report drift between a render of the green commit and the live rendered objects, read those objects through the `gt-drift-reader` ClusterRole (`deploy/k8s/drift-rbac.yaml`) that grants `get` and `list` on the kinds the compare reads and nothing else, add the polecat annotation and dev-tag checks to the Job's verify, then let the Job apply a render when only environment, image, annotation, resource and probe fields differ, and raise an attention item for any other difference. It starts from beads `gt-uzllg0`, `gt-67hb1x`, `gt-py6f37` and `gt-k4ldi8`. `gt town cluster drift` reads the admission policy and update RBAC documents embedded from `deploy/k8s`, so a hand-applied object is compared with the file the running binary was built from.
- **Polecats with no bead access.** This is the planned end state of `files` mode: a sandbox seat holds no route to Dolt and runs no `bd` or `gt` call that reads or writes a bead. The task arrives as a file at spawn, and the result leaves as an outbox the host validates and applies. It is tracked from `gt-1m0kb`.

Dolt, the Postgres databases and the retrieval models stay on the Mac by the operator's rule. That rule belongs to the local era. Open question, not a plan: when the town moves to the cloud, where Dolt, Postgres and the retrieval models live is undecided (`~/.claude` bead `claude-q3f.12`). The deploy values already separate a `cloud` environment from the local one (`deploy/k8s/values/cloud`), so the manifests name an environment in one place.

## Reading the live town

Facts that change are read, not written down.

| Question | Where to read it |
|---|---|
| Which rigs exist and their sessions | `gt rig list` |
| How many polecats may run, and of which kind | `polecat_pool` in `settings/config.json` |
| Is dispatch held or stopped | `seat-refill.hold`, `ESTOP` and `ESTOP.<rig>` in the pod's town root, which is the town-state claim (presence is the signal): the dashboard's header chip shows the dispatch hold, and `gt estop status` reports an ESTOP. A copy in the Mac town directory has no effect on the pod |
| Are new landing passes paused | `landing.hold` in the pod's town root, which is the town-state claim (presence is the signal): the health line and the Landings pane show `landings paused` and the file's first line. A copy in the Mac town directory has no effect on the pod |
| What the daemon runs in the cluster | `kubectl --context colima-gt-control -n gt get deploy,pvc,secret` |
| The sandboxes in use | `kubectl --kubeconfig <town>/.runtime/sbx-k8s/kubeconfig -n openshell get pods` |
| What needs a human | the dashboard's Attention pane, or `gt attention` |
| Is the town healthy | `gt doctor` |
| Which image the pod runs | the daemon Deployment's image (`kubectl --context colima-gt-control -n gt get deploy daemon -o jsonpath='{.spec.template.spec.containers[?(@.name=="daemon")].image}'`) or `gt version`; `deploy/values/images.yaml` is the recorded pair, written by the roll |
| Is a roll due | the *deploy-pair-ready* item in `gt attention`, and the `update:` lines in the daemon log |
| What a bead says | `bd show <id>` from the rig that owns its prefix |

## Terms

- **Bead.** A tracked unit of work in the Dolt database, read and written with `bd`.
- **Shaped bead.** A bead with the sections that let an agent build it alone.
- **Rig.** A project the town works on, with its own bare repository and beads database.
- **Polecat.** An agent that builds one bead in a sandbox and ends with `gt done`.
- **Seat.** A slot a polecat runs in. A seat class fixes the model, the sandbox profile and the cap.
- **Overseer.** The Claude session that runs the town day to day.
- **Bird.** A long-lived named Claude session with a handoff bead.
- **Landing.** The daemon's merge of finished work onto `main`.
- **Merge candidate.** The merged tree pushed as `land/<bead>` for the gate to judge.
- **Gate.** The fast test, integration-vet and lint run (`make gate`) that every candidate must pass.
- **Tier sweep.** The run of the slow test tiers, one cycle an hour by default. `daemon.patrols.tier_sweep.interval` sets another interval.
- **Green ref.** The `green/<sha12>` branch published when a whole sweep cycle is green.
- **Promotion.** The fast-forward push of a green commit to GitHub.
- **Attention queue.** The derived list of conditions that need a human.
- **Hold and ESTOP.** The files that stop dispatch. Owned by the overseer (hold) and the operator (ESTOP).
