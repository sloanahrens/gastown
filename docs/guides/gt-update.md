> Status: current (2026-11). The operator's runbook for `gt update`: what the job does, how to run and read it, how to switch the daemon's trigger, and what to do when a run dies or ends badly.

# gt update: the operator's runbook

`gt update` installs the latest gt build and its sandbox image, runs the town's
maintenance, waits for the daemon to restart, verifies the town, and lifts the
dispatch hold — one job, in its own process. A run holds the update lock under
`.runtime/update/` in the pod's town root, so two runs cannot overlap; a second
one exits at once and names the run holding it. The job moves images only; a change to a Deployment's spec, a policy, a Role or a Secret goes through [the cluster deploy guide](cluster-deploy.md).

Before the first hand run on a town, read [Installing gt](../INSTALLING.md): it
covers installing the binary and the daemon, and the restart command used
below.

## What a run does

The run decides a plan from the town's state — the installed build against
main, whether the image is published — and prints one line per step saying
whether it will run and why. `gt update` never runs the maintenance step: the
daemon's reconciler is the trigger for the maintenance. A daemon running as a
pod (`--pod-context` or `--pod-in-cluster`) starts its due maintenance on the
check that finds the roll due, returns instead of blocking, and launches the
roll on a later check once the cycle has ended. Every outcome that ends the
step — done, deferred or failed — is logged and the roll launches either way.
While the reconciler is off or shadow, no maintenance cycle starts. `--dry-run`
stops after the plan.

| Step | What it does | When it skips |
|------|--------------|---------------|
| drain | Takes the dispatch hold if no hold exists, then waits up to 30 minutes for working polecats to finish. A working seat silent for 5 minutes counts as drained; no seat is ever stopped. | No install is planned; or the daemon runs as a pod, which drains itself on stop. |
| maintenance | Nothing: `gt update` starts no maintenance cycle. The daemon's reconciler runs the maintenance when a duty is due; a pod starts its due maintenance before the roll and launches the roll on a later check once the cycle has ended. | Always. |
| install | Builds and installs the target build and publishes its sandbox image. | The installed build is main and its image is published. |
| restart | Waits up to 15 minutes for the daemon to report the new build. | No install is planned. |
| verify | Checks the installed gt, the running daemon and the image label against the target build, and that the town health line reads green. | No install is planned, or the restart timed out. |
| lift | Releases the dispatch hold if this run created it. | No install is planned, or the daemon runs as a pod, which drains itself on stop; a hold someone else set is left in place. |

A run ends:

- **ok** when the run finished with nothing failed, deferred or aborted; work
  that was not due was skipped.
- **partial** when a step fell short without stopping the run: a restart that
  timed out, or a verify check that failed. An install the plan made still
  happened.
- **aborted** when the run stopped without installing: the drain did not
  finish, the hold could not be taken, or the installer was busy.
- **failed** when the install failed — the town keeps running on the old
  binary — or when a hold the run owned could not be released, which leaves
  dispatch stopped until someone removes the file.
- **interrupted** when the run received Ctrl-C or SIGTERM. A hold the run owns
  is released on the way out.

## Running it by hand

Print the plan first; it writes no record and runs no step:

```bash
gt update --dry-run
```

Then run it:

```bash
gt update
```

```bash
gt update --skip maintenance
gt update --only install
gt update --force
```

- `--skip <step>` skips a step and is repeatable. Skipping install also skips
  drain, restart, verify and lift; skipping drain also skips lift.
- `--only <step>` keeps only the named steps and is repeatable. A named step
  the plan found no work for still skips; `--force` is what makes an install
  run.
- The selectable steps are `drain`, `maintenance`, `install`, `restart`,
  `verify` and `lift`. The plan itself is always decided before them.
- `--force` plans an install even when the installed build is main and its
  image is published.
- `--json` prints the final record as JSON instead of the text report.
- `--from-daemon` records the run's source as daemon. The daemon's trigger
  passes it; a hand run leaves it off.

| Exit | Meaning |
|------|---------|
| 0 | the run ended ok, or `--dry-run` printed the plan |
| 1 | the run failed, or it could not make its plan or write its record |
| 3 | the run ended partial |
| 4 | the run was aborted |
| 5 | another run holds the update lock; nothing ran |
| 130 | the run was interrupted |

## Holding rolls for a sitting

To hold update rolls for a deployer sitting, set the roll hold instead of
switching `daemon.patrols.update.enabled` off; leave `patrols.update.enabled`
true throughout. Set it where the daemon runs; the owner is `BEADS_ACTOR`:

```bash
kubectl -n gt exec deploy/daemon -c daemon -- env BEADS_ACTOR=town/crew/<name> \
  gt update hold --reason "<which sitting and why>"
```

An empty owner or reason, or a second hold while one is set, is refused and
writes nothing.

The hold stops the pod daemon from starting a new roll: it reads the hold
before creating an update Job, and a daemon outside a pod does not read it.
It does not stop an update Job already running, nor a hand-run `gt update`,
and it is not the dispatch hold (`seat-refill.hold`). Check for a running Job
and the `roll hold:` line of `gt update status`; wait for an active Job to end:

```bash
kubectl -n gt get jobs -l app.kubernetes.io/name=gt-update
gt update status
```

`gt update status` prints a `roll hold: <owner> since <time>: <reason>` line
while a hold is set. The hold is a file under the update state directory, so
it stays across daemon restarts. After two hours `gt attention --all` shows a
medium item naming the owner, the reason and the age; nothing lifts the hold
by itself.

Lift it when the sitting is done with the same exec:

```bash
kubectl -n gt exec deploy/daemon -c daemon -- env BEADS_ACTOR=town/crew/<name> \
  gt update release
```

It prints `roll hold released` or `no roll hold was set`.

## Holding tier sweeps

Beside the roll hold above, the sweep hold is a second named hold, on the town
the command runs in. Set and lift it where the daemon runs, with the owner from
`BEADS_ACTOR`. The tier sweep obeys the sweep hold: while it is set the daemon
starts no tier sweep, and a sweep already running finishes:

```bash
kubectl -n gt exec deploy/daemon -c daemon -- env BEADS_ACTOR=town/crew/<name> \
  gt sweep hold --reason "<why>" --for 2h
kubectl -n gt exec deploy/daemon -c daemon -- env BEADS_ACTOR=town/crew/<name> \
  gt sweep release
```

`--for` is required and lasts at most four hours; an empty owner or reason, a
missing or invalid `--for`, a duration over four hours, or a second hold while
one is set is refused and writes nothing. `gt sweep hold` prints the owner, the
reason and the time the hold ends; `gt sweep release` prints `sweep hold
released` or `no sweep hold was set`. It does not stop a sweep already running.

## Reading a run

`gt update status` prints the current or last run's record. It takes no lock,
writes nothing and runs nothing.

```bash
gt update status
```

```text
run 20261103T195300Z-1a2b3c4d (manual): running
started 2026-11-03T19:53:00Z, last heartbeat 1m30s ago
target 01234567 (installed fedcba98)
hold: gt update 20261103T195300Z-1a2b3c4d: draining
  drain: ok
  install: running
```

A running record prints its start and heartbeat age; a finished one prints when
it ended. The hold line appears only when the run owns the hold. With no
record, the command prints `no gt update has run`.

```bash
gt update status --json
```

`--json` prints the whole recorded state as indented JSON — the record the
daemon and the dashboard read.

The dashboard draws the run as a chip in the header beside the hold chip. While
a run is in flight the chip is amber and reads `update: install 8m`, or
`update: starting 5s` before the first step names itself. Past three minutes
without a heartbeat it reads `update stalled`. A finished run that ended
failed, partial or aborted keeps an amber chip naming the outcome; an
interrupted run is quiet; an ok run, and a town with no update record, shows no
chip. Hovering a chip lists the run id and source, then one line per step with
its result and detail; the stalled chip leads with the time since the last
heartbeat.

Files under `.runtime/update/` in the pod's town root:

| File | Holds |
|------|-------|
| `state.json` | The current run's record: run id, source, start, heartbeat and end times, target and installed builds, each step's plan, result and detail, the current step, the hold and its note, and the outcome. Rewritten atomically at every step; `gt update status` and the dashboard read it. |
| `state.json.next` | The staging file of a write in progress; absent except during a publish. |
| `history.jsonl` | One JSON line per finished run: the same record plus `durations_ms` for each step. |
| `lock` | The exclusive lock a running job holds. The kernel drops it when the process exits, so a dead job leaves no lock. |
| `roll-maintenance.json` | The pre-roll maintenance outcome the daemon writes before it launches a pod roll: JSON with `outcome`, `detail` and `at`, mode 0600, replaced atomically. The daemon the roll starts reads it, because the old pod's memory dies with it, and raises the pre-roll attention item for an outcome other than done. A record older than 24 hours, or an empty or `done` outcome, raises nothing; one that does not parse, or is stamped more than a minute in the future, is an error named in the attention source, never a silent skip. |
| `archive-request`, `archive-result.json` | The archive-now command's request and the daemon's answer. The names are their own so a daemon that predates archive-now never reads them. |
| `launch-<timestamp>.log` | The output of a run the daemon launched, one file per launch. A hand run writes its output to the terminal. |

## The daemon trigger

The daemon decides when an update is due. The trigger is off unless
`patrols.update.enabled` is true. The block is in the pod's town root's
`settings/config.json`, under `daemon` — operator-owned runtime settings, not a
file in this repository. A town not yet on the two-file layout keeps the same
document in `mayor/daemon.json` in that root.

```json
{
  "daemon": {
    "patrols": {
      "update": {
        "enabled": true,
        "min_interval": "3h",
        "max_runtime": "2h"
      }
    }
  }
}
```

| Key | Default | Meaning |
|-----|---------|---------|
| `enabled` | `false` | Whether the daemon decides when an update is due. Absent means off. |
| `window` | — | Retired: accepted and ignored, and the load warns to remove it. The update job has no window. |
| `min_interval` | `3h` | How long after a run ends before main moving with a landing waiting makes the next run due. A Go duration from `30m` to `24h`. |
| `max_runtime` | `2h` | How long a run may last before the daemon escalates `update:overrun`. A Go duration from `10m` to `12h`. |

An update is due at any time when main differs from the installed build, at
least one landing waits to deploy, and `min_interval` has passed since the last
run ended. The daemon launches nothing while a run is in progress, while an
install marker is pending, or in standby — the town ESTOP or a waned Ring.

A run that ended failed or aborted on main's current target holds the rule:
nothing launches until main moves to a new target or a run succeeds, and the
reason says to run `gt update` by hand. A town with no gt source checkout has
no main to read and no build to install, so nothing launches there either;
restore the checkout to bring the trigger back.

The daemon reloads the patrol config at its next heartbeat after the settings
file changes (`reloadPatrolConfig` in `internal/daemon/patrol_reload.go`,
gt-6frjqf), so `enabled` true or false, and the other keys the update trigger
reads on each pass, take effect without a restart. A settings file that does not
parse keeps the previous config in force, and the daemon raises the
`config-parse-failed` attention item until the file loads.

Two things still need a restart, and the command below is for those cases only.
A patrol that was off when the daemon started has no ticker, so a reload that
switches it on logs `patrol <name> is switched on by this reload` and the patrol
starts at the next daemon restart. A value a reader keeps across ticks — an
interval read once at start, the Dolt server manager's config — holds until a
restart. Restart the daemon between landing passes:

```bash
gt daemon restart
```

Switching `enabled` to false hands the decision back: `rebuild_gt` makes install
decisions again, and the reconciler starts the maintenance cycle when a
maintenance duty is due — the configured window
(`patrols.scheduled_maintenance.window`, the old `03:00` schedule) no longer
starts it.

### In a pod: the roll starts as a Job

A daemon that runs as a pod (`KUBERNETES_SERVICE_HOST` is set) does not start a
roll as a child process. The roll replaces the pod that would own that child, so
the daemon creates the roll as a Job in namespace `gt` instead. The Job is
`gt-update-<sha12>`, rendered from `deploy/k8s/update-job` for one pair-ready
green commit and run with the daemon image the values file records for the
running commit. The same commit names the same Job, so a second launch of it
finds the first and starts nothing.

- The switch is the same `patrols.update.enabled`. Off, a pod creates no Job,
  and the daemon logs `update: off in this pod` once per start.
- On, a roll is due by the rule above and only when a pair-ready commit is
  ahead of the running commit. A commit with only one of its two images
  published, or one equal to or older than the running commit, starts nothing.
- The daemon also holds a roll while a `gt-update-*` Job for any commit is
  still active, while main's tip is red, while main's verdict is unknown, or
  while main's verdict is still pending past the bound in
  `internal/daemon/update_job.go`. A read that fails holds the roll too.
- A Job the cluster already holds for the commit counts as already launched,
  whether it is running, completed or failed. So a commit whose Job failed is
  not rolled again by the daemon. To retry it, delete that Job first:
  `kubectl -n gt delete job gt-update-<sha12>`.
- A create the cluster refuses, or does not answer within 30 seconds, parks the
  commit after that first failure: it starts nothing, is logged once, and is not
  created again. A newer pair-ready commit un-parks it, and so does an update Job
  for the commit in the cluster, created by the daemon or by hand; a restart
  drops the park.
- The pre-roll maintenance cycle runs in the daemon process; the flag that marks
  it running, the time the daemon started it and the hold it puts on the roll
  are memory only. A restart mid-cycle ends the cycle and clears all three. The
  new daemon judges the duties again, and a cycle that did not complete is still
  due.
- A daemon outside a pod keeps the detached `gt update --from-daemon` child.

The Job's pod runs the commit's images through `gt update images` and then
`gt update`, as the `gt-update` ServiceAccount. The RBAC it runs under, and what
the daemon's grant to create Jobs reaches, are in the header of
`deploy/k8s/update-rbac.yaml`; what bounds the grant is in the header of
`deploy/k8s/update-admission.yaml`.

The Job's containers set git's credential helper in their environment. Git then
reads main's tip with the viewer token the Job mounts read-only.

With the daemon's bd gateway configured, the Job also carries `BD_GATEWAY_URL`
and `BD_GATEWAY_TOKEN_FILE`, and it mounts the daemon-class gateway token Secret
read-only, so its `bd` answers the pre-swap handshake through the gateway. The
admission policy `deploy/k8s/update-admission.yaml` pins `BD_GATEWAY_URL` to two
addresses: `http://192.168.5.2:7440` and `http://bd-gateway.gt.svc:7440`. The
policy `deploy/k8s/bd-gateway-service-admission.yaml` holds the `bd-gateway`
Service to ClusterIP with no external address, so nothing wider is admitted.

#### What the Job does

When the images workflow has published a green commit's daemon and polecat
images as a pair, and the pair is newer than the running commit, the attention
queue gains a *deploy-pair-ready* item. A green commit that changes only
documentation, markdown, test sources or testdata raises none, since the update
patrol would not roll it.

Before the check calls a pair ready, it reads the bd commit the green commit's
`deploy/daemon/image-pins` names. It compares the schema level that commit
carries with the level the live database has migrated to. A pair whose pin
carries another level raises a *deploy-pair-skew* item naming the pin and both
levels, because the daemon the roll would start is refused at its startup
handshake. A level the check cannot read raises a *deploy-pair-unreadable* item
in place of *deploy-pair-ready*, naming the commit and the read error. That item
clears when the level reads again, and an unverified pair never reads as one
whose levels agree.

The Job's init container records the pair's digests in
`.runtime/update/images.yaml`. Its `update` container moves up to four
Deployments. The trackerd's moves first, when the cluster has one, and the Job
waits for its rollout: it is new and Ready before the bd gateway moves. A
cluster with none skips it without a printed line, and a trackerd step that
fails moves nothing else. The bd gateway's moves after it, when the cluster has
one and the pair names its image, because a gateway change runs with the
previous daemon for one roll. The daemon's moves next. Its container takes the
daemon image. Its pod template takes the polecat image annotation. The
dashboard's moves after it, when the cluster has one. The Job waits for each
rollout, so the daemon is not patched until the gateway is new and Ready. A step
that fails, the gateway's included, puts the recorded previous pair back on all
four Deployments. The run then verifies the installed build and the town's
health.

After an ok run on a pod, the run writes the pair, with its commit line, into
the town's own `<town>/gastown/deploy/values/images.yaml`. That is the running
values file the pair-ready check reads. The values file holds digests, never
tags, so the pod runs exactly the commit the file names. `gt update images --bd`
also records the digest of the bd gateway image built for that commit under a
`bd:` key. A pod roll refuses a values file without that key, because the town's
copy of the file names the compose unit's bd image. The pair check compares the
gateway image too when both pairs name one.

The daemon's polecat-image step publishes the polecat image to the registry the
town's `daemon.env` names, `localhost:5001/gastown-polecat:dev` here, when it
builds a new image or resumes a publish that did not finish.

#### Proof before the switch is turned on

Turn `patrols.update.enabled` on in a pod only under the overseer's watch, as
one proof roll through the Job:

1. Apply the update manifests: `deploy/k8s/update-rbac.yaml`,
   `deploy/k8s/update-admission.yaml`, `deploy/k8s/bd-gateway-service-admission.yaml`
   (the guard on the gateway Service the Job's `BD_GATEWAY_URL` names), and the Job
   the daemon renders from `deploy/k8s/update-job`. Before you apply the
   policy, read the cluster-version requirement in the header of
   `deploy/k8s/update-admission.yaml`; that header carries the check command.
2. The proof roll is the daemon's own first Job, started under the overseer's
   watch. The overseer sets `patrols.update.enabled` true only inside a held
   window and watches the Job the daemon creates
   (`kubectl -n gt get jobs -l app.kubernetes.io/name=gt-update`, the label
   `internal/daemon/update_job.go` lists by) through steps 3 and 4. If anything
   is wrong, the overseer sets it false again, which stops further launches.
3. Watch it through the swap, `kubectl -n gt logs -f job/gt-update-<sha12>`,
   through the rollout of the `trackerd`, `bd-gateway`, `daemon` and `dashboard`
   Deployments, and through the checks the run reports at its end.
4. Confirm the daemon came back at the new pair: `gt version` in the daemon pod
   reports the new build, and the dashboard runs the same image.
5. Leave `patrols.update.enabled` true: the daemon picks the change up at its
   next heartbeat, since the update trigger is a heartbeat step in every town, a
   pod included.

## When it goes wrong

The daemon raises three escalations at MEDIUM, under source `update`. Each key
is stable, so a repeat lands on the escalation already open, and the clear names
the same key. They are checked on every daemon heartbeat even with the trigger
switched off — a hand-started run can die too — and the town ESTOP and a waned
Ring do not silence them.

| Key | When it is raised | What it means |
|-----|-------------------|---------------|
| `update:stale` | A record still says `running` and its heartbeat is more than 3 minutes old, or it has none. | The job is dead, not slow: it refreshes the heartbeat every 15 seconds. The message names the run, its current step, the heartbeat age, the hold note if the run owns the hold, and the run log. It clears when the heartbeat resumes or the run ends. |
| `update:overrun` | A running run has lasted longer than `max_runtime`. | The run may still be alive — check the heartbeat. A long install or maintenance step trips it. The message names the step, the elapsed time, the limit and the log. It clears when the run ends. |
| `update:last-run-failed` | The current record ended failed, partial or aborted within the last two hours. | Names the run, its outcome and every failed or deferred step with the detail. It clears when a later run replaces the record, or when the two hours pass. An ok or interrupted run never raises it. |

The stale and overrun messages name `.runtime/update/run-<run-id>.log`, a file no
run writes. A daemon-launched run writes its output to `launch-<timestamp>.log`
in the same directory, stamped at launch: the latest one before the run's start
time in `gt update status` is the run's log. A hand run writes to its terminal.

### A dead job or a slow step

`gt update status` shows the heartbeat age while a run is in flight. The
heartbeat comes from a 15-second timer that runs for the whole run, not from the
steps, so a heartbeat that stops advancing means the process is gone or wedged.
A heartbeat no more than three minutes old means the job is alive, possibly on a
slow step; the `update:overrun` escalation covers a run that is merely long. A
heartbeat older than three minutes has missed twelve ticks: the job is dead or
wedged. To see whether a process is still there:

```bash
pgrep -fl 'gt update'
```

### Removing the hold a dead run left

A run that owned the dispatch hold and died leaves the file behind, so dispatch
stays stopped. The stale alert names the run and the hold note. The hold is
`seat-refill.hold` in the pod's town root. The Mac's `~/gt` copy is stale, and
reading or removing it leaves dispatch stopped. The overseer reads the note and
removes the file in the pod's town root.

Remove a hold only when its note names a dead `gt update <run id>: draining`
run. A hold with any other note is someone else's; leave it to its author.

Removing the file lets dispatch resume but does not clear the stale alert: the
record still says `running`. Run the job again. It takes the lock the dead
process dropped, replans from the town's current state so finished work is
skipped, and replaces the record, which clears the alert.

A hold set by hand is never cleared by the job: the job releases only the file
it created itself. If a hold already exists when the run starts, the run drains
and installs under it, records the hold as not its own, and leaves it in place.
Lift your own hold when its work is done.

### "installed, restart pending"

When the daemon does not report the new build within 15 minutes of the install,
the restart step records `installed, restart pending`, verify is recorded
skipped, and the run ends partial. The new binary is installed; the daemon
still runs the old build until it restarts. The install leaves a restart marker
for the daemon, and the daemon restarts itself once it is idle. The hold is
released, and the partial run raises
`update:last-run-failed` naming the deferred restart step.

Nothing needs doing while the marker stands. If the marker has waited 30 minutes
for an idle daemon, the daemon escalates the wait and keeps waiting. Then restart
it by hand at a quiet moment, and confirm the town is on the target build:

```bash
gt daemon restart
gt version
gt update status
```

The next run's verify checks gt, the daemon, the image label and the health line
together.

### Other bad endings

- An aborted drain names the seats still working, or the seat probe's error;
  run it again when the seats are idle.
- An aborted install when the installer is busy means another process holds the
  install lock or a container-gate slot; wait, then run it again.
- A failed install leaves the old binary running; the step's detail carries the
  installer's reason.
- A partial verify names the check that did not match; the town is not fully on
  the target build until they all pass.
- A run that could not take or release the dispatch hold names the hold in its
  step detail. The hold is `seat-refill.hold` in the pod's town root; the
  overseer fixes its permissions there, or removes it if it is stale. Dispatch
  stays stopped while the file is there.
