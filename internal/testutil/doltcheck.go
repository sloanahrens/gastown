package testutil

import (
	"context"
	"fmt"
	"testing"
)

// checkSharedDoltServer makes a stalled or dead shared test Dolt server cost one
// failing test per package, not one per test: a recorded verdict fails t before
// the probe, and a failing probe records the probe error, state and log tail.
func checkSharedDoltServer(t testing.TB, v *doltVerdict, probe func(context.Context) error, state containerState, logTail containerLog) {
	t.Helper()
	failIfDoltServerFailed(t, v)
	// A real Fatalf never returns; one that does must not probe a failed server.
	if v.current() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), doltProbeDeadline)
	defer cancel()
	err := probe(ctx)
	if err == nil {
		return
	}
	// A stalled probe's ctx is expired, so the reads get their own deadline.
	readCtx, cancelRead := context.WithTimeout(context.Background(), goneContainerReadTimeout)
	defer cancelRead()
	cause := fmt.Errorf("%s: %w\n%s", doltServerVerdictWords(readCtx, state), err, goneContainerDetail(readCtx, state, logTail))
	v.record(cause)
	t.Fatalf("shared test Dolt server unusable: %v", cause)
}
