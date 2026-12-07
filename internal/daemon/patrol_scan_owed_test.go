package daemon

import (
	"fmt"
	"sync/atomic"
	"testing"
)

const owedDeferredLine = "patrol_scan: between-pass sweep deferred, the patrol_scan flag is held"

func TestOwedSweepSweepOrOwe(t *testing.T) {
	t.Parallel()

	t.Run("held flag runs nothing, sets owed and logs", func(t *testing.T) {
		t.Parallel()
		var flag, owed atomic.Bool
		flag.Store(true)
		runs, logged := 0, ""
		sweepOrOwe(&flag, &owed, func() { runs++ }, func(f string, a ...any) { logged = fmt.Sprintf(f, a...) })
		if runs != 0 || !owed.Load() || logged != owedDeferredLine {
			t.Errorf("runs = %d, owed = %t, log = %q; want 0, true, %q", runs, owed.Load(), logged, owedDeferredLine)
		}
	})

	t.Run("free flag runs with owed clear, then releases the flag", func(t *testing.T) {
		t.Parallel()
		var flag, owed atomic.Bool
		owed.Store(true)
		runs, logged := 0, ""
		sweepOrOwe(&flag, &owed, func() {
			runs++
			if owed.Load() || !flag.Load() {
				t.Errorf("owed = %t, flag = %t during run; want false, true", owed.Load(), flag.Load())
			}
		}, func(f string, a ...any) { logged = fmt.Sprintf(f, a...) })
		if runs != 1 || owed.Load() || flag.Load() || logged != "" {
			t.Errorf("runs = %d, owed = %t, flag = %t, log = %q; want 1, false, false, none", runs, owed.Load(), flag.Load(), logged)
		}
	})
}

func TestOwedSweepRunOwedSweep(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name      string
		owed      bool
		wantCalls int
	}{
		{"owed set calls sweep once", true, 1},
		{"owed clear calls nothing", false, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var owed atomic.Bool
			owed.Store(tt.owed)
			calls := 0
			runOwedSweep(&owed, func() { calls++ })
			runOwedSweep(&owed, func() { calls++ })
			if calls != tt.wantCalls || owed.Load() {
				t.Errorf("sweep calls = %d, owed = %t over two releases; want %d, false", calls, owed.Load(), tt.wantCalls)
			}
		})
	}
}
