package testutil

import (
	"context"
	"fmt"
	"time"
)

// containerState reads how a started container ended.
type containerState func(ctx context.Context) (status string, exitCode int, oomKilled bool, finished time.Time, err error)

// goneContainerDetail says how a dead test Dolt container ended, so a sweep failure names the death rather than only its absence (gt-t34tct).
func goneContainerDetail(ctx context.Context, state containerState) string {
	if state == nil {
		return "no shared Dolt container was started"
	}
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
