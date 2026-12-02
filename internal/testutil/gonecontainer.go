package testutil

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// containerState reads how a started container ended.
type containerState func(ctx context.Context) (status string, exitCode int, oomKilled bool, finished time.Time, err error)

// containerLog reads a dead container's log tail.
type containerLog func(ctx context.Context) (string, error)

// goneContainerDetail says how a dead test Dolt container ended, so a sweep failure names the death rather than only its absence, and appends the container's log tail (gt-t34tct, gt-albqs7).
func goneContainerDetail(ctx context.Context, state containerState, logTail containerLog) string {
	if state == nil {
		return "no shared Dolt container was started"
	}
	detail := containerStateDetail(ctx, state)
	if logTail == nil {
		return detail
	}
	tail, logErr := logTail(ctx)
	return withContainerLogs(errors.New(detail), tail, logErr).Error()
}

// containerStateDetail names the state read's outcome, including its failure, so a failed read does not stop the log tail read that follows.
func containerStateDetail(ctx context.Context, state containerState) string {
	status, exitCode, oomKilled, finished, err := state(ctx)
	if err != nil {
		return fmt.Sprintf("container state unavailable: %v", err)
	}
	oom := "not OOM-killed"
	if oomKilled {
		oom = "OOM-killed"
	}
	detail := fmt.Sprintf("status %s, exit code %d, %s", status, exitCode, oom)
	if finished.IsZero() {
		return detail + ", finish time not reported"
	}
	return detail + ", finished " + finished.UTC().Format(time.RFC3339)
}
