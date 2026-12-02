package testutil

import (
	"context"
	"fmt"
	"io"
)

// reportContainerAtFinish says how the shared test Dolt container ended when
// the test binary exits non-zero, so a run whose later bd call found no
// container still names its death (gt-5bbmmm). A read that fails is part of
// the text; a passing run writes nothing, and the exit code never changes.
func reportContainerAtFinish(w io.Writer, code int, state containerState, logTail containerLog) {
	if code == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), goneContainerReadTimeout)
	defer cancel()
	fmt.Fprintf(w, "shared test Dolt container at exit (test binary exit code %d): %s\n",
		code, goneContainerDetail(ctx, state, logTail))
}
