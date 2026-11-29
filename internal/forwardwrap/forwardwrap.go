// Package forwardwrap holds the shell wrapper a launchd job runs to keep a
// kubectl port-forward on one Running pod of a Service.
package forwardwrap

// Script is the wrapper, run as "/bin/sh -c Script sh client context namespace
// service bind port": $1 to $6 are those values, kept as positional arguments, so
// no value is ever read as script text, and $0 is the sh placeholder.
//
// It forwards the port to the first Running pod labeled
// app.kubernetes.io/name=<service> in the background, and starts a matching
// wait --for=delete that kills the forward, so a pod replaced by a roll ends
// the script. A forward that ends first also ends the script: it kills the
// watcher and the wait it started, so no process outlives the script, and
// launchd's KeepAlive restarts it to resolve a new pod. Both the pod's
// deletion and the forward's own end exit 1. A TERM to the script itself, as
// launchd's stop sends, kills the watcher and the forward, waits for both, and
// exits 1.
// When the get finds no pod, it names the selector on stderr and exits 1
// before starting a forward.
const Script = `pod=$("$1" --context="$2" --namespace="$3" get pods -l "app.kubernetes.io/name=$4" --field-selector=status.phase=Running -o name | head -n 1)
[ -n "$pod" ] || { echo "no Running pod for app.kubernetes.io/name=$4" >&2; exit 1; }
"$1" --context="$2" --namespace="$3" port-forward --address="$5" "$pod" "$6":"$6" &
p=$!
{ trap 'kill "$w" 2>/dev/null; exit' TERM
"$1" --context="$2" --namespace="$3" wait --for=delete "$pod" --timeout=8760h &
w=$!
wait "$w"
kill "$p"
} &
t=$!
trap 'kill "$t" "$p" 2>/dev/null; wait "$t" 2>/dev/null; wait "$p" 2>/dev/null; exit 1' TERM
wait "$p"
kill "$t" 2>/dev/null
wait "$t" 2>/dev/null
exit 1`
