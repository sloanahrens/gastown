package cmd

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/steveyegge/gastown/internal/done"
	"github.com/steveyegge/gastown/internal/land"
)

// seatPresubmitBudget bounds a seat's gate run, so a gate that hangs reports as
// could-not-run instead of holding the seat open.
const seatPresubmitBudget = 10 * time.Minute

// seatPresubmitFor runs the seat's pre-submit gate when its settings name a command; an empty command runs nothing.
func seatPresubmitFor(cwd string, read func(cwd string) (string, error), build func(dir, command string) (land.Gate, error), out io.Writer, note *string) error {
	command, err := read(cwd)
	if err != nil {
		return fmt.Errorf("the seat's settings could not be read: %w", err)
	}
	if command == "" {
		return nil
	}
	gate, err := build(cwd, command)
	if err != nil {
		return err
	}
	n, err := runSeatPresubmit(context.Background(), cwd, gate, out)
	if err != nil {
		return err
	}
	if note != nil {
		*note = n
	}
	return nil
}

// runSeatPresubmit runs a seat's own pre-submit gate in dir: a pass returns
// the note, a red gate the failing step, tail and fix, an unrunnable one its error.
func runSeatPresubmit(ctx context.Context, dir string, gate land.Gate, _ io.Writer) (note string, err error) {
	ctx, cancel := context.WithTimeout(ctx, seatPresubmitBudget)
	defer cancel()
	res := gate.Run(ctx, dir)
	if res.Err != nil {
		return "", fmt.Errorf("the seat presubmit gate could not run; this is not a verdict on the change, so re-run gt done once, and escalate (gt escalate -s medium) if it repeats: %w", res.Err)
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
