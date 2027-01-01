# The daemon pod's container engine

The live compose daemon reaches a Docker engine at `DOCKER_HOST=tcp://sweep-dind:2375`, the privileged dind service of the compose project on an internal network with nothing published. The pod render sets no `DOCKER_HOST` on purpose: `composeOnlyEnv` in `deploy/k8s/daemon/daemon_test.go` lists it as a compose-only name, under the reason "the pod has no engine sidecar". This page lists every place the daemon process, or a command it starts, runs the docker CLI, gives each one the pod's answer, and cites the line that decides that answer (gt-cd5rqa).

## How to read a row

There is a row for each docker call site in a non-test Go file under `internal/`: a function that runs two docker commands has two rows. A command whose program the scan cannot read, because it is a name the file binds to something other than a literal, a parameter, or an element read by index, has a row too when the daemon reaches its package, marked by what it runs. A runner the daemon reaches that takes its program from a caller is listed under "Runners the caller names" instead, and an unresolved program outside that reach is listed under "Out of the daemon's closure". The guard in `internal/podengine` holds the table and the tree equal: when you add, move or delete a call site, run `go test ./internal/podengine`, and its failure names the row to add or remove. A row names its call by File, Function and Source: Source is the call's whole line, whitespace collapsed, so a change that only moves lines needs no edit here, and the guard fails a row whose file or function is gone or whose Source is on no line of its function. The Line column is a hint the guard does not read: a blank or stale value passes. `go test ./internal/podengine -update-lines` rewrites the Line hint from the row's Source, found once within the row's function, and prints each change; a row whose Source is missing or occurs more than once in its function is printed and left for you to fix.

The disposition is the pod's answer for that call:

- **kube-api** — the answer comes from the Kubernetes API or from a Job. The evidence cites the Job renderer line.
- **mac-job** — only a command or Mac job answers it, and no file in `internal/daemon` calls it. The evidence cites the entry point. The guard refuses a `mac-job` in the daemon package, or for a function a daemon-package file calls.
- **gated** — a named gate stops the pod from running the call. The disposition cites the gate line and the condition the gate tests.
- **degrades** — the call fails in the pod, and the error is logged or recorded without stopping the daemon. The disposition cites the error-handling line and names the effect.
- **needs-engine `<bead>`** — the call fails in the pod with no gate. The bead that supplies an engine is named, or `no bead yet`, which the closing section lists for the overseer.
- **container-off `<step>`** — `daemon.container_off` names the step, so the container daemon skips it. No row takes this value today.

The dispositions `deferred`, `unknown` and blank are refused.

A `gated` row's condition may sit on any line of the cited file, a comment included, and the guard fails the row when no line of that file holds it; the cited line must still exist. A `degrades` row's effect is a static claim the guard does not read: it checks that the cited line exists, not what the line does. Read the line before you rely on the effect.

The Evidence column's caller claims are prose the guard does not read. It checks that each cited `file:line` exists and, for a `mac-job` row, that no file in `internal/daemon` calls the function. It does not check that a cited line makes the call the text names, or any claim about imports, such as that `internal/daemon` does not import a package. Read the cited line before you rely on the claim.

The three container-mode gates were re-read on 2026-11-09 against the current render. `deploy/k8s/daemon/daemon.go:597` (the `ContainerModeEnv` entry of `podEnvDecisions`) sets it to the supervisor container value, and `deploy/k8s/daemon/daemon.go:1774` (in `containerEnvironment`) carries it into the pod's environment. The lines are a snapshot of this tree; the symbols `podEnvDecisions` and `containerEnvironment` are what to search for if they move. So `config.InContainerMode()` is true in the pod, and each gate takes its probe-file branch there.

**What the scan reads.** The scan reads a program when it is a literal in the call's function or file, or a name bound to one. It cannot read, and reports as unresolved, a parameter of the function or function literal the call sits in (a variadic one included), or an element read by index from a name the file binds. An argv list written as a literal is read where it is written, so an index read of that list is not a second program. A program held in a struct field is not read. `host.probe` is the parameter case on the daemon's path: `probe(name string, args ...string)` at `internal/doltserver/host.go:297` runs `name`, and its caller `containerRunningState` passes `"docker"`, so the row for `host.probe` (listed under needs an engine) is the pod's answer for that call.

The daemon closure is the set of packages `internal/daemon` reaches through the import specs of its non-test files, and of the internal packages those files import in turn. It is the widest set the daemon can reach: no build constraint narrows it. An unresolved program in a package outside the closure has no row; it is listed under "Out of the daemon's closure". Inside the closure, a runner that takes its program from a caller is listed under "Runners the caller names" (gt-cesfam).

The scan's binding is also flow-insensitive: a name bound to `docker` in one place and rebound to another literal on a later branch is read as its last binding, so such a site can drop out of the guard. The guard catches a forgotten row, not a program rebound on purpose; gt-cesfam records this limit too.

The live setting's runner backend, as this page claims it and as the guard reads it:

```yaml
sweep-runner-backend: kubernetes
```

## The inventory

The match and citation rules are in "How to read a row" above.

The guard in `internal/podengine` is the source of truth for these rows; this table is a reviewer-facing snapshot of what the guard holds, and where the two differ the guard is right.

| File | Function | Line | Source | Asks the engine for | Disposition | Evidence |
| --- | --- | --- | --- | --- | --- | --- |
| `internal/cmd/daemon_rehearse.go` | `rehearsal.dockerOutput` | 531 | `argv := append([]string{"docker", "--context", daemonimage.DockerContext}, args...)` | the entrypoint container's log in a rehearsal run | mac-job | `internal/cmd/daemon_rehearse.go:834` calls it from the rehearsal command; `internal/daemon` does not import `cmd` |
| `internal/cmd/daemon_rehearse.go` | `rehearsal.dockerWithin` | 541 | `argv := append([]string{"docker", "--context", daemonimage.DockerContext}, args...)` | one rehearsal check under its own budget | mac-job | `internal/cmd/daemon_rehearse.go:519` calls it from the rehearsal command |
| `internal/cmd/daemon_supervisor.go` | `daemonControl.composeArgv` | 447 | `argv := []string{"docker", "--context", c.dockerCLIContext(), "compose", "-p", project, "-f", composeFile}` | the live compose project's service commands, for the host supervisor | mac-job | `internal/cmd/daemon_supervisor.go:412` builds the host supervisor's commands |
| `internal/cmd/dolt.go` | `execDoltLogContainerTail` | 1551 | `logsCmd := exec.Command("docker", doltLogContainerArgs(container, lines, follow)...)` | the external Dolt container's log in container mode: its last lines, or the live stream with `--follow` | mac-job | `internal/cmd/dolt.go:1563` (`doltLogsTo`) reaches it from `gt dolt logs` when `dolt.external_container` names a container; `internal/daemon` does not import `cmd` |
| `internal/cmd/dolt_compose.go` | `doltComposeUnit.argv` | 97 | `return append([]string{"docker", "compose", "-p", doltComposeProject, "-f", u.file}, verb...)` | the compose unit's `docker compose` argv for `gt dolt start`, `stop` and `status` with `--compose-unit` | mac-job | `internal/cmd/dolt.go:348` (`gt dolt start`), `:465` (`gt dolt stop`) and `:630` (`gt dolt status`) reach it through `doltComposeStart`, `doltComposeStop` and `doltComposeStatus`, and `gt doctor --check data-unit` through `doltComposePsFor`; `internal/daemon` does not import `cmd` |
| `internal/cmd/town_state_migrate.go` | `execDocker` | 985 | `cmd := exec.CommandContext(ctx, "docker", args...) //nolint:gosec // fixed argv; the volume name is validated before it is built` | one helper run of the docker CLI for a `gt town state migrate` step: the copy, verify or rollback export into the named volume | mac-job | `internal/cmd/town_state_migrate.go:878` builds the engine in `migrateEnvFromFlags`, which the operator's `gt town state migrate` subcommands call on the host to seed the volume; the daemon never calls it, and `internal/daemon` does not import `cmd` |
| `internal/cmd/update_effects.go` | `composeDaemonSwap.recreate` | 409 | `_, exit, err := s.Run(ctx, filepath.Dir(s.ComposeFile), nil, "docker", append([]string{"--context", s.Context}, argv...)...)` | recreating the compose daemon after an update | needs-engine no bead yet | the daemon starts `gt update --from-daemon` (`internal/daemon/update_trigger.go`), a process the pod runs; nothing gates it in container mode |
| `internal/cmd/update_probes.go` | `updateProbes.ImagePublished` | 74 | `_, exit, err := p.env.Run(ctx, "", nil, "docker", "image", "inspect", image)` | whether the sandbox image is in the engine | needs-engine no bead yet | the same `gt update` process the daemon starts (`internal/daemon/update_trigger.go`) |
| `internal/cmd/update_verify.go` | `verifyProbes.ImageLabel` | 147 | `out, exit, err := p.env.Run(ctx, "", nil, "docker", "image", "inspect", image, "--format", verifyImageLabelFormat)` | the sandbox image's gt commit label | needs-engine no bead yet | the same `gt update` process the daemon starts (`internal/daemon/update_trigger.go`) |
| `internal/daemon/attention_host.go` | `systemHostProbes.Containers` | 196 | `out, err := exec.CommandContext(ctx, "docker", "ps", "--format", "{{.Names}}").Output()` | the running containers, for the boot gate's docker probe (`internal/daemon/boot_probes.go:66` leaves it out in container mode) | gated internal/daemon/attention_host.go:140 when getenv(config.ContainerModeEnv) == config.SupervisorContainer | the pod sets GT_DAEMON_SUPERVISOR to container (`deploy/k8s/daemon/daemon.go`, carried into the pod's environment at `deploy/k8s/daemon/daemon.go`), so `attentionHostProbes` picks the probe-file reader |
| `internal/daemon/ci_engine_prune.go` | `ciEngineRemovals` | 189 | `out = append(out, ciEngineRemoval{kind: "container", argv: append([]string{"docker", "rm"}, ids...), ids: ids})` | removal of the planned stopped containers (`docker rm` over the ids), inside the CI runner's dind container through `kubectl exec` | gated internal/daemon/ci_engine_prune.go:1385 when mode != agentconfig.DiskMaintenanceModeApply | the argv is built here and handed to `ciEngineExec` by `ciEnginePrune` only in apply mode (the dry run lists and plans only); the engine is the runner's dind in the control cluster, never the pod's host |
| `internal/daemon/ci_engine_prune.go` | `ciEngineRemovals` | 196 | `out = append(out, ciEngineRemoval{kind: "orphan", argv: append([]string{"docker", "rm", "-f"}, ids...), ids: ids})` | removal of the planned orphan job containers, running jobs whose task no longer runs (`docker rm -f` over the ids), inside the CI runner's dind container through `kubectl exec` | gated internal/daemon/ci_engine_prune.go:1385 when mode != agentconfig.DiskMaintenanceModeApply | the argv is built here and handed to `ciEngineExec` by `ciEnginePrune` only in apply mode (the dry run lists and plans only); the forced verb is needed because the container is still running; the engine is the runner's dind in the control cluster, never the pod's host |
| `internal/daemon/ci_engine_prune.go` | `ciEngineRemovals` | 203 | `out = append(out, ciEngineRemoval{kind: "image", argv: append([]string{"docker", "rmi", "-f"}, ids...), ids: ids})` | removal of the planned unused images (`docker rmi -f` over the ids), inside the CI runner's dind container through `kubectl exec` | gated internal/daemon/ci_engine_prune.go:1385 when mode != agentconfig.DiskMaintenanceModeApply | the argv is built here and handed to `ciEngineExec` by `ciEnginePrune` only in apply mode (the dry run lists and plans only); the engine is the runner's dind in the control cluster, never the pod's host |
| `internal/daemon/ci_engine_prune.go` | `ciEngineDropInUseImages` | 463 | `return ciEngineRemoval{kind: r.kind, argv: append([]string{"docker", "rmi", "-f"}, ids...), ids: ids}, dropped` | removal of the planned images a container's image-id re-read right before the image command did not find in use (`docker rmi -f` over the ids), inside the CI runner's dind container through `kubectl exec` | gated internal/daemon/ci_engine_prune.go:1385 when mode != agentconfig.DiskMaintenanceModeApply | the argv is built here, returned to `ciEngineImagesSkipInUse` and handed to `ciEngineExec` by `ciEngineRemoveKind`; `ciEnginePrune` reaches that only in apply mode (the dry run lists and plans only); the engine is the runner's dind in the control cluster, never the pod's host |
| `internal/daemon/ci_engine_prune.go` | `ciEngineRemovals` | 210 | `out = append(out, ciEngineRemoval{kind: "volume", argv: append([]string{"docker", "volume", "rm"}, names...), ids: names})` | removal of the planned anonymous volumes (`docker volume rm` over the names), inside the CI runner's dind container through `kubectl exec` | gated internal/daemon/ci_engine_prune.go:1385 when mode != agentconfig.DiskMaintenanceModeApply | the argv is built here and handed to `ciEngineExec` by `ciEnginePrune` only in apply mode (the dry run lists and plans only); the engine is the runner's dind in the control cluster, never the pod's host |
| `internal/daemon/ci_engine_prune.go` | `ciEngineBuildCachePruneArgv` | 260 | `return []string{"docker", "builder", "prune", "-af", "--filter", "until=" + ciEngineUntil(unusedAge),` | the build cache prune of what is unused for the unused age and beyond the keep size, sent to docker as a duration (`until=6h`) and a size (`--reserved-space`), inside the CI runner's dind container through `kubectl exec` | gated internal/daemon/ci_engine_prune.go:1385 when mode != agentconfig.DiskMaintenanceModeApply | `ciEnginePrune` runs it after the removals, apply mode only, through `ciEngineExec` into the runner's dind |
| `internal/daemon/ci_engine_prune.go` | `ciEngineBuildCacheCapArgv` | 268 | `return []string{"docker", "builder", "prune", "-af", ciEngineMaxUsedSpaceFlag, ciEngineKeepStorageSize(keepBytes)}` | the build cache cap: the least recently used records go until the cache's used space is at most the keep size, with no until filter (`--max-used-space`), inside the CI runner's dind container through `kubectl exec` | gated internal/daemon/ci_engine_prune.go:1385 when mode != agentconfig.DiskMaintenanceModeApply | called by `ciEnginePrune` after the age prune, only when the cache is still over the keep size, apply mode only, through `ciEngineExec` into the runner's dind |
| `internal/daemon/ci_engine_prune.go` | `ciEngineRemoval.presenceArgv` | 253 | `return append([]string{"docker", r.dockerKind(), "inspect", "--format", format}, ids...)` | which of the planned ids (names, for a volume) the engine still holds after a removal (`docker <kind> inspect --format` over the ids docker did not report removed), inside the CI runner's dind container through `kubectl exec` | gated internal/daemon/ci_engine_prune.go:1385 when mode != agentconfig.DiskMaintenanceModeApply | `ciEngineRemoveKind` runs it only after a removal, which `ciEnginePrune` reaches only in apply mode (the dry run lists and plans only); the engine is the runner's dind in the control cluster, never the pod's host |
| `internal/daemon/ci_engine_prune.go` | `Daemon.ciEngineBuildCacheReclaimable` | 1745 | `out, stderr, err := d.ciEngineExec(ctx, at, "docker", "system", "df", "--format", ciEngineSizeReportFormat)` | the build cache's reclaimable size, read once before the build cache prune, inside the CI runner's dind container through `kubectl exec` | gated internal/daemon/ci_engine_prune.go:1385 when mode != agentconfig.DiskMaintenanceModeApply | read by `ciEnginePrune` only in apply mode, before the build cache prune; a failed read skips only the zero-reclaim WARN, never the prune |
| `internal/daemon/cloud_check.go` | `Daemon.cloudCheckRun` | 200 | `cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // G204: the program is the operator's configured command` | the cloud check binary, named by `daemon.patrols.cloud_check.command` (not an engine call) | degrades internal/daemon/cloud_check.go:494 the failed run is logged and escalates under cloud_check:failed | a failed run writes no status and raises one escalation keyed `cloud_check:failed` (line 494), cleared by the next good run |
| `internal/daemon/disk_maintenance_disks.go` | `Daemon.diskMaintTownDisks` | 119 | `{name: diskMaintDiskDockerDesktop, df: d.diskMaintDF("docker", "exec",` | the Docker Desktop disk's use, through `docker exec df` | gated internal/daemon/disk_maintenance_disks.go:107 when d.containerMode | container mode takes the host agent's probe file instead; `containerMode` comes from GT_DAEMON_SUPERVISOR (`internal/daemon/daemon.go`) |
| `internal/daemon/dolt_version_check.go` | `doltImageCheck.runningVersion` | 318 | `out, err := inspect(ctx, []string{"docker", "inspect", "-f", "{{.Config.Image}}", container})` | the external Dolt container's image tag | degrades internal/daemon/dolt_version_check.go:226 the Dolt server's version is read, and a docker error is logged at 229 only if that read fails too, with the item at 230 then saying the running version cannot be read | a failed inspect falls back to the Dolt server's own version (line 226); if that read also fails, one line at 229 names both errors and one item at 230 replaces the held item with one that says the running version cannot be read |
| `internal/daemon/hm_skew.go` | `Daemon.hmSkewInstalledSHA` | 370 | `out, err := d.combinedOutput(exec.CommandContext(ctx, hmPath, "version"))` | the installed hm's version, by running `hm version` (not an engine call) | degrades internal/daemon/hm_skew.go:136 the skew check makes no comparison | the error becomes the reading's error at line 136, and the skew check makes no comparison |
| `internal/daemon/plugin_script.go` | `pluginProcess` | 300 | `cmd = exec.CommandContext(ctx, bin) //nolint:gosec // G204: the argv is empty; BinaryPath refused a path that leaves the plugin directory` | the plugin script's binary (not an engine call) | degrades internal/daemon/plugin_script.go:466 the run is recorded and escalated | a failed script run is recorded and escalated by the failure hook of `completeScriptRun` (line 466 starts the run) |
| `internal/daemon/rebuild_gt.go` | `Daemon.rebuildGTInstall` | 812 | `cmd := exec.CommandContext(ctx, program, args...)` | the gt-installer script that rebuilds the host's gt (not an engine call) | degrades internal/daemon/rebuild_gt.go:770 the cycle alerts and installs nothing | a missing installer in the pod is alerted and the cycle fails (line 770) rather than installing nothing |
| `internal/daemon/tier_sweep.go` | `Daemon.tierSweepRunnerImagePresent` | 2681 | `cmd := exec.CommandContext(ctx, "docker", "--context", spec.Context, "image", "ls", "--quiet", spec.Image) //nolint:gosec // G204: fixed program, argv built from a validated Spec, run directly and never through a shell` | whether the runner image is in the sweep engine | gated internal/daemon/tier_sweep.go:2648 when cfg.ImageRegistry != "" | with an image_registry set, `tierSweepEnsureRunnerImage` asks the registry and returns before this call (the live setting is `daemon.patrols.tier_sweep.runner.image_registry`, which the gate tests) |
| `internal/daemon/tier_sweep.go` | `Daemon.tierSweepLoadRunnerImage` | 2816 | `cmd := exec.CommandContext(ctx, "docker", "save", spec.Image) //nolint:gosec // G204: fixed program, argv built from a validated Spec, run directly and never through a shell` | a copy of the runner image out of the default engine | gated internal/daemon/tier_sweep.go:2648 when cfg.ImageRegistry != "" | the load is reached only after the same registry return in `tierSweepEnsureRunnerImage` |
| `internal/daemon/tier_sweep.go` | `Daemon.tierSweepLoadRunnerImage` | 2843 | `loadCmd := exec.CommandContext(ctx, "docker", "--context", spec.Context, "load") //nolint:gosec // G204: fixed program, argv built from a validated Spec, run directly and never through a shell` | the runner image into the sweep engine | gated internal/daemon/tier_sweep.go:2648 when cfg.ImageRegistry != "" | the same registry return in `tierSweepEnsureRunnerImage` |
| `internal/daemon/update_trigger.go` | `buildUpdateLaunch` | 649 | `cmd := exec.Command(exe, "update", "--from-daemon") //nolint:gosec // G204: this binary, fixed arguments` | starts the gt update that runs the update's docker calls (not an engine call) | degrades internal/daemon/update_trigger.go:171 the launch error goes to the update patrol | a launch error is returned to `launchUpdate`'s caller (lines 171-172); the update's own docker calls are the rows above |
| `internal/daemonimage/build.go` | `imageArgv` | 755 | `return []string{"docker", "--context", DockerContext, "build", "-f", dockerfile, "-t", tag, context}` | the daemon image build | mac-job | `internal/daemonimage/build.go:1185` is the imageArgv call; `internal/daemon` does not import `daemonimage` |
| `internal/daemonimage/mango.go` | `mangoArgv` | 53 | `"docker", "--context", DockerContext, "run", "--rm",` | the mango compile container | mac-job | `internal/daemonimage/mango.go:125` runs it from the image build |
| `internal/deps/claude.go` | `CheckClaudeCode` | 47 | `cmd := exec.CommandContext(ctx, path, "--version")` | the installed claude's version (not an engine call) | mac-job | `internal/doctor/claude_binary_check.go:35` is the doctor's probe; `internal/daemon` does not import `deps` |
| `internal/deps/dolt.go` | `execDoltVersion` | 61 | `cmd := exec.CommandContext(ctx, path, "version")` | the installed dolt's version (not an engine call) | mac-job | `internal/doctor/dolt_binary_check.go:35` is the doctor's probe; `internal/daemon` does not import `deps` |
| `internal/diskmaint/dockerimg/images.go` | `Client.Docker` | 111 | `return c.Run(ctx, []string{"DOCKER_HOST=" + c.Host}, "docker", args...)` | one docker command on the colima sandbox daemon | mac-job | the colima target is built by the disk-maintenance command and runs its reads and its `rmi` through this client (`internal/diskmaint/colima/target.go:109` and `:114` are the reads, `:185` the `rmi`); `internal/daemon` does not import `dockerimg` |
| `internal/diskmaint/nodes/target.go` | `Target.docker` | 348 | `return t.cfg.Run(ctx, nil, "docker", argv...)` | crictl on a cluster node, through `docker exec` | mac-job | the nodes target is built by the disk-maintenance command (`internal/diskmaint/nodes/target.go:348` is its only docker call); `internal/daemon` does not import `nodes` |
| `internal/diskmaint/registry/gc.go` | `Target.gc` | 93 | `_, err := t.cfg.Run(context.WithoutCancel(ctx), env, "docker",` | registry garbage collect inside the registry container | needs-engine no bead yet | the daemon builds this target (`internal/daemon/disk_maintenance.go`) and applies it (`disk_maintenance.go`, through `internal/diskmaint/registry/apply.go`); no container-mode gate |
| `internal/doltserver/containerplan.go` | `ContainerPlan` | 94 | `"docker", "create",` | the create argv for the Dolt container | mac-job | `internal/cmd/dolt_container_plan.go:100` is the only caller; `internal/daemon` does not call it |
| `internal/doltserver/doltserver.go` | `host.startExternalContainer` | 2217 | `if _, err := h.exec(exec.Command("docker", "start", name)); err != nil {` | starting the external Dolt container | needs-engine no bead yet | `internal/daemon/dolt.go` starts it when `dolt.external_container` is set (`dolt.go` sets containerMode); no pod gate |
| `internal/doltserver/doltserver.go` | `host.stopExternalContainer` | 2251 | `if _, err := h.exec(exec.Command("docker", "stop", "-t", grace, name)); err != nil {` | stopping the external Dolt container with a grace period | needs-engine no bead yet | `internal/doltserver/doltserver.go` (`Stop`) reaches it; the daemon stops Dolt through `dolt.go`; no pod gate |
| `internal/doltserver/doltserver.go` | `host.containerRunningState` | 2267 | `out, err := h.probe("docker", "inspect", "-f", "{{.State.Running}}", name)` | whether the external Dolt container is running | needs-engine no bead yet | `internal/doltserver/doltserver.go` (`ContainerRunning`) is the daemon's interface (`internal/daemon/dolt.go`); no pod gate |
| `internal/doltserver/external_container.go` | `host.RefuseUnreachableDocker` | 15 | `if _, err := h.probe("docker", "version", "--format", "{{.Server.Version}}"); err == nil {` | whether the engine answers, before `gt dolt stop`, `start` or `restart` acts | degrades internal/doltserver/external_container.go:15 the verb refuses and names the host command | the `gt dolt` verbs call it (gt-jgyc3m); in the pod the probe fails |
| `internal/doltserver/host.go` | `host.probe` | 342 | `cmd := exec.CommandContext(ctx, name, args...)` | whatever program the caller passes; on the daemon's path, `docker` from `containerRunningState` | needs-engine no bead yet | the program is a parameter, which the scan reads (gt-cesfam); `containerRunningState` (the row above) passes `"docker"` at `internal/doltserver/doltserver.go`, so the daemon's container probe fails in the pod with no gate |
| `internal/gtwrap/docker.go` | `dockerCommand` | 341 | `argv := []string{"docker"}` | the Mac wrapper's docker argv for one tool, in the daemon image or the bd container | mac-job | `internal/gtwrap/docker.go:168` runs it from the Docker target's attach and `internal/gtwrap/bddocker.go:96` from the bd container target's; `internal/daemon` does not import `gtwrap` |
| `internal/hoststat/hoststat.go` | `psOutput` | 159 | `out, err := exec.CommandContext(ctx, name, args...).Output()` | the process table, `ps` on macOS and `top` on linux (not an engine call) | degrades internal/hoststat/hoststat.go:160 the sample reports the process table unread | `psOutput` is the `ps` probe of `hostProbes` (`internal/hoststat/hoststat.go`); an error is returned with the output, and the sample reports the table unread |
| `internal/installer/image.go` | `startImageWorker` | 595 | `cmd := exec.Command(exe, workerArgs(b)...)` | starts the sandbox image worker (not an engine call) | mac-job | `internal/installer/image.go:567` is the installer's caller; `internal/daemon` does not import `installer` |
| `internal/metrics/source_host.go` | `hostSource.probes` | 323 | `"docker", "--context", "desktop-linux", "exec",` | the Docker Desktop disk percentage | gated internal/metrics/source_host.go:71 when env.HostProbes != nil | `Collect` reads the probe file when `env.HostProbes` is set; container mode sets it at `internal/metrics/snapshot.go`, from the flag `config.InContainerMode()` passed at `internal/metrics/snapshot.go` |
| `internal/resourcesampler/gateway_read.go` | `ResolveGatewayContainer` | 25 | `out, err := run(ctx, []string{"docker", "--context", "colima-gt-sbx", "exec", "gt-sbx-control-plane",` | the gateway pod's node and container id | mac-job | `internal/resourcesampler/gateway_read.go:23` is the function's declaration; no file in internal/daemon calls it; its caller will be gt-gateway-mem (gt-17eds5) |
| `internal/resourcesampler/gateway_read.go` | `GatewayCgroupArgv` | 45 | `return []string{"docker", "--context", "colima-gt-sbx", "exec", node, "sh", "-c", script, "sh", id}` | the gateway container's cgroup files | mac-job | `internal/resourcesampler/gateway_read.go:43` is the function's declaration; no file in internal/daemon calls it; its caller will be gt-gateway-mem (gt-17eds5) |
| `internal/session/backend_openshell.go` | `runDocker` | 295 | `cmd := exec.CommandContext(ctx, "docker", args...)` | the sandbox image's gt commit label, from the host's docker | needs-engine no bead yet | `internal/session/backend_openshell.go` wires it as the backend's `imageGT`, and `internal/daemon` reaches the session package; no pod gate |
| `internal/slot/gate.go` | `dockerCLI.List` | 57 | `out, err := exec.CommandContext(ctx, "docker", "ps", "--format", dockerPSFormat).Output() //nolint:gosec // G204: fixed args, no user input` | the containers holding a gate slot | degrades internal/daemon/doctor_dog.go:225 the reap error is logged as a skip note outside the container and dropped inside it, and the daemon keeps running | the daemon's doctor reap calls `slot.Reap` (`internal/daemon/doctor_dog.go`); a failed list is logged as "slot reap skipped" outside the container, and dropped inside it, where no engine is expected |
| `internal/slot/gate.go` | `dockerCLI.Remove` | 114 | `out, err := exec.CommandContext(ctx, "docker", dockerRmArgs(id, opts)...).CombinedOutput() //nolint:gosec // G204: fixed args, id comes from docker's own listing` | removing one reaped gate container | degrades internal/daemon/doctor_dog.go:225 the reap error is logged as a skip note outside the container and dropped inside it, and the daemon keeps running | the same reap (`internal/daemon/doctor_dog.go`); a failed removal is a "slot reap failed" finding in both modes |
| `internal/slot/gate.go` | `dockerCLI.Info` | 126 | `out, err := exec.Command("docker", "info", "--format", "{{.NCPU}} {{.MemTotal}}").Output() //nolint:gosec // G204: fixed args, no user input` | the Docker VM's CPU and memory bound | needs-engine no bead yet | reached only through the `ContainerRuntime` interface (`internal/slot/gate.go`); no caller in the tree reads it, and the bead notes flag it for removal |
| `internal/sweeprunner/docker.go` | `dockerStep` | 212 | `return Step{Argv: append([]string{program, "--context", spec.Context}, args...)}` | every step of the Docker backend | gated internal/daemon/tier_sweep.go:3595 when sweeprunner.Docker{}.Name() | the backend is chosen by name in `tierSweepRunnerBackend`; the live runner backend is kubernetes, so this backend does not run |
| `internal/sweeprunner/seed.go` | `Docker.RenderSeed` | 72 | `steps = append(steps, dockerStep(spec, "exec", seedName, "docker", "pull", image))` | pulling the packages' test images into the seed engine | gated internal/daemon/tier_sweep.go:3595 when sweeprunner.Docker{}.Name() | the Docker backend only (`tierSweepRunnerBackend`) |
| `internal/sweeprunner/k8s.go` | `dindContainer` | 959 | `Exec: &ExecAction{Command: []string{"docker", "-H", "tcp://" + dindAddress + ":" + dindPort, "info"}},` | the dind sidecar's readiness inside the sweep Job pod | kube-api | `internal/sweeprunner/k8s.go:959` is the Job renderer's readiness probe; the pod's own dind sidecar answers it |
| `internal/templates/container_state.go` | `ContainerJobState` | 76 | `argv := []string{"docker", "--context", dockerContext, "inspect", "-f", containerInspectFormat, containerName}` | a named container's state, as the host's docker reports it | needs-engine gt-wgr6ck | `internal/daemon/startup_guard.go` asks it for the recorded owner at the daemon's start; gt-wgr6ck handles the pod's answer (`startup_guard.go` holds no docker literal of its own) |
| `internal/testutil/doltserver.go` | `isDockerAvailable` | 148 | `dockerAvail = exec.Command("docker", "info").Run() == nil` | whether a test host's docker answers, so a container test can run | mac-job | `internal/testutil/doltserver.go:499` is a test's skip check; only Mac test runs call it |
| `internal/tiersweep/dockerevents.go` | `readDockerEvents` | 15 | `"docker", "events",` | the container engine's events from since to until, the sweep's record of what happened to its test containers | kube-api | `internal/sweeprunner/k8s.go:806` is the `runnerContainer` `env = append(env, EnvVar{Name: "DOCKER_HOST", ...})` that points the Job pod's runner container at its dind sidecar when `spec.Dind`; the sweep runs this call inside that Job pod, never in the daemon process |
| `internal/townreboot/dead_dials.go` | `deadDialDocker` | 28 | `return run(ctx, "docker", "--context", "colima-gt-sbx", "exec", "gt-sbx-control-plane", "bash", "-c", script)` | the dead-address reject rules from the gt-sbx control-plane container | mac-job | run on the Mac by `gt town reboot-check` through `DeadDialChecks` (`internal/cmd/town_reboot_check.go:108`), which `internal/townreboot/check.go:53` runs; `internal/daemon` does not import `townreboot` |
| `internal/townreboot/host.go` | `DatabaseCheck` | 34 | `out, err := run(ctx, "docker", "--context", "desktop-linux", "ps", "--format", "{{.Names}}")` | the running container names, for the four databases a reboot leaves stopped | mac-job | run on the Mac by `gt town reboot-check`, which gt-9lciim adds; no caller in the tree yet, and `internal/daemon` does not import `townreboot` (`internal/townreboot/check.go:52` is the engine that will run it) |

## Runners the caller names

These runners are in the daemon's closure. Each runs the program its caller passes, which the scan does not read, so none has a row of its own. A caller that writes `"docker"` as a literal is already a row: the scan reads that literal as the program of a command, as an argument ahead of a call's subcommand, or as the first element of an argv list in a function, in any file under `internal/`. A docker program held in a name and passed in here is not read; the file check names every file that holds the literal, so such a file still needs a row or a named-file line. The guard holds this list to the scan: each runner here holds an unresolved program in the closure, and each unresolved program in the closure has a row or is listed here.

The `hm-sync` plugin runs the sync, and the daemon reads `hm status` after each of its runs, failed or not (`checkHMSyncHealth`, `internal/daemon/plugin_script.go`).

- `internal/bdgateway/process.go` `realRunner.Start` — the gateway's executor picks it (`internal/bdgateway/executor.go:235`) and runs the program in `Options.Binary`, its "bd program to run" (`internal/bdgateway/executor.go:101`), never docker
- `internal/beads/beads.go` `probeAllowStale`
- `internal/beads/exec.go` `CommandContextWithPath`
- `internal/beads/exec.go` `CommandWithPath`
- `internal/config/overseer.go` `runDetectionCommand`
- `internal/crewfresh/gitexec.go` `realGit`
- `internal/daemon/cluster_drift_child.go` `startDriftChild` — runs the program its caller passes (the daemon's own binary, for the drift compare); no docker call
- `internal/daemon/disk_maintenance.go` `Daemon.diskMaintRunner` — its callers pass `kubectl` (`internal/daemon/disk_maintenance_disks.go:154` and `:209`); the registry garbage collect's `"docker"` literal is a row of its own (`internal/diskmaint/registry/gc.go:93`)
- `internal/daemon/health_notify.go` `Daemon.runNotifyCommand`
- `internal/daemon/hm_sync.go` `Daemon.hmSyncRun`
- `internal/daemon/om_skew.go` `Daemon.omSkewInstalledSHA`
- `internal/doltserver/doltserver.go` `NewSQLServerCommand`
- `internal/exectax/exectax.go` `runFile`
- `internal/imagebuild/supervisor.go` `realSystem`
- `internal/installer/contract.go` `Contract.exec`
- `internal/installer/execute.go` `RealExecute`
- `internal/installer/repo.go` `combinedOutput`
- `internal/land/gate.go` `runStep`
- `internal/land/slow.go` `execOutput`
- `internal/lock/lock.go` `realOutput`
- `internal/metrics/runner.go` `osRun`
- `internal/notify/pushcmd/pushcmd.go` `Run`
- `internal/nudge/poller.go` `buildPollerCommand`
- `internal/polecat/manager.go` `runSetupProcess`
- `internal/polecatimage/nodeprune.go` `execProgram` — the node-prune helper's runner: `nodePruneWith` passes it, and it runs the `--crictl-bin` program (crictl, or k3s with `--crictl-arg crictl`), never docker
- `internal/rig/setuphooks.go` `runHook`
- `internal/sandbox/cli.go` `execRunner`
- `internal/session/backend_openshell.go` `hostGitEmail`
- `internal/slot/run.go` `childCommand`
- `internal/templates/container_state.go` `RunDockerInspect` — its argv is built by `ContainerJobState`, whose `"docker"` literal is that file's row (line 76)
- `internal/templates/supervisor_state.go` `runSupervisorProbe` — its argv is `launchctl` or `systemctl`, not docker
- `internal/tiersweep/gotier.go` `<package>`
- `internal/tiersweep/gtbuild.go` `<package>`
- `internal/tmux/exec.go` `realExec`
- `internal/update/installer.go` `<package>`
- `internal/util/exec.go` `ExecRun`
- `internal/util/exec.go` `ExecWithOutput`

## Out of the daemon's closure

These unresolved programs are in packages the daemon does not reach, so the daemon process does not link them and their calls are not the pod question this page answers. They have no rows. The guard holds this list to the scan: each function here holds an unresolved program outside the closure, and each such function is listed.

- `internal/bdshim/osmain.go` `realCommand`
- `internal/bdshim/recordexec.go` `execRunner`
- `internal/binaryinstall/replace.go` `Files.run`
- `internal/binaryinstall/sign.go` `Signer.run`
- `internal/binaryinstall/sign.go` `runStdinWith`
- `internal/ci/cmd/imagepreflight/main.go` `jqVersion`
- `internal/cmd/agents.go` `runAgents`
- `internal/cmd/daemon.go` `spawnDaemonProcess`
- `internal/cmd/daemon_claude_exec.go` `runClaudeChild`
- `internal/cmd/daemon_container_entrypoint.go` `runEntrypointCommand`
- `internal/cmd/daemon_image.go` `execImageRunner`
- `internal/cmd/daemon_rehearse.go` `execImageCapture`
- `internal/cmd/daemon_supervisor.go` `commandWithEnv`
- `internal/cmd/daemon_supervisor.go` `realDaemonControl`
- `internal/cmd/dashboard.go` `dashboardJevSpend`
- `internal/cmd/dashboard.go` `execSpend`
- `internal/cmd/dashboard_reexec.go` `verifyBinary`
- `internal/cmd/dolt_compose.go` `runDoltComposeCommand`
- `internal/cmd/dolt_repack_plan_cmd.go` `<package>`
- `internal/cmd/editor.go` `openInEditor`
- `internal/cmd/maint.go` `maintExecRun`
- `internal/cmd/metrics_questions.go` `questionsExec`
- `internal/cmd/prime.go` `execPrimeExternalCommand`
- `internal/cmd/rig.go` `runRigMenu`
- `internal/cmd/town_cluster_render_sbx.go` `execHelm`
- `internal/cmd/town_deployer_reissue_exec.go` `colimaFetcher`
- `internal/cmd/town_reboot_check.go` `rebootExecRunner`
- `internal/cmd/town_deployer_reissue_switch.go` `newReissueSwitcher`
- `internal/cmd/town_runner_podexec.go` `productionPodExec`
- `internal/cmd/town_deployer_reissue_apply.go` `reissueApply.runAsDeployer`
- `internal/cmd/town_deployer_reissue_kube.go` `runKubeArgv`
- `internal/cmd/town_state_check.go` `runDayOneCommand`
- `internal/cmd/town_vms_start.go` `execRunner`
- `internal/cmd/update_effects.go` `buildCommand`
- `internal/doctor/daemon_check.go` `DaemonCheck.Fix`
- `internal/doctor/hooks_live_fire_check.go` `runLiveFireClaude`
- `internal/forgejoresync/refs.go` `gitCommandIn`
- `internal/gtwrap/docker.go` `OSShell.AttachStreams`
- `internal/gtwrap/docker.go` `OSShell.Capture`
- `internal/gtwrap/native.go` `OSProcess.Run`
- `internal/hmhints/hmhints.go` `ExecRunner`
- `internal/holdclaim/holdclaim.go` `Kubectl`
- `internal/mactests/cli.go` `ExecRunner`
- `internal/polecat/imagectx/imagectx.go` `runArgv`
- `internal/procutil/run.go` `Output`
- `internal/procutil/run.go` `Start`
- `internal/rehearsal/execrun.go` `ExecRun`
- `internal/rehearsal/siderun.go` `sideCmd`
- `internal/repoguard/gofmt.go` `CLIExec.Run`
- `internal/sbxcreds/runner.go` `ExecRunner` — runs the argv that `Request.Argv` builds with the `docker exec` prefix, so the program is docker; `internal/daemon` does not reach `sbxcreds`, and its caller is the command bead gt-diasrp
- `internal/squashrehearsal/bdcommand.go` `bdCommand` — builds the rehearsal's bd child from the caller's program, arguments, directory and environment; `internal/daemon` does not reach `squashrehearsal`
- `internal/testpolicy/cmd/budget/main.go` `execTest`
- `internal/testpolicy/cmd/integrationvet/main.go` `command`
- `internal/testutil/harness_host.go` `processHost`
- `internal/testutil/icuprobe/probe.go` `compileProbe`
- `internal/uninstallgt/remove.go` `OSExec`

## Named, not a call site

These files hold the literal `docker` without running the CLI as a program of a command, so they are named here rather than given a row:

- `internal/ci/imagepublish/imagepublish.go` — the publisher's default program name.
- `internal/ci/preflight/preflight.go` — the host tools a preflight looks for.
- `internal/cmd/town_cluster_exec.go` — the interim docker-exec read path builds `docker --context … exec …` and hands it to an injected runner; this file runs no process of its own (gt-smwhb8).
- `internal/config/daemon_config.go` — `TierSweepRunnerDocker`, one of the two backend names.
- `internal/config/daemon_steps.go` — the audit's Needs column, which names programs a step execs.
- `internal/config/types.go` — `SandboxDriverDocker`, one of the two sandbox driver names.
- `internal/daemon/boot_probes.go` — the boot gate's engine probe, named `docker` (`Name: "docker"`). It runs no docker command: its check calls the `docker ps` read behind `systemHostProbes.Containers` (`internal/daemon/attention_host.go:196`, its row in the table above). The probe is left out of the set when `inContainer` holds (`internal/daemon/boot_probes.go:66`, `if !inContainer {`), which is `getenv(config.ContainerModeEnv) == config.SupervisorContainer` at line 64; the pod and the compose daemon set `GT_DAEMON_SUPERVISOR` to container (`deploy/k8s/daemon/daemon.go:597`).
- `internal/dockerstats/row.go` — `Source` is the label `docker` on a resource row; the file runs no program.
- `internal/hostload/cpuline.go` — `VMName` returns the label `docker` for the lsof path `/com.docker.docker/Data/vms/`; the file runs no program.
- `internal/polecatimage/program.go` — the default program name the image build runs.
- `internal/polecatimage/registryprune.go` — `if name == "docker"` (line 201) gives the garbage collect its own context. The garbage collect is the `Target.gc` row above, run by `PruneRegistry` (`internal/polecatimage/program.go:31`); the file's comment (line 139) says it inherits this process's `DOCKER_HOST`, which is left empty on purpose.
- `internal/sbxcreds/request.go` — `Request.Argv` returns the docker exec argv for the caller's runner; this package runs no process itself (gt-16pu5p).
- `internal/scratchtown/scratchtown.go` — a key of the map of programs a scratch town allows.
- `internal/specdispatch/boxcheck.go` — the word a dispatcher box is scanned for.
- `internal/sweeprunner/docker.go` — the Docker backend's `program` constant, which every step it renders runs (the `dockerStep` row).
- `internal/templates/daemon_compose.go` — the scratch render's dind alias.
- `internal/templates/images.go` — the pinned docker client the daemon image carries, which is not an engine.
- `internal/testutil/unittier/tools.go` — the host tools a unit-tier run may exec.
- `internal/vmstart/dns_repair.go` — the restarts a DNS repair returns as argv for the caller's runner: the gt-sbx kind node restart names `docker`, and the gt-control one names `kubectl`; this package runs neither (gt-x5a7bz).
- `internal/vmstart/registry_repair.go` — the `gt-registry` restart a registry repair returns as argv for the caller's runner; this package runs no process itself (gt-6imyon).
- `internal/vmstart/start.go` — the database start, the sandbox container start and the gt-kind node start Start hands its caller's runner as argv, `docker --context desktop-linux start gt-dolt hm-postgres forgejo-db-1 tracker-tracker-db-1` (the town's four database containers, started first), `docker --context colima-gt-sbx start …` and `docker --context colima-gt-kind start gt-local-control-plane`; this package runs no process itself (gt-igzpx9, gt-r4cgp0, gt-k2u4pp).

## Needs an engine

The rows whose disposition is `needs-engine`, with the bead that supplies the pod's engine. A row with `no bead yet` is for the overseer to file; it is listed here so the table is the honest answer for the pod.

- `internal/cmd/update_effects.go` `composeDaemonSwap.recreate` — no bead yet
- `internal/cmd/update_probes.go` `updateProbes.ImagePublished` — no bead yet
- `internal/cmd/update_verify.go` `verifyProbes.ImageLabel` — no bead yet
- `internal/diskmaint/registry/gc.go` `Target.gc` — no bead yet
- `internal/doltserver/doltserver.go` `host.startExternalContainer` — no bead yet
- `internal/doltserver/doltserver.go` `host.stopExternalContainer` — no bead yet
- `internal/doltserver/doltserver.go` `host.containerRunningState` — no bead yet
- `internal/doltserver/host.go` `host.probe` — no bead yet (the program is a parameter, read by the scan at line 297)
- `internal/session/backend_openshell.go` `runDocker` — no bead yet
- `internal/slot/gate.go` `dockerCLI.Info` — no bead yet
- `internal/templates/container_state.go` `ContainerJobState` — gt-wgr6ck (the startup owner guard)

## Recommendation: the pod has no engine

Three reasons:

1. The tier sweep runs as a Kubernetes Job (the runner backend claim above). Each run's Job pod carries its own dind sidecar when the run asks for one (`internal/sweeprunner/k8s.go`), so the sweep does not use the daemon's engine. The daemon's sweep docker calls are gated on the registry (`tierSweepEnsureRunnerImage`), and the Docker backend on its name (`tierSweepRunnerBackend`). A pod start that enables the sweep with no registry is refused by the entrypoint (`refuseTierSweepWithoutRegistry`, `internal/cmd/daemon_container_entrypoint.go`) before any patrol runs.
2. A Service to `sweep-dind` cannot work: the service sits on an internal compose network and publishes nothing, so nothing outside the project reaches it.
3. A privileged dind sidecar in the daemon pod would share a pod with the promote keys and the forgejo-landing token, the escape the privileged-sidecar design avoids (`internal/sweeprunner/backend.go`, the dind address's comment; gt-7zy61).

The `needs-engine` list above is what the pod cannot answer today. Each entry is a call the daemon process, or a command it starts, makes with no gate in container mode.
