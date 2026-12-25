# Daemon in a container

The live daemon is a pod: the `daemon` Deployment in the control cluster (see
[architecture.md](architecture.md#the-daemon) and `deploy/k8s/daemon/daemon.go`).
No launchd job runs it. This page holds the Deployment's render details, the
runbooks for restoring the town configuration, for the Mac's crew clones and for
building the daemon image, and the backup spike guard's keys.

## The daemon Deployment

The Deployment runs one replica with the `Recreate` strategy, so two daemons never write the same town. It carries no shutdown hook. On `SIGTERM` the pod gets a grace period long enough to finish the landing it is in.

`DoltBackupHostPath` mounts the host's Dolt backup directory read-write in place of the `dolt-backup` claim (`Values` in `deploy/k8s/daemon/daemon.go`). It must be the path the Dolt container writes. `TownStateBackupHostPath` mounts the host's town-state archive directory read-write at that same path. A copy the daemon writes under it lands in the host's directory. A rehearsal, the pod that proves a restore, refuses `DoltBackupHostPath`. A rehearsal mounts the town-state directory read-only. It only reads the archives. The render refuses a `TownStateBackupHostPath` that is not absolute, is not clean, or is another mount's path.

With `--daemon-bd-gateway-url` the daemon's bd forwarder points at the bd gateway. The Deployment carries `BD_GATEWAY_URL` and `BD_GATEWAY_TOKEN_FILE`. It mounts the daemon-class token Secret `bd-gateway-daemon` read-only at `/run/gt/bd-gateway`. The render names that Secret and never creates it. The operator creates the Secret before the apply. No token value reaches a manifest. The dashboard's read-class Secret is its own, as [the dashboard](architecture.md#the-dashboard) describes. Without the flag the Deployment is unchanged.

A values file that names a bd image also renders the gateway's push Service. The Service is `bd-gateway-push` on port 7441. It publishes the gateway pod before the pod is ready. The same render points the daemon and the dashboard at the Service with `BD_GATEWAY_PUSH_URL`. The `bd-gateway` Service keeps publishing ready pods only. A `bd` exec therefore never reaches a gateway whose workspace is not ready. The update Job carries neither the push URL nor a seventh environment name. The admission policy pins six environment names. The Service admission policy (`deploy/k8s/bd-gateway-service-admission.yaml`) admits exactly `bd-gateway-push` on port 7441. It admits nothing else that selects the gateway pods. The render refuses a push URL unless the policy is in the same render through `Values.IncludeStatic`, or the values file attests it is applied through `Values.BdGatewayServicePolicyApplied`.

With `Values.BdGatewayDoltCredentialSecret` set, the gateway Deployment copies that Secret's `credentials` key at 0600 into a pod-owned emptyDir. It mounts the copy read-only at `/run/bdgw/dolt`. It runs `bdgw serve` and its readiness probe with `--dolt-credential-file=/run/bdgw/dolt/credentials`. Unset, the Deployment renders as before. The render names that Secret and never creates it, as with the gateway tokens ([Secrets](architecture.md#secrets)).

With `Values.BdGatewayDoltSQLCredentialSecret` set (flag `--bd-gateway-dolt-sql-credential-secret`), the init container copies that Secret's `credentials` key at 0600 into a pod-owned emptyDir, reading it from the Secret's mount at `/dolt-sql-secrets`. The gateway mounts the copy read-only at `/run/bdgw/dolt-sql` and runs `bdgw serve` with `--dolt-sql-credential-file=/run/bdgw/dolt-sql/credentials`. A `sql` call then runs on that credential only and never falls back to the general one. `Values.BdGatewayRequireDoltSQLCredential` (flag `--bd-gateway-require-dolt-sql-credential`) adds `--require-dolt-sql-credential`, which makes a gateway with no sql credential refuse to start; it defaults to off, and the render refuses it without the Secret name. Unset, the Deployment renders as before. Rollback: drop the flags from the recorded render and apply. The render names the Secret and never creates it.

The gateway container takes a CPU request and no CPU limit. The request comes from the `--bd-gateway-cpu-request` flag of `gt town cluster render`, which defaults to 1 core (`bdGatewayResources` in `deploy/k8s/daemon/bdgateway_workload.go`). `gt town cluster render --help` prints that default. Without a limit the container is Burstable, so contention does not throttle it. An explicit empty value renders no CPU request. A value that is not whole cores or millicores is refused. The container's memory request, memory limit and GOMEMLIMIT come from the `--bd-gateway-memory-request`, `--bd-gateway-memory-limit` and `--bd-gateway-gomemlimit` flags of `gt town cluster render`, each of which defaults to empty and renders none; a malformed value, a limit below the request, and a GOMEMLIMIT at or above the limit are refused (`validateBdGatewayMemory` and `validateBdGatewayGoMemLimit` in `deploy/k8s/daemon/bdgateway.go`). The gateway's heap profile threshold in bytes comes from `gt town cluster render`'s `--bd-gateway-heap-profile-bytes`, which defaults to 0 (no profile) and reaches the cluster only through plan and apply. The gateway's child memory limit comes from `--bd-gateway-child-memory-limit`, which defaults to empty (no limit) and sets the GOMEMLIMIT of each bd child the gateway runs, so a child collects harder before it grows; it is not a kill limit, it reaches the cluster only through plan and apply, and a malformed value or one at or above the memory limit is refused (`validateBdGatewayChildMemoryLimit` in `deploy/k8s/daemon/bdgateway.go`).

The gateway refuses a bd call by actor with 403 (`actorlessWrite`, `reservedRefused` and `heldEditCheck` in `internal/bdgateway/server.go` and `held_edit.go`): a write that names no actor (`sql` and `sample` are exempt, reads pass); a call naming a reserved actor, which only an operator-class token may speak as; and a text edit of a bead that is held (`hooked` or `in_progress` with an assignee) by an actor that is not the assignee and passes no attached `--if-assignee=<assignee>` (the check covers operator-class tokens and crew-session actors under `town/crew/`). A call names its actor with `BD_ACTOR`, `BEADS_ACTOR` or `--actor`; `--actor` wins, then `BEADS_ACTOR`, then `BD_ACTOR`.

The daemon container also carries `STORYPOINTS_EMBED_URL`, which names the host's Ollama at the name the pod reaches the host by (`StorypointsEmbedURL` in `deploy/k8s/daemon/daemon.go`). The weekly story-points retrain embeds through it. Without it the retrain reads its own default, the process loopback. In the pod that loopback is the pod itself, so the run fails. The dashboard carries none, because it runs no retrain. A pod with no hostAlias carries none. That name resolves in the pod only through the alias.

The render writes the nine static control-cluster manifests `deploy/k8s` embeds when `Values.IncludeStatic` is set (`deploy/k8s/daemon/daemon.go`). It writes them right after the ServiceAccount. The cluster-scoped objects come first. That order lets the admission policies exist before the Services they judge. It refuses a namespaced document outside the render's own namespace, the sweep's namespace or Forgejo's. Every decision reads the document's bytes rather than the metadata struct beside them. Those bytes are what an apply sends. Two deployer credentials, `deployer-apply` and `deployer-policy`, and a read supplement are defined in `deploy/k8s/deployer-rbac.yaml`. That file's header says what each reaches. The certificates of both carry the group `gt-deployers`. That group, not either role, is what the supplement binds.

The gt-sbx cluster applies its own static set. `SbxStatic` in `deploy/k8s` returns that set in apply order: the same four priority classes first, then the three control-plane Services, the gateway's NodePort Service and the shared cache claim. The gt-sbx render names the objects the cluster creates itself (`Set.Runtime`, the system namespaces and the `system:` and `kubeadm:` prefixes). The compare therefore does not report them as extra.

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

### For a rehearsal

A rehearsal seeds a claim from a scratch copy of the night, not from the host
town. Extract the archive into a fresh directory under the town's own `.runtime`
tree:

```bash
tar -xzf <archive> -C <scratch root>
```

Then run the seed command of step 3 with `--town <scratch root>`, adding
`--pod-town` set to the pod's town root (the Deployment's town root value) and
`--rehearsal`, with `--namespace` naming the rehearsal namespace. `--pod-town`
is accepted only with `--rehearsal`: the live copy reads the dispatch hold and
the daemon container from the host's real town, so a real restore into the live
claim keeps steps 2 and 3 as written. The archive holds no Dolt data and no
Secrets, so a rehearsal started on it has no beads.

### Secrets and the restore proof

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


## Building the daemon image

`<rev>` is the 7-or-more character commit the image is built from, and `<build-dir>` is an empty absolute directory the build writes its context into.

```
gt daemon image --rev <rev> --out <build-dir> --gt-src <gt checkout> \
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
client tools from the town's Forgejo copy of each (`templates.DaemonClientTools`;
each is checked against its sha256), and builds the image with the
`desktop-linux` context. The Dockerfile is read from `--gt-src`'s working tree. With `--apply --context-only` the run stops
after the binaries, the plugins, the tools, the claude CLI and the client tools:
neither the mango build nor the image build runs, so no container-engine command
is issued, and the last line is `context: <absolute dir>`, the build context to
build the image from elsewhere. Expected: without `--context-only` the last line
it prints is the tag `gt-daemon:<rev>`, and
`docker --context desktop-linux image inspect gt-daemon:<rev> --format '{{.Id}}'`
prints an image id. Never point `--gt-src`, `--bd-src`, `--om-src`, `--hm-src`,
`--devops-src`, `--mango-src` or `--out` at a canonical `mayor/rig` clone: the
command refuses one.

## Before any change to the live daemon's config: the container-config rehearsal
From `~/gt`, run `gt daemon rehearse --live-root ~/gt --image gt-daemon:<rev>`;
`--help` says what it stages and checks, and the table `rehearsalChecks` in
`internal/cmd/daemon_rehearse.go` is the list. The container's settings carry
`daemon.container_off`, the plugins and patrols the container does not run (the
table says which, and the rehearsal fails when one is missing). It reads the
live settings, writes only a scratch copy under `.runtime/rehearsal` (removed
when it exits), and prints one row per check. The window does not open until it
exits zero.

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
