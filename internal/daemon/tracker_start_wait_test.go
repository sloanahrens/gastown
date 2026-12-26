package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
)

func TestWaitForTracker(t *testing.T) {
	t.Parallel()
	errRefused := errors.New("connect: connection refused")
	const bound, interval = 10 * time.Second, time.Second
	tests := []struct {
		name       string
		failures   int  // failed probes before the first nil; negative never answers
		pauseStops bool // the first pause returns false
		probes     int
		pauses     int
		wantErr    error // nil: the call must return nil
	}{
		{name: "ready at once", probes: 1},
		{name: "ready late", failures: 2, probes: 3, pauses: 2},
		{name: "never ready", failures: -1, probes: 11, pauses: 10, wantErr: errRefused},
		{name: "stopped", failures: 1, pauseStops: true, probes: 1, pauses: 1, wantErr: errTrackerWaitStopped},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clk := newFixedClock()
			probes, pauses := 0, 0
			ready := func(context.Context) error {
				probes++
				if tc.failures < 0 || probes <= tc.failures {
					return errRefused
				}
				return nil
			}
			pause := func(_ context.Context, d time.Duration) bool {
				pauses++
				if d != interval {
					t.Errorf("pause got %s, want %s", d, interval)
				}
				// The cap ends a loop that ignores bound, so a regression fails instead of hanging.
				if tc.pauseStops || pauses > 100 {
					return false
				}
				clk.Advance(d)
				return true
			}
			err := waitForTracker(context.Background(), clk, ready, pause, bound, interval)
			if probes != tc.probes || pauses != tc.pauses {
				t.Fatalf("probes = %d, pauses = %d; want %d, %d", probes, pauses, tc.probes, tc.pauses)
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("waitForTracker() = %v, want %v", err, tc.wantErr)
			}
			if tc.wantErr == errRefused && !strings.Contains(err.Error(), bound.String()) {
				t.Errorf("error %q does not name the bound %s", err, bound)
			}
		})
	}
}

func TestPauseOnClock(t *testing.T) {
	t.Parallel()
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	t.Run("canceled context", func(t *testing.T) {
		t.Parallel()
		if pauseOnClock(newFixedClock())(canceled, time.Minute) {
			t.Error("pause returned true for a canceled context on an unadvanced fake clock, want false")
		}
	})
	t.Run("zero wait", func(t *testing.T) {
		t.Parallel()
		// A fake clock fires a timer only on Advance, so this row uses the real clock.
		if !pauseOnClock(clockwork.NewRealClock())(context.Background(), 0) {
			t.Error("pause returned false for a zero wait with a live context, want true")
		}
	})
}
