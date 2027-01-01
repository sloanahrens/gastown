# Forgejo runners and workflows

## The two runners

A *Forgejo runner* executes workflows. It runs beside a docker-in-docker container so a workflow can build images. The town runs two. The *gate runner* takes the label `ci-base`, an image with Go and the tools the gate needs, and runs two jobs at a time; the `ci` workflow asks for it. The *aux runner* takes the label `ci-aux`, which names the same job image, and runs two jobs at a time; the `post-land`, `post-land-integration` and `images` workflows ask for it, so they never queue behind a landing gate, and at most two of them run at once. The aux runner also takes the label `ci-browser`, the same job image plus Chromium, which the fractals staging flight check asks for, and that flight check holds one of the runner's two job slots while it runs. Jobs run as uid 1000. Both runners' jobs mount the cache volumes `ci-gomod`, `ci-gocache` and `ci-npm`, and the gate runner's also `ci-gocacheprog`. The job image creates those directories owned by the job user, so a new volume needs no manual step. The job image `ci-base:latest` is in no registry: it is built on the Mac in two layers (a host base image, then `make ci-base-image` over it, `deploy/ci-base/Dockerfile`) and loaded by hand into each runner's own engine, and an engine that loses it can run no job. The gate runner also takes the labels `docker-cli` and `node`, which name upstream images. Each runner's capacity and sizes are in `deploy/k8s/forgejo-runner/` (`values.control.yaml` and `values.aux.yaml`). Four workflow files matter:

Each runner pod has its own container engine, a docker-in-docker sidecar, so a workflow can build images without the daemon's engine. `gt town runner roll` rolls the gate runner (`--runner aux` names the other), and a real roll refuses, since no credential for the `forgejo` namespace reaches the Mac or the daemon pod; `--dry-run` previews the change without taking the landing hold, and the change itself goes through [Rolling a runner](#rolling-a-runner). The rendered pod template carries a digest of `config.yml` as an annotation, so a config.yml change alone recreates the pod. The daemon pod has no container engine, and [the pod engine design](../design/pod-engine.md) lists every Docker call the daemon reaches and the answer the pod gives to each.

## Checking the job image before a push

Before every push of a ci-base image, run this on the engine that built the image:

```sh
docker history --no-trunc <image> | grep -iE "token|secret|password|key"
```

The pass mark: every hit is one of the expected hits listed here; any other hit, or a listed name followed by a value that is not a public checksum, stops the push. The built image's two expected hits are both public checksums:

- The build-argument line that records the `JQ_SHA256` and `UV_SHA256` checksums.
- `PGDG_KEY_SHA256`, the sha256 of PostgreSQL's public APT signing key.

A change that adds a build argument whose name holds `token`, `secret`, `password` or `key` adds it to this list in the same change.

## Recording the runners' CPU and memory

The daemon's resource sampler patrol runs a runner sampler about once a minute. It execs into each runner pod's `dind` and `runner` containers, through the Role `gt-ci-cache-trim` (no new grant), and reads their cgroup files `memory.current`, `memory.peak`, `memory.max`, `memory.stat` and `cpu.stat`. The rows go to `<town>/.runtime/metrics/resources/<UTC date>.jsonl` in the daemon pod, with `source` `"k8s"` and `class` `"ci"`. Each container writes a current row, a peak row and an anon row that carries `memory.stat`'s `anon` line, the anonymous memory without the reclaimable file cache `memory.current` counts: the gate runner's components are `forgejo-runner-dind`, `forgejo-runner-dind-peak`, `forgejo-runner-dind-anon`, `forgejo-runner-runner`, `forgejo-runner-runner-peak` and `forgejo-runner-runner-anon`, and the aux runner's are the same six (`forgejo-runner-aux-dind`, `forgejo-runner-aux-dind-peak`, `forgejo-runner-aux-dind-anon`, `forgejo-runner-aux-runner`, `forgejo-runner-aux-runner-peak`, `forgejo-runner-aux-runner-anon`). `cpu_pct` is the change in `cpu.stat` `usage_usec` over the row's `interval_s`, and the first row after a daemon start or a pod restart has none. A read that fails writes no row, and the daemon log names the runner and container once per gap. Read the file in the pod, because the copy under `~/gt/.runtime/metrics` on the Mac is a stale leftover since the daemon moved into the pod.

## The four workflows

| Workflow | Runs on | What it does |
|---|---|---|
| `ci` (`gate.yml`) | a push to `land/**` | Runs `make gate` on the merge candidate. Its result is one of the two required statuses, `ci / gate (push)`. The landing bot posts the other, `om / review`, on the candidate commit. |
| `post-land` | a push to `main` | Builds every package of the landed commit, on `ci-aux`. The landing worker reads its result as the rig's verdict on `main`. |
| `post-land-integration` | a push to `main` | Runs the integration tests of the landed change, on `ci-aux`, as its own status, so a newer push does not cancel it and a green `post-land` run does not clear its red. Where the rig's settings name that status, a red one files a bead and never reverts. |
| `images` | a push to `green/**` | Builds the daemon, polecat and bd gateway images at the same commit and labels each, on `ci-aux`. |

The workflow files in Forgejo are protected: only named accounts may change them (see [The security model](../architecture.md#the-security-model)). The reviewed text of the `images` workflow lives in `deploy/ci/` and a person copies it into place.

## Rolling a runner

A runner change reaches the cluster by plan and apply, in four steps:

1. The deployer plans the change: `gt town deployer request --kind plan --plan <name>`. Each answer appears under the deployer's answers directory. A plan whose only change is a non-runner image is refused as an image roll; a runner's image is not counted toward that refusal, so the plan lists it.
2. The operator approves the apply: `gt-approve apply-plan control <id12>`.
3. After the operator approves, the overseer runs `gt town runner apply --plan <name> --inbox <inbox> --answers <answers> --kubeconfig <the gt-deployer-ops kubeconfig>`. It takes the hold through the pod exec, waits for the landing pass and the gate and post-land runs, writes the apply request, waits for the answer and releases the hold on every exit.
4. The apply writes the runner's ConfigMaps, claims and Deployment in `forgejo` and waits for the Deployment's rollout there. The Role `deployer-apply-runner` bounds what it may write: update and patch on those named objects, with no create or delete ([deployer-rbac.yaml](../../deploy/k8s/deployer-rbac.yaml)).

The hold matters because the runner Deployments use the `Recreate` strategy: the rollout replaces the pod, so a gate running in it dies with it. [Plan](cluster-deploy.md#plan) and [Apply](cluster-deploy.md#apply) say what each deployer step writes.
