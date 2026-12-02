package testutil

import (
	"context"
	"fmt"
)

// doltServerVerdictWords says in plain words whether the shared test Dolt server
// stalled or is gone, so a reader can tell a stall from a death (gt-knhj2h 4/6).
// It reads the container state once.
func doltServerVerdictWords(ctx context.Context, state containerState) string {
	if state == nil {
		return "server silent: container state unreadable"
	}
	status, exitCode, _, _, err := state(ctx)
	if err != nil {
		return "server silent: container state unreadable"
	}
	if status == "running" {
		return "server stalled: container running"
	}
	return fmt.Sprintf("server gone: container exited %d", exitCode)
}
