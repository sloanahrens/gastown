package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/steveyegge/gastown/internal/update"
)

// nodePruneKubeTimeout bounds the ListJSON and Apply calls of a node-prune run. The run
// is on the heartbeat, so a cluster that does not answer costs this much and no more.
const nodePruneKubeTimeout = 30 * time.Second

// kubectlNodePrune drives the node-prune Job with kubectl. It names no context, so
// in a pod kubectl uses the pod's service account, as kubectlUpdateJob does. The
// manifest is written under dir first, because update.RunFunc has no stdin.
type kubectlNodePrune struct {
	dir string
	run update.RunFunc

	// onPanic, when set, receives a panic recovered in a wait goroutine. No production
	// caller sets it yet: the bead that adds one wires d.noteHeartbeatStepPanic("patrol:node_image_prune", r).
	onPanic func(r any)
}

// nodePruneWaitTimeout bounds WaitComplete: the Job's 900 second deadline, kubectl's
// own --timeout of 960 seconds, and a 60 second margin, so a Job that outlives its
// deadline is answered by kubectl's timeout and not by the kill.
const nodePruneWaitTimeout = (nodeImagePruneDeadlineSec+60)*time.Second + 60*time.Second

// nodePruneCallTimeout bounds the Logs and Delete calls of a node-prune run.
const nodePruneCallTimeout = 120 * time.Second

// The assertion checks that kubectlNodePrune satisfies nodePruneKube.
var _ nodePruneKube = kubectlNodePrune{}

// nodePruneErrHeadMax bounds how much of kubectl's answer an error carries.
const nodePruneErrHeadMax = 300

// nodePruneErrHead returns the head of kubectl's answer for an error: at most
// nodePruneErrHeadMax bytes, every control byte turned to a space, cut at a rune
// boundary with "..." where it was cut. The reason kubectl gave tells a Forbidden,
// an AlreadyExists and a policy denial apart in the log; the ledger records no error
// text (gt-eg0ji0).
func nodePruneErrHead(out string) string {
	head := []byte(out)
	for i, c := range head {
		if c < 0x20 || c == 0x7f {
			head[i] = ' '
		}
	}
	if len(head) <= nodePruneErrHeadMax {
		return string(head)
	}
	cut := nodePruneErrHeadMax
	for cut > 0 && !utf8.RuneStart(head[cut]) {
		cut--
	}
	return string(head[:cut]) + "..."
}

// ListJSON returns the gt namespace's Jobs, Deployments and Pods as kubectl's JSON
// object. A non-zero exit is an error naming the verb, the status and the head of
// kubectl's answer (gt-d4zhkq). The bound is a context deadline, not
// --request-timeout (see kubectlUpdateJob.CreateJob).
func (k kubectlNodePrune) ListJSON(ctx context.Context) ([]byte, error) {
	bounded, cancel := context.WithTimeout(ctx, nodePruneKubeTimeout)
	defer cancel()
	out, exit, err := k.run(bounded, "", nil, "kubectl", "-n", nodeImagePruneNamespace, "get", "job,deploy,pod", "-o", "json")
	if err != nil {
		return nil, fmt.Errorf("running kubectl get: %w", err)
	}
	if exit != 0 {
		return nil, fmt.Errorf("kubectl get of the gt namespace exited %d: %s", exit, nodePruneErrHead(out))
	}
	return listJSONObject("get", out)
}

// listJSONObject returns the one JSON object in kubectl's answer to verb. kubectl
// prints a deprecation warning on stdout and still exits 0, so the object is not the
// whole answer: lines before the first line that begins with "{" are skipped, one
// value is decoded and what follows is ignored. An answer with no such line, or a
// value that does not decode, is an error naming the verb, because a prune with no
// list must not run.
func listJSONObject(verb, out string) ([]byte, error) {
	start := -1
	for off := 0; off < len(out); {
		end := strings.IndexByte(out[off:], '\n')
		if end < 0 {
			end = len(out)
		} else {
			end += off
		}
		if strings.HasPrefix(out[off:end], "{") {
			start = off
			break
		}
		off = end + 1
	}
	if start < 0 {
		return nil, fmt.Errorf("kubectl %s answered no JSON object", verb)
	}
	var object json.RawMessage
	if err := json.NewDecoder(strings.NewReader(out[start:])).Decode(&object); err != nil {
		// The decoder's error quotes a byte of kubectl's answer, so it is not wrapped.
		return nil, fmt.Errorf("kubectl %s answered a JSON object that does not decode", verb)
	}
	return object, nil
}

// nodePruneManifestName names the manifest file by its content. Two applies of one
// manifest share a name and hold the same bytes; two different manifests never do.
func nodePruneManifestName(manifest []byte) string {
	sum := sha256.Sum256(manifest)
	return "node-prune-" + hex.EncodeToString(sum[:8]) + ".yaml"
}

// Apply creates the node-prune Job from manifest. The manifest is written under the
// update directory and removed when Apply returns. A non-zero exit is an error naming
// the verb, the status and the head of kubectl's answer (gt-d4zhkq).
func (k kubectlNodePrune) Apply(ctx context.Context, manifest []byte) error {
	if err := os.MkdirAll(k.dir, 0o700); err != nil {
		return fmt.Errorf("create the update directory %s: %w", k.dir, err)
	}
	path := filepath.Join(k.dir, nodePruneManifestName(manifest))
	// Registered before the write, so a partial write is removed too. A manifest that
	// cannot be removed stays under the update directory; the caller acts on the apply's
	// result, so a failed cleanup is not reported as a failed apply.
	defer os.Remove(path)
	if err := os.WriteFile(path, manifest, 0o600); err != nil {
		return fmt.Errorf("write the node-prune manifest: %w", err)
	}

	bounded, cancel := context.WithTimeout(ctx, nodePruneKubeTimeout)
	defer cancel()
	out, exit, err := k.run(bounded, "", nil, "kubectl", "-n", nodeImagePruneNamespace, "create", "-f", path)
	if err != nil {
		return fmt.Errorf("running kubectl create: %w", err)
	}
	if exit != 0 {
		return fmt.Errorf("kubectl create of the node-prune Job exited %d: %s", exit, nodePruneErrHead(out))
	}
	return nil
}

// runBounded runs one kubectl call under a deadline of limit. A call that outlives it
// was killed and is an error naming the verb and the limit. A deadline the exec reports
// while the caller's own context has ended is the caller's, so it wraps the deadline
// without naming the limit. update.ExecRun reports a killed process as its own error,
// not ctx.Err(), so the bound's state is read too.
func (k kubectlNodePrune) runBounded(ctx context.Context, limit time.Duration, verb string, args ...string) (string, int, error) {
	bounded, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	out, exit, err := k.run(bounded, "", nil, "kubectl", args...)
	if err == nil {
		return out, exit, nil
	}
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() != nil {
		return "", -1, fmt.Errorf("kubectl %s ended when the caller's context did: %w", verb, err)
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(bounded.Err(), context.DeadlineExceeded) {
		return "", -1, fmt.Errorf("kubectl %s did not finish within its %ds deadline: %w", verb, int64(limit/time.Second), context.DeadlineExceeded)
	}
	return "", -1, fmt.Errorf("running kubectl %s: %w", verb, err)
}

// WaitComplete blocks until the node-prune Job completes or fails, under
// nodePruneWaitTimeout. kubectl's own timeout is the Job's deadline plus 60 seconds.
// The Job has backoffLimit 0, so a helper that fails at once leaves a Failed Job
// that never becomes complete; waiting only on complete would hold for kubectl's
// whole timeout. Two waits run at once under the one bound, one for each condition:
// the first to exit 0 decides, the other kubectl is canceled and waited for, and a
// wait that exits non-zero names the condition, the status and the head of kubectl's
// answer (gt-d4zhkq). A Job that reaches neither condition is an error naming both,
// and the deadline error keeps the bound's text.
func (k kubectlNodePrune) WaitComplete(ctx context.Context, name string) error {
	// The waits take the caller's context, not one already carrying this call's bound,
	// so runBounded reads the caller's own deadline when it names one. stop cancels the
	// other wait once the first has decided.
	waits, stop := context.WithCancel(ctx)
	defer stop()
	timeout := "--timeout=" + strconv.Itoa(nodeImagePruneDeadlineSec+60) + "s"

	type waitResult struct {
		condition string
		out       string
		exit      int
		err       error
	}
	results := make(chan waitResult, 2)
	wait := func(condition string) {
		completed := false
		var panicked any
		// Registered first, so it runs last: it answers the caller when the wait did not
		// complete, with the panic value the recover below set (gt-9pljt3).
		defer func() {
			if !completed {
				results <- waitResult{condition: condition, err: fmt.Errorf("kubectl wait: the node-prune wait panicked: %v", panicked)}
			}
		}()
		defer func() {
			if r := recover(); r != nil {
				panicked = r
				if k.onPanic != nil {
					k.onPanic(r)
				}
			}
		}()
		out, exit, err := k.runBounded(waits, nodePruneWaitTimeout, "wait", "-n", nodeImagePruneNamespace, "wait", "--for=condition="+condition, "job/"+name, timeout)
		results <- waitResult{condition: condition, out: out, exit: exit, err: err}
		completed = true
	}
	go wait("complete")
	go wait("failed")

	// decide reports the condition a wait that exited 0 reached: a Failed Job is an
	// error naming the Job, and a Complete one is a finished prune.
	decide := func(r waitResult) error {
		if r.condition == "failed" {
			return fmt.Errorf("kubectl wait: the node-prune Job %s failed", name)
		}
		return nil
	}

	first := <-results
	if first.err == nil && first.exit == 0 {
		// The Job reached the condition this wait asked for. The other kubectl is
		// canceled and waited for, so none outlives this call.
		stop()
		<-results
		return decide(first)
	}
	// The first wait ended without its condition; the other still may reach its own.
	second := <-results
	if second.err == nil && second.exit == 0 {
		return decide(second)
	}
	if errors.Is(first.err, context.DeadlineExceeded) && errors.Is(second.err, context.DeadlineExceeded) {
		return first.err
	}
	status := func(r waitResult) string {
		if r.err != nil {
			return r.condition + ": " + r.err.Error()
		}
		return fmt.Sprintf("%s: exited %d: %s", r.condition, r.exit, nodePruneErrHead(r.out))
	}
	return fmt.Errorf("kubectl wait: the node-prune Job %s reported neither complete nor failed: %s; %s", name, status(first), status(second))
}

// Logs returns the node-prune Job's log, untrimmed, under nodePruneCallTimeout. A
// non-zero exit is an error naming the verb, the status and the head of kubectl's
// answer (gt-d4zhkq).
func (k kubectlNodePrune) Logs(ctx context.Context, name string) ([]byte, error) {
	out, exit, err := k.runBounded(ctx, nodePruneCallTimeout, "logs", "-n", nodeImagePruneNamespace, "logs", "job/"+name)
	if err != nil {
		return nil, err
	}
	if exit != 0 {
		return nil, fmt.Errorf("kubectl logs of the node-prune Job exited %d: %s", exit, nodePruneErrHead(out))
	}
	return []byte(out), nil
}

// Delete removes the node-prune Job, and succeeds when it is already gone, under
// nodePruneCallTimeout. A non-zero exit is an error naming the verb, the status and
// the head of kubectl's answer (gt-d4zhkq).
func (k kubectlNodePrune) Delete(ctx context.Context, name string) error {
	out, exit, err := k.runBounded(ctx, nodePruneCallTimeout, "delete", "-n", nodeImagePruneNamespace, "delete", "job", name, "--ignore-not-found", "--wait=true")
	if err != nil {
		return err
	}
	if exit != 0 {
		return fmt.Errorf("kubectl delete of the node-prune Job exited %d: %s", exit, nodePruneErrHead(out))
	}
	return nil
}
