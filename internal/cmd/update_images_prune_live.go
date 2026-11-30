package cmd

import (
	"context"
	"fmt"
	"time"

	"github.com/steveyegge/gastown/internal/diskmaint"
	"github.com/steveyegge/gastown/internal/update"
)

// pruneLiveReadTimeout bounds the read of the gt namespace's live workloads.
const pruneLiveReadTimeout = 30 * time.Second

// pruneLiveReader returns a reader of the digests the gt namespace's live
// workloads run. A prune keeps those digests, so it never stops a workload's
// own image.
//
// The read names no --context and no --kubeconfig: the prune runs in a pod,
// where kubectl authenticates with the ServiceAccount (gt-ndp5w8).
func pruneLiveReader(run diskmaint.Runner) func(ctx context.Context) (map[string]string, error) {
	return func(ctx context.Context) (map[string]string, error) {
		// The read passes no --request-timeout: in a pod that flag drops
		// kubectl's in-cluster configuration and every request goes to
		// localhost:8080 (gt-8nsq57). The deadline below bounds it instead.
		bounded, cancel := context.WithTimeout(ctx, pruneLiveReadTimeout)
		defer cancel()
		args := []string{"-n", "gt", "get", "deployment,cronjob,job,pod", "-o", "json"}
		out, err := run(bounded, nil, "kubectl", args...)
		if err != nil {
			return nil, fmt.Errorf("the gt namespace's live workload images could not be read: %w", err)
		}
		digests, err := update.PruneLiveDigests(out)
		if err != nil {
			return nil, fmt.Errorf("the gt namespace's live workload images could not be read: %w", err)
		}
		return digests, nil
	}
}
