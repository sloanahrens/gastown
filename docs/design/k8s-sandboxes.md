# Kubernetes sandboxes

Polecats run in OpenShell sandboxes on Kubernetes: the gateway and the sandbox pods are in the gt-sbx kind cluster, and the seats are entries of `polecat_pool.seats`. A cloud install is to use the same files with its own values.

## Principles

- **Same artifacts, different values.** `deploy/k8s/` holds the install and one values file per environment (`values/kind.yaml` today, a GKE file later).
- **Stable names for the control plane.** Sandboxes reach Forgejo as the `forgejo` Service, an ExternalName for the Mac host (`deploy/k8s/values/kind/control-plane-services.yaml`), where a port forward publishes the control cluster's Forgejo. Moving what stands behind the name changes no policy or image.
- **The control cluster is the control plane.** The daemon runs there and reaches the gateway through a relay. See [the architecture](../architecture.md#the-control-plane).
- **Isolated from the town by default.** The kind VM has its own Colima profile, and the gateway is registered in a private CLI config (`XDG_CONFIG_HOME`).

## Decisions (the operator, 2026-10-24)

1. The gateway is reached on a fixed loopback port through a kind port mapping and a NodePort Service, not `kubectl port-forward`.
2. A local registry runs beside kind; the polecat image is published to it, and the profile image becomes a registry reference.
3. Sandboxes use the stable `forgejo` name.
4. No persistent per-rig Go build cache at first; measure cold builds, then add a module proxy if needed.
5. First seat `deepseek-flash-sandbox-k8s` at cap 1, done when five beads land through it.
6. Order: kind wiring and registry, small backend beads, one bead end to end, then Dolt and Forgejo in-cluster, then GKE.

## Running it

`deploy/k8s/kind/up.sh` builds the environment and prints the `export` line for the next shell; `--register-town` also copies the `k8s` entry and its client certificates into `~/.config/openshell`, where the daemon's `openshell -g k8s` looks. `down.sh` removes that town entry before it tears anything down, and refuses while `k8s` is the active gateway, since removing it would leave none selected (`--stop-vm` also stops the VM). `kind_test.sh` runs the stub-tool tests without a VM. `up.sh` runs helm only on a first install; a rerun on a deployed release never upgrades, since every upgrade regenerates the gateway's certificates, and chart or values changes reach the cluster through `gt town cluster apply --cluster gt-sbx` from an approved plan (`GT_K8S_FORCE_HELM` on a deployed release stops the run). Before changing a port, the profile or the directory, read the `GT_K8S_*` defaults in `deploy/k8s/kind/common.sh`.

## After a rebuild

`up.sh` does not do these. Run them in order after a gt-sbx rebuild; each line gives the failure seen when its step is skipped.

1. Run `up.sh --register-town`. Skipped, the daemon's `openshell -g k8s` finds no `k8s` gateway. On the 12-07 rebuild its provider step failed once and passed when run again, so run it again if the provider step fails.
2. Recreate every per-seat provider with `openshell-providers -g k8s --all-seats`. Skipped, the per-seat providers are gone and a seat has no credentials of its own.
3. Recreate the `anthropic-oauth` provider from its token file. Skipped, the provider is absent and a seat cannot authenticate to Claude.
4. Restart the daemon after step 9 and before the first sling: a daemon start copies the running commit's polecat image
   from the CI registry into the sandbox registry's `gastown-polecat:dev`, keeping its digest
   (`internal/daemon/polecat_image_devtag.go`). In its log, check for the `polecat image:` line saying
   `dev moved to gt commit`. Seats pull by the digest the daemon pod records (`internal/session/image_pin.go`, gt-v2luii):
   skipped, the first sling finds no seat image. Never fill the registry by rebuilding the image or with a tool that
   rewrites the manifest. This path has not been observed on a rebuilt cluster.
5. Apply `deploy/k8s/gt-cache/claim.yaml`. Skipped, every sling fails with `PersistentVolumeClaim does not exist`.
6. Add the new cluster's entry to the daemon's own container kubeconfig: server `host.docker.internal:28444`, `tls-server-name localhost`. Skipped, `disk_maintenance` cannot see the cluster.
7. Apply `deploy/k8s/sbx-deployer-rbac.yaml` with the admin kubeconfig, once per rebuild; see [The deployer's rights](#the-deployers-rights). Skipped, every deployer certificate is refused for read, policy and apply.
8. Reissue the read, policy and apply deployer certificates from the new cluster's CA with `gt town cluster credentials --cluster gt-sbx --role <role> --out <kubeconfig>`, run on a native gt on the Mac, and install them for the gt-deployer account. The rebuild changes the CA, so the old certificates stop verifying. Skipped, drift, plan and apply against gt-sbx fail to authenticate.
9. Refill the control cluster's `gt/daemon-openshell` Secret from `~/.config/openshell` on the Mac (gateway metadata and mTLS for the new gateway), an operator break-glass step. Skipped, the daemon pod cannot reach the new gateway, so every sling and every polecat nuke fails.

## Node pools (sandbox cluster)

The gt-sbx cluster has a control plane and two workers, `core` and `sandbox`; the labels, the sandbox taint and which workloads each pool carries are in `deploy/k8s/kind/cluster.yaml`, which `up.sh` renders with the cluster name and gateway port, and the eviction order is in `deploy/k8s/priority-classes.yaml`. A node can read only the Secrets of pods scheduled on it, so sandbox pods, which tolerate the taint, share no node with the control plane's secrets.

## Things that cost time

- **Chart pin.** Use OpenShell chart 0.1.12 from `oci://quay.io/ai-openshell/charts/openshell`. The chart is published there under the `openshell` name from 0.1.10; the old ghcr reference has no 0.1.12.
- **Manifest pins.** The first fetch records each downloaded manifest's digest beside it (agent-sandbox, metrics-server), and a changed manifest fails the run; set `GT_K8S_AGENT_SANDBOX_SHA256` or `GT_K8S_METRICS_SERVER_SHA256` to pin one from the first fetch.
- **The first certificate read can be stale.** After install the chart's certificate job can leave the gateway serving a different CA than the one first read from the secret. `up.sh` re-exports the client certificates until `gateway info` is healthy, bounded by `GT_K8S_CERT_TRIES`.
- **Control-plane resources.** `up.sh` gives every container of the gateway statefulset (500m CPU, 1Gi memory) and of the agent-sandbox controller (100m, 128Mi) requests equal to limits, so both pods run Guaranteed and the kubelet evicts them after the BestEffort and Burstable pods under memory pressure. The gateway numbers come from a measured pod memory peak of 1541 MB across its restarts on 2026-11-25; its two containers share that figure, so 1Gi per container covers it where 768Mi per container had no room once the VM was starved (gt-1sf6og). The resource patches restart the pods but do not regenerate the gateway's certificates, so they need no certificate export. A first-install helm run does create them, and `up.sh`'s certificate export step exports the client certificates in the same run.
- **Client key format.** The CLI needs a PKCS8 key; escape the dot in jsonpath keys (`tls\.key`) or the file is silently empty.
- **Active gateway.** `openshell gateway add` makes the new gateway active, so a town registration reads the active gateway first and selects it back afterwards; a restore that fails stops the run and names the `openshell gateway select` to run. A rebuild replaces the client certificates, so `--register-town` re-adds only the `k8s` entry on every run. The old entry is removed before the new certificates are written, and an exit trap re-adds it and selects the previous gateway if the run stops in between, so a failed registration never leaves the daemon without `k8s`. A run that finds no active gateway in the town config says so and leaves `k8s` active.
- **Docker context.** `colima start` switches Docker's global context and sends the town's plain `docker` calls to the wrong VM. Every kind and registry call here uses the VM's socket through `DOCKER_HOST`; if colima flips the context anyway, `up.sh` restores the original.
- **Ports.** Someone else may already listen on a port; `up.sh` refuses a busy gateway port and never signals the other process.
- **Image GC.** kind's kubelet garbage-collects no images by default, which once filled the VM's disk (gt-ppgga). Read `deploy/k8s/kind/cluster.yaml` for the thresholds before changing the kubelet's image GC; it applies to every node, so a rebuilt cluster prunes unused images from its first start.
- **NetworkPolicy lag.** kindnet starts filtering a new pod some time after the pod has its address (about 1 s observed, no bound in its code), so a policy created before the workload does not cover the pod's first moments, and a connection opened then stays open. Seat commands do not depend on it: OpenShell binds every workload socket to loopback and brokers each connect inside the pod, and fails closed at start if it cannot. Only the runtime's own start code runs outside that confinement. The control cluster's k3s controller has the same per-pod lag.
- **VM inotify limit.** `up.sh` sets `fs.inotify.max_user_instances` in the sandbox VM to 1024 (`inotify_min` in `deploy/k8s/kind/up.sh`). Every run reads the limit and raises it when it is lower, and a read or write that fails stops the run. A rebuilt VM starts at the kernel's 128, which containerd's OOM watches exhaust. A seat's OOM kill then has no exit code.

## What the render keeps and drops

The OpenShell gateway lives in the `gt-sbx` cluster and creates one pod per running polecat. The gateway and the agent-sandbox controller run Guaranteed (requests equal limits), so the kubelet evicts them last under memory pressure. The OpenShell render (`deploy/k8s/sbx/openshell.go`) drops the chart's helm hook documents and every Secret from the objects it applies, and names the Secrets for the existence check. A sandbox can reach only what its policy allows.

## VM DNS after a Mac reboot

A Mac reboot can leave a Colima VM's resolver pointing at an address that no longer answers. `internal/vmstart` reads `/etc/resolv.conf` and runs a bounded lookup. When the lookup fails, it backs the file up to `/etc/resolv.conf.bak-<UTC stamp>`, points it at the Lima gateway `192.168.5.2`, and restarts what reads the resolver once at start-up. On `gt-control` that is `coredns` in the `kube-system` namespace. On `gt-sbx` it is the kind node containers.

## The gt-sbx desired set

This section says what the deployer owns on the gt-sbx cluster and what stays in the bootstrap. Each claim names the file or command that shows it; the last subsection says what was not checked. There is no live cluster or chart render in the sandbox this was written in, so the code is the source.

### Apply order

`deploy/k8s/sbx/render.go` (`renderSet`) composes the set in this order, which is
also the order the set and the plan list the files in:

1. The Namespaces in the pinned agent-sandbox manifest, in manifest order (`deploy/k8s/sbx/agentsandbox.go`).
2. The `openshell` Namespace (`openshellNamespace`).
3. The PriorityClasses from `deploy/k8s/priority-classes.yaml`, through `k8s.SbxStatic` (`deploy/k8s/sbx_static.go`).
4. The other agent-sandbox objects, in manifest order. The controller Deployment is patched here.
5. The OpenShell chart's objects: `helm template` output with the hook documents and the Secrets removed (`deploy/k8s/sbx/openshell.go`). A namespaced object whose document names no namespace gets `openshell`, the release namespace, written into its document (`readChartObject`). The gateway StatefulSet is re-encoded Guaranteed at 500m CPU and 1Gi memory.
6. The static Services `openshell-nodeport`, `control-plane`, `forgejo` and `tracker`, then the PersistentVolumeClaim `gt-cache` (`sbxStaticOrder` in `render.go`; sources `deploy/k8s/kind/gateway-nodeport.yaml`, `deploy/k8s/values/kind/control-plane-services.yaml` and `deploy/k8s/gt-cache/claim.yaml`).
7. The ConfigMap `gt-bootstrap` in `openshell`, last. Its `helm` key holds the chart version and the SHA-256 of the values file.

The render refuses a Secret in the composed list (`checkNoSecrets`) and two objects with the same kind, namespace and name (`checkDuplicates`).

The apply does not send the files in that order. `applySbxSteps`
(`internal/cmd/town_cluster_apply.go`) gives the order the apply uses, and
`TestClusterShapeSbxOrder` pins it:

(a) Phase P's files, the plan's cluster-scoped static objects, in plan order and under the policy kubeconfig.
(b) Then every other phase W file, the plan's namespaced objects, that is not the controller, a StatefulSet or `gt-bootstrap`, in plan order and whatever its namespace, so the agent-sandbox ServiceAccount, the openshell objects, the static Services and the `gt-cache` claim all go before the controller. A Deployment in this group is waited for as any Deployment is.
(c) Then the agent-sandbox controller Deployment, waited for its rollout and its Available condition.
(d) Then the openshell StatefulSet, waited for its rollout and its ready replica count.
(e) Then the `gt-bootstrap` ConfigMap, last.

A failed apply or wait stops the run where it is, with no rollback; the undo lines
printed before the first apply are how an operator undoes by hand.

### Runtime objects the compare ignores

`gt town cluster drift` reports a live object the set does not name, unless `Set.IsRuntime` names it (`internal/cmd/town_cluster_drift_sbx.go`). The ignore lists are `sbxRuntime`, `sbxRuntimeNamespaces` and `sbxRuntimeClusterPrefixes` in `render.go`. Each cluster entry is created by something other than the deployer:

- **The gateway and the daemon:** the NetworkPolicies `openshell-sandbox-supervisors` and `openshell-sandbox-workloads`, and the cache trim Job `gt-cache-trim-gt-cache`.
- **The chart's certgen hook,** which leaves its ServiceAccount, Role and RoleBinding `openshell-certgen` behind. The hook document itself is never applied.
- **kind and kubeadm:** the Namespaces `default`, `kube-system`, `kube-public`, `kube-node-lease` and `local-path-storage`; every object in `kube-system`, `kube-public` and `kube-node-lease`; the ClusterRoles and ClusterRoleBindings with the `system:` and `kubeadm:` prefixes; the bootstrap ClusterRoles `admin`, `edit`, `view` and `cluster-admin`; and kindnet.
- **kind's local-path add-on,** including the StorageClass `standard`.
- **The metrics-server manifest** that `up.sh` applies, including the APIService `v1beta1.metrics.k8s.io`.
- **The deployer's own RBAC objects,** which the operator applies from `deploy/k8s/sbx-deployer-rbac.yaml` in the sitting; see [The deployer's rights](#the-deployers-rights).

The cluster lists were copied by hand from `deploy/k8s/kind/cluster.yaml`, `up.sh` and kind's defaults; the `sbxRuntime` comment says no live cluster was read for them. A missed object shows as an extra in the compare, and the fix is one more row.

### The deployer's rights

`deploy/k8s/sbx-deployer-rbac.yaml` holds the policy ClusterRole and its binding, the apply Role and RoleBinding in each namespace of the rendered set, the read credential's view and reader-extra bindings, and the named-Secrets Role with its read and apply bindings. The operator applies it with the admin kubeconfig once per rebuild, in the sitting. Neither the plan nor the apply writes it, and neither the control cluster's static set nor the gt-sbx set embeds it, so `sbxRuntime` names its objects as runtime.

### The four Secrets

None of these four is rendered or applied. `Set.Secrets` names them so the existence check can look for them (`Chart.Secrets` in `openshell.go`; `internal/secretpreflight`).

| Secret | Made by |
|---|---|
| `openshell-server-tls` | the certgen hook Job, through `--server-secret-name` |
| `openshell-client-tls` | the certgen hook Job, through `--client-secret-name` |
| `openshell-jwt-keys` | the certgen hook Job, through `--jwt-secret-name` |
| `openshell-credential-storage-key-encryption-key` | the chart's template, with a random value |

The chart's template renders that last Secret with a new random value under `helm template`. Applying it would replace the live key and make the stored credentials unreadable (the `OpenShell` doc comment in `openshell.go`).

### Why helm upgrade is never run

The certgen Job is a `pre-install,pre-upgrade` hook (`deploy/k8s/sbx/testdata/openshell-trimmed.yaml`). Every `helm upgrade` therefore regenerates the CA and every certificate and rolls the gateway, so each exported client certificate goes stale at once, the town registration included (`deploy/k8s/kind/up.sh`, the comment above the helm block).

- The render runs only `helm template` and never `helm upgrade` (`OpenShell` in `openshell.go`).
- `up.sh` is the one place that runs `helm upgrade --install`, and only on a first install (no deployed openshell release). On a deployed release it says it is not running helm; chart and values changes go through the deployer, and a set `GT_K8S_FORCE_HELM` stops the run rather than upgrading (`up.sh`, the helm block).
- A `gt-bootstrap` marker with no deployed openshell release (failed, pending or removed) is not a first install either: the run stops before any apply or helm call and names the rebuild, `deploy/k8s/kind/down.sh && deploy/k8s/kind/up.sh` (`up.sh`, the statement after `first_install`).
- The first install stays a helm install inside the rebuild sitting. Plain applies come after it and never call helm (`openshell.go`, the `OpenShell` comment).

### The cluster-per-plan rule

A plan record names the cluster it is for (`planRecord` in `internal/cmd/town_cluster_plan.go`). `gt town cluster apply --cluster` refuses a plan for another cluster, and a plan that names none (`applyClusterGate` in `internal/cmd/town_cluster_apply_cmd.go`). The gate runs before the approval is verified and before any cluster is called.

### The interim read exception

`gt town cluster drift --exec-via docker-exec:<context>:<container>` reads the sandbox cluster's kubectl through `docker exec`, using the kind `admin.conf` inside the node (`internal/cmd/town_cluster_exec.go`). The command prints `ClusterExecViaInterimHeader` before any read. The exception expires at the sandbox cluster's next rebuild, when the read certificate replaces it.

### What stays in the bootstrap

The deployer does not apply these. Each is run by `deploy/k8s/kind/up.sh` or `down.sh`, or is owned by someone else, as the list below says. `SbxExcluded` in `deploy/k8s/sbx_static.go` records the bootstrap files.

- **Cluster create and destroy:** `kind create cluster` (`up.sh`) and `down.sh`.
- **The local registry container,** which runs beside kind (`up.sh`).
- **The containerd `hosts.toml`** for `localhost:<registry port>` on each node (`up.sh`).
- **The metrics-server patch:** `up.sh` applies the pinned manifest and patches its args. Its object names are in the runtime list above.
- **local-path storage:** kind creates it, and it is in the runtime list above.
- **The sandbox policy,** `deploy/k8s/policy/kind.yaml`. The gateway takes it per sandbox create. It is not a cluster object (`StaticExcluded` in `deploy/k8s/static.go`).
- **Sandbox profiles and providers:** created on the gateway through the CLI, not as cluster objects and not in the render. `up.sh --register-town` runs `cmd/openshell-providers`, which creates the `deepseek` and `forgejo-polecat` providers from the key files under `~/.config/gt`. A provider the gateway already has is left alone. It does not create the `anthropic-oauth` provider or the per-seat `forgejo-seat-NAME` providers. Before creating a per-seat provider, read [Per-seat Forgejo providers](../openshell-gateway.md#per-seat-forgejo-providers).

`up.sh` also applies the PriorityClasses (`up.sh`, before the metrics-server step), `gateway-nodeport.yaml` and `control-plane-services.yaml`, and the render places the same objects. The PriorityClasses apply only on a first install (no deployed openshell release). The gateway NodePort and the control-plane Services apply only while the install is unfinished: a first install, or a run that finds no `gt-bootstrap` marker because an earlier run stopped before writing it. On a deployed cluster that has the marker, `up.sh` leaves all three to the deployer from an approved plan.

### What was not verified

- No live cluster was read. The runtime lists are copies of the code's lists, not observations.
- No real chart was rendered. `helm` and the pinned chart are not in the sandbox, and the chart fixture is trimmed, so the certgen Secret names come from the fixture, and the random value of the template Secret comes from the render's comment.
- The agent-sandbox manifest's objects were not listed one by one; its bytes must match `AgentSandboxSHA256` before the render uses them.
- The sandbox profiles and providers were checked against the docs and bead titles, not against a gateway.
