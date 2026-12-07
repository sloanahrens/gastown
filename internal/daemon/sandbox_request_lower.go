package daemon

// A sandbox waiting for its landing still holds its seat-sized requests, so the
// scheduler cannot place the next seat (gt-qi8zia, gt-qq9nkk).

import (
	"context"
	"fmt"
	"strings"
)

const (
	// sandboxRequestLowerNamespace is where the seat sandbox pods run.
	sandboxRequestLowerNamespace = "openshell"
	// sandboxRequestLowerPodPrefix marks a seat's sandbox pod name.
	sandboxRequestLowerPodPrefix = "default--"
	// sandboxRequestLowerBody is a strategic merge patch that sets only the
	// agent container's requests: 10m of CPU and 64Mi of memory. It names no
	// limit, so the patch leaves the container's limits as they are.
	sandboxRequestLowerBody = `{"spec":{"containers":[{"name":"agent","resources":{"requests":{"cpu":"10m","memory":"64Mi"}}}]}}`
)

// lowerSandboxCPURequest lowers the agent container's requests in one seat
// sandbox pod to 10m of CPU and 64Mi of memory, in namespace openshell and the
// sandbox context the call names. kubeconfig is the caller's file, never a path
// built here. A refusal from the resize subresource is returned naming the pod,
// never read as a lowered request.
func (d *Daemon) lowerSandboxCPURequest(ctx context.Context, kubeconfig, pod string) error {
	if strings.TrimSpace(pod) == "" {
		return fmt.Errorf("lowering a sandbox request: the pod name is empty")
	}
	if !strings.HasPrefix(pod, sandboxRequestLowerPodPrefix) {
		return fmt.Errorf("lowering a sandbox request: pod %q is not a seat sandbox (no %s prefix)", pod, sandboxRequestLowerPodPrefix)
	}
	_, err := d.cacheTrimKubectl(ctx, kubeconfig,
		"patch", "pod", pod,
		"--namespace", sandboxRequestLowerNamespace,
		"--subresource", "resize",
		"--type", "strategic",
		"-p", sandboxRequestLowerBody,
	)
	if err != nil {
		return fmt.Errorf("lowering the requests of sandbox pod %s: %w", pod, err)
	}
	return nil
}
