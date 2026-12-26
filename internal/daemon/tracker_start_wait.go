package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jonboulle/clockwork"
)

// errTrackerWaitStopped is the cause of a tracker wait whose pause ended; that wait never returns nil.
var errTrackerWaitStopped = errors.New("tracker wait stopped")

// waitForTracker calls ready until it returns nil, pausing interval between failed
// probes. Once bound has passed on clk, it returns the last probe error wrapped.
func waitForTracker(ctx context.Context, clk clockwork.Clock, ready func(context.Context) error, pause func(context.Context, time.Duration) bool, bound, interval time.Duration) error {
	start := clk.Now()
	for {
		err := ready(ctx)
		if err == nil {
			return nil
		}
		if clk.Since(start) >= bound {
			return fmt.Errorf("tracker not ready within %s: %w", bound, err)
		}
		if !pause(ctx, interval) {
			return fmt.Errorf("%w: last probe: %w", errTrackerWaitStopped, err)
		}
	}
}

// pauseOnClock returns a pause that waits on clk, and reports false if ctx ends first.
func pauseOnClock(clk clockwork.Clock) func(context.Context, time.Duration) bool {
	return func(ctx context.Context, wait time.Duration) bool {
		timer := clk.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-timer.Chan():
			return true
		case <-ctx.Done():
			return false
		}
	}
}
