# Changing the control cluster: drift, plan, apply, roll, rollback

This guide is for an operator who changes a Deployment's spec (an environment variable, a probe, a mount or a resource), a policy, a Role or a Secret in the control cluster. The update Job, which rolls a new image pair, does not make these changes; [the gt update runbook](gt-update.md) covers it. The commands below are on `main` and carry the rest.

Four terms recur. The *static set* is the control-cluster objects the checked-in `deploy/k8s` documents hold: the admission policies and their bindings, the priority classes, the Roles and bindings, and the reviewed Secret. A plan has two phases, applied in order. *Phase P* holds the control-cluster objects the policy certificate applies, and *phase W* holds the workloads; the Plan section below says exactly what each holds. The *approval record* is the file that authorizes one plan id, for one cluster, inside a time window; apply refuses a plan it does not authorize.

## Drift

`gt town cluster drift` renders the daemon's Deployment, and the dashboard's, trackerd's and the bd gateway's when the recorded flags name each, from the flags a live render recorded (`gt town cluster render --record-flags`) and the image values file, and each runner's Deployment and ConfigMap from the checked-in control values. `gt town cluster record-live` records them from the live Deployments, including the names, never the values, of the gateway's token and Dolt credential Secrets. It compares the Services, the claims, the ServiceAccount and the tracker backup CronJob beside them, and the static control-cluster set with the documents embedded from `deploy/k8s` at the commit the binary was built from. Each live object is read through kubectl, and every field the render names and the live object carries differently is printed. An image roll is not a difference: container images, the polecat-image and restartedAt annotations, and the fields the API server fills are skipped. The exit status is the answer: 0 for a cluster in step, 1 for a difference, 2 for an input it could not read, since an unread object is never one in step. A difference listed in the drift exceptions file prints as explained and does not set exit 1. Each difference prints one line with a JSON path and a fingerprint of each side, never a value, because a spec can hold a secret; a Secret is never read and prints one line saying it is not compared, since the cluster fills its data.

## The drift patrol

Off until `daemon.patrols.cluster_drift.enabled` is set, it runs `gt town cluster drift` as a bounded child of the daemon's own binary (`wireClusterDriftCompare` in `internal/daemon/daemon.go`, `internal/daemon/cluster_drift_compare.go`) once per 15 minutes and retries nothing. An answer with a difference raises `cluster.drift`; a read that failed raises `cluster.drift_unreadable`, and a failed read keeps the last readable difference rather than clearing it; a clean answer raises neither and clears both. Inside the 3 minutes after the daemon starts it holds the previous heartbeat's items, so a roll raises nothing new.

## Plan

`gt town cluster plan` renders the desired set, the static set included, from the flags the last live render recorded into an empty `--out`, reads the cluster with get only, and sends each file as a server-side dry run; nothing is applied. It prints the short form of the plan's id and writes `plan.json` with the full id, each file's phase and SHA-256, the dry run's output, and the revision the cluster holds for each Deployment and StatefulSet. Phase P holds the static set except the Secret and the ServiceAccounts and every admission, RBAC, priority class and Namespace document the render writes itself, each compared with its live object the way a static object is, when a document other than the Secret or a ServiceAccount differs; phase W holds the workloads and the static ServiceAccounts in the render's namespace, which the apply certificate writes; a rendered Secret or Pod, and a static ServiceAccount outside the render's namespace, are left out of `plan.json`, the id, the phase counts and the dry runs, and printed as not planned and applied by hand; phase P takes `--policy-kubeconfig` and phase W `--apply-kubeconfig`, and a phase with files and no kubeconfig flag is refused. A plan whose only differences are image digests and the `gastown.dev/polecat-image` annotation is refused, naming the gt-update Job that owns an image roll, unless the server-side dry run reports a listed file that is not a Deployment created: a plan that creates an object is not refused as an image roll. A daemon pod-template change is refused unless `--daemon-landing-hold` states that the landing hold is on and no landing is in flight, naming who took it; the plan records the statement in `plan.json`, and the apply cannot check it. A Secret granted only by the plan's own `deployer-secret-names` Role is printed as not verified until phase P is applied and recorded in `plan.json` under `deferred_secrets`.

The bd gateway's memory request, memory limit and GOMEMLIMIT come from `gt town cluster render`'s `--bd-gateway-memory-request`, `--bd-gateway-memory-limit` and `--bd-gateway-gomemlimit`, each of which defaults to empty; they reach the cluster only through plan and apply. The bd gateway's heap profile threshold in bytes comes from `--bd-gateway-heap-profile-bytes`, which defaults to 0, leaving the profile off; it reaches the cluster only through plan and apply.

A permission widening can take two passes: when the rendered deployer-policy adds an escalate or bind name that a planned Role, ClusterRole or binding waits for, the plan holds only the deployer-policy ClusterRole, prints what waits and says to apply it and plan again. Each pass is a full plan with its own dry runs and approval, so the second plan holds the rest once the first is applied.

## Apply

`gt town cluster apply` checks that the approval record authorizes this plan id, for this cluster, inside its window, re-reads the Deployments, then applies phase P before phase W, the bd gateway ahead of the daemon, the dashboard and trackerd, and waits for each Deployment's rollout and Available condition before the next object. Phase W refuses, on every cluster, the admission policies and their bindings (validating and mutating), and the ClusterRoles and ClusterRoleBindings; it refuses a Role or RoleBinding on every cluster but gt-sbx. A Role or ClusterRole the cluster lacks is dry-run and applied server-side, except deployer-policy's own ClusterRole, because a client-side create carries no name for deployer-policy's named escalate rule, which refuses it. Which cluster applies is the plan record's, never a flag's, and an empty one is judged as the control cluster. Before the first apply it prints a `kubectl rollout undo` line for every Deployment it writes, with the revision `plan.json` records, and never runs one; a Deployment with no recorded revision refuses with nothing applied. After phase P and before phase W the apply reads each Secret `plan.json` records as deferred, and refuses phase W when one is absent or unreadable.

## The ledger

Whatever the outcome, an apply appends one line to `apply-ledger.jsonl`, beside the approval record for a run by hand and in the deployer's `--state` directory for a deployer apply (the broker owns the approvals directory): the time, the plan, the objects in apply order, and the result. The result is `applied`, `refused` or `partial`. A ledger line that cannot be written fails the run rather than being dropped.

## Policies, RBAC and Secrets

The admission policies and their bindings, the priority classes, and the Roles and bindings beside them reach the cluster through plan's phase P, which carries the static set when one of its documents differs; apply sends phase P under `--policy-kubeconfig` only after the approval, and none of them is applied by hand. Neither plan nor apply ever applies a Secret: Secrets stay operator-created, the render prints, for each Secret a Deployment mounts, the kubectl line that creates it from the operator's own file (a note in place of a line for the bd gateway's token Secrets), plan compares only the fields a Secret document declares and never its data, and apply refuses a plan file that holds one, in either phase.

## The roll

`gt town cluster roll` previews a render change, and it only previews: run it with `--dry-run`. The dry run prints the Deployment differences the daemon namespace's render would cause, and it takes no hold and writes nothing. Run from outside a pod, the dry run runs in the daemon pod and says whether that pod can reach the landing hold. A real roll refuses, everywhere, before it looks the town up or runs kubectl, since no control-cluster credential exists on the Mac or in the daemon pod. The way to change the cluster is [Plan](#plan), then [Apply](#apply): `gt town cluster plan` writes the plan, and `gt town deployer request --kind apply` asks the operator to approve the apply.

## Rollback

`gt town cluster rollback --plan <dir> --kubeconfig <file>` returns a plan's Deployments to their recorded revisions.

## Reissue the deployer certificates

The deployer's client certificates last at most 30 days for gt-deployer-apply and gt-deployer-ops, and 90 days for gt-bird-read. The cue is the attention item `host.deployer_cert_expiring`, raised 14 days before a certificate expires. Run the reissue on the host, in one sitting, not in a pod (the command refuses inside one):

    gt town deployer reissue --identity all --stamp <MMDD>

`--identity` takes `apply`, `ops`, `bird-read` or `all`; `all` runs ops, then bird-read, then apply. `--stamp` is the MMDD the new directories carry, and each must not exist already. The run prints one line per identity: its new notAfter, or `not reissued` for one it did not reach.

The operator types the sudo password when sudo asks for the apply identity's steps, and types `yes` at each identity's `Type yes to approve:` prompt, once per identity, so `all` asks three times. Any other answer refuses that identity and the run stops there.

Before a new certificate replaces the old one, the run proves it with its own kubeconfig. `auth whoami` must name the identity, and `auth can-i get secrets -n gt` must answer no. Then gt-deployer-ops must answer yes to `create pods --subresource=exec -n gt` and no to `patch deployments -n gt`; gt-deployer-apply the reverse; gt-bird-read no to both. A failed proof switches nothing and leaves the old certificate in place.

The cluster's admin kubeconfig is written to `gt-control.kubeconfig` in a 0700 directory the run makes, and the run removes that file on every exit, a failed identity included. A kill skips the removal: the next run refuses while the file exists and names its path, and the operator removes it by hand.

The sitting needs the cluster's admin credential for the minutes it takes, and only to approve each signing request, because the approval runs under it and RBAC cannot bound an approver by subject. The run checks each request before the cluster sees it: the subject is exactly CN and O for the identity, the one usage is client auth, and the lifetime is within the limit above. Option B, a broker-approved renewal that would keep the admin credential out, was ruled out without a further operator ruling; only a further operator ruling reopens it.

The way back, per identity:

- gt-deployer-apply: the run first copies the apply kubeconfig to `gt-deployer-apply.kubeconfig.before-<stamp>` in the gt-deployer account's home. To go back, copy that file over `gt-deployer-apply.kubeconfig`. If the run backed up the certificate too, restore `gt-deployer-apply.crt` in `~/.config/gt/deployer-certs` from its `.before-` copy.
- gt-deployer-ops and gt-bird-read: the run points `deployer-ops-current` or `bird-read-current` in `~/gt/.runtime/overseer` at the new directory. It prints the old target only when it fails, so read the link with `readlink` before the sitting. To go back, point the link at that target, and restore the certificate from its `.before-` copy as for apply.
