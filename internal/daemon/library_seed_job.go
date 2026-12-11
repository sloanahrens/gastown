package daemon

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/steveyegge/gastown/internal/polecat/cachevol"
)

// libraryJobRead reads a library Job's state and the version key it was applied
// for, with cacheTrimJobState's read and state rules. An error names the Job and
// carries kubectl's first stderr line only.
func (d *Daemon) libraryJobRead(ctx context.Context, kubeconfig, namespace, jobName string) (state cacheTrimJobStateKind, appliedKey string, err error) {
	out, stderr, err := d.cacheTrimKubectlRun(ctx, kubeconfig, nil, "get", "job", jobName, "-n", namespace, "-o", "json")
	if err != nil {
		return 0, "", fmt.Errorf("reading the Job %s: %w: %s", jobName, err, cacheTrimFirstLine(string(stderr)))
	}
	// A runner that ignores the context can still answer, and that says nothing about the Job.
	if err = ctx.Err(); err != nil {
		return 0, "", fmt.Errorf("reading the Job %s: %w", jobName, err)
	}
	var job struct {
		Metadata struct {
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
		Status struct {
			Active     int `json:"active"`
			Failed     int `json:"failed"`
			Conditions []struct {
				Type   string `json:"type"`
				Status string `json:"status"`
			} `json:"conditions"`
		} `json:"status"`
	}
	if err = json.Unmarshal(out, &job); err != nil {
		return 0, "", fmt.Errorf("decoding the Job %s: %w", jobName, err)
	}
	var complete, failed bool
	for _, c := range job.Status.Conditions {
		complete = complete || (c.Status == "True" && c.Type == "Complete")
		failed = failed || (c.Status == "True" && c.Type == "Failed")
	}
	switch {
	case complete:
		state = cacheTrimJobStateComplete
	case job.Status.Failed > 0 || failed:
		state = cacheTrimJobStateFailed
	case job.Status.Active > 0:
		state = cacheTrimJobStateActive
	default:
		return 0, "", fmt.Errorf("the Job %s status is none of active, failed or complete", jobName)
	}
	return state, job.Metadata.Annotations[cachevol.LibraryVersionsAnnotation], nil
}
