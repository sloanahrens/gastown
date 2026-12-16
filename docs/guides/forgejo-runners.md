# Forgejo runners and workflows

## The two runners

A *Forgejo runner* executes workflows. It runs beside a docker-in-docker container so a workflow can build images. The town runs two. The *gate runner* takes the label `ci-base`, an image with Go and the tools the gate needs, and runs one job at a time; the `ci` workflow asks for it. The *aux runner* takes the label `ci-aux`, which names the same job image, and runs two jobs at a time; the `post-land`, `post-land-integration` and `images` workflows ask for it, so they never queue behind a landing gate, and at most two of them run at once. Jobs run as uid 1000. Both runners' jobs mount the cache volumes `ci-gomod`, `ci-gocache` and `ci-npm`, and the gate runner's also `ci-gocacheprog`. The job image creates those directories owned by the job user, so a new volume needs no manual step. The job image `ci-base:latest` is in no registry: it is built on the Mac in two layers (a host base image, then `make ci-base-image` over it, `deploy/ci-base/Dockerfile`) and loaded by hand into each runner's own engine, and an engine that loses it can run no job. The gate runner also takes the labels `docker-cli` and `node`, which name upstream images. Each runner's capacity and sizes are in `deploy/k8s/forgejo-runner/` (`values.control.yaml` and `values.aux.yaml`). Four workflow files matter:

Each runner pod has its own container engine, a docker-in-docker sidecar, so a workflow can build images without the daemon's engine. `gt town runner roll` rolls the gate runner (`--runner aux` names the other) and holds landings while it runs: it takes the landing hold, `landing.hold`, and releases it on every exit, so no landing pass starts during the roll. It also waits for the running gate and post-land runs, and it is run with a `gt` built on the Mac: through the wrapper only `--dry-run` works. The rendered pod template carries a digest of `config.yml` as an annotation, so a config.yml change alone recreates the pod. The daemon pod has no container engine, and [the pod engine design](../design/pod-engine.md) lists every Docker call the daemon reaches and the answer the pod gives to each.

## The four workflows

| Workflow | Runs on | What it does |
|---|---|---|
| `ci` (`gate.yml`) | a push to `land/**` | Runs `make gate` on the merge candidate. Its result is one of the two required statuses, `ci / gate (push)`. The landing bot posts the other, `om / review`, on the candidate commit. |
| `post-land` | a push to `main` | Runs the shell tier on the landed commit, on `ci-aux`. The landing worker reads its result as the rig's verdict on `main`. |
| `post-land-integration` | a push to `main` | Runs the integration tests of the landed change, on `ci-aux`, as its own status, so a newer push does not cancel it and a green `post-land` run does not clear its red. Where the rig's settings name that status, a red one files a bead and never reverts. |
| `images` | a push to `green/**` | Builds the daemon, polecat and bd gateway images at the same commit and labels each, on `ci-aux`. |

The workflow files in Forgejo are protected: only named accounts may change them (see [The security model](../architecture.md#the-security-model)). The reviewed text of the `images` workflow lives in `deploy/ci/` and a person copies it into place.
