> Status: current (2026-12). Where the town's state lives (the town-state claim) and which Kubernetes Secrets hold the credentials the daemon uses.

# State and secrets

## The town-state claim

The *town-state claim* is a Kubernetes persistent volume claim, a request for disk that outlives any pod, and it holds the town's files: settings, runtime state, the rigs' bare repositories, locks, the dispatch hold. It is the one town copy. The daemon owns it and runs against it; the dashboard mounts the same state to read it. The Mac holds no town, so it shows only the rigs the pod's town holds. The Mac's `gt`, `bd`, `om` and `hm` are one thin wrapper (`gt-wrap`, in `cmd/gt-wrap`) that runs the command in the daemon pod with `kubectl exec`, under a kubeconfig for the narrow `gt-deployer-ops` account, except a call its config covers as native, which runs on the Mac (below). The Mac keeps `~/.claude` and plain git clones. The pod mounts the claim at the same `~/gt` path the Mac used, so the two are easy to confuse: a town edit is made in the pod, and a file under the Mac's `~/gt` is not one the pod reads. When the pod's town root differs from the Mac's, the wrapper rewrites the pod root to the Mac root in the tool's stdout and stderr, so a printed path still works on the Mac. A bd write whose exec stream breaks before its reply (stderr ends in kubectl's stream error) gets a one-line note that the call may have run. The wrapper never lets a failing caller stream stop that copy of stderr. A call whose tool runs records the wrapper's build revision in the town, at `.runtime/gt-wrap/revision` under the pod town root, when it differs from the one on file. Before editing that rewriter, read `docs/design/gt-in-container.md`, which holds its rules.

A call the wrapper's config covers under its `native` key runs on the Mac with that tool's own binary, not in the pod. Before editing which calls run natively, read [Native calls](design/gt-in-container.md#native-calls), which holds the set and why each call is on it.

The daemon image's `bd` is the `gt-wrap` forwarder, and the real bd sits beside it as `/usr/local/bin/bd.real`: a bd call in the pod goes to the bd gateway when `BD_GATEWAY_URL` is set and to the local bd when it is not. The bd gateway image's `bd` is the real binary with no wrapper in front of it: `deploy/bd/Dockerfile.bd` copies the real bd into the image as `/usr/local/bin/bd.real` and links `/usr/local/bin/bd` to it. The bd shim that routes tracker rigs is deferred with the tracker program and ships in neither image.

Before changing a row or a backup tag in the claim's manifest, read [the claim manifest](design/gt-in-container.md#the-claim-manifest), which lists the paths the claim holds, the rows a backup carries and the bare repositories it keeps.

## Secrets

The credentials the daemon mounts are Kubernetes Secrets. The kinds are:

- the Forgejo bot tokens for landing and viewing;
- one promote key for each rig that publishes to GitHub;
- the om daemon token;
- the daemon's bd gateway token and the derived hm config;
- the bd gateway's Dolt credential and its sql credential, each held as a Secret and named by the render only when set. The gateway pod's init container copies the Secret's `credentials` key to a 0600 directory, and the gateway mounts that copy read-only; `bdgw serve` reads the sql credential with `--dolt-sql-credential-file`, and `--require-dolt-sql-credential` makes it refuse to start without that file;
- the OpenShell gateway config;
- the jev key, the ledger reader DSN and the Dolt archive key;
- the read-only cloud auditor key for the cloud check, mounted only when the operator's config directory holds it;
- the DeepSeek balance key the `deepseek_balance` patrol reads;
- the SMTP password for escalation email, mounted only when the operator's config directory holds it.

`deploy/daemon/secrets.yaml` lists the file-mount credentials only. The Secrets the operator creates (SMTP, DeepSeek balance, the cloud check key and the hm config) are not in that list. A Secret that only the plan's own `deployer-secret-names` Role grants is printed as not verified until phase P is applied, and plan.json records it under `deferred_secrets`.

The registry tokens are not in the daemon or dashboard pod. The registry bot can write the registry's packages where the viewer cannot, so one compromise of the daemon pod must not be enough to roll images. The hourly CronJob `gt-registry-prune` (`deploy/k8s/registry-prune.yaml`) alone mounts the delete token, from the Secret `gt-registry-delete`.

The Claude seats (`sbx-haiku`), the om reviews, the overseer and the birds run on the Claude Pro Max plan's OAuth sign-in. The DeepSeek seat uses the DeepSeek key, held as a Secret. No raw Anthropic API key exists anywhere in the town.

## The nightly town-state archive

The claim is the one copy of the town, so the daemon also writes a verified copy of its configuration off the pod every night. The step runs in the scheduled-maintenance cycle after the Dolt backup, and it is independent of it: a night the Dolt copy fails still gets its town-state copy. Each night is a dated directory under a backup root, holding `state.tar.gz` and a `backup.json` manifest that is written last, so a directory with a date is always complete. Rotation keeps the newest 14 nights, and `gt town state backup verify <archive>` checks one archive.

The root is the setting `maintenance.town_state_backup_root`, an absolute path. A key left out of a present section raises the `town_state_backup:nightly` alert, and an explicit empty string turns the step off. The pod mounts a host directory at the root (the `town-state-backup` volume), so the nights land outside the cluster. This is a different job from the `town_state_backup` patrol, which copies configuration into the JSONL backup repository and is a different copy. [Restoring the town configuration](daemon-container.md#restoring-the-town-configuration) gives the restore steps.
