#!/usr/bin/env bash
# Stand up the local Kubernetes sandbox environment (see docs/design/k8s-sandboxes.md):
# a Colima VM, a kind cluster with a fixed gateway port, a local image
# registry, the pinned metrics-server and agent-sandbox releases and the
# OpenShell chart, then register the gateway as `k8s` in an isolated CLI config.
# Safe to rerun.
# --register-town also registers it in the town's OpenShell config, where the
# daemon looks, and leaves the previously active gateway selected (gt-0knzj).
set -euo pipefail
# shellcheck source=common.sh
. "$(dirname "$0")/common.sh"

register_town=0
while [ $# -gt 0 ]; do
  case "$1" in
    --register-town) register_town=1 ;;
    -h | --help)
      echo "usage: $0 [--register-town]"
      exit 0
      ;;
    *)
      echo "usage: $0 [--register-town]" >&2
      die "unknown argument: $1"
      ;;
  esac
  shift
done

for tool in colima kind kubectl helm docker openssl openshell curl; do
  command -v "$tool" >/dev/null 2>&1 || die "$tool is not on PATH (helm may live in $OUT/bin)"
done
# --register-town also creates the gateway's providers, which needs the Go
# toolchain and gt; checked here, before anything is changed.
if [ "$register_town" = 1 ]; then
  for tool in go gt; do
    command -v "$tool" >/dev/null 2>&1 || die "$tool is not on PATH (--register-town creates the gateway's providers with it)"
  done
fi
# The API port is written into the kind config and probed as a port, so a value
# that is not a port number is refused before anything is started. A leading
# zero is refused too, so each port has one spelling in the config.
[[ "$API_PORT" =~ ^[1-9][0-9]{0,4}$ ]] && [ "$API_PORT" -le 65535 ] ||
  die "GT_K8S_API_PORT must be a port number from 1 to 65535, not \"$API_PORT\""
mkdir -p "$OUT"

# port_in_use answers whether 127.0.0.1:$1 has a listener. A probe that cannot
# run is not a free port: reporting it as free would let the run bind a port
# someone else owns (or report a stale value), so it stops the run instead.
port_in_use() { # a listener on 127.0.0.1:$1, whoever owns it
  local out rc msg
  if command -v lsof >/dev/null 2>&1; then
    rc=0
    out="$(lsof -nP -iTCP:"$1" -sTCP:LISTEN 2>&1)" || rc=$?
    case "$rc" in
      0) [ -n "$out" ] ;;
      1) return 1 ;; # lsof's "no matching listener"
      *) die "cannot probe 127.0.0.1:$1 with lsof (exit $rc): $out" ;;
    esac
  else
    if msg="$({ exec 3<>"/dev/tcp/127.0.0.1/$1"; } 2>&1)"; then
      return 0
    fi
    case "$msg" in
      *"Connection refused"*) return 1 ;;
      *) die "cannot probe 127.0.0.1:$1: $msg" ;;
    esac
  fi
}

original_context="$(docker context show)"
cert_stage=""
town_rollback_pending=0
town_unverified=0 # 1 while a freshly added town entry has not yet been seen healthy
# colima start can fail after it has already switched docker's global context,
# so the restore is an EXIT trap rather than a call after the start returns.
# --register-town registers its rollback here too: a run that stops between
# removing the town's k8s entry and re-adding it puts the previous entry and
# the previous active gateway back (town_rollback, defined below).
cleanup() {
  if [ -n "$cert_stage" ]; then
    rm -rf "$cert_stage"
  fi
  if [ "$town_rollback_pending" = 1 ] && declare -F town_rollback >/dev/null; then
    town_rollback
  fi
  restore_context "$original_context" || true
}
trap cleanup EXIT

if ! colima status -p "$PROFILE" >/dev/null 2>&1; then
  say "starting colima profile $PROFILE"
  colima start "$PROFILE" --activate=false --cpu "$COLIMA_CPU" --memory "$COLIMA_MEMORY" --disk "$COLIMA_DISK" --vm-type vz --runtime docker ||
    die "colima start $PROFILE failed"
fi
restore_context "$original_context"

# A rebuilt VM starts at the kernel's inotify instance limit (128), which
# containerd's OOM watches exhaust (gt-sr6ubn). Every run reads the limit and
# raises it to 1024 when it is lower; a read or write that fails stops the run.
inotify_min=1024
inotify_limit="$(colima ssh -p "$PROFILE" -- sysctl -n fs.inotify.max_user_instances 2>/dev/null)" ||
  die "cannot read fs.inotify.max_user_instances in the $PROFILE VM"
case "$inotify_limit" in
  '' | *[!0-9]*) die "fs.inotify.max_user_instances in the $PROFILE VM is not a number" ;;
esac
if [ "$inotify_limit" -lt "$inotify_min" ]; then
  say "raising fs.inotify.max_user_instances in $PROFILE to $inotify_min"
  # colima ssh joins its words with spaces and the VM's login shell re-parses the result, so the
  # privileged script is one remote string run by sudo sh -c: the redirect runs in sudo's shell.
  script="printf \"fs.inotify.max_user_instances = $inotify_min\\n\" >/etc/sysctl.d/99-gt-inotify.conf && sysctl --system >/dev/null"
  colima ssh -p "$PROFILE" -- "sudo sh -c '$script'" ||
    die "cannot raise fs.inotify.max_user_instances in the $PROFILE VM (writing /etc/sysctl.d/99-gt-inotify.conf and sysctl --system)"
fi

# The registry is ensured on every run, so a lost registry is repaired even
# when the cluster already exists.
if ! vmdocker inspect "$REGISTRY_NAME" >/dev/null 2>&1; then
  port_in_use "$REGISTRY_PORT" && die "127.0.0.1:$REGISTRY_PORT already has a listener; set GT_K8S_REGISTRY_PORT"
  say "starting local registry on 127.0.0.1:$REGISTRY_PORT"
  # The named volume keeps pushed images across a recreate of a registry created here; an existing
  # container is left alone with whatever volume it has. The delete flag lets the pruner remove
  # manifests, and the registry listens on the loopback address only.
  vmdocker run -d --restart=always -p "127.0.0.1:$REGISTRY_PORT:5000" -v gt-registry-data:/var/lib/registry -e REGISTRY_STORAGE_DELETE_ENABLED=true --name "$REGISTRY_NAME" registry:2 >/dev/null
fi

if vmkind get clusters 2>/dev/null | grep -qx "$CLUSTER"; then
  say "kind cluster $CLUSTER exists; leaving it"
else
  # The API server port must be its own free port: the gateway port is
  # published on the same loopback address, and the registry's port belongs to
  # its container. A clash is a settings error, so it is refused before either
  # port is probed and named as GT_K8S_API_PORT to point at the fix.
  [ "$API_PORT" != "$GATEWAY_PORT" ] ||
    die "GT_K8S_API_PORT and GT_K8S_GATEWAY_PORT are both $API_PORT; set GT_K8S_API_PORT to a free port"
  [ "$API_PORT" != "$REGISTRY_PORT" ] ||
    die "GT_K8S_API_PORT and GT_K8S_REGISTRY_PORT are both $API_PORT; set GT_K8S_API_PORT to a free port"
  port_in_use "$GATEWAY_PORT" && die "127.0.0.1:$GATEWAY_PORT already has a listener (not ours to touch); set GT_K8S_GATEWAY_PORT to a free port"
  port_in_use "$API_PORT" && die "127.0.0.1:$API_PORT already has a listener (not ours to touch); set GT_K8S_API_PORT to a free port"
  # cluster.yaml is the checked-in kind config; the cluster name, the gateway
  # port and the API server port are the values up.sh sets per run. The
  # replacement is escaped so an operator's GT_K8S_* value cannot rewrite the
  # expression or the config.
  sed_replacement() { printf '%s' "$1" | sed 's/[&\\|]/\\&/g'; }
  sed -e "s|__CLUSTER__|$(sed_replacement "$CLUSTER")|g" \
    -e "s|__GATEWAY_PORT__|$(sed_replacement "$GATEWAY_PORT")|g" \
    -e "s|__API_PORT__|$(sed_replacement "$API_PORT")|g" \
    "$HERE/cluster.yaml" >"$OUT/kind-config.yaml"
  say "creating kind cluster $CLUSTER"
  vmkind create cluster --config "$OUT/kind-config.yaml" --wait 180s
fi

# Nodes pull localhost:$REGISTRY_PORT/... from the registry container over the kind network.
vmdocker network connect kind "$REGISTRY_NAME" >/dev/null 2>&1 || true
for node in $(vmkind get nodes --name "$CLUSTER"); do
  vmdocker exec "$node" mkdir -p "/etc/containerd/certs.d/localhost:$REGISTRY_PORT"
  printf 'server = "http://%s:5000"\n[host."http://%s:5000"]\n  capabilities = ["pull", "resolve"]\n' "$REGISTRY_NAME" "$REGISTRY_NAME" |
    vmdocker exec -i "$node" sh -c "cat > /etc/containerd/certs.d/localhost:$REGISTRY_PORT/hosts.toml"
done

# A cluster built before the three-node layout has no pools. Refuse it rather
# than half-configure it: rebuild with down.sh then up.sh.
# A kubectl failure is not a missing layout: the two get different messages.
pool_list="$(kubectl get nodes -l gt.dev/pool -o name 2>&1)" ||
  die "cannot list the nodes of cluster $CLUSTER: $(tr '\n' ' ' <<<"$pool_list" | cut -c1-160)"
pool_nodes="$(grep -c . <<<"$pool_list" || true)"
[ "$pool_nodes" = 2 ] ||
  die "cluster $CLUSTER lacks the core and sandbox nodes ($pool_nodes labelled, want 2); rebuild it: deploy/k8s/kind/down.sh && deploy/k8s/kind/up.sh"

# helm_release_deployed answers whether openshell is a deployed release. helm
# status exits 0 for a failed release too, and skipping helm for one would leave
# the gateway down while the marker says it is installed. A helm list that
# exits non-zero is not "no release": it stops the run before any apply, patch
# or helm upgrade that a first-install answer would lead to. Its output is not
# captured into the error (it can hold anything), and its stderr stays visible.
helm_release_deployed() {
  local listed rc=0
  listed="$(helm list --namespace openshell --deployed --filter '^openshell$' --short)" || rc=$?
  [ "$rc" = 0 ] || die "helm list --namespace openshell --deployed failed (exit $rc); cannot tell whether openshell is deployed, so nothing is applied"
  [ "$listed" = openshell ]
}

# gt-bootstrap is the record that an install finished: up.sh writes it last,
# after the gateway NodePort and the control-plane Services. A run that stops
# part way leaves it absent, and the next run completes the install. A
# successful read that finds no ConfigMap means absent (--ignore-not-found); a
# read that fails is not absence, so it stops the run here, before any apply or
# helm call.
bootstrap_read="$(kubectl -n openshell get configmap gt-bootstrap --ignore-not-found -o 'jsonpath={.metadata.name}')" ||
  die "cannot read the gt-bootstrap ConfigMap in namespace openshell; nothing is applied"
bootstrap_present=0
[ "$bootstrap_read" = gt-bootstrap ] && bootstrap_present=1

# first_install is the one first-install test: 1 while no openshell release is
# deployed. Only a first install applies the in-cluster objects here (the
# priority classes and the agent-sandbox manifest with its patches) and runs
# helm; on a deployed cluster the deployer applies them from an approved plan.
first_install=1
helm_release_deployed && first_install=0
# up.sh never upgrades an installed cluster, because every helm upgrade
# regenerates the gateway's certificates. A set GT_K8S_FORCE_HELM is refused
# here, before any apply, patch or helm call; on a first install it changes
# nothing.
if [ "$first_install" = 0 ] && [ -n "${GT_K8S_FORCE_HELM:-}" ]; then
  die "GT_K8S_FORCE_HELM is set, but up.sh never upgrades an installed cluster; chart and values changes go through gt town cluster apply --cluster gt-sbx from an approved plan"
fi
# An installed cluster (a gt-bootstrap marker) whose openshell release is not
# deployed (failed, pending or removed) is not a first install: helm here would
# upgrade an installed cluster and replace every certificate. Only a rebuild
# recovers it, so the run stops before any apply, patch or helm call.
if [ "$bootstrap_present" = 1 ] && [ "$first_install" = 1 ]; then
  die "cluster $CLUSTER has a gt-bootstrap marker and no deployed openshell release; rebuild it: deploy/k8s/kind/down.sh && deploy/k8s/kind/up.sh"
fi
# unfinished is the one test for the objects only an unfinished install
# applies: the install is unfinished while no openshell release is deployed or
# no gt-bootstrap marker says a run finished.
unfinished=1
if [ "$first_install" = 0 ] && [ "$bootstrap_present" = 1 ]; then
  unfinished=0
fi
if [ "$first_install" = 1 ]; then
  kubectl apply -f "$HERE/../priority-classes.yaml"
else
  say "in-cluster objects (the priority classes and the agent-sandbox manifest) are applied by gt town cluster apply --cluster gt-sbx from an approved plan; not applying them on this rerun"
fi

# fetch_pinned NAME VERSION URL DEST PIN downloads URL and moves it to DEST only
# once its sha256 matches PIN or the digest the first fetch recorded beside DEST,
# so a rejected manifest never replaces the verified copy a later run applies.
# A release tag can be re-pointed at different bytes; the digest is what pins
# them.
fetch_pinned() { # fetch_pinned NAME VERSION URL DEST PIN
  local name=$1 version=$2 url=$3 dest=$4 expected=${5:-} actual
  curl -fsSL -o "$dest.tmp" "$url"
  actual="$(sha256_of "$dest.tmp")"
  if [ -z "$expected" ] && [ -f "$dest.sha256" ]; then
    expected="$(cat "$dest.sha256")"
  fi
  if [ -z "$expected" ]; then
    printf '%s\n' "$actual" >"$dest.sha256"
    say "recorded the $name manifest digest ($actual) in $dest.sha256"
  elif [ "$actual" != "$expected" ]; then
    rm -f "$dest.tmp"
    die "$name $version is $actual, expected $expected; refusing to apply it"
  fi
  mv -f "$dest.tmp" "$dest"
}

# metrics-server feeds `kubectl top` and the resource sampler. kind's kubelet
# serves a certificate metrics-server cannot verify, so the metrics API answers
# only once its deployment allows insecure TLS; the flag is appended here and
# never in a values file a cloud environment reuses.
say "installing metrics-server $METRICS_SERVER_VERSION"
metrics_manifest="$OUT/metrics-server-$METRICS_SERVER_VERSION.yaml"
fetch_pinned metrics-server "$METRICS_SERVER_VERSION" \
  "https://github.com/kubernetes-sigs/metrics-server/releases/download/$METRICS_SERVER_VERSION/components.yaml" \
  "$metrics_manifest" "$METRICS_SERVER_SHA256"
kubectl apply -f "$metrics_manifest"
# stdout only: kubectl can warn on stderr during a successful read, and text
# appended to the args would hide the flag from the check below.
metrics_args="$(kubectl -n kube-system get deployment metrics-server -o jsonpath='{.spec.template.spec.containers[0].args[*]}' 2>/dev/null)" ||
  die "cannot read the metrics-server deployment's args in cluster $CLUSTER"
case " $metrics_args " in
  *" --kubelet-insecure-tls "*) ;;
  *)
    kubectl -n kube-system patch deployment metrics-server --type json \
      -p '[{"op":"add","path":"/spec/template/spec/containers/0/args/-","value":"--kubelet-insecure-tls"}]'
    ;;
esac
kubectl -n kube-system rollout status deployment/metrics-server --timeout=180s

# guaranteed_pod NAMESPACE KIND/NAME CPU MEMORY [CONTAINER] gives every container
# and init container of the pod template requests equal to limits, so the pod
# runs Guaranteed (gt-cjm8fu). Every container gets the same pair: the sizes are
# set for the main container, and Guaranteed needs the pair on all of them.
# CONTAINER, when given, must be one of the containers; a missing name stops the
# run and lists the names present. Each index in the patch is the container's
# place in the live object, read in the same call, not a position assumed here.
guaranteed_pod() {
  local ns=$1 target=$2 cpu=$3 mem=$4 must=${5:-} names inits i ops="" res
  names="$(kubectl -n "$ns" get "$target" -o 'jsonpath={.spec.template.spec.containers[*].name}')" ||
    die "cannot read the containers of $target in $ns"
  inits="$(kubectl -n "$ns" get "$target" -o 'jsonpath={.spec.template.spec.initContainers[*].name}')" ||
    die "cannot read the init containers of $target in $ns"
  # An empty list would patch nothing and report success, so it stops the run.
  [ -n "$names" ] || die "$target in $ns has no containers to size"
  if [ -n "$must" ]; then
    case " $names " in
      *" $must "*) ;;
      *) die "$target in $ns has no container named $must (it has: $names)" ;;
    esac
  fi
  res="{\"requests\":{\"cpu\":\"$cpu\",\"memory\":\"$mem\"},\"limits\":{\"cpu\":\"$cpu\",\"memory\":\"$mem\"}}"
  i=0
  for _ in $names; do
    ops="$ops,{\"op\":\"add\",\"path\":\"/spec/template/spec/containers/$i/resources\",\"value\":$res}"
    i=$((i + 1))
  done
  i=0
  for _ in $inits; do
    ops="$ops,{\"op\":\"add\",\"path\":\"/spec/template/spec/initContainers/$i/resources\",\"value\":$res}"
    i=$((i + 1))
  done
  kubectl -n "$ns" patch "$target" --type json -p "[${ops#,}]"
}

# The agent-sandbox manifest and its controller patches are in-cluster objects
# like the priority classes, so only a first install applies them (first_install).
if [ "$first_install" = 1 ]; then
  say "installing agent-sandbox $AGENT_SANDBOX_VERSION"
  sandbox_manifest="$OUT/agent-sandbox-$AGENT_SANDBOX_VERSION.yaml"
  fetch_pinned agent-sandbox "$AGENT_SANDBOX_VERSION" \
    "https://github.com/kubernetes-sigs/agent-sandbox/releases/download/$AGENT_SANDBOX_VERSION/sandbox.yaml" \
    "$sandbox_manifest" "$AGENT_SANDBOX_SHA256"
  kubectl apply -f "$sandbox_manifest"
  # Until this patch the controller may start on the control-plane node; it can
  # never start on the sandbox node (the taint), and the patch rolls it onto core
  # before the rollout below is awaited.
  kubectl -n agent-sandbox-system patch deployment agent-sandbox-controller --type merge \
    -p '{"spec":{"template":{"spec":{"nodeSelector":{"gt.dev/pool":"core"}}}}}'
  guaranteed_pod agent-sandbox-system deployment/agent-sandbox-controller 100m 128Mi agent-sandbox-controller
  kubectl -n agent-sandbox-system rollout status deployment/agent-sandbox-controller --timeout=180s
fi

# The chart's certificate job is a helm pre-install AND pre-upgrade hook, so
# every `helm upgrade` regenerates the CA and every certificate and rolls the
# gateway: each exported copy of the client certificates (the town
# registration included) goes stale at once. So helm runs only on a first
# install; on a deployed release chart and values changes reach the cluster
# through `gt town cluster apply --cluster gt-sbx` from an approved plan.
helm_marker="$CHART_VERSION:$(sha256_of "$VALUES")"
if [ "$first_install" = 1 ]; then
  say "installing OpenShell chart $CHART_VERSION"
  helm upgrade --install openshell oci://quay.io/ai-openshell/charts/openshell --version "$CHART_VERSION" \
    --namespace openshell --create-namespace -f "$VALUES" --wait --timeout 7m
else
  say "not running helm on the deployed release: chart and values changes go through gt town cluster apply --cluster gt-sbx from an approved plan (every helm upgrade regenerates the gateway's certificates)"
fi

# The gateway NodePort and the control-plane Services are in-cluster objects
# like the priority classes, so only an unfinished install applies them; on a
# finished install the deployer owns them.
if [ "$unfinished" = 1 ]; then
  kubectl apply -f "$HERE/gateway-nodeport.yaml"
  kubectl apply -f "$HERE/../values/kind/control-plane-services.yaml"
else
  say "the gateway NodePort and the control-plane Services are applied by gt town cluster apply --cluster gt-sbx from an approved plan; not applying them on this rerun"
fi
# The marker is written last, after the two applies: a run that stops before
# them leaves it absent and the next run completes the install. Only an
# unfinished install writes it, so a run on a finished install writes nothing.
if [ "$unfinished" = 1 ]; then
  kubectl -n openshell create configmap gt-bootstrap --from-literal="helm=$helm_marker" --dry-run=client -o yaml |
    kubectl apply -f -
fi
# The gateway is a control-plane pod, so it runs Guaranteed (gt-cjm8fu). The
# chart's container names are not fixed here, so every container gets the pair.
guaranteed_pod openshell statefulset/openshell 500m 1Gi
kubectl -n openshell rollout status statefulset/openshell --timeout=300s

# Client certificates for the CLI. The key is never printed; the CLI wants
# PKCS8. Each file is written under umask 077 into a mktemp-created 700
# staging directory inside the destination and only then moved into place, so
# no reader ever sees a world-readable key or a half-written one.
mtls="$XDG_CONFIG_HOME/openshell/gateways/$GATEWAY_NAME/mtls"
export_certs() { # export_certs MTLS_DIR
  local dest=$1 old_umask key
  old_umask="$(umask)"
  umask 077
  mkdir -p "$dest"
  chmod 700 "$(dirname "$dest")" "$dest"
  cert_stage="$(mktemp -d "$dest/.stage.XXXXXX")"
  for key in ca.crt tls.crt tls.key; do
    kubectl -n openshell get secret openshell-client-tls -o "jsonpath={.data['${key//./\\.}']}" |
      base64 -d >"$cert_stage/$key"
  done
  openssl pkcs8 -topk8 -nocrypt -in "$cert_stage/tls.key" -out "$cert_stage/tls.key.pk8"
  chmod 600 "$cert_stage/ca.crt" "$cert_stage/tls.crt" "$cert_stage/tls.key.pk8"
  mv -f "$cert_stage/tls.key.pk8" "$cert_stage/tls.key"
  mv -f "$cert_stage/ca.crt" "$cert_stage/tls.crt" "$cert_stage/tls.key" "$dest/"
  rm -rf "$cert_stage"
  cert_stage=""
  umask "$old_umask"
}

# gateway_healthy reads the status gateway info reports. A word match would call
# a gateway healthy on a line like "last check: the certificate is not healthy",
# so only the Status field counts and only when it is exactly healthy.
gateway_healthy() { # gateway_healthy INFO_OUTPUT
  local status
  status="$(sed -n 's/^[[:space:]]*Status:[[:space:]]*\([^[:space:]]*\).*/\1/p' <<<"$1")"
  [ "$status" = healthy ]
}

# Exact field match: a gateway named k8s-other in the list is not this one.
gateway_registered() {
  openshell gateway list 2>/dev/null |
    awk -v name="$GATEWAY_NAME" '{ for (i = 1; i <= NF; i++) if ($i == name) found = 1 } END { exit !found }'
}

# Colima forwards a published port to the Mac a moment after the container
# publishes it, so wait (bounded) for the gateway to answer before using it.
tries="${GT_K8S_POLL_TRIES:-30}"
interval="${GT_K8S_POLL_INTERVAL:-2}"
until curl -sk -o /dev/null "https://127.0.0.1:$GATEWAY_PORT/"; do
  tries=$((tries - 1))
  [ "$tries" -gt 0 ] || die "the gateway does not answer on 127.0.0.1:$GATEWAY_PORT (kind port mapping or Colima port forward)"
  sleep "$interval"
done

# The chart's certificate job can rewrite the secrets after the first read
# (seen 2026-10-24: the CA read at install was not the one the gateway then
# served), so the real acceptance is a healthy handshake, not a successful
# export. Re-export and retry, bounded.
healthy=0
attempts="${GT_K8S_CERT_TRIES:-30}"
while [ "$attempts" -gt 0 ]; do
  export_certs "$mtls"
  gateway_registered ||
    openshell gateway add "https://127.0.0.1:$GATEWAY_PORT" --local --name "$GATEWAY_NAME"
  info="$(openshell -g "$GATEWAY_NAME" gateway info 2>&1 || true)"
  if gateway_healthy "$info"; then healthy=1; break; fi
  attempts=$((attempts - 1))
  say "gateway not healthy yet ($(tr '\n' ' ' <<<"$info" | tr -s ' ' | cut -c1-110)); re-exporting client certificates ($attempts tries left)"
  sleep "$interval"
done
[ "$healthy" = 1 ] || die "gateway $GATEWAY_NAME is not healthy after re-exporting its client certificates"

# --register-town: the daemon runs `openshell -g k8s ...` against the town
# config, not the private one above, so copy the certificates and the entry
# there. A rebuild changes the client certificates, so every run replaces the
# k8s entry. `gateway add` makes the new gateway active, so read the active
# gateway first and select it back afterwards. The town helpers live in common.sh.

# town_rollback runs from the EXIT trap when the run stops after removing the
# town's k8s entry but before its replacement is in place: the entry is added
# back (with the certificates this run exported) and the gateway that was
# active before is selected again, so a failed or interrupted registration
# never leaves the daemon without k8s or on a gateway nobody chose. A rollback
# that cannot put the old state back warns loudly rather than failing twice.
town_rollback() {
  if [ "$town_entry_before" = 1 ] && ! town_gateway_registered; then
    if town_openshell gateway add "https://127.0.0.1:$GATEWAY_PORT" --local --name "$GATEWAY_NAME" >/dev/null 2>&1; then
      warn "the run stopped while re-registering $GATEWAY_NAME; its previous entry is back in $TOWN_CONFIG"
    else
      warn "the run stopped while re-registering $GATEWAY_NAME and $TOWN_CONFIG has no $GATEWAY_NAME entry; restore it with: openshell gateway add https://127.0.0.1:$GATEWAY_PORT --local --name $GATEWAY_NAME"
    fi
  fi
  # An entry this run added where none existed and that never turned healthy
  # (the town health check failed) does not stay behind. A failure of only the
  # active-gateway restore leaves the working entry in place.
  if [ "$town_entry_before" = 0 ] && [ "$town_unverified" = 1 ] && town_gateway_registered; then
    town_openshell gateway remove "$GATEWAY_NAME" >/dev/null 2>&1 ||
      warn "the unverified $GATEWAY_NAME entry could not be removed from $TOWN_CONFIG; run: openshell gateway remove $GATEWAY_NAME"
  fi
  if [ -n "$town_active_before" ] && [ "$town_active_before" != "$GATEWAY_NAME" ] &&
    ! town_openshell gateway select "$town_active_before" >/dev/null 2>&1; then
    warn "the active gateway in $TOWN_CONFIG was not restored to $town_active_before; run: openshell gateway select $town_active_before"
  fi
}

# The providers command as the failure and the no-flag run print it: from the
# repository root, where the profiles live, with the town's config home.
repo_root="$(cd "$HERE/../../.." && pwd)"
providers_cmd="(cd $repo_root && XDG_CONFIG_HOME=$TOWN_XDG_CONFIG_HOME go run ./cmd/openshell-providers -g $GATEWAY_NAME)"
if [ "$register_town" = 1 ]; then
  town_active_before="$(town_active_gateway)"
  town_entry_before=0
  town_gateway_registered && town_entry_before=1
  if [ -z "$town_active_before" ]; then
    warn "no active gateway is named in $TOWN_CONFIG; $GATEWAY_NAME becomes the active gateway (openshell gateway select <name> to change it)"
  fi
  # From the remove to the add the config has no k8s entry, so the EXIT trap
  # owns putting it back; town_rollback_pending arms it and the successful add
  # disarms it. The old entry is removed before the new certificates are
  # written, so a stale entry never points at the new cluster's certificates.
  town_rollback_pending=1
  if [ "$town_entry_before" = 1 ]; then
    town_openshell gateway remove "$GATEWAY_NAME" >/dev/null ||
      die "cannot remove the stale $GATEWAY_NAME entry from $TOWN_CONFIG"
  fi
  export_certs "$TOWN_CONFIG/gateways/$GATEWAY_NAME/mtls"
  town_openshell gateway add "https://127.0.0.1:$GATEWAY_PORT" --local --name "$GATEWAY_NAME" ||
    die "cannot register $GATEWAY_NAME in $TOWN_CONFIG"
  if [ -n "$town_active_before" ] && [ "$town_active_before" != "$GATEWAY_NAME" ]; then
    town_openshell gateway select "$town_active_before" ||
      die "$GATEWAY_NAME is registered in $TOWN_CONFIG but the active gateway could not be restored to $town_active_before; run: openshell gateway select $town_active_before"
    active_after="$(town_active_gateway)"
    [ "$active_after" = "$town_active_before" ] ||
      die "$GATEWAY_NAME is registered in $TOWN_CONFIG but the active gateway is $active_after, not $town_active_before; run: openshell gateway select $town_active_before"
  fi
  # The export above can land between two rewrites of the secrets, so the town
  # copy is only accepted once the gateway is healthy under the TOWN config,
  # like the private copy: re-export and retry, bounded. A failure here leaves
  # the rollback armed, so the previous entry and active gateway come back.
  town_unverified=1
  town_tries="${GT_K8S_CERT_TRIES:-30}"
  until town_info="$(town_openshell -g "$GATEWAY_NAME" gateway info 2>&1 || true)"; gateway_healthy "$town_info"; do
    town_tries=$((town_tries - 1))
    [ "$town_tries" -gt 0 ] ||
      die "$GATEWAY_NAME is not healthy under $TOWN_CONFIG: $(tr '\n' ' ' <<<"$town_info" | tr -s ' ' | cut -c1-160)"
    say "town copy not healthy yet; re-exporting its client certificates ($town_tries tries left)"
    export_certs "$TOWN_CONFIG/gateways/$GATEWAY_NAME/mtls"
    sleep "$interval"
  done
  town_unverified=0
  town_rollback_pending=0
  say "registered $GATEWAY_NAME in $TOWN_CONFIG (active gateway: $(town_active_gateway))"
  # From the repository root, where it finds the profiles, against the key files
  # under the town's config home; after the entry is healthy and its rollback
  # disarmed, so a failed run here leaves the k8s entry registered. It leaves an
  # existing provider alone, so every --register-town run calls it.
  (cd "$repo_root" && XDG_CONFIG_HOME="$TOWN_XDG_CONFIG_HOME" go run ./cmd/openshell-providers -g "$GATEWAY_NAME") ||
    die "the $GATEWAY_NAME providers were not created; run again: $providers_cmd"
else
  say "the gateway's providers are created by: $providers_cmd"
fi

say "ready: openshell -g $GATEWAY_NAME ..."
say "export XDG_CONFIG_HOME=$XDG_CONFIG_HOME KUBECONFIG=$KUBECONFIG"
