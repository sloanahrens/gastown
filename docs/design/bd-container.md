# bd runs as its own container behind a gateway

The bd gateway runs as the `bd-gateway` workload in the control cluster, rolled with
the daemon. The code under `cmd/bdgw`, `internal/bdgateway` and `deploy/bd` is the
source of truth. Related designs: [gt runs from the daemon image](gt-in-container.md),
[the town tracker decision](../adr/0006-tracker-replaces-dolt-backed-beads.md).

## Architecture

The diagram shows the state until the cutover. After it, the pods reach the
gateway in the cluster, as described in
[The in-cluster gateway](#the-in-cluster-gateway).

```
 Mac callers                        Docker Desktop (Mac)                    Colima VMs
 -----------                        --------------------                    ----------
 bd (gt-wrap, docker target)  --docker exec--> [ bd container "gt-bd" ]
                                                  bdgw  (gateway)      <--HTTP, bearer-- daemon pod, dashboard pod
                                                  bd    (-> bd.real)                      (bd = gt-wrap, bdgateway target,
                                                  bd.real                                  via 192.168.5.2:7440)
                                                  workspace tree  -----------> Dolt  [ "gt-dolt" container, same compose unit ]
                                                  tracker client  -----------> trackerd Service (via 127.0.0.1:7433 forward)
```

- `bdgw` is one static Go binary (package `internal/bdgateway`, command
  `cmd/bdgw`). It is the container's entrypoint. It has two modes sharing one
  policy, one auth and one call log: `bdgw serve` (HTTP) and `bdgw exec -- <bd
  args>` (local, for the Mac wrapper's docker target, so a Mac call is checked
  and logged the same way).
- Inside the bd container (image `gt-bd`), `/usr/local/bin/bd` is the bd shim:
  `deploy/bd/Dockerfile.bd` copies it there, and the real bd sits beside it as
  `/usr/local/bin/bd.real`. The gateway runs `bd`, so the shim is on PATH in
  front of the real bd; it passes a command to `bd.real` unless the command's rig
  is a tracker route (the note at the top).
- The bd container reaches Dolt over the compose network by service name, never
  through a published port.
- The gateway holds one tracker credential: an operator-class tracker token
  with the add-as capability (gt-qr8pe), in a mounted file named by
  `TRACKER_TOKEN_FILE`. The actor on a tracker write comes from the caller's
  `BD_ACTOR`, which the gateway has authenticated by token class. This removes
  the per-actor tracker token the flip left open: callers hold gateway tokens,
  the gateway holds the one tracker token. It makes gt-qr8pe a prerequisite of
  the first tracker rig behind the gateway.

### Call path from each caller

| Caller | Today | After |
|---|---|---|
| Mac shell, scripts, hooks | gt-wrap kubernetes target: `kubectl exec` into the daemon pod, 304 ms | gt-wrap `bdgateway` target at `127.0.0.1:7440`, the port-forward to the `bd-gateway` Service that `gt town forward bd-gateway` prints; until the cutover, the docker target: `docker exec gt-bd bdgw exec -- <args>` |
| Daemon patrols, spec dispatcher, landing worker, sling, done | `bd` on PATH in the pod, exec per call | `bd` on PATH is gt-wrap with the `bdgateway` target: HTTP to the `bd-gateway` Service in the cluster ([The in-cluster gateway](#the-in-cluster-gateway)), class `daemon`; until the cutover, `http://host.docker.internal:7440` |
| Dashboard Deployment | `internal/beads` in its own pod | same forwarder, class `read`, to the same Service |
| Plugins (town-metrics, app-promote), hm-sync | inherit the daemon pod's `bd` | same forwarder; hm-sync's bd use is not verified |
| gt commands run by sessions through gt-wrap in the pod | bd inside the pod | the forwarder, class `daemon`; the actor is logged from `BD_ACTOR` |
| Polecat seats (sandboxes) | their own bd, Dolt via policy endpoint | unchanged until approach A; a gateway endpoint would need a new policy entry in deploy/polecat/policy.yaml and deploy/k8s/policy/kind.yaml |

A forwarder per call cannot keep an HTTP connection alive. The first phase
accepts that (one extra TCP connect, about 3 to 5 ms). A later, optional step
gives the daemon an in-process client behind `bdRunFunc` with keepalive; it needs
no protocol change.

## The in-cluster gateway

After the cutover the gateway is a workload in the cluster, rolled with the
daemon. Its Deployment, container and Service are all named `bd-gateway`, and
the Service publishes port 7440 as `http://bd-gateway.<namespace>.svc:7440`.
The render creates it only when the values file names a gateway image, and that
image is a digest from the values file's `bd` key. Its workspace lives on the
`bd-gateway-workspace` claim (1Gi), beside the `bd-gateway-log` claim (512Mi)
that holds its call log and survives a pod replacement. It reaches Dolt through
the host alias the render builds from the host gateway IP. `Values.BdGatewayReplicas`
sets its replica count at one or two, one by default; a second pod serves while
the first rolls or fails, and both pods match the Service's selector, so the
Service sends a call to either (gt-o9u1yn).

Its strategy is RollingUpdate with `maxUnavailable: 0` and `maxSurge: 1`: the
new pod starts and passes its readiness before the old one stops, so a roll
leaves a ready gateway throughout (gt-t9pihj). For the length of a roll two
gateway processes share the `bd-gateway-workspace` and `bd-gateway-log` claims,
and with two replicas they share them in steady state too. ReadWriteOnce bounds
a claim to one node, not to one pod, and the control cluster is one node whose
`local-path` volumes are node-local, so the second pod attaches the claims the
first holds and the roll does not stall. A ten-minute, 4000-call check under two
pods found bd's runtime files on the shared workspace safe (gt-yz0s8v), and the
workspace push serializes its pushers on a file lock (gt-fo7rf0). On several
nodes that stops holding: the workspace needs a design with no claim shared
across pods, or claims that are ReadWriteMany.

The token Secret is mounted only by an init container, `tokens-0600`, which runs
the proxy image as the pod's user and copies each token file into an emptyDir at
mode 0600. The gateway mounts that emptyDir read-only at `/run/bdgw/tokens`. The
Secret volume is 0440, which the pod's fsGroup needs for the copy to read it, but
the gateway's token loader refuses any mode other than 0600. `Values.BdGatewayMaxConcurrent`
is the cap across the gateway's pods, and each pod runs that total divided by
the replica count, rounded up; zero means the gateway's own default of 8 in
total, so four per pod at two replicas. The 8 is under the about 12 simultaneous
new connections the VM-to-host path admits, since each bd process opens its own
connection (gt-w0iqhu).
The readiness probe is `bdgw ready` with the same `--tokens-dir`, `--verbs` and
`--workspace` paths the serve command uses, the three flags `bdgw ready` requires.

The update order is `trackerd`, then the bd gateway, then the daemon and the
dashboard. The trackerd's Deployment is patched and its rollout is waited on
before anything else moves, and a trackerd step that fails moves nothing else.
The gateway's Deployment is patched and its rollout is waited on (three minutes
at most, so its pods are Ready) before the daemon's Deployment is patched, and
the dashboard's moves after the daemon's. A Deployment that does not exist is
skipped, and the gateway moves only when the pair names its image.

The compatibility rule binds every change to the gateway wire (verbs, exit
codes, frame kinds, headers) and to what the daemon and dashboard send. A new
gateway must work with the previous daemon and dashboard for one roll, because
the gateway moves before them and runs beside them until their rollouts complete. A
new daemon or dashboard must work with the previous gateway for one roll,
because a rollback restores the old gateway before them, so they run against it
until they roll back.

Rollback puts the recorded previous pair back over all three images through the
same swap. A failure in the gateway step is reported as the gateway's check, and
the daemon is not rolled onto the pair. A previous pair that names no gateway
image leaves the gateway Deployment on its current image.

## The gateway protocol

One endpoint does the work; two more are for health and the workspace.

```
POST /v1/exec
  Authorization: Bearer <token>
  Content-Type:  application/vnd.gt.bdexec+json   (the request head) 
  X-Gt-Caller:   <free text the gateway logs: the target's caller, "gt-wrap" by default>
  X-Gt-Origin:   <optional: the gt command the call came from, e.g. "sling"; logged as origin only when it is lowercase letters and hyphens, at most 24 bytes>
  body:          one JSON head line, a newline, then the caller's stdin bytes
```

Head (JSON):

```json
{
  "argv":    ["show", "gt-abc", "--json"],
  "env":     {"BD_ACTOR": "town/crew/dipper", "BD_JSON_ENVELOPE": "1"},
  "rig":     "gastown",
  "cwd":     "gastown/crew/dipper",
  "timeout_ms": 30000
}
```

- `argv` is bd's arguments, never `bd` itself, never a shell string; the gateway
  runs the process with an argv vector, no shell.
- `rig` and `cwd` are relative to the town root. The forwarder computes them from
  its own absolute `BEADS_DIR` and working directory with the town-root mapping
  gt-wrap already has (`pod_town_root`, internal/gtwrap), so the caller's
  absolute path is never sent and the container needs no same-path mount.
- `env` is an allowlist, below. Anything else is refused, not dropped, so a
  caller learns it sent something the gateway does not take.
- stdin streams after the head line. The gateway caps it at 1 MiB (a bead body
  is the largest user: `--body-file=-`). The forwarder keeps the file-argument
  rewrite `internal/gtwrap/filearg.go` already does: `--body-file`,
  `--description-file`, `--design-file`, `--reason-file`, and `-f` on
  `comments add`, `note`, `human respond` and `dep add` become `-` and the file
  travels as stdin; a call with two files, or a file beside `--stdin`, is
  refused before any request.
- Response: HTTP 200 with a stream of frames, each one kind byte, a four-byte
  big-endian length, then the payload. Kinds: `1` stdout, `2` stderr, `3` exit
  (payload: the exit status as ASCII digits, always the last frame), `4` gateway
  error (payload: JSON `{"code":"...","message":"..."}`, followed by an exit
  frame with status 125). bd's stdout and stderr are therefore separate and in
  order, and the exit status passes through unchanged, as gt-wrap does today.
- Refusals are HTTP before any frame: 401 no or bad token, 403 verb or flag not
  allowed for the class, 400 malformed head, 413 stdin over the cap, 429 the
  concurrency cap (default 16 running bd processes) is full, 504 timeout.
- Timeouts: the head's `timeout_ms` is capped by the class maximum (reads 30 s,
  writes 60 s, `list` and `ready` on a large rig 120 s). On timeout or on the
  client closing the connection the gateway kills bd's whole process group and
  returns frame 4, then exit 124. An orphan bd must never outlive its request.
- `GET /healthz` (no token): 200 when the process serves; `GET /readyz` (token,
  class `read`): 200 only when a read-class token authenticates, the token
  table, the verbs file and a workspace are loaded, and Dolt answers at
  `--dolt-host`:`--dolt-port` (one TCP dial, with its own bound). `bdgw ready`
  answers the same questions for the container's exec probe. The compose health
  check uses `readyz` from inside the container.
- `PUT /v1/workspace` (class `daemon` only): see [The workspace](#the-workspace).

### Environment allowlist

Accepted from the caller: `BD_ACTOR`, `BEADS_ACTOR`, `BD_MACHINE`,
`BD_JSON_ENVELOPE`, `BD_READONLY`, `BD_DOLT_AUTO_COMMIT`. Computed by the gateway
and never accepted: `BEADS_DIR` (from `rig`), `GT_TOWN_ROOT` (the executor's
workspace root, set when there is one), `BEADS_DOLT_SERVER_HOST` and
`BEADS_DOLT_SERVER_PORT` (the compose service name and port), `TRACKER_URL`,
`TRACKER_TOKEN_FILE`, `HOME`, `PATH`. `BD_ALLOW_NEW_DATABASE` is refused with
every class: `init` is not served. The class forces `BD_READONLY=true` for
`read`, whatever the caller sent.

### Token classes

Tokens are 32-byte random values in files, compared in constant time; the
gateway reads a directory of `<class>.<caller>.token` files, so the file name
resolves both what a token may run and which caller it speaks as, and reloads
on `SIGHUP`, so rotation needs no restart.

| Class | Used by | May run |
|---|---|---|
| `read` | dashboard, monitors, anything that only looks | the read verbs |
| `daemon` | daemon, landing worker, plugins, wrapped gt in the pod | read verbs and the write verbs gt makes; may call `PUT /v1/workspace` |
| `operator` | the Mac wrapper (docker target needs no token; the token is for a future network Mac target) | everything `daemon` may, plus `config set` for `issue_prefix` |

Not served to any class: `init`, `migrate`, `dolt` and `backup` administration,
`sql`, `mail`, `hooks`, `edit`, and any flag that makes bd open an arbitrary path
or point at another database (`--db`, `--dolt-*`, `--sandbox`). These stay a
`docker exec gt-bd bd.real ...` by the overseer.

### The verb allowlist

The program bead's "45 of 118" comes from the tracker design (line 21: 80,000
recorded calls on 2026-10-25) and the design does not list the 45 verbs; the
recorded-call table is not verified to survive. The list is therefore built, not
quoted, from three sources that exist on main:

1. the shim's 23 handlers (`internal/bdshim/osmain.go:14`): `show list children
   ready blocked query search count create update close reopen delete defer
   undefer unclaim comments label kv dep config events stats`, with `cook` and
   `formula` passed through to bd.real;
2. the daemon's call sites from the bd census lines in `daemon.log` (the top
   callers are `landworker.landReady`,
   `landworker.sweepBeadDone`, `daemon.showRigBead`, `rules.rigDones.Done`,
   `land.openDescendants`, `schedulerrun.listAllSlingContextRecords`,
   `rig.getBeadLabel`, `submission.rigBeads.Since`, the plugin Recorder's
   create and close, `writeComment`), plus `sample add/list`, `config get`, and
   the `--allow-stale version` probe gt makes once per binary path;
3. the verbs the shim refuses or does not yet answer (`mol`, `wisp`, `gate`):
   included only if the census shows a daemon caller, and then as `daemon`
   class pass-through to bd.real.

The result is `deploy/bd/verbs.json` (verb path, class, flags refused; `history`
is a read verb for a bead's commit snapshots and events rows, gt-l4tc8c), checked
by a test against `internal/cmdtree/bd-command-tree.json` (every allowed verb
exists in the tree; every shim handler verb is allowed) so a bd upgrade that
renames a verb fails the gate instead of the daemon.

### The call log

One JSON line per call to a file in a mounted log volume, rotated at 50 MiB with
seven files kept: time, token class, `X-Gt-Caller`, `BD_ACTOR`, rig, the verb
path, the flag names (not values) and bead ids found in argv, stdin byte count,
stdout and stderr byte counts, exit status and duration. Free-text values
(titles, descriptions, comment bodies) are never logged. `GET /v1/stats` (class
`read`) returns the counters since the process started, per verb and per actor,
which is the evidence for revisiting the 1 CPU and 1 GiB limit.

In the cluster the log is not on the pod's disk. It lives on its own claim,
`bd-gateway-log` (512Mi, ReadWriteOnce), mounted at `/var/log/bdgw`, so it
survives a pod replacement. `bdgw serve` runs with `--log-per-pod`, which puts
each pod's log under `/var/log/bdgw/<pod>/`, the directory named for the pod's
hostname, so the old and new pods of a roll keep separate `call.log` files
instead of appending to one (gt-sbzzro). Each directory keeps its own 350 MiB of
rotation (50 MiB times seven files), so two pods want 700 MiB of the claim;
`local-path` does not enforce the 512Mi request, so the volume grows to fit, and
a log write the volume refuses drops its line and counts it in `dropped`.
The claim is separate from `bd-gateway-workspace` (1Gi), so a full log cannot
make the gateway unready. The render writes both claims; see gt-fn4lrl and
gt-2kqwzv.

`GET /v1/calls` (class `read`) reads the live `call.log` in the log directory
and in every pod directory, merges their entries by time stamp, and applies the
caller's `since` and `limit` to the merged list, so a read through the Service
shows both pods' calls; a pod log it cannot read fails the request rather than
answering with a partial window (gt-njdluo). The `GET /v1/stats` counters stay
per process: each pod counts only the calls it served, so a read through the
Service reports the pod the load balancer chose. The merged `GET /v1/calls`
list carries the totals. With `newest=true`, `GET /v1/calls` serves the newest
entries after `since` up to a `limit` of 5000 and marks the answer
`"newest": true`; any other `newest` value is refused. A `match` Go regexp keeps
only the entries whose JSON line matches, before `limit` cuts the answer, and
marks it `"matched": true`; a regexp that does not compile is refused.

## The workspace

bd reads four files per rig and one per town: `<rig>/.beads/redirect`,
`metadata.json`, `config.yaml`, `dolt-server.port`, and `routes.jsonl` at the
town's `.beads/` (seagull's facts, internal/sandbox/skeleton.go). `bd cook` also
reads the town's formulas, `.beads/formulas/<name>.formula.toml`. They are
written by gt (`EnsureMetadata`, `EnsureMetadataForBeadsDir`, `WriteRoutes`, rig
setup) and by `bd init` and `bd config set`. A route flip is an edit to
`routes.jsonl`; the bd container must see it at once.

Two ways to give the container those files:

- A. Mount the Mac's `~/gt` at the same path. Simple, and the paths mean the
  same thing. It fails the moment the Mac stops being a town (gt-qq5kv4), puts a
  read-write mount of the whole town in a network-facing container, and the Mac
  copy and the pod's claim are already two copies that can drift.
- B. The gateway owns a small workspace tree, `/var/lib/bdgw/ws/<rig>/.beads/
  {metadata.json, config.yaml, redirect, dolt-server.port}` and
  `/var/lib/bdgw/ws/.beads/routes.jsonl` and the town's formulas under
  `/var/lib/bdgw/ws/.beads/formulas/`, and gt pushes it. The image links
  `/ws` to `/var/lib/bdgw/ws`, so the `/ws/<rel>` paths gt writes into redirects
  resolve. The root is not a mount point and sits under `/var/lib/bdgw`, which
  the gateway user owns: the store renames its temp tree in the root's parent,
  and a rename cannot replace a mount point or write under `/`. **Recommended.**

Under B:

- gt-side, `gt bd workspace push` reads the files from the town copy it runs in
  (the pod's claim) and sends them with `PUT /v1/workspace` as one JSON document
  `{"manifest_sha":"...","files":{"<rel path>":"<content>"}}`. The gateway
  validates every path (relative, no `..`, only the five file names above or a
  town formula name), writes into a temp tree, renames it into place atomically,
  and answers with its own manifest hash. Paths inside `metadata.json` and
  `redirect` are rewritten to `/ws` relative form on the gt side.
- The town's formulas are pushed as they are: each regular file
  `<town>/.beads/formulas/<name>.formula.toml` goes to the same relative path,
  because `bd cook` reads a sling's formula from there, and a sling through the
  gateway fails with "issue not found" without it. A rig's formulas directory is
  not pushed. Other files in the town's formulas directory (a README, the
  installed record) and subdirectories are skipped. A formula entry that is a
  link or not a regular file, a formula over the per-file cap, and a formulas
  directory that is a link (out of the town, or naming nothing) each refuse the
  whole push. A town with no formulas directory pushes none.
- It is called, always, after the function that changes the files returns:
  `EnsureMetadata*` and `WriteRoutes` call it through a small `workspacePusher`
  interface (nil when no gateway is configured, so every existing test and the
  Mac-only paths are untouched), the daemon calls it at start and every five
  minutes as a reconcile, and the tracker flip procedure calls it after the
  routes edit.
- Every gateway response carries `X-Bd-Workspace: <manifest_sha>`. The forwarder
  compares it with the hash of the files it believes current (the daemon knows;
  other callers skip the check) and the daemon's doctor reports a mismatch as
  drift, which is how staleness is noticed, not only prevented.
- `readyz` reads `routes.jsonl` from the same tree, at `/ws/.beads/`; the deferred
  shim finds it by walking up from `BEADS_DIR`, which the gateway sets under `/ws`.
- Dolt's own databases are not in the workspace; they stay in Dolt.

Open: how `bd init` (a rig add) works under B. Init is not served over the
network; `gt rig add` runs it once with `docker exec gt-bd bd.real init` against
a temp workspace and then pushes the result. Not verified: that bd
accepts a workspace whose `redirect` was rewritten; the first gateway task proves
it with a real bd before anything else is built on it.

## Latency budget

Baseline: 35 to 40 ms warm per bd call in the pod (866 ms for the first call of
a process), 304 ms through the Mac wrapper. A tick makes 21 to 228 calls
(median 27), a minute 50 to 60, bursts to 90 in a 60 s window.

Budget for the gateway path, measured from the forwarder's `exec` to its exit:
overhead over today's in-pod call at most 15 ms at the median and 40 ms at the
95th percentile, with a hard failure at 200 ms. At 15 ms a median tick adds
0.4 s; the 228-call worst tick adds 3.4 s, which the in-process keepalive client
brings back under 1 s. The measured hop is 3 to 5 ms, the spawn is the same as
today, so the budget leaves about 10 ms for authentication, policy, the call log
write and frame copying; the call log writes through a buffered channel, never
inline. The Mac path should get faster, not slower: `docker exec` into a
resident container replaces a `kubectl exec` that cost 304 ms.

The measurement that decides is a load run of 200 `show` calls and 50
`list --json` calls through the gateway from the daemon pod, recorded as p50, p95
and p99 against the same calls through the in-pod bd.

## Images and CI

One image: `gt-bd` carries both the real bd and the gateway, and
gastown's image CI builds it, because `cmd/bdgw` is gastown's; the beads repo
builds no image.

1. **`deploy/bd/Dockerfile.bd`.** One stage, `FROM ubuntu:24.04`, installing
   only `ca-certificates`, `git` and `tini`. It builds nothing and copies what
   it runs from the build context: `bd.real`, the real bd built from the beads
   source at the commit `deploy/daemon/image-pins` names; `bdgw`,
   cross-compiled for linux/arm64 from gastown at the green commit; and
   `verbs.json`, the gateway's policy at that same commit. It copies the shim
   `bdshim` to `/usr/local/bin/bd` beside `bd.real`, runs as the numeric user
   65532, and puts `tini` in front of `bdgw serve` as PID 1.
2. **CI.** `.forgejo/workflows/images.yml` builds and pushes
   `forgejo:3000/bot-registry/gastown-bd` on a push to `green/**`, in the same
   job as the daemon and polecat images and at the same commit. Its "stage the
   gt-bd image's build context" step runs `gt daemon image --apply
   --context-only --gateway`, which stages the four files `bd.real`, `bdshim`,
   `bdgw` and `verbs.json`; the image carries
   `org.gastown.gt-commit=<green sha>`, and `imagepublish check` reads that label
   back with the other two images'. A beads change reaches the image only through
   the bd pin.

The pin: `deploy/values/images.yaml` (written by `gt update images --bd`, read by
`internal/imagevalues`) holds a `bd:` key beside `daemon:` and `polecat:`.
`gt update images --bd --sha <commit>` resolves the `gastown-bd:<sha12>` tag to
a digest and writes it; the compose unit reads the digest from the values file,
and nothing runs `:latest`.

Docker Desktop must be able to pull from the Forgejo registry. The cluster
pulls from `forgejo:3000/bot-registry`; whether Docker Desktop's daemon can
resolve and trust that name is not verified, and it is the first thing the
compose task checks (insecure-registry entry or a pull through `localhost`).

### Hands the operator must supply

The Forgejo hook `20-gt-protect-workflows` admits only the operator's account to
`.forgejo/workflows/`, so each workflow change is a reviewed text the operator
copies:

1. `.forgejo/workflows/images.yml` is the operator's byte-for-byte copy of
   `deploy/ci/images.workflow.yml`; the gt-bd staging, build, push and check
   steps are in that text, and a test holds the live copy equal to it.
2. the CI secrets `REGISTRY_TOKEN` (the registry user `bot-registry`) and
   `SOURCES_TOKEN` (the source reader `bot-viewer`), set in the Forgejo UI; the
   bd build fetches the beads source with the second.
3. the three gateway tokens and the tracker add-as token: created on the host,
   never printed, put in the secrets directory the compose unit mounts and in a
   Secret for the daemon and dashboard pods.
