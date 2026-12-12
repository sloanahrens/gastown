package cmd

import (
	"context"
	"fmt"
	"io"

	"github.com/steveyegge/gastown/internal/done"
	"github.com/steveyegge/gastown/internal/land"
)

// runSeatPresubmit runs a seat's own pre-submit gate in dir: a pass returns
// the note, a red gate the failing step, tail and fix, an unrunnable one its error.
func runSeatPresubmit(ctx context.Context, dir string, gate land.Gate, _ io.Writer) (note string, err error) {
	res := gate.Run(ctx, dir)
	if res.Err != nil {
		return "", fmt.Errorf("the seat presubmit gate could not run: %w", res.Err)
	}
	if !res.Passed {
		step := "gate"
		if n := len(res.Steps); n > 0 {
			step = res.Steps[n-1].Name
		}
		return "", fmt.Errorf("the seat presubmit gate failed at step %s:\n%s\nfix what it names and run gt done again", step, res.FailureTail())
	}
	return done.LocalGateNote(res, 0), nil
}
