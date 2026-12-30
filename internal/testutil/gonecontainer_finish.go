package testutil

import (
	"context"
	"fmt"
	"io"
	"time"
)

// reportContainerAtFinish says how the shared test Dolt container ended when
// the test binary exits non-zero, so a run whose later bd call found no
// container still names its death (gt-5bbmmm). A read that fails is part of
// the text; a passing run or one that started no container writes nothing, and
// the exit code never changes.
func reportContainerAtFinish(w io.Writer, code int, state containerState, logTail containerLog) {
	if code == 0 || state == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), goneContainerReadTimeout)
	defer cancel()
	fmt.Fprintf(w, "shared test Dolt container at exit (test binary exit code %d): %s\n",
		code, goneContainerDetail(ctx, state, logTail))
}

// snapshotContainerAtFinish reads how the shared container ended while it
// still exists, and returns reads that replay those values. The dockerContainerReads
// closures do Docker I/O when called, and the teardown removes the container,
// so Finish takes the reads here and reports after the exit code is final.
func snapshotContainerAtFinish(state containerState, logTail containerLog) (containerState, containerLog) {
	if state == nil {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), goneContainerReadTimeout)
	defer cancel()
	status, exitCode, oomKilled, finished, err := state(ctx)
	replayState := func(context.Context) (string, int, bool, time.Time, error) {
		return status, exitCode, oomKilled, finished, err
	}
	if logTail == nil {
		return replayState, nil
	}
	tail, logErr := logTail(ctx)
	return replayState, func(context.Context) (string, error) { return tail, logErr }
}
