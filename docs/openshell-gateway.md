# OpenShell gateway

The OpenShell gateway is the long-lived service behind the `openshell` session backend: polecat seats whose `backend` is `openshell` run in sandboxes the gateway creates, and the daemon reaches them through it.

## The k8s gateway

- Sandbox seats run on the k8s gateway: `defaultSandboxGateway` in `internal/config/types.go` is `"k8s"`.
- The gateway lives in the sandbox cluster, the Colima VM `gt-sbx` in namespace `openshell`, and creates two pods per running polecat, the agent pod and its `os-supervisor-<id>` pod. See [the architecture](architecture.md).
- The daemon pod reaches the gateway through a socat relay, see [the architecture](architecture.md#the-control-plane), and holds the gateway's config and mTLS client files in the `daemon-openshell` Secret (`openShellKeys` in `deploy/k8s/daemon/daemon.go`).
- A seat runs on the k8s gateway when its sandbox profile's `driver` is `kubernetes`. Before editing a profile, read [Sandbox profile driver](#sandbox-profile-driver).

## Sandbox profile driver

A sandbox profile's `driver` field names the compute driver its gateway runs. It takes `docker` or `kubernetes`, and `docker` is the default when the field is unset.

- A `kubernetes` profile must not set `cache_volume`. Validation refuses the pair, because a kubernetes gateway has no Docker volumes.
- A `kubernetes` profile creates no Docker cache volume and sends no `docker.mounts` config to the gateway.
- A `docker` profile, or one with no `driver`, keeps the Docker cache volume when it names a `cache_volume`.
- Any other value is refused at validation: `want docker or kubernetes`.
- A `kubernetes` profile may set `kubernetes_cache_claim` to a shared PersistentVolumeClaim, which the driver mounts at `/tmp/gt-cache` as the agent container's only mount. `/sandbox` is the sandbox's workspace PVC, and any mount under it replaces that PVC, so the pod loses its workspace.
- A `kubernetes` profile may set `kubernetes_namespace` to the namespace the gateway places its sandbox pods in. It defaults to `openshell`, the namespace the OpenShell chart creates them in. gt sends nothing to the gateway for it: the daemon reads that namespace's pods to raise the sandbox-pending item, so it must match where the gateway runs them. A `docker` profile that sets it is refused at validation.
- A `kubernetes` profile may also set `node_selector`, `tolerations`, `priority_class`, `runtime_class`, `requests` and `limits`. gt sends them to the gateway as the create call's driver config, so the gateway needs `allow_driver_config = true` in `[openshell.drivers.kubernetes]` as well; `deploy/k8s/values/kind.yaml` sets the chart's `server.drivers.kubernetes.allowDriverConfig` for the sandbox cluster. A `docker` profile that sets any of the six is refused at validation, and a `kubernetes` profile that sets none sends no driver config.

## Per-seat Forgejo providers

A profile's `providers` lists the OpenShell providers every sandbox it creates attaches. `forgejo_per_seat` (default `false`) makes each sandbox attach its seat's own `forgejo-seat-<polecat>` provider in place of `forgejo-polecat`, so a push credits that seat's Forgejo account (gt-9x9wv8).

Validation refuses `forgejo_per_seat: true` on a profile whose `providers` omits `forgejo-polecat`, naming the key in the error: the swap replaces that entry, so a profile without it has no Forgejo provider to replace.

Turn the setting on only after the seat's account and provider exist, in this order:

1. Provision the seat's Forgejo account and token with `forgejo-provision --seat <name>`. Before running it, read [the Forgejo runbook](forgejo-runbook.md).
2. Create the seat's provider on every gateway that runs seats with `openshell-providers --seat <name>`.
3. Turn it on with `gt sandbox per-seat <profile> on`, or set `forgejo_per_seat: true` by hand. The command lists every seat name the town's rigs may hand out, asks the profile's `gateway` whether each has its `forgejo-seat-<name>` provider, and writes nothing when one is missing, naming the count and the names. It covers the pool's names only: a numbered overflow name (a base name the pool numbers past its size) is not checked. With per-seat on, the pool refuses a draw when every seat name is held instead of handing out an overflow name, and editing `settings/config.json` by hand skips the check. `gt sandbox per-seat <profile> off` is the way back and reads no gateway. A sandbox already running keeps the provider it was created with; the setting applies to the next create.

## What a sandbox polecat cannot do

A sandbox seat runs in a container the gateway creates, not on the Mac. Before you hand it work a host polecat could do, check the task against these differences; each names the file that decides it.

- **The network is an allowlist.** The policy file the seat's profile names denies egress by default; a URL it does not list fails. The Kubernetes one, `deploy/k8s/policy/kind.yaml`, is rendered from `deploy/polecat/policy.yaml` by `cmd/render-policy`, so change the source and render again.
- **Only the worktree, /tmp and a few device paths are writable.** `filesystem_policy` in the same file decides which paths a sandbox may write. The image no longer seeds the Go caches; `GOCACHE` and `GOMODCACHE` default to `/tmp/gocache` and `/tmp/gomodcache`, so a module the image lacks is fetched into the sandbox's own layer and the image is unchanged (gt-pvudz). A sandbox with a kubernetes cache claim points both at the claim's seeded directories instead (gt-nposw).
- **The environment is the sandbox's, not the host's.** `contract` in `internal/session/backend_openshell.go` sets what gt and bd read, and drops the host's credentials.
- **Git authenticates through a helper, not a stored token.** `internal/session/sandbox_runtime.go` writes the credential helper, and `cloneScript` in `internal/session/backend_openshell.go` makes the clone.
- **Commands that print the environment or a secret are refused.** The guard in `internal/cmd/tap_guard_sandbox_secrets.go` blocks them inside a sandbox only.
- **The agent's tmux is invisible to the host's.** The sandbox runs its own tmux server; gt reaches it through `openshell sandbox exec` (see `internal/session/sandbox_registry.go`).
