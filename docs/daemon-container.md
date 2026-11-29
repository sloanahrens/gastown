# Daemon in a container: runbooks

The live daemon is a pod: the `daemon` Deployment in the control cluster (see
`docs/architecture.md` and `deploy/k8s/daemon/daemon.go`). No launchd job runs
it. The design and plan notes are in git history (see CHANGELOG).
This page holds the live daemon's Deployment and the operator's runbook for a
scratch town: the ladder of checks, one section per rung, and the procedure for
fetching the daemon image, which the L1 section gives. Run a rung only after the
one before it is recorded green. The list below is a summary of the runbook.

- L1, below: a scratch town's daemon starts in a container and stays healthy for
  30 minutes. Nothing in it touches the live daemon.
- [L2](#l2-landing-through-a-throwaway-forgejo), below: the scratch town lands a
  bead through a throwaway Forgejo and runner. The dispatch half is not yet
  provable; see that section's first paragraph.
- [Restoring the town configuration](#restoring-the-town-configuration), when a
  claim has lost its configuration.

## The daemon Deployment

The Deployment runs one replica with the `Recreate` strategy, so two daemons never write the same town. It carries no shutdown hook. On `SIGTERM` the pod gets a grace period long enough to finish the landing it is in.

`DoltBackupHostPath` mounts the host's Dolt backup directory read-write in place of the `dolt-backup` claim (`Values` in `deploy/k8s/daemon/daemon.go`). It must be the path the Dolt container writes. `TownStateBackupHostPath` mounts the host's town-state archive directory read-write at that same path. A copy the daemon writes under it lands in the host's directory. A rehearsal, the pod that proves a restore, refuses `DoltBackupHostPath`. A rehearsal mounts the town-state directory read-only. It only reads the archives. The render refuses a `TownStateBackupHostPath` that is not absolute, is not clean, or is another mount's path.

With `--daemon-bd-gateway-url` the daemon's bd forwarder points at the bd gateway. The Deployment carries `BD_GATEWAY_URL` and `BD_GATEWAY_TOKEN_FILE`. It mounts the daemon-class token Secret `bd-gateway-daemon` read-only at `/run/gt/bd-gateway`. The render names that Secret and never creates it. The operator creates the Secret before the apply. No token value reaches a manifest. The dashboard's read-class Secret is its own, as [the dashboard](architecture.md#the-dashboard) describes. Without the flag the Deployment is unchanged.

A values file that names a bd image also renders the gateway's push Service. The Service is `bd-gateway-push` on port 7441. It publishes the gateway pod before the pod is ready. The same render points the daemon and the dashboard at the Service with `BD_GATEWAY_PUSH_URL`. The `bd-gateway` Service keeps publishing ready pods only. A `bd` exec therefore never reaches a gateway whose workspace is not ready. The update Job carries neither the push URL nor a seventh environment name. The admission policy pins six environment names. The Service admission policy (`deploy/k8s/bd-gateway-service-admission.yaml`) admits exactly `bd-gateway-push` on port 7441. It admits nothing else that selects the gateway pods. The render refuses a push URL unless the policy is in the same render through `Values.IncludeStatic`, or the values file attests it is applied through `Values.BdGatewayServicePolicyApplied`.

With `Values.BdGatewayDoltCredentialSecret` set, the gateway Deployment copies that Secret's `credentials` key at 0600 into a pod-owned emptyDir. It mounts the copy read-only at `/run/bdgw/dolt`. It runs `bdgw serve` and its readiness probe with `--dolt-credential-file=/run/bdgw/dolt/credentials`. Unset, the Deployment renders as before. The render names that Secret and never creates it, as with the gateway tokens ([Secrets](architecture.md#secrets)).

The gateway container takes a CPU request and no CPU limit. The request comes from the `--bd-gateway-cpu-request` flag of `gt town cluster render`, which defaults to 1 core (`bdGatewayResources` in `deploy/k8s/daemon/bdgateway_workload.go`). `gt town cluster render --help` prints that default. Without a limit the container is Burstable, so contention does not throttle it. An explicit empty value renders no resources block. A value that is not whole cores or millicores is refused.

The daemon container also carries `STORYPOINTS_EMBED_URL`, which names the host's Ollama at the name the pod reaches the host by (`StorypointsEmbedURL` in `deploy/k8s/daemon/daemon.go`). The weekly story-points retrain embeds through it. Without it the retrain reads its own default, the process loopback. In the pod that loopback is the pod itself, so the run fails. The dashboard carries none, because it runs no retrain. A pod with no hostAlias carries none. That name resolves in the pod only through the alias.

The render writes the eight static control-cluster manifests `deploy/k8s` embeds when `Values.IncludeStatic` is set (`deploy/k8s/daemon/daemon.go`). It writes them right after the ServiceAccount. The cluster-scoped objects come first. That order lets the admission policies exist before the Services they judge. It refuses a namespaced document outside the render's own namespace, the sweep's namespace or Forgejo's. Every decision reads the document's bytes rather than the metadata struct beside them. Those bytes are what an apply sends. Two deployer credentials, `deployer-apply` and `deployer-policy`, and a read supplement are defined in `deploy/k8s/deployer-rbac.yaml`. That file's header says what each reaches. The certificates of both carry the group `gt-deployers`. That group, not either role, is what the supplement binds.

The gt-sbx cluster applies its own static set. `SbxStatic` in `deploy/k8s` returns that set in apply order: the same four priority classes first, then the four control-plane Services, the gateway's NodePort Service and the shared cache claim. The gt-sbx render names the objects the cluster creates itself (`Set.Runtime`, the system namespaces and the `system:` and `kubeadm:` prefixes). The compare therefore does not report them as extra.

The gt-sbx cluster's desired set is `deploy/k8s/sbx.Render`'s: that static set, the pinned OpenShell chart, and the agent-sandbox release. The agent-sandbox release is v1.0.7. Its manifest is refused unless its bytes hash to `AgentSandboxSHA256`. The render applies `up.sh`'s two patches to the controller Deployment. The first sets the core-pool nodeSelector. The second sets requests equal to limits on every container and init container (`deploy/k8s/sbx/agentsandbox.go`). The apply order, the ignored runtime objects, the Secrets and the bootstrap boundary are in [the gt-sbx desired set](design/k8s-sandboxes.md#the-gt-sbx-desired-set). On a cluster with a deployed openshell release, a rerun of `up.sh` leaves the priority classes, the agent-sandbox manifest with its patches, the gateway NodePort and the control-plane Services to the deployer. The deployer applies them from an approved plan. `up.sh` applies the priority classes and the agent-sandbox manifest only on the first install. It applies the NodePort and control-plane Services only while the install is unfinished. The install is unfinished when there is no deployed release, or no `gt-bootstrap` marker.

The deployer user makes its client certificate on the host, not from a Secret. `gt town deployer csr` writes the key into a directory the deployer user owns at 0700. It prints the request an operator signs. `gt town deployer kubeconfig` stores the signed certificate beside the key. It writes a kubeconfig that names the certificate and key by path, with the cluster CA embedded. The private key is never copied into a second file. Both commands refuse inside a pod or as a user other than `--as-user`. The kubeconfig refuses the admin context name, so it never shadows the operator's (`internal/cmd/town_deployer.go`).

The daemon is granted the right to start the pod update's Job, so the roll outlives the pod it replaces. Through that Job it reaches the update ServiceAccount's grants and every Secret in `gt`. It can also run any image the nodes pull. The reason it is accepted is in the header of `deploy/k8s/update-rbac.yaml`. What bounds it is in the header of `deploy/k8s/update-admission.yaml`.

## Restoring the town configuration

The restore path is the nightly town-state backup and `gt town state seed`. The
`town_state_backup` patrol (`internal/daemon/town_state_backup.go`) is not it.
That patrol copies the town's configuration rows into the JSONL backup
repository under `town-state/` and pushes the commit to the backup
repository's origin; it is off by default, and it is not enabled on the live
town, so a claim is not restored from it.

The scheduled-maintenance step (`internal/daemon/town_state_nightly.go`), when
`patrols.scheduled_maintenance.town_state_backup_root` names a directory, writes
one verified night per day under it. An absent key alerts
(`town_state_backup:nightly`) and an explicit empty string is the off state. On
the Mac it is `~/gt-backups/town-state`; the pod sees it at its mount,
`/Users/Shared/gt-backups/town-state`. A night is the dated directory
`~/gt-backups/town-state/<date>/`, holding `state.tar.gz` (the exported town
state) and `backup.json` (the manifest, written last, so a directory without
one never finished). Rotation keeps the newest 14 nights (`townbackup.Keep`).
Set the directory with `gt config set maintenance.town_state_backup_root
/abs/path`; `gt config set maintenance.town_state_backup_root ""` writes the
off state.

To restore a night:

1. Check the archive. `verify` refuses one it cannot read in full, one with no
   `mayor/town.json`, and one carrying a secret-shaped name or a credential,
   and exits non-zero:

   ```bash
   gt town state backup verify ~/gt-backups/town-state/<date>/state.tar.gz
   ```

2. Extract `state.tar.gz` into a scratch town root, a fresh directory at the
   absolute path the seed helper Pod mounts the empty claim at.
3. Seed the claim from the restored root. The seed streams the root through
   `gt town state export` and `gt town state import`, then compares both sides
   by sha256 and link target:

   ```bash
   gt town state seed --town <scratch-root> --namespace <namespace> \
     --pod <seed-helper-pod> --context <kubectl-context> \
     --secrets-manifest deploy/daemon/secrets.yaml
   ```

The archive holds no Secrets: the backup export leaves out every entry whose
path has a secret shape, and `--secrets-manifest` keeps the manifest's
files out of the seed's stream and of its listing. Before changing what counts
as a secret shape, read `backupSecretEntry` and the `SecretShape` it calls in
`internal/townstate/secretshape.go`; they are the one definition. The Secrets
come from the operator's own copy of the config directory, `~/.config/gt`:
`gt daemon compose write --image gt-daemon:<rev> --config-dir ~/.config/gt
--secrets-manifest deploy/daemon/secrets.yaml` mounts the manifest's files
read-only for a container, and `gt town cluster render` turns the same list
into the pod's Secrets. A restored claim takes them from that copy, not from the
archive.

`TestTownStateBackupRestoreIsAcceptedBySeed`
(`internal/cmd/town_state_backup_restore_test.go`, from bead gt-9x9bou) proves
the restore: a night's archive passes `backup verify`, extracts into a fresh
town root unchanged, and the seed accepts that root into an empty claim. The
test extracts into a temporary directory and runs a fake pod engine, so it does
not prove the live host mount the daemon writes is writable.

## Mac crew and bird clones

A crew or bird clone on the Mac is a plain git clone, not `gt crew add`. The
pod claim is the only town copy, so the Mac keeps no town state the pod could
lack. `gt crew add` runs in the pod through the wrapper, so the plain clone is the
Mac form.

```bash
git clone http://forgejo:3000/<owner>/<repo>.git ~/gt/<rig>/crew/<name>
git -C ~/gt/<rig>/crew/<name> config user.name <name>
git -C ~/gt/<rig>/crew/<name> config user.email <name>@gastown.local
```

`<repo>` is the rig's Forgejo repository and `<name>` is the agent. A bird clone
takes the same commands at the path its rig gives it. To list each town file the
claim lacks, run `gt doctor --check mac-town-state --pod-town <listing>`;
`gt doctor --help` gives the listing's format.

After creating a clone, run `gt doctor --check mac-crew-hooks` on a native gt on
the Mac. Git skips a clone's hooks silently when its `core.hooksPath` points at
a missing directory, so a pre-push guard can be off with nothing else reporting
it; the check finds that clone and names the repair. A pod run warns instead of
passing, because the pod sees no crew clones.

## L1: the scratch town

L1 proves four things, and only these four are the result:

1. The container is up: the scratch project's daemon, Dolt and engine are
   running and `gt daemon status` in the scratch town shows the container.
2. The daemon's health checks stay green for 30 minutes.
3. The host probe file is fresh.
4. A daemon started by hand in the scratch town is refused.

L1 runs beside the live daemon. Every `gt` command below runs with the scratch
town or `<scratch-parent>` (defined below) as the working directory, never the
live town, and no step runs a `gt daemon` command in the live town. Every Docker command names its context.

### Before you start

- The Docker Desktop VM is up: `docker --context desktop-linux info` prints
  `Server Version:` and exits 0. Every command below passes
  `--context desktop-linux` and never relies on the shell's current context.
- Choose the names once and use them in every step:

  | | value |
  |---|---|
  | live town | the live town's root, for example `~/gt` (written `<live-town>` below); it is only ever named to be refused, nothing is run or written in it |
  | scratch root | an absolute directory that does not exist yet and is neither under `<live-town>` nor an ancestor of it, `~/gt-scratch.noindex/l1/town`, under the operator-approved scratch location `~/gt-scratch.noindex/l1/` beside the live tree (written `<scratch-root>`); the scratch render refuses a root under the live town root, so a directory in the crew area, which is under it, cannot be used |
  | compose file | an absolute path that is not inside the scratch root and not under `<live-town>`, for example `~/gt-scratch.noindex/l1/compose.yml` (`<compose-file>`) |
  | scratch parent | the scratch root's parent directory, `~/gt-scratch.noindex/l1` (`<scratch-parent>`); the commands that must not run from either town run from here |
  | project | `gt-scratch` |
  | container | `gt-scratch-daemon-1` |
  | image | `gt-daemon:<rev>`, where `<rev>` is the 7-or-more character commit the image is built from (`<rev>`) |

  The compose file lives outside the scratch root because the container
  refuses to install a town into a directory that holds anything besides its
  marker.
- A settings key an installed `gt` does not know must not be in any live
  `settings/config.json`: the strict settings parser reads every key at boot.
  Every settings edit in this section is to the scratch town's own file.
- Record what is running now, so the end can show nothing else changed:

  ```
  docker --context desktop-linux ps --format '{{.Names}} {{.Status}}'
  ```

  Expected: the live town's containers, if any, and none named `gt-scratch*`.

### Steps

Each step gives the command, the output to expect, and what to do when it
differs. The outputs below are derived from the code on `main`, not yet
observed in a live run (see [What has not been observed](#what-has-not-been-observed)).

**Step 1. Create the scratch root and its marker.**

```
mkdir -p <scratch-root> <scratch-parent>/build
touch <scratch-root>/.gt-scratch-town
ls -A <scratch-root>
```

Expected: `ls -A` prints exactly `.gt-scratch-town`. The container installs the
scratch town only into a directory that holds this marker and nothing else, so
put nothing else here.

**Step 2. Build the image.**

```
cd <scratch-parent>
gt daemon image --rev <rev> --out <scratch-parent>/build --gt-src <gt checkout> \
  --bd-src <beads checkout> --om-src <om checkout> \
  --hm-src <hm checkout> --devops-src <devops checkout> \
  --mango-src <mango checkout> --mango-commit <mango commit> \
  --pins <gt checkout>/deploy/daemon/image-pins
```

Run it with a `gt` built by `make build` in a checkout of `main`: a binary built
with plain `go build` refuses to run ("use 'make build' instead"). The six
source paths are checkouts, not the canonical `mayor/rig` clones, which the
command refuses: make each with a local clone of the canonical repo's objects
(`git clone --no-checkout <canonical> <new dir>`, which reads the canonical clone
and never fetches in it) and fetch the commit to build. The bd, om, hm and
devops commits come from `--pins`, the committed `deploy/daemon/image-pins`
(one `<name> <url> <commit>` line each), not from flags: om is built at its
pinned commit, never at the checkout's `HEAD`. The mango commit comes from
`--mango-commit`, which must be a commit in `--mango-src`; mango is not one of
the pinned sources. Every source checkout must hold the commit it is built at,
and `--hm-src` and `--devops-src` must be at it with no uncommitted changes.
The image's `bd` is stamped with the commit it was built from (`main.Commit`),
so compare that stamp with the running `bd`'s commit before the image is used.
`om` carries no commit stamp; compare it with its pin. The mango commit is in
`/usr/local/lib/gt/mango/mango.sha`.

`--rev`, `--out`, `--gt-src`, `--mango-src`, `--mango-commit` and `--pins` are
required. A `--bd-src`, `--om-src`, `--hm-src` or `--devops-src` left out fetches
that source from the URL and commit its line in `--pins` names, with the
caller's environment answering for authentication. The fetch is: an empty
directory under `--out`, then `git init`, `git fetch --depth 1 <url> <commit>`,
and a detached checkout of `FETCH_HEAD`; the fetched tree is refused unless it is
at the pinned commit. For the drift check it then runs
`git fetch --depth 41 <url> main:refs/remotes/origin/main` in that directory: one
more than the guard's commit bound, so a pin exactly at the bound is in the
fetched history. The fetched tree is removed once the binaries are built.
Each path must be absolute and an existing directory (and `--pins` an absolute
existing file), `--rev` is 7 or more hex characters, and each commit in the pins
file is a full 40-character lowercase hex sha. Without `--apply` it validates the
flags, prints the pins and the commands it would run, ends with
`dry run: nothing was run. Pass --apply to build.`, and writes nothing. Read
that output, then run the same command with `--apply`. With `--apply` the
pin-drift guard compares each pin with its source's `origin/main` and refuses a
pin that is not an ancestor of it, more than 40 commits behind it, or whose
oldest missing commit is more than 7 days older than its tip (the `MaxPinBehind`
and `MaxPinAge` constants in
`internal/daemonimage/pins.go`), naming the pin and the line to edit. A source that
has a checkout is read from it; a fetched source's main tip is the one fetched
from its pin URL above, and a tip that cannot be fetched or read is a refusal.
It then builds
gt, bd and om for linux/arm64 in clean worktrees of the pins, builds hm
and the two devops reporters (devops-reporter, release-reporter) the same way from
their pinned checkouts. mango is compiled for linux/arm64 inside a container of
the builder image, from a clean worktree of `--mango-src` at `--mango-commit`,
because its `go-api` module links DuckDB through cgo and cannot be
cross-compiled on the host. release-reporter's version is the one the go command
stamps from that checkout (a pseudo-version past its last tag); the build reads
it back with `go version -m` and refuses it unless it is
vMAJOR.MINOR.PATCH[-pre]. It downloads the pinned claude CLI and the pinned
client tools (`templates.DaemonClientTools`; each is checked against its
sha256), and builds the image with the `desktop-linux` context. The Dockerfile is
read from `--gt-src`'s working tree. With `--apply --context-only` the run stops
after the binaries, the plugins, the tools, the claude CLI and the client tools:
neither the mango build nor the image build runs, so no container-engine command
is issued, and the last line is `context: <absolute dir>`, the build context to
build the image from elsewhere. Expected: without `--context-only` the last line
it prints is the tag `gt-daemon:<rev>`, and
`docker --context desktop-linux image inspect gt-daemon:<rev> --format '{{.Id}}'`
prints an image id. Never point `--gt-src`, `--bd-src`, `--om-src`, `--hm-src`,
`--devops-src`, `--mango-src` or `--out` at a canonical `mayor/rig` clone: the
command refuses one.

**Before any change to the live daemon's config: the container-config rehearsal.**
From `~/gt`, run `gt daemon rehearse --live-root ~/gt --image gt-daemon:<rev>`;
`--help` says what it stages and checks, and the table `rehearsalChecks` in
`internal/cmd/daemon_rehearse.go` is the list. The container's settings carry
`daemon.container_off`, the plugins and patrols the container does not run (the
table says which, and the rehearsal fails when one is missing). It reads the
live settings, writes only a scratch copy under `.runtime/rehearsal` (removed
when it exits), and prints one row per check. The window does not open until it
exits zero.

**Step 3. Render and start the scratch project.**

Run these from `<scratch-parent>`, a directory that is neither the live town nor
the scratch town. `--live-root <live-town>` names the live town. It is read only
to refuse a scratch root under or around it; nothing is run or written in the
live town. `render` and `up` take `--live-root`, `--root`, `--compose-file`,
`--image`, `--project`, `--container` and `--om-token-file`.

```
cd <scratch-parent>
gt daemon scratch render --live-root <live-town> --root <scratch-root> \
  --compose-file <compose-file> --image gt-daemon:<rev> \
  --project gt-scratch --container gt-scratch-daemon-1
gt daemon scratch up --live-root <live-town> --root <scratch-root> \
  --compose-file <compose-file> --image gt-daemon:<rev> \
  --project gt-scratch --container gt-scratch-daemon-1
```

`render` prints the compose file to stdout and writes nothing. Expected in it,
by the names of the rendered golden `internal/templates/testdata/daemon-compose-scratch.golden.yml`:
the three services `daemon`, `scratch-dind` and `scratch-dolt`, the container
name `gt-scratch-daemon-1`, the command in the golden (`--scratch-town`, `--dolt-host` and `--dolt-port` for the scratch Dolt), a `scratch-dolt`
service with no published ports, and a bind mount of `<scratch-root>` and
nothing of the live town.

`up` first checks that `<scratch-root>` exists and holds `.gt-scratch-town`
(Step 1). It then writes `<compose-file>` and runs
`docker --context desktop-linux compose -p gt-scratch -f <compose-file> up -d daemon`,
which starts the daemon and the two services it depends on. `up` does not run
the first-start check. The container's entrypoint installs the scratch town
when the daemon starts, and Step 4 is where that install is checked. If the
daemon should run with the om token loaded, add
`--om-token-file <path in the container>` to both commands.

After `up`:

```
docker --context desktop-linux compose -p gt-scratch -f <compose-file> ps
```

Expected, and observed in the L1 run: the golden's three services, `daemon`,
`scratch-dind` and `scratch-dolt`, all running, the last two `healthy`. Their
containers are named `gt-scratch-daemon-1`, `gt-scratch-scratch-dind-1` and
`gt-scratch-scratch-dolt-1`. The daemon starts only after both are healthy. If `scratch-dolt`
never becomes healthy, its healthcheck uses `bash` in the pinned image; run
`docker --context desktop-linux compose -p gt-scratch -f <compose-file> exec scratch-dolt bash -c 'exec 3<>/dev/tcp/127.0.0.1/3306'`
and stop here with its output if it fails.

**Step 4. Watch the first start.**

```
docker --context desktop-linux logs gt-scratch-daemon-1
ls <scratch-root>/mayor/town.json
```

Expected in `docker logs`: the install's own output, `Creating Gas Town HQ at
<scratch-root>` through `HQ created successfully!`. The daemon's own lines are
in the town's log file, not in `docker logs`:
`grep -E 'Daemon (starting|owner)' <scratch-root>/daemon/daemon.log` prints
`Daemon starting (PID 1)` and `Daemon owner: container "gt-scratch-daemon-1"`
(observed). `ls` prints the path: the entrypoint installed the town into the
marker-only directory. `<scratch-root>/daemon/state.json` then names owner
`container` and `gt-scratch-daemon-1`, `"running": true`.

Two things the L1 run saw that are not yet fixed on `main`. The install started
a Dolt server inside the daemon container (`docker exec gt-scratch-daemon-1 ps`
shows `dolt sql-server --config <scratch-root>/.dolt-data/config.yaml`), so the
`scratch-dolt` service is up and unused; the planned change is gt-fwoso's
three beads (`gt install --dolt-host`, the remote `hq` set-up, the entrypoint and
render flag). A container without an init also collects defunct children under
PID 1 (16 after four minutes, 45 after 35; `docker exec gt-scratch-daemon-1 sh -c
'ps -eo stat | grep -c Z'`); gt-4pdud adds `init: true` and has landed, so an
image built from a `main` after it should show none. Expected to be absent from the log: any mention of the live town's
path or container.

If the install failed, the entrypoint removed what it wrote, kept the marker and
left `<scratch-root>/.gt-install-incomplete`; every later start refuses until
the operator removes that marker, and what the install left, from the host
side. Stop here, read the log, remove the incomplete marker and everything but
`.gt-scratch-town` from `<scratch-root>`, and start again.

**Step 5. Point the scratch town's settings at its container.**
The scratch town has settings only after the install. Observed: a fresh scratch
install writes `mayor/daemon.json` and no `settings/config.json`, so the file is
`<scratch-root>/mayor/daemon.json`, and in it the three keys are top level, next
to `heartbeat` and `patrols`, not under a `daemon` key. (In a
`settings/config.json` they would sit in its `daemon` section.) In the scratch
town only, add:

```
"supervisor": "container",
"container_name": "gt-scratch-daemon-1",
"compose_project": "gt-scratch"
```

Both container fields must be set; a town that sets one inherits the live
town's default for the other and `gt` refuses it. Do not set
`daemon.om_token_meta` unless this `gt` knows it, and never in a live file.
Then, with the scratch root as the working directory:

```
gt daemon status
```

Expected: a line `Supervised: container gt-scratch-daemon-1 running <image>`,
where the image is `gt-daemon:<rev>` (observed). This is green condition 1.

If the line names the live container, stop: the settings were read from the wrong
town.

Observed, and a defect until gt-i2z9l lands: on the host, `gt daemon status`
also prints `Daemon is not running` and exits 3 for a running container daemon,
because it decides by the `daemon.lock` flock and a lock taken inside the
container is not visible across the mount (shown directly: the container's
`/proc/locks` holds it and a host `flock` on the same file succeeds). Until that
is fixed, read "running" from the Supervised line and from the checks in Step 7,
which read the container and `state.json` and were correct.

**Step 6. Check the host probes for the scratch town.** gt runs no host agent.
Before relying on the file, read [Host probes in the pod](design/pod-host-probes.md)
for what the Mac's gt-mac-watch is and how it publishes. This step checks only
that the scratch root's `.runtime/host/probes.json` is being written; if no
publisher writes it, the file goes stale and the daemon refuses it after 180
seconds.
Nothing in this step starts or stops gt-mac-watch, and it stays loaded for the
rest of L1.

**Step 7. Sample the health checks.** From the scratch root, now and every 5
minutes for 30 minutes (seven samples):

```
gt doctor --check daemon --check daemon-liveness
ls -l <scratch-root>/.runtime/host/probes.json
cat <scratch-root>/daemon/state.json
```

Expected, each sample: the two checks report OK (for a container town they
read the container and `state.json`, not a pid; the first sample of a run
reports `daemon-liveness` as `unknown: no baseline yet` and records one, which is
a skip, not a failure); `probes.json` was modified in
the last 180 seconds (the daemon refuses an older file: that check is the alarm
when gt-mac-watch stops);
`state.json` names owner `container` / `gt-scratch-daemon-1`, `"running": true`,
and `heartbeat_count` larger than in the previous sample. Once, at any sample:

```
gt doctor --check om-token-expiry
```

Expected: skipped while `daemon.om_token_meta` is unset; OK or a warning with a
date and days left once it is set in the scratch town. Skipped is fine here.

**Step 8. Try to start a second daemon by hand.** Once, after the first sample
and before the last. With the scratch root as the working directory, never the
live town:

```
gt daemon run
```

Expected, and observed: it exits 1 without starting, with a message such as
`container owner "gt-scratch-daemon-1" and its heartbeat was 2m35s old (2
minutes), under the 12m0s takeover window; refusing to start manual owner
"<host>:<pid>" beside it`, which contains `refusing to start` and `takeover
window` and names the container's owner.
Afterward `state.json` is unchanged: still owner `container`, still running,
heartbeat count still advancing from the container alone. If the command is
refused before the guard (a message about the bd version or the town config,
not `takeover window`), that does not show condition 4: note it and treat the
condition as not met.

**If the hand-started daemon is not refused, L1 has failed.** That is the case
`takeover window` is absent from the output, or the command keeps running
instead of exiting, or `state.json` changed. A second daemon on the town root
is the worst failure this program guards against. Do this at once, in order,
and do not continue to the checklist:

1. If `gt daemon run` is still running, press Ctrl-C in its tab.
2. From the scratch root: `gt daemon stop`. It stops the scratch container
   through the supervisor and reads nothing of the live town.
3. Run the whole Teardown below.
4. Write `FAIL` on the L1 record on the program bead, with the time.
5. File a P1 bead naming the exact output seen from `gt daemon run` and the
   `state.json` before and after, so the guard can be fixed. Do not paste a
   token or any secret.

The window is not green and L1 is not repeated until that bead is fixed and
landed.

### Green

L1 is green only when every box is true. There are five: the four things L1
proves, in order, and a check that nothing else changed. Record each on the
program bead with its time.

- [ ] The container is up: `compose ps` shows `daemon`, `scratch-dolt` and
      `scratch-dind` running, and `gt daemon status` in the scratch town prints
      `Supervised: container gt-scratch-daemon-1 running ...`.
- [ ] The two daemon checks were OK at all seven samples over 30 minutes.
- [ ] The probe file was modified within 180 seconds at all seven samples.
- [ ] A hand-started `gt daemon run` in the scratch town was refused with
      `takeover window`, and `state.json` was unchanged by it.
- [ ] At the end, `docker --context desktop-linux ps` shows the same
      containers as before Step 1 plus the three `gt-scratch*` ones, and the
      live daemon's container and `state.json` were not touched.

### Teardown

Step 2 below removes the scratch project's containers, networks and volumes
and nothing else; the scratch root and the compose file's directory are removed
by hand in Step 4. Never use `docker system prune` or `docker volume prune`: they reach every
project on the host.

1. Nothing to stop on the host: gt-mac-watch is devops' launchd job, not the
   scratch town's.
2. Remove the project and its volumes. From `<scratch-parent>`:

   ```
   gt daemon scratch down --live-root <live-town> --compose-file <compose-file> \
     --project gt-scratch --container gt-scratch-daemon-1
   ```

   `down` takes `--live-root`, `--compose-file`, `--project` and `--container`;
   the last two are required. It does not read `--root`, `--image` or
   `--om-token-file`, which only `render` and `up` read. It refuses
   the live town's names before it runs anything. It then
   runs `docker --context desktop-linux compose -p gt-scratch -f <compose-file> down -v`
   in the compose file's directory. Expected: the three containers, the two
   networks and the volumes named `gt-scratch_*` are removed.
3. Check:

   ```
   docker --context desktop-linux ps -a --filter name=gt-scratch
   docker --context desktop-linux volume ls --filter name=gt-scratch
   ```

   Expected: both print only their header.
4. Remove the scratch directories by hand, after checking that
   `<scratch-parent>` is the path chosen in
   [Before you start](#before-you-start), that it holds only `build`,
   `<scratch-root>` and `<compose-file>`, and that `<scratch-root>` still holds
   `.gt-scratch-town`: remove `<scratch-parent>`.
5. Compare `docker --context desktop-linux ps --format '{{.Names}} {{.Status}}'`
   with the list recorded before Step 1: identical.

### What has been observed, and what has not

The L1 window was run on 2026-10-30 at `main` 1bf9f540d, with the host's load
between 19 and 52. Observed and now written into the steps above: the marker, the
image build (24 to 39 seconds), the render and `up` of the three services, the
install and the daemon's start as owner `container`, the location of the daemon's
log lines, the `mayor/daemon.json` keys, the four checks at seven samples over 30
minutes (all OK; probe file age 2 to 51 seconds; heartbeat count 1, 3, 5, 6, 8,
10, 11), the refusal of a hand-started daemon, and Teardown (containers, networks,
volumes and the directory removed; `docker ps` equal to the baseline).

Observed outside the runbook's steps: at 11:35:49, 31 minutes into the window, the
daemon's doctor dog removed the `scratch-dolt` container
(`daemon.log`: `doctor_dog: slot reap removed: dolthub/dolt-sql-server:2.3.2
gt-scratch-scratch-dolt-1`), because the container gate then treated every Dolt
container outside the gate as an unwrapped container suite. The town never used
that container, so the window's checks were unaffected.

The scratch project's containers are a known holder of the host (gt-4gixm). The
project's name, its container names, the image repositories it renders and the
directory its compose file lives under are the constants of
`internal/scratchtown/scratchtown.go`; `scratchtown.Identity.Matches` grants the
exemption only when all of them agree with what docker reports. The gate slot
neither waits behind the project's containers nor reports them as an unwrapped
suite, the slot reap never removes them, and `rebuild_gt` proceeds past a
steadily running one and names it:

```
rebuild_gt: proceeding despite the documented scratch project's containers: ... (a known holder, not an unwrapped suite)
```

`rebuild_gt` still refuses while the project is mid-work
(`scratchtown.Building`): a container docker is creating (the `compose up` that
follows an image build), restarting, paused or removing, or a buildx builder
container for the project — the one thing `docker ps` reports about a build in
flight. The line is
`rebuild_gt: not quiet: the documented scratch project is being built or
restarted: ...`; an image build and a Docker restart are what the quiet check
protects. A plain `docker build` creates no container, so the check first sees
the build in the state the compose `up` leaves the container in.

A docker listing that fails refuses the install as a VM that could not be read,
except when docker itself says it cannot connect to its daemon: nothing can be
running then. A container that only names itself `gt-scratch-*`, or any other
unknown one, keeps the ordinary rule — the gate blocks until it is gone.

The first start failed once before it passed: the image had no git identity, and
the install's Dolt preflight refused (fixed by gt-33hr1).

Still not observed:

- `gt daemon status` printing the running form for a container town (gt-i2z9l).
- The scratch town using the `scratch-dolt` service instead of a local Dolt
  (gt-fwoso's three beads).
- The first-sample `daemon-liveness` result when the count has a baseline from an
  earlier run on the same town.
- The behaviour of the probe file when gt-mac-watch stops publishing for more
  than 180 seconds.
- `gt daemon scratch up` with `--om-token-file`.

## L2: landing through a throwaway Forgejo

L2 follows L1. Run it only after L1 is recorded green. It proves that a scratch
town whose daemon runs in a container lands a bead through a Forgejo and a
runner that belong to the scratch project, while the live Forgejo, the live Dolt
and the live daemon stay exactly as they were. The result is five things:

1. The scratch Forgejo and its runner are up and the runner is registered to the
   scratch Forgejo only.
2. The bots exist in the scratch Forgejo and their tokens sit under
   `<scratch-root>`, never under `~/.config/gt`.
3. The scratch rig is connected to the scratch Forgejo and the scratch daemon's
   landing worker is on.
4. One bead lands: the worker pushes `land/<bead>`, the scratch runner's gate
   goes green, and the branch merges into `main` of the scratch repo.
5. The checks in [Checks that the live town was not touched](#checks-that-the-live-town-was-not-touched)
   all hold.

**What L2 does not prove, and what blocks a run.** One thing stands between this
page and a full proof, and it is not hidden below.

- **The dispatch half is not provable here.** The scratch town has no polecat
  seat, and the container has no `openshell`, which is how sandbox seats are
  reached. L2 therefore proves the landing half (Step 9 submits the work by
  hand) and records dispatch as not proven. Whether the scratch town gets a
  seat, or dispatch is proven another way, is the overseer's decision and is not
  made on this page.

The forge ports are no longer a blocker. gt-t6rkn landed (`74424317`):
`gt daemon scratch render` and `up` take `--forge-http-port` and
`--forge-ssh-port`. Both together turn the throwaway Forgejo on, neither leaves
it off, and one alone is refused. `up` then names the four forge services
beside `daemon`, because they are not dependencies of it. Do not hand-edit the
compose file instead: the render's refusals (the live Forgejo's ports 3000 and
2222, the live names) are the point of rendering it.

Docker commands name their context as in L1. Every `gt`
command that needs the scratch town's beads runs inside the container with
`docker --context desktop-linux exec`, because the scratch Dolt is on an
internal network and publishes no port, so the host cannot reach it. Every `gt`
command run on the host runs from `<scratch-parent>`, never from the live town.
The outputs below are derived from the code and the live Forgejo compose file on
`main` and checked against a live run (see [What L2
observed](#what-l2-observed)); where a step says "observed", it was seen.

### Before you start (L2)

- gt-4gixm has landed (see L1's observed section): a running scratch project
  no longer blocks installs and its containers are never reaped.
- L1 is green and torn down, or its project is still running: Steps 1 to 5 of L1
  are redone below with the forge on, so a project from L1 is removed first with
  L1's Teardown.
- Use the names from L1's [Before you start](#before-you-start), and add:

  | | value |
  |---|---|
  | forge http port | `3100` (`<forge-http>`), a host port that is not the live Forgejo's 3000 |
  | forge ssh port | `2322` (`<forge-ssh>`), not the live 2222 |
  | forge directory | `<scratch-parent>/forge`, for the admin token files; never under `<scratch-root>` and never under the live town |
  | token directory | `<scratch-root>/forge-tokens`, where the bots' token files go; the container sees it at the same path |
  | repo | `scratch-admin/l2rig`, and the rig is named `l2rig` |

  The daemon's git pushes (the landing worker's `land/<bead>` candidates) are
  authenticated by `gt git-credential-forgejo`, which the entrypoint sets as the
  container's credential helper for `scratch-forgejo:3000` when the render passes
  `--forge-host` and `--forge-token-file` (the forge golden shows both). The
  helper reads `<scratch-root>/forge-tokens/forgejo-landing.env` when git asks, so
  the file need not exist at the first start; it refuses a file that group or
  others can read.

- The two ports are free on the host. Expected: this prints nothing.

  ```
  lsof -nP -iTCP:3100 -iTCP:2322 -sTCP:LISTEN
  ```

- Record what the live Forgejo looks like now, so the end can show it did not
  change. These commands read and never write:

  ```
  docker --context desktop-linux ps --format '{{.Names}} {{.Status}}'
  docker --context desktop-linux volume ls --format '{{.Name}}'
  lsof -nP -iTCP:3000 -iTCP:2222 -iTCP:3307 -sTCP:LISTEN
  ls -l ~/.config/gt/forgejo-*.env
  cat <live-town>/daemon/state.json
  ```

  Keep the output. The `ls -l` prints sizes and times, never a token; do not
  `cat` those files.
- Start the baseline for the modification-time check, once, before Step 1 of L2
  and never again during it:

  ```
  mkdir -p <scratch-parent> && touch <scratch-parent>/.l2-start
  ```

### Steps (L2)

**Step 1. Render and start the scratch project with the forge.**

From `<scratch-parent>`:

```
gt daemon scratch render --live-root <live-town> --root <scratch-root> \
  --compose-file <compose-file> --image gt-daemon:<rev> \
  --project gt-scratch --container gt-scratch-daemon-1 \
  --forge-http-port 3100 --forge-ssh-port 2322
gt daemon scratch up --live-root <live-town> --root <scratch-root> \
  --compose-file <compose-file> --image gt-daemon:<rev> \
  --project gt-scratch --container gt-scratch-daemon-1 \
  --forge-http-port 3100 --forge-ssh-port 2322
```

(Do Step 1 of L1 first if the scratch root does not exist.) Expected in the render: the golden
`internal/templates/testdata/daemon-compose-scratch-forge.golden.yml` is the
authority for its contents, and the things to read for here are the forge's
ports, `127.0.0.1:3100:3000` and `127.0.0.1:2322:22`, and no name the live
Forgejo project declares (the list is `liveForge*` in
`internal/templates/daemon_compose_scratch_forge_test.go`). A port of 3000 or
2222 is refused with a message that names it, and nothing is run.

```
docker --context desktop-linux compose -p gt-scratch -f <compose-file> ps -a
```

Expected: the forge services running, `scratch-forgejo-db` `healthy`, and
`scratch-forge-runner` exited. The runner is `restart: "no"` and exits without a
`config.yml`; Step 6 gives it one. If the forge services are absent, `up` was
a `gt` built before gt-t6rkn, which names only `daemon`: stop and rebuild `gt`.

**Step 2. Check the forge answers.**

```
curl -sS http://127.0.0.1:3100/api/healthz
```

Expected: a JSON object whose `status` is `pass`. Forgejo needs the database
first and its install lock is set in the compose file, so it comes up with no
install page. If it does not answer within two minutes, read
`docker --context desktop-linux compose -p gt-scratch -f <compose-file> logs scratch-forgejo`
and stop here with its last lines.

**Step 3. Create the scratch admin and a token, without printing it.**

```
mkdir -p <scratch-parent>/forge && chmod 700 <scratch-parent>/forge
docker --context desktop-linux compose -p gt-scratch -f <compose-file> exec -T -u git \
  scratch-forgejo forgejo admin user create --admin --username scratch-admin \
  --email scratch-admin@scratch.invalid --random-password --must-change-password=false
docker --context desktop-linux compose -p gt-scratch -f <compose-file> exec -T -u git \
  scratch-forgejo forgejo admin user generate-access-token --username scratch-admin \
  --token-name l2 --scopes all --raw | (umask 077; read -r t; \
  printf 'FORGEJO_ADMIN_TOKEN=%s\n' "$t" > <scratch-parent>/forge/admin.env; \
  printf 'Authorization: token %s\n' "$t" > <scratch-parent>/forge/admin.hdr)
ls -l <scratch-parent>/forge
```

Expected: the first command reports the user created; the second prints nothing,
because its output goes into the two files; `ls -l` shows `admin.env` and
`admin.hdr`, both `-rw-------`. The random password is printed once by the first
command and is not needed again: the admin signs in by token. These are throwaway
credentials for a throwaway Forgejo; still, do not paste either file or the
password anywhere.

**Step 4. Create the repo and put the gate in it.**

```
curl -sS -H @<scratch-parent>/forge/admin.hdr -H 'Content-Type: application/json' \
  -d '{"name":"l2rig","private":false,"auto_init":true,"default_branch":"main"}' \
  http://127.0.0.1:3100/api/v1/user/repos | head -c 200
```

Expected: a JSON object that begins with an `id` and a `name` of `l2rig`. The
repo is public so the container can clone it with no credentials, which is
acceptable only because the scratch Forgejo publishes on `127.0.0.1` alone, has
registration disabled, and holds nothing but scratch data; the bots push with
their tokens. Next, a clone on the host holding the gate workflow, which the
landing worker's candidate branch `land/<bead>` triggers (the same file name and
context the live gate uses, `.forgejo/workflows/gate.yml`, `ci / gate (push)`):

```
cd <scratch-parent>
git clone http://127.0.0.1:3100/scratch-admin/l2rig.git l2rig-src
cd l2rig-src
mkdir -p .forgejo/workflows
cat > .forgejo/workflows/gate.yml <<'YAML'
name: ci
on:
  push:
    branches: ["land/**"]
jobs:
  gate:
    runs-on: node
    steps:
      - run: echo scratch gate ok
YAML
git add .forgejo/workflows/gate.yml
git commit -m "scratch: the gate"
GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=http.extraHeader \
  GIT_CONFIG_VALUE_0="$(cat <scratch-parent>/forge/admin.hdr)" git push origin main
```

The workflow runs one echo and checks nothing out, so it needs no network beyond
the runner's own image pull. The header reaches git through its environment, so the token is on no
command line. Expected: the push reports
`main -> main`. The main branch is not yet protected; Step 5 protects it.

**Step 5. Provision the bots against the scratch Forgejo.**

The provisioning script takes every endpoint and path as a flag, so one run
touches only the scratch Forgejo and writes only into the scratch token
directory. The flags that matter are `--api-url`, `--web-url`,
`--admin-token-file` and `--config-dir`; with the defaults the script would
write `~/.config/gt`, which is the live town's, so none of the four may be left
out. Run it directly: the broker's run act is for the live Forgejo.

```
cd <scratch-parent>
mkdir -p <scratch-root>/forge-tokens && chmod 700 <scratch-root>/forge-tokens
go run <gt checkout>/cmd/forgejo-provision --dry-run \
  --api-url http://127.0.0.1:3100/api/v1 --web-url http://scratch-forgejo:3000 \
  --admin-token-file <scratch-parent>/forge/admin.env \
  --config-dir <scratch-root>/forge-tokens \
  --role polecat --role landing --repo scratch-admin/l2rig \
  --gate-context "ci / gate (push)"
```

Expected: one line per action for the two bot users and their tokens, each
naming a path under `<scratch-root>/forge-tokens`, and then an abort at the
collaborator check with `unexpected HTTP 422 ... user does not exist`. The dry
run creates no user, so the check it makes for the grant cannot pass, and it
never prints `dry run: no write was sent`. Read the action lines it printed
(every URL is the scratch Forgejo's, every path is under
`<scratch-root>/forge-tokens`); the abort is expected, not a failure. The check
that counts is the real run: run the same command without `--dry-run`. Expected:
it ends with `provisioning complete`, and
`ls -l <scratch-root>/forge-tokens` shows `forgejo-polecat.env` and
`forgejo-landing.env`, each `-rw-------`. The only gate context required is the
one the scratch runner produces: the default second context, `om / review`, is
posted by the landing worker's review, which this proof turns off. The web URL
written into the token files is the name the container uses, not the host's.

**Step 6. Register the scratch runner.**

The registration token comes from the scratch Forgejo and goes to the runner
through the environment, never through argv:

```
REG_TOKEN=$(docker --context desktop-linux compose -p gt-scratch -f <compose-file> exec -T -u git \
  scratch-forgejo forgejo actions generate-runner-token) \
docker --context desktop-linux compose -p gt-scratch -f <compose-file> run --rm -T --no-deps \
  --user 0:0 -e REG_TOKEN scratch-forge-runner sh -c \
  'forgejo-runner generate-config > config.yml && forgejo-runner --config config.yml register --no-interactive --instance http://scratch-forgejo:3000 --token "$REG_TOKEN" --name scratch-runner --labels "node:docker://code.forgejo.org/oci/node:lts" && chown -R 1000:1000 /data'
docker --context desktop-linux compose -p gt-scratch -f <compose-file> up -d scratch-forge-runner
```

Expected: the register step prints that the runner was registered, naming
`http://scratch-forgejo:3000`; the runner container then stays up, its log
(`docker --context desktop-linux compose -p gt-scratch -f <compose-file> logs scratch-forge-runner`)
reports that it is polling for jobs, and the runner shows as idle under Site
administration, Actions, Runners at `http://127.0.0.1:3100`. The runner's
instance URL is the scratch Forgejo and nothing else: confirm the only URL in
`config.yml` and `.runner` is `http://scratch-forgejo:3000`. If the runner cannot
pull its job image, its engine (`scratch-forge-dind`) has no way out: stop and
read its log.

**Step 7. Point the scratch town at the scratch Forgejo.**

Two edits, both in the scratch town only. First, the daemon config file L1's
Step 5 found, add the landing worker, scoped to the scratch rig, with
review off and the token directory inside the scratch root:

```
"patrols": {
  "landing_worker": {
    "enabled": true,
    "rigs": ["l2rig"],
    "review": false,
    "forgejo": { "token_dir": "<scratch-root>/forge-tokens" }
  }
}
```

The same directory holds `forgejo-landing.env`, the file the daemon's git
credential helper reads at push time (see [Before you start
(L2)](#before-you-start-l2)); the render passes its path as
`--forge-token-file`. If the file already has a `patrols` block, add
`landing_worker` to it. Restart
the scratch daemon so it reads the change, from `<scratch-parent>`:

```
gt daemon scratch up --live-root <live-town> --root <scratch-root> \
  --compose-file <compose-file> --image gt-daemon:<rev> \
  --project gt-scratch --container gt-scratch-daemon-1 \
  --forge-http-port 3100 --forge-ssh-port 2322
```

Observed: `up` leaves the running container as it is, so the daemon has not read
the change. Restart the scratch container itself (it is a `gt-scratch` container,
not a live one):

```
docker --context desktop-linux restart gt-scratch-daemon-1
grep -a -E 'Daemon owner|landing_worker: enabled' <scratch-root>/daemon/daemon.log | tail -3
```

Expected: the daemon starts again with owner `container "gt-scratch-daemon-1"`
and `landing_worker: enabled (pass interval 1m0s, land timeout 30m0s)`. Second, after Step 8
has created the rig, its settings file gets the Forgejo block; Step 8 gives it.

**Step 8. Add the rig inside the container.**

```
docker --context desktop-linux exec -w <scratch-root> gt-scratch-daemon-1 \
  gt rig add l2rig http://scratch-forgejo:3000/scratch-admin/l2rig.git
```

Expected: the rig is created under `<scratch-root>/l2rig` with its own
`.beads`, its `mayor/rig` clone made from the scratch Forgejo, and no output
that names the live town. Then, in `<scratch-root>/l2rig/settings/config.json`
(create it if absent), set:

```
{
  "merge_queue": {
    "forgejo": {
      "remote_url": "http://scratch-forgejo:3000/scratch-admin/l2rig",
      "gate_workflow": "gate",
      "bots": { "polecat": "bot-polecat", "landing": "bot-landing" }
    },
    "test_command": "true"
  }
}
```

The block names roles and URLs and never a token; the token files are the ones
from Step 5. This file is the operator-only place the setting is read from.
`test_command` is needed because `gt done` builds a local gate first and the
scratch rig has no Go module: without it `gt done` refuses with `no local gate
could be built ... the rig sets no lint_command, build_command or test_command`
(observed). `true` is the scratch rig's whole gate; the real gate is the
workflow on the scratch runner.

**Step 9. Submit one bead by hand and watch it land.**

Dispatch is not part of this step (see the top of this section). The step
submits work the way a crew session does, which hands the landing worker the
same input a polecat would.

```
docker --context desktop-linux exec -w <scratch-root>/l2rig gt-scratch-daemon-1 \
  bd create --type task --title "L2: add a line" --labels l2
```

Expected: a bead id with the rig's prefix. Make the change on a branch of the
rig's clone and push it with the polecat bot's token, which is read inside the
container from its token file and never printed (the header goes through git's
environment, not argv):

```
docker --context desktop-linux exec -w <scratch-root>/l2rig/mayor/rig gt-scratch-daemon-1 sh -c \
  'git switch -c crew/l2/<bead> && echo l2 >> l2.txt && git add l2.txt && git commit -m "L2: add a line" \
   && . <scratch-root>/forge-tokens/forgejo-polecat.env \
   && GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=http.extraHeader GIT_CONFIG_VALUE_0="Authorization: token $FORGEJO_TOKEN" \
      git push origin HEAD:crew/l2/<bead>'
```

The variable `FORGEJO_TOKEN` is the one the provisioned `forgejo-polecat.env`
file holds (checked in the file `forgejo-provision` wrote during L2).

Then submit it. `gt done` in the container needs the crew actor named for that
one command (observed: without it, `gt done requires BD_ACTOR to identify the
assigned polecat`), and it refuses a branch that is not already pushed (`origin/
crew/l2/<bead> is not at HEAD ... push it first`):

```
docker --context desktop-linux exec -e BD_ACTOR=l2rig/crew/l2 -e BEADS_ACTOR=l2rig/crew/l2 \
  -e GT_ROLE=l2rig/crew/l2 -w <scratch-root>/l2rig/mayor/rig gt-scratch-daemon-1 gt done --bead <bead>
```

Expected: `Local gate passed`, then `Submitted for landing`, and the bead labelled
`gt:ready-to-land`. The landing worker's own pushes of `land/<bead>` use the
daemon's git credential helper (see [Before you start (L2)](#before-you-start-l2)),
not the token above. Then watch the worker, from the host:

```
docker --context desktop-linux logs -f gt-scratch-daemon-1
```

Expected, in order, within the landing worker's interval (60 seconds by default)
plus the gate's run time: a landing pass naming the bead; the worker pushing
`land/<bead>`; the scratch runner running `ci / gate (push)` and reporting
success; the worker merging into `main`. Check the result on the host:

```
curl -sS http://127.0.0.1:3100/api/v1/repos/scratch-admin/l2rig/commits?limit=3 | head -c 400
```

Expected: the top commit on `main` is the landing of the bead, and `l2.txt` is in
the tree. If `gt done` refuses for a reason not listed above, that is a finding
about the container, not a failure of the landing worker: record the exact
refusal and stop; do not work around it by pushing to `main`.

### Checks that the live town was not touched

Run these after Step 9, before Teardown, and compare each with what was
recorded in [Before you start (L2)](#before-you-start-l2). Every one reads and
writes nothing in the live town; none runs a `gt` command there. First close the
window by writing the end marker next to the start marker (it is outside the
live town): `touch <scratch-parent>/.l2-end`. The window is the time between
`.l2-start` (Before you start) and `.l2-end`.

- [ ] The live Forgejo's containers are the same, with the same status.
      `docker --context desktop-linux ps --format '{{.Names}} {{.Status}}'`
      matches the recorded list plus the seven `gt-scratch*` containers.
- [ ] The live Forgejo's volumes are the same:
      `docker --context desktop-linux volume ls --format '{{.Name}}'` matches the
      recorded list plus the volumes named `gt-scratch_*`.
- [ ] The live Forgejo still answers on 3000, and the listeners on 3000, 2222
      and 3307 are the processes recorded: `lsof -nP -iTCP:3000 -iTCP:2222
      -iTCP:3307 -sTCP:LISTEN` prints the same pids; the live Dolt on 3307 was
      never restarted.
- [ ] The live Forgejo's token files are the same files: `ls -l
      ~/.config/gt/forgejo-*.env` shows the recorded sizes and times. A
      provisioning run against the wrong Forgejo would have rewritten them.
- [ ] The live daemon was not touched: `cat <live-town>/daemon/state.json` shows
      the same owner as before, `"running": true`, and a `heartbeat_count` that
      has only advanced by the live daemon's own beats.
- [ ] The live town's configuration was not written during L2. This prints
      nothing, where `<scratch-parent>/.l2-start` is the marker from Before you
      start and `<scratch-parent>/.l2-end` is the marker you `touch` when L2
      ends. Run `test -f <scratch-parent>/.l2-end || echo "NO .l2-end: this check is not valid"`
      first: without the end marker `find` prints an error and nothing else, and
      empty output must not be read as a pass. Then
      `find <live-town>/settings <live-town>/mayor -maxdepth 2 -type f
      -newer <scratch-parent>/.l2-start ! -newer <scratch-parent>/.l2-end`. It looks only at the configuration
      directories, because the live daemon writes `daemon/`, its logs and
      `.runtime` itself, and a find over the whole town is slow and proves
      nothing about them.

The daemon-state box and the configuration `find` hold on a quiet live town and
fail when the town's own operation changes it during the window (pool and patrol
edits, an install that restarts the daemon). A failure is told from an L2 effect
with this command; run it, keep the output with the rest of the evidence, and
record which box fired and why:

```
for b in $(find <live-town>/settings -maxdepth 1 -name 'config.json.bak-*' -newer <scratch-parent>/.l2-start ! -newer <scratch-parent>/.l2-end | sort); do
  diff <(jq -S . "$b") <(jq -S . <live-town>/settings/config.json); done | grep -i -E 'landing_worker|forgejo|token'
```

A pass is: the command prints nothing (no changed key mentions the landing
worker, a Forgejo or a token, so the edits are not L2's). Any other output means
the live town may have been touched: take the steps below.

A second command once listed here, which read the `Daemon owner:` lines the live
daemon wrote inside the window and expected `launchd "com.gastown.daemon"`, is
retired. gt-o17leb removed launchd from `daemon.supervisor`: the live daemon is
the `daemon` Deployment (deploy/k8s/daemon/daemon.go), and the daemon still logs
`Daemon owner: %s %q` (internal/daemon/daemon.go) with an owner kind of systemd,
container or manual, none of them launchd for the live town. No live setup writes
a launchd owner line, so the check could never pass.

L2 is green when Steps 1 to 9 passed as described and every box above is
true. Record each step and box on the program bead, with the time.

**If any box is false, L2 has failed and the live town may have been touched.**
Do this at once, in order, and do not run Teardown until the evidence is saved:

1. Stop. Do not run another L2 step and run no command in the live town that
   changes anything: do not restart, repair or revert anything there.
2. Save the evidence: the output of every check above, the recorded baseline
   from Before you start, and `docker --context desktop-linux ps -a`.
3. Run Teardown, which removes only the `gt-scratch` project.
4. Write `FAIL` on the L2 record on the program bead, with the time and the
   first box that was false.
5. File a P1 bead naming that box and the saved output, and tell the overseer.
   Do not paste a token or any secret. L2 is not repeated until the cause is
   found and fixed.

### Teardown (L2)

Use L1's [Teardown](#teardown). Its `down` removes every service, network and
volume of the `gt-scratch` project, the forge's included, so no separate
command is needed for them. Then remove `<scratch-parent>`, which now also holds
`forge`, the admin token files. First check that it is the path chosen in
Before you start and outside the live town: `realpath <scratch-parent>` prints
`~/gt-scratch.noindex/l1` spelled out, and neither it nor `<scratch-root>` is
`<live-town>`, under it or above it. Then check that it holds only `build`,
`forge`, `l2rig-src`, `<scratch-root>`, `<compose-file>` and `.l2-start`. The bots' token
files are inside `<scratch-root>` and go with it. Run the checks above once more
after Teardown: the live containers and volumes are the recorded ones and
nothing named `gt-scratch*` is left.

### What L2 observed

L2 ran with image `gt-daemon:14dde2609`, built from `main` at 14dde260, and the
landing half passed (test bead `l2-kpv`; the scratch repo's `main` carried the
landing commit `f1e28064`). Observed, and written into the steps above: the render with
the forge; the install against the scratch Dolt (`Created the hq database on the
remote Dolt at scratch-dolt:3306`); the daemon owner `container
"gt-scratch-daemon-1"`; the admin, repo and gate push; the bot provisioning; the
runner registration, whose only instance URL is the scratch Forgejo; the landing
worker enabled after a container restart; `gt rig add`; and the landing itself:
the worker merged the bead's branch onto `origin/main` as a candidate, pushed
`land/<bead>`, the scratch runner's `ci / gate (push)` reported success, the
worker merged through pull request #1 and deleted `land/<bead>`, and `main` of
the scratch repo carried the landing commit and `l2.txt`.

Behaviours the steps depend on: the scratch install dials the port the scratch
Dolt serves (gt-i2ekc); the scratch Dolt accepts root from the daemon's container
(gt-sd4za); and the daemon's git has the credential helper that Before you start
(L2) describes (gt-dhjz6, gt-2d6f2).

Checks that the live town was not touched: the live containers, named volumes,
listeners on 3000, 2222 and 3307, and `~/.config/gt/forgejo-*.env` matched the
recorded baseline. **Two boxes read different from the baseline: the live
daemon's state and the configuration `find`.** What was seen: the `find` printed
backups of `settings/config.json`; the diff of those backups showed the pool and
patrol settings changed; and the live daemon was restarted twice, at times that
match installs. That is consistent with the live town's own
operation and not with L2, but it is not proven by these readings. The command
under [Checks that the live town was not touched](#checks-that-the-live-town-was-not-touched)
is the way to prove it. On a quiet town both boxes hold. The run's evidence (landing
log, scratch commits, the container's credential config, the baseline and the
readings) is recorded on the program bead gt-qpeei.

Not observed: **dispatch.** The scratch town has no polecat seat and the
container has no `openshell`, so L2 proves the landing half only; Step 9 submits
the work by hand. Also not observed: a gate that builds anything (the scratch
gate runs one echo), the landing worker's om review (turned off), and a landing
under load.

## The backup spike guard's keys

The `jsonl_git_backup` patrol halts a database's export when its record count
moves too far from the baseline its recent backup commits set. Three keys under
`daemon.patrols.jsonl_git_backup` tune the check. They sit beside the other
patrol keys (`patrols` in `mayor/daemon.json`, or `settings/config.json`'s
`daemon` section, whichever the daemon reads):

| Key | Default | What it does |
|---|---|---|
| `spike_threshold` | `0.50` | The fraction of the baseline a change may move before it halts. A jump is judged at twice this value. A drop that keeps under a tenth of its baseline halts at any value. |
| `spike_floor` | `500` | The baseline size a database must reach before a jump is judged. Drops are judged at any size. `0` judges every jump. |
| `spike_growth_cap` | `2000` | The records a jump under `spike_floor` may add before it is judged anyway. `0` judges every jump under the floor. |

A halted database commits nothing, and the halt log line names what clears it:
the next count back within bounds, one of the keys above raised or widened, or
the counts accepted with the `git commit --allow-empty` command the line prints.
