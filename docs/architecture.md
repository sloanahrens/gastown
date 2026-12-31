# Gas Town architecture

Gas Town builds software with a crew of AI agents and a small set of programs that keep them in line: a person writes down work, agents do it, programs check, merge and publish it, and a person is called in only when a machine cannot decide.

This page is for someone who may operate or adopt a town: it says what the town is made of, how a piece of work reaches `main` and where to read more, and it leaves out numbers that change, such as how many agents may run at once, because each place that needs one says where to read it live ([Operating it](#operating-it)).

Six words appear on nearly every page:

- **Bead:** a record in a database that stands for one piece of work, with a title, a description and a state.
- **Polecat:** an AI agent that builds one bead in its own sandbox.
- **Rig:** one code repository the town works on.
- **Landing:** the daemon's merge of a polecat's finished branch into `main`.
- **Gate:** the build, lint and test check that must pass before a landing.
- **Sweep:** the slower test run over `main`, off until the operator turns it on, that decides which commit is called green.

## Contents

1. [The town in ten lines](#the-town-in-ten-lines)
2. [The four ideas](#the-four-ideas)
3. [The machines](#the-machines)
4. [The control plane](#the-control-plane)
5. [The data plane and the agents](#the-data-plane-and-the-agents)
6. [A piece of work, end to end](#a-piece-of-work-end-to-end)
7. [Attention and the security model](#attention-and-the-security-model)
8. [Operating it](#operating-it)
9. [Terms](#terms)

## The town in ten lines

1. A piece of work is a bead, a record in Dolt that agents read and write with `bd`.
2. The spec dispatcher slings a shaped bead to a polecat in a sandbox.
3. `gt done` marks the polecat's branch ready to land, and it never pushes `main`.
4. The landing worker builds `land/<bead>`, a merge candidate of `main`.
5. `main` accepts the candidate only when two statuses are green on it: `ci / gate (push)`, from `make gate` run by CI, and `om / review`, from om.
6. The merge is pinned to the candidate commit, and the rig's post-land check then runs on `main`.
7. The tier sweep, which the operator turns on, runs the slow test tiers on `main` about once an hour. A commit that is green on every tier is published as `green/<sha12>` for the rigs the operator names, and a fully green sweep also promotes it to GitHub for a rig that has a promote target (the green ref and the promotion are separate settings, so a rig can have either without the other). [Testing](testing.md#the-tier-sweep) says what each stage runs, and [Daemon patrols](guides/daemon-patrols.md) lists its settings.
8. The `images` workflow builds the daemon, polecat and bd gateway images for a published green commit, and a roll Job installs them. GitHub receives a commit by fast-forward only, and promotion waits for neither the images nor the roll. [Cluster deploy](guides/cluster-deploy.md) describes the roll.
9. The Mac holds no town. Its `gt`, `bd`, `om` and `hm` run in the daemon pod through `gt-wrap`, except the calls its config runs natively on the Mac.
10. What a machine cannot decide goes to the attention queue, where a person looks.

### Where to read more

- [Forgejo-primary landing](design/forgejo-primary-landing.md): the landing path on Forgejo, from the candidate branch to the merge.
- [The daemon pod's container engine](design/pod-engine.md): every Docker call the daemon reaches, and the answer the pod gives to each.
- [Escalation protocol](design/escalation.md): severities, `gt escalate`, and how an escalation becomes an attention item.
- [Scheduler architecture](design/scheduler.md): config-driven, capacity-controlled polecat dispatch.
- [Non-sandbox polecat inventory](design/non-sandbox-polecats.md): the code that can still run a polecat on the host, outside the sandboxes.
- [Daemon patrols](guides/daemon-patrols.md): every daemon patrol, what it does, its settings key and its default.
- [State and secrets](state-and-secrets.md): the town-state claim, the Secrets the daemon mounts, and the nightly town-state archive.

## The four ideas

Four ideas carry the whole design.

1. **Work is a bead.** Every task, bug, review finding and escalation is a bead. Agents read and write beads with the `bd` command, never by editing files.
2. **A shaped bead can be built by a stranger.** A bead with a goal, constraints, a gate command and a short list of acceptance boxes can be handed to an agent that knows nothing else. A program (`gt spec lint`) checks the shape, and only shaped beads are handed out automatically.
3. **Nothing reaches `main` except through the landing path.** An agent finishes with `gt done`. The daemon, not the agent, builds a candidate, has a reviewer program read it, runs the gate on a clean machine, and only then merges.
4. **The town watches itself.** Patrols and checks turn "something is wrong" into an item in one queue, the attention queue. A person looks at that queue instead of at logs.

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

The town runs on one Mac. Nearly everything else runs in virtual machines on that Mac, and the machines below are the ones you will see named in logs and commands.

```mermaid
flowchart TB
    subgraph MAC["The Mac (macOS)"]
        direction TB
        SESS["Agent sessions<br/>overseer, birds, crew<br/>(claude in terminals)"]
        LAUNCHD["launchd jobs that start<br/>the VMs and forward ports"]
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
            POLE["Polecat sandboxes<br/>two pods per polecat"]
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

- **The Mac.** It hosts the human-facing sessions (the overseer, the birds and any crew session) and the launchd jobs that start the virtual machines at login, forward ports and watch the host. [The host jobs page](host-jobs.md#the-operators-login) lists each job and the port forward that publishes Forgejo.
- **Docker Desktop.** Four database containers live here because they must survive everything else: `gt-dolt` (every bead), `forgejo-db-1`, `hm-postgres` and `tracker-tracker-db-1`. [The database containers](guides/dolt-container.md#the-database-containers) says what each holds and what to read before changing the Dolt unit.
- **Colima VM `gt-control`.** Colima runs Linux VMs on the Mac. This one holds a single-node k3s cluster (a small Kubernetes), the control cluster. It runs the daemon, the dashboard, the bd gateway, `trackerd`, Forgejo and its two runners, and the tier sweep Jobs. [The control plane](#the-control-plane) covers it.
- **Colima VM `gt-sbx`.** A three-node kind cluster, the sandbox cluster. The OpenShell gateway lives here and creates two pods in namespace `openshell` for each running polecat: the agent pod and its `os-supervisor-<id>` pod ([sandbox rescue](sandbox-rescue-runbook.md)). [The sandbox cluster design](design/k8s-sandboxes.md) has the sizes and the bootstrap rules. [What the render keeps and drops](design/k8s-sandboxes.md#what-the-render-keeps-and-drops) says how the gateway is rendered and what a sandbox can reach, and [VM DNS after a Mac reboot](design/k8s-sandboxes.md#vm-dns-after-a-mac-reboot) says what the start-up repair changes.
- **Colima VM `gt-kind`.** It runs the `gt-local` kind cluster where apps are deployed locally, separate from the control and sandbox clusters. `gt town vms start` starts it with the others.
- **The `gt-cloud` user.** A separate Colima profile owned by its own macOS user that holds the cloud-side keys; see [Future work](#future-work). [The host jobs page](host-jobs.md#the-gt-cloud-user) lists its jobs and schedules, and [Other system users](host-jobs.md#other-system-users) covers `gt-deployer` and `gt-forge`.
- **The retrieval models.** history-man's embedder and reranker run on the Mac through ollama and llama-server, and history-man uses them to search the town's beads, docs and review verdicts.

## The control plane

The control plane decides what runs, schedules the work and merges the result. It runs as Kubernetes workloads in the control cluster. A *pod* is a group of containers, a *Deployment* keeps pods running, a *Job* runs a task to its end, a *CronJob* starts a Job on a schedule, and a *Secret* holds a credential. A *namespace* is a named group of these objects, and the diagram groups them by namespace.

```mermaid
flowchart TB
    subgraph GT["namespace gt"]
        DAEMON["Deployment: daemon<br/>1 replica, strategy Recreate"]
        SOCAT["two socat relays<br/>(registry, OpenShell gateway)"]
        DASH["Deployment: dashboard<br/>same image, serves a read-only page"]
        TRK["Deployment: trackerd"]
        BDG["Deployment: bd-gateway<br/>serves bd calls over HTTP"]
        PE["Deployment: people-eater<br/>1 replica, strategy Recreate"]
        PECJ["CronJob: people-eater-funnel<br/>Mondays 06:00 US Central"]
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
    DAEMON -->|"status, ideas, proposals"| PE
    DASH -->|"weekly report"| PE
    PECJ -->|"scores ideas"| PE
    DAEMON -->|"creates"| UPD
    DAEMON -->|"git push, PR merge, status"| FORGEJO
    RUNNER -->|"runs CI workflows"| FORGEJO
    RUNNERAUX -->|"runs CI workflows"| FORGEJO
    DAEMON -->|"creates"| JOBS
    JOBS -->|"report a summary line"| DAEMON
```

### The daemon

The daemon is one long-running program that keeps the town moving by running a fixed set of jobs on timers. A job on its own timer is a *patrol*, and each firing of that timer is a *tick*. Many jobs run as steps of the *heartbeat*, a pass every 3 minutes. [Daemon patrols](guides/daemon-patrols.md) lists every job.

In the code, `internal/cmd` is the command layer and the logic lives in packages such as `internal/specdispatch`, `internal/sling` and `internal/sandbox`.

The spec dispatcher turns a spec bead, a work bead that passes the spec lint, into a running *polecat*, an agent that works one bead. It gives the bead to a free *seat*, the sandbox pod the polecat works in. [The spec dispatcher](guides/spec-dispatcher.md#seats-and-budget) covers the details.

The landing worker is the only writer of `main`. It builds a *merge candidate*, a throwaway copy of `main` with a ready bead's branch merged in, and lands it only when the CI gate and the review by *om*, the code reviewer, both pass on that candidate. [The path today](design/forgejo-primary-landing.md#the-path-today) lists the steps.

The other patrols include the overrun guard, which stops a seat that runs too long; maintenance of the Dolt databases (SQL databases with Git-style history); the update job, which rolls a new build into the cluster; and the red hold, which stops automatic dispatch while main or the build is unhealthy. Some patrols raise an item in the attention queue, where a person looks.

The *town-state claim* is a persistent volume claim, storage that outlives any one pod. It holds the one copy of the town's files, and the daemon owns it. The Mac holds no town: its `gt`, `bd`, `om` and `hm` run in the daemon pod, except the calls its config runs natively. [State and secrets](state-and-secrets.md#the-town-state-claim) describes the claim.

The Deployment runs one replica with the `Recreate` strategy, so two daemons never write the same town. The *render* is the set of Kubernetes manifests generated from the daemon's values. When the render names a bd gateway, a Deployment that serves bd calls over HTTP, the daemon reaches bd through it. [The daemon Deployment](daemon-container.md#the-daemon-deployment) has the render details.

The render also emits the `bd-gateway-push` Service, which publishes the gateway pod before it is ready. A push URL is refused unless the Service's admission policy is in the same render, through `Values.IncludeStatic`, or the values file attests it is applied, through `Values.BdGatewayServicePolicyApplied`.

### Secrets

The credentials the daemon mounts are Kubernetes Secrets, grouped by kind: the Forgejo bot tokens, the promote keys for GitHub, the om and bd gateway tokens, and the keys for the cloud check, DeepSeek balance and escalation email. The registry tokens are kept out of the daemon pod on purpose. [State and secrets](state-and-secrets.md#secrets) lists them.

### Forgejo and its runner

Forgejo is the git forge the town runs for its own repositories. Forgejo also runs Actions workflows and hosts the container registry, and its database is the Postgres container `forgejo-db-1` ([the database containers](guides/dolt-container.md#the-database-containers) says what it holds). A *runner* executes the jobs of a *workflow*, a file of jobs that Forgejo starts when an event such as a push arrives. Each job runs in a *job image*, a container image. The town runs two runners. The gate runner takes the label `ci-base`, which names the job image with Go and the tools `make gate` needs, and runs two jobs at a time. `make gate` is the fast check every landing must pass. The aux runner takes the label `ci-aux` and runs two jobs at a time, so the post-land and image workflows never queue behind the gate. Workflow files are protected: only named accounts may change them (see [The security model](#the-security-model)). The [runner guide](guides/forgejo-runners.md#the-two-runners) covers the cache volumes and the job image.

### Tier sweep Jobs

The *tier sweep* runs the slower test tiers that `make gate` leaves out. It runs on a timer as Kubernetes Jobs (workloads that run to completion) in the `gt-sweeps` namespace, one cycle an hour by default. [The tier sweep](testing.md#the-tier-sweep) in the testing page lists the stages and what a fully green cycle does.

### The dashboard

The dashboard is a second Kubernetes Deployment (a workload that keeps pods running) of the same image. It serves a read-only page and mounts the same state as the daemon. Nothing publishes it. An operator reaches the page through a port-forward, a tunnel from a local port into a Kubernetes Service, at `http://127.0.0.1:8787/`. The [dashboard guide](guides/dashboard-and-tracker.md#the-dashboard) covers its feeds and tokens.

Metrics are files. The town-metrics plugin runs hourly, `gt metrics snapshot` appends a record to `<town>/.runtime/metrics/snapshots.jsonl`, and `gt metrics analyse` rebuilds `<town>/.runtime/metrics/latest` daily ([metrics](metrics.md)). The dashboard computes its cost and plan panels from files under `<town>/.runtime`.

### The tracker

The tracker is an issue service the town owns: `trackerd` over its own Postgres. The route table says which rigs it serves, and the other rigs stay on Dolt. [Its guide](guides/dashboard-and-tracker.md#the-tracker) and [ADR 0006](adr/0006-tracker-replaces-dolt-backed-beads.md) hold the detail.

### people-eater

people-eater is a Deployment and a Service in namespace `gt`. Its pod runs the `serve` command: one replica under the `Recreate` strategy, so two pods never open its SQLite ledger at once, serving HTTP on port 8080 with a `/healthz` health check. Its ledger, execution files and Claude config live on a ReadWriteOnce claim, and its Secret holds the DeepSeek key, the caller list, prices, a Claude token and the funnel's token and profile. Callers authenticate with a bearer token. It reports the month's spend against its soft and hard caps at `/v1/status`, the weekly report of drafts, scored ideas and held cards at `/v1/weekly`, and held proposals at `/v1/proposals`, where `POST /v1/proposals/<id>/decision` records an approved or rejected decision. Its NetworkPolicy admits only the daemon, dashboard and funnel pods on the service port, and egress reaches cluster DNS and public TCP 443 only.

The CronJob `people-eater-funnel` runs every Monday at 06:00 US Central (the cluster's clock) in namespace `gt` from the same image, with `Forbid` concurrency and a 30-minute deadline. Its pod runs two containers: the funnel fetches Hacker News candidates, scores them through the people-eater Service, and writes candidates, scores and the seen list to the shared data claim; `people-eater-draft` runs the draft command, writing the week's drafts and cards under the shared data claim. Nothing may connect to the funnel pod; its egress reaches only cluster DNS, public TCP 443 for the Hacker News API, and the people-eater Service port.

The daemon patrol `people_eater` reads the token file and fetches `/v1/status`; when the token file is absent it logs that the town is unconfigured and checks nothing. It raises an alert under the key `people_eater:soft` when the month's spend has reached the soft threshold, and `people_eater:unreachable` after three consecutive failed checks; a good reading clears those two keys when it did not raise them. When idea filing is on, it files the week's try-rated ideas as beads, at most five per week; when proposal filing is on, it files held proposals as beads, and a token refused on `/v1/proposals` raises `people_eater:proposals_auth`, which a proposals step without an auth refusal clears.

The dashboard reads the weekly report through its executive reader and shows it in the Executive section: the month's spend against its cap, the week's drafts and scored ideas, and the held cards.

## The data plane and the agents

### The data plane

Dolt is a SQL database server with git-style history, and it holds every bead: one database for each rig's beads and one for the town. It runs in a Docker Desktop container on the Mac, and if it is down the town cannot read its work. [The database containers](guides/dolt-container.md#the-database-containers) lists each container.

Every 15 minutes the `jsonl_git_backup` patrol exports each database to JSONL and pushes it to a separate git repository; its scrub removes noise and is not a secret filter. Nightly maintenance takes a native `dolt_backup` of every database ([restoring a database](dolt-restore.md)), and the tracker has its own nightly dump ([restoring the tracker](tracker-restore.md)). The only routine history rewrite is the rolling squash, for the databases listed in `scheduled_maintenance.squash`, which archives first ([offline history procedures](dolt-history-offline.md)). The `wisp_reaper` patrol closes and later deletes old wisps and closes stale issues ([daemon patrols](guides/daemon-patrols.md)).

Agents do not open Dolt. They run `bd`, the command that reads and writes beads. When `BD_GATEWAY_URL` is set, `bd` sends each call to the *bd gateway*, a service that runs it against Dolt over HTTP, checks the caller's token class (which limits the verbs a token may run) and writes it to a call log. When the variable is unset, `bd` talks to Dolt directly. Only a few programs read Dolt by SQL: the daemon's export and maintenance, and `hm sync`. History-man, or `hm`, is the town's search index over beads, docs and review verdicts. Forgejo, history-man and the tracker keep their own Postgres databases, but beads stay in Dolt. [The gateway protocol](design/bd-container.md#the-gateway-protocol) describes the calls.

### The agents

An agent is a Claude Code session or a similar model session with a name and a job. What each kind may write differs.

- **The overseer** runs the town day to day. It releases held beads and keeps the dispatch hold file. The emergency stop files belong to the operator alone.
- **Birds** are long-lived named sessions that work for the operator under the overseer. They research, write designs, file shaped beads and build work in their own worktrees. A bird lands work by the same path as everyone else and never pushes `main`.
- **Crew sessions** are a person's own working sessions, each in its own worktree.
- **Polecats** each build one bead in a sandbox, finish with `gt done` and are removed.

Programs are not agents. The landing worker in the daemon is the only writer of `main`. om, the reviewer, reads each merge candidate and returns a verdict, and hm answers searches. [The security model](#the-security-model) lists the acts reserved for a person. Mayor, deacon, witness, refinery, boot, dog and steward are retired, and nothing runs them.

### Bead access

A *seat* is the slot a polecat runs in, and a seat always runs in `files` mode. Its task is staged in `TASK.md`. It writes its bead changes to an *outbox*, the files `result.json` and `notes.md`, and the host applies the outbox when the seat ends. With the outbox poll patrol on, an escalation is applied while the seat still runs ([daemon patrols](guides/daemon-patrols.md)). A seat's settings drop the hooks that would read beads, and its sandbox has no route to Dolt. The seat classes, caps and models are in [the spec dispatch settings](reference.md#spec-dispatch-polecat_pool).

### How a polecat is isolated

A sandbox is a pod that the OpenShell gateway creates from a profile. The profile sets the image, the resource limits, a network policy and the model provider for the seat. The policy denies by default, and [the security model](#the-security-model) lists what a sandbox may reach. The sandbox's town carries the town's formulas, so each polecat can build its own checklist from them. [What the render keeps and drops](design/k8s-sandboxes.md#what-the-render-keeps-and-drops) says how the gateway is rendered.

### Rigs and repositories

A *rig* is one project the town works on: a git repository with the town's bookkeeping, such as a bare repository, a beads directory, settings and worktrees. The rule is Forgejo first, GitHub second. The town's primary remote is its own Forgejo, where landing, review and CI all happen. GitHub is a published mirror, and a rig's `main` reaches it only as a fast-forward of a commit that the tier sweep, or `gt promote`, has called green. Only a rig whose settings name both a promote target and a promote key publishes, and those keys are [Secrets](state-and-secrets.md#secrets) that the daemon mounts. Every other rig stays on Forgejo. The steps are in [the Forgejo landing design](design/forgejo-primary-landing.md#the-path-today), and [the tier sweep](testing.md#the-tier-sweep) says what counts as green. Agents work in worktrees, never in the rig root ([working directories by role](reference.md#working-directories-by-role)), and `gt rig list` shows the rigs ([reading the live town](#reading-the-live-town)).

## A piece of work, end to end

This is one bead's path from filing to a running cluster. The chart shows the order of the calls, and the text names the human gates and the rejection loop.

```mermaid
sequenceDiagram
    autonumber
    actor H as Person
    participant B as Beads (Dolt)
    participant S as Spec dispatcher
    participant P as Polecat (sandbox)
    participant L as Landing worker
    participant O as om (reviewer)
    participant F as Forgejo
    H->>B: file a shaped bead
    S->>P: sling the bead to a free seat
    P->>B: gt done: push branch, ready to land
    L->>L: merge the branch into a candidate of main
    L->>O: review the candidate
    O-->>L: verdict
    alt rejected by om or a red gate
        L->>B: write the rejection, back for rework
    else approved and green
        L->>F: push land/bead, ci runs make gate
        L->>F: merge to main, pinned to the candidate
    end
```

A person files a *shaped* bead, one with Goal, Constraints, Out of scope, Gate, Size and Acceptance sections, and `gt spec lint` checks that shape. The spec dispatcher, a daemon program, lints the ready beads on each tick and *slings* a clean one to a free *seat*, the slot a polecat runs in. A dispatch hold file, an emergency stop file or a `split` label keeps a bead off a seat until a person acts. The rules are in [the spec dispatcher guide](guides/spec-dispatcher.md#gt-spec-dispatch), and its [seats and budget](guides/spec-dispatcher.md#seats-and-budget) section has the limits.

The polecat is an AI agent in its own *sandbox*, a pod with its own worktree and a network policy that denies by default. A sandbox pulls the polecat image by the digest the daemon pod records, not by a tag. It reads its task from `TASK.md`, edits files in its worktree and writes the tests. When it is done it runs `gt done`, which checks that the changed Go files parse and are gofmt-formatted (a sandbox has no Go toolchain), pushes the branch to Forgejo, the town's own git host, and marks the bead ready to land; the landing gate builds, lints and tests. A crew member's `gt done` runs `make presubmit` first. It never merges and never pushes `main`.

The landing worker is a daemon program and the only writer of `main`. It takes the first ready bead of its rig in queue order (a P0 first, then the earliest submission) and merges the branch into a throwaway worktree of `main`. That tree is the *merge candidate*. Before anything is pushed, *om*, the reviewer program, reads the candidate and returns a verdict. A head that changes `.om.json`, the context file that config names, or `.forgejo/` from a branch outside `crew/` waits for a person before om runs at all.

An approved candidate is pushed as `land/<bead>`, and the `ci` workflow runs `make gate` on that exact commit, so the gate tests what would become `main`. When `ci / gate (push)` and `om / review` are both green, the worker opens a pull request from `land/<bead>` to `main` and merges it, pinned to the candidate commit. It then records the landing on the bead and closes the bead. [Forgejo-primary landing](design/forgejo-primary-landing.md#the-path-today) gives the steps in order.

A rejection loops back to the start. If om rejects the candidate, or the gate turns red, nothing lands. The worker writes the findings on the bead and hands it back for rework, and a later polecat reworks the branch and submits it again through the same path. A bead rejected twice raises an attention item, and repeated refusals of one kind go to the overseer, the agent that runs the town day to day. [The rejection record](design/forgejo-primary-landing.md#rejection) shows what the worker writes.

After the merge, the `post-land` workflows run on `main`. A red verdict raises a red-main item in the [attention queue](#attention-and-the-security-model), the one list where the town asks a person for help, and it can revert the landing. On a schedule, the tier sweep runs the slow test tiers on `main`. When every tier passes for a commit of a rig the sweep covers, the daemon publishes `green/<sha12>` on Forgejo. A rig with a promote target also gets that commit as a fast-forward push to its GitHub `main`. The push is never a force push, and a commit reaches GitHub only after the sweep or `gt promote` has called it green. [The tier sweep](testing.md#the-tier-sweep) says what each tier runs.

The `images` workflow then builds the daemon, polecat and bd gateway images for the green commit. An update Job named `gt-update-<sha12>`, started by the update patrol or an operator, rolls the cluster to those images one component at a time. If a step fails, the Job puts the previous images back. [The update runbook](guides/gt-update.md#what-the-job-does) has the steps, and [the cluster deploy guide](guides/cluster-deploy.md) covers changes the roll never makes.

A person stays in the path at these points:

- shaping a bead, and holding or splitting one;
- a head that changes `.om.json`, the context file it names, or `.forgejo/` from outside `crew/`, before om runs;
- a landing that touches a risk path, which a person reviews afterwards through the attention queue;
- a change to a CI workflow file;
- a change to a Deployment's spec, or to a policy, Role or Secret.

## Attention and the security model

The *attention queue* turns the town's signals into one list. Its state, acknowledgements and events are files under `<town>/.runtime/attention/`. Each heartbeat, collectors return the items whose condition holds now, such as a stuck landing, red main or an image pair ready to roll. Reconcile keeps the first time each item was seen and drops the ones that cleared. A person or the overseer acknowledges an item with a disposition, and `gt attention` hides it until its condition clears (`--all` shows it). Each `gt escalate` files a bead. How an escalation is routed and pushed is in [the escalation design](design/escalation.md). A question that needs a decision is filed as an item and not as a chat message, so it survives the session that asked it. The overseer's beat refuses to run when it cannot read the acknowledgements, while any item is unacknowledged or an escalation is open, and once none are, while the town is stalled (no polecat seat running, a ready backlog). [The attention queue](reference.md#attention-queue) lists the items.

### The security model

Agents can be wrong or compromised, so the town limits what each one can reach.

| Asset | Who holds it | What protects it |
|---|---|---|
| `main` | The landing worker, the only writer | A pull request from `land/<bead>` with both required statuses green, merged pinned to the candidate commit ([merge](design/forgejo-primary-landing.md#merge)). A direct push to `main` is refused for every account and raises a *direct push* item. |
| Workflow files in `.forgejo/` | A human only | A pre-receive hook in Forgejo, since branch rules miss a new branch that adds a workflow file. It refuses any change except the human's own, a landing bot's carry of a reviewed change to `main`, a polecat's push to `polecat/` or `land/` refs, and the green ref publisher ([the hook](design/forgejo-primary-landing.md#what-protects-the-workflow-files)). |
| Bot tokens and GitHub deploy keys, except the registry bot's | The daemon, as [Secrets](state-and-secrets.md#secrets) | One account per bot, each with the narrowest token that works: the landing bot pushes `land/**` and merges, polecats push work branches, a viewer reads, a registry bot pushes images. Agents never see a raw secret. |
| Registry write and delete tokens | The registry bot; the prune CronJob for delete | Neither is in the daemon pod, because the pod creates update Jobs and can write `images.yaml`, and one compromise of the pod must not be enough to roll images of the attacker's choosing ([Secrets](state-and-secrets.md#secrets)). |
| Landing bot token and promote keys | The daemon pod, which is the landing worker | The pod's own boundary: polecats run in separate sandbox pods that do not mount them. The daemon needs them to land and promote, so this trust stays until the landing worker is split out of the daemon. |
| Forgejo admin and cloud admin credentials | A human | No agent holds them. |

**Sandboxes.** A polecat's pod denies traffic by default. Its network reaches only the named Services (Forgejo, the tracker and the control-plane host), its seat's model provider and, read only, the Go module proxy and checksum database, `storage.googleapis.com`, the npm registry and Google Fonts. A seat's outbox, `result.json` and `notes.md`, is applied to the bead by the host when the seat ends, or sooner for an escalation in it.

**Guards against silent failure.** A safety check answers pass, fail or unknown, and a check that cannot read its input never reports pass.

**Stop switches.** The *dispatch hold* file stops new work from being handed out. The *landing hold* file, `landing.hold` at the town root, stops new landing passes, and the pass in flight finishes. Its first line is the reason the health line shows `landings paused`, and a file that cannot be read holds. The scheduled maintenance gc takes its own in-process landing hold once a database is due. `landing.hold` does not show it, because it is not a file. The hold lasts through the Dolt lock wait, the quiet guard and each database's gc, and is released on every exit, including a deferral. Its wait for in-flight passes is bounded at 15 minutes (`maintenanceGCHoldBound`); a pass that outlasts it defers the gc to a later tick. The *ESTOP* files stop dispatch and restarts for the town or one rig, and signal no running session. The overseer owns the dispatch and landing holds, and the operator owns the ESTOP files. The daemon also holds dispatch by itself under the *red hold*, which applies while main or the build is unhealthy ([red hold](guides/daemon-patrols.md#notes-on-each-patrol)), and under the *boot gate*, the start-up check that Dolt, Forgejo and the container engine answer. It takes its own landing holds for an upgrade restart, an om rebuild and a shutdown drain. A *roll* moves the cluster to new images, and it takes the landing hold for its apply, and `gt town runner roll` and `gt town cluster roll` each release it on every exit, a failed step and a signal included ([the roll](guides/cluster-deploy.md#the-roll)).

**What humans do by hand.** Some acts stay with a person: changing a CI workflow file, pushing release and teardown tags, holding and rotating the Forgejo admin and cloud admin credentials, copying the reviewed `images` workflow into place, and applying cluster manifests ([apply](guides/cluster-deploy.md#apply), [policies, RBAC and Secrets](guides/cluster-deploy.md#policies-rbac-and-secrets)). A workflow change reaches `main` when the human pushes a branch under their own account and the overseer lands it. The *auth broker*, `gt-approve`, runs some of them, one named rule per run ([operator-only acts](design/forgejo-primary-landing.md#operator-only-acts)).

## Operating it

The guides own the procedures: [cluster deploy](guides/cluster-deploy.md), [the update runbook](guides/gt-update.md), [daemon patrols](guides/daemon-patrols.md), [state and secrets](state-and-secrets.md), [the spec dispatcher](guides/spec-dispatcher.md), [testing](testing.md) and [the CLI reference](reference.md).

### Reading the live town

The town's files are in the pod, so a copy of a hold or ESTOP file in the Mac town directory has no effect on the pod.

| Question | Where to read it |
|---|---|
| Which rigs exist and their sessions | `gt rig list` |
| How many polecats may run, and of which kind | `polecat_pool` in `settings/config.json` |
| Is dispatch held or stopped | `seat-refill.hold`, `ESTOP` and `ESTOP.<rig>` in the [town-state claim](state-and-secrets.md#the-town-state-claim), where presence is the signal; the dashboard's header chip shows the hold, and `gt estop status` reports an ESTOP |
| Are new landing passes paused | `landing.hold` in the same claim; the health line and the Landings pane show `landings paused` |
| What the daemon runs in the cluster | `kubectl --kubeconfig <kubeconfig of the read-only identity> --context gt-bird-read -n gt get deploy,pvc` (`bird-read` has no Secrets) |
| The sandboxes in use | `kubectl --kubeconfig <town>/.runtime/sbx-k8s/kubeconfig -n openshell get pods` |
| What needs a human | the dashboard's Attention pane, or `gt attention` |
| Is the town healthy | `gt doctor` |
| Which image the pod runs | the daemon Deployment's image (`kubectl --kubeconfig <kubeconfig of the read-only identity> --context gt-bird-read -n gt get deploy daemon -o jsonpath='{.spec.template.spec.containers[?(@.name=="daemon")].image}'`); the recorded pair is `deploy/values/images.yaml` in the town's gastown rig, which the roll writes |
| Is a roll due | the *deploy-pair-ready* item in `gt attention`, and the `update:` lines in the daemon log; [the roll](guides/cluster-deploy.md#the-roll) |
| What a bead says | `bd show <id>` from the rig that owns its prefix |

### Future work

These are stated plans and open questions, not running systems.

- **The gt-cloud deployer.** It is still a Colima profile on the Mac. What it becomes (its own cluster, a namespace or a cloud runner) is undecided and unowned.
- **Retiring `<rig>/mayor/rig`.** Its contents are moving to `<rig>/.beads`, `<town>/directives` and `.runtime/`. Until then a rig may keep the old directory, which no agent commits in.
- **Rolling Deployment specs.** The update Job moves images, not Deployment specs. Render flags and drift reporting are built ([the cluster deploy guide](guides/cluster-deploy.md)); letting the Job apply a render is not, and no bead carries it.
- **Data services.** Dolt, the Postgres databases and the retrieval models run on the Mac today. Dolt runs as the `gt-dolt` container of `deploy/data/docker-compose.yml`, and the daemon pod reaches the Mac's Ollama (`deploy/k8s/daemon/daemon.go`). Where they live in the cloud is undecided (deferred bead `claude-q3f.12`, in the `claude-beads` rig). The deploy values already name a `cloud` environment (`deploy/k8s/values/cloud`).

## Terms

- **Bead.** A tracked unit of work in Dolt, read with `bd`.
- **bd gateway.** The service that runs `bd` calls over HTTP for callers, checking token class and verb.
- **gt-wrap.** The Mac's wrapper for `gt`, `bd`, `om` and `hm`. It runs calls in the daemon pod unless its config runs them natively ([the town-state claim](state-and-secrets.md#the-town-state-claim)).
- **Shaped bead.** A bead with the sections an agent needs to build it alone.
- **Rig.** A project the town works on, with its own bare repository and beads database.
- **Polecat.** An agent that builds one bead in a sandbox and ends with `gt done`.
- **Seat.** A slot a polecat runs in, with a class that fixes its model, profile and cap.
- **Overseer.** The session that runs the town day to day.
- **Bird.** A long-lived named session with a handoff bead.
- **Landing.** The daemon's merge of finished work onto `main` ([landing](design/forgejo-primary-landing.md#landing)).
- **Merge candidate.** The merged tree pushed as `land/<bead>` for the gate to judge ([landing](design/forgejo-primary-landing.md#landing)).
- **Gate.** The fast `make gate` run every candidate must pass ([the gate](design/forgejo-primary-landing.md#the-gate)).
- **Tier sweep.** The slow test tiers run on `main`, once an hour by default ([the tier sweep](testing.md#the-tier-sweep)).
- **Green ref.** The `green/<sha12>` branch published when a sweep cycle is fully green ([sweep](testing.md#the-tier-sweep)).
- **Promotion.** The fast-forward push of a green commit to GitHub ([sweep](testing.md#the-tier-sweep)).
- **Deploy pair.** The daemon and polecat image digests of one green commit, plus the bd gateway's when built. `deploy/values/images.yaml` in the town's gastown rig records them. An ok roll also writes `deploy/daemon/secrets.yaml` into that checkout, from the pinned commit.
- **Roll.** The move of the cluster to a deploy pair. The `gt-update-<sha12>` Job moves `trackerd`, then the bd gateway, then the daemon and the dashboard, in that order. A render or runner change between image rolls reaches the cluster by plan and apply; both `gt town runner roll` and `gt town cluster roll` only preview, with `--dry-run` ([the roll](guides/cluster-deploy.md#the-roll)).
- **Attention queue.** The derived list of conditions that need a human.
