package daemon

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// TestOverrunStopUsageOrder: the stop writes the run's usage once, after the
// sandbox step leaves the transcript copy and before the worktree reset, and a
// failed write is logged without holding the stop.
func TestOverrunStopUsageOrder(t *testing.T) {
	t.Parallel()
	d, buf := newOverrunDaemon(t, false)
	f := newOverrunFake(20*time.Minute, stopSeat)
	f.usageErr = errors.New("disk full")
	var atSandbox, atReset int
	f.removeSandbox = func(overrunSeat) error { atSandbox = len(f.usageWrites); return nil }
	f.resetWorktree = func(overrunSeat) error { atReset = len(f.usageWrites); return nil }
	d.runOverrunGuard(f.seams())
	if atSandbox != 0 || atReset != 1 || len(f.usageWrites) != 1 {
		t.Fatalf("usage writes at sandbox %d, at reset %d, total %d; want 0, 1, 1", atSandbox, atReset, len(f.usageWrites))
	}
	if got := f.usageWrites[0]; got.Rig != stopSeat.Rig || got.Polecat != stopSeat.Polecat {
		t.Errorf("usage written for %s/%s, want %s/%s", got.Rig, got.Polecat, stopSeat.Rig, stopSeat.Polecat)
	}
	if !strings.Contains(buf.String(), "usage write for "+stopSeat.Bead+": disk full") {
		t.Errorf("log lacks the usage-write failure:\n%s", buf.String())
	}
}

// TestOverrunStopUsageHeldStopDoesNotCall: a stop held at its session stop,
// before the sandbox step, never reaches the usage write.
func TestOverrunStopUsageHeldStopDoesNotCall(t *testing.T) {
	t.Parallel()
	d, buf := newOverrunDaemon(t, false)
	f := newOverrunFake(20*time.Minute, stopSeat)
	f.failOn = map[string]error{"stop": errors.New("refused")}
	d.runOverrunGuard(f.seams())
	if len(f.usageWrites) != 0 {
		t.Errorf("usage writes = %v, want none: the stop held before its sandbox step", f.usageWrites)
	}
	if !strings.Contains(buf.String(), "session stop failed") {
		t.Errorf("the stop did not hold at its session stop:\n%s", buf.String())
	}
}
