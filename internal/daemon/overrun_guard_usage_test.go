package daemon

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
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

// TestOverrunStopUsageOnce: a stop retried on a later tick because a step after
// the usage write keeps failing writes the seat's usage once; the stamp the
// first tick saves keeps the retry from calling the seam again.
func TestOverrunStopUsageOnce(t *testing.T) {
	t.Parallel()
	d, _ := newOverrunDaemon(t, false)
	f := newOverrunFake(20*time.Minute, stopSeat)
	f.failOn = map[string]error{"retire": errors.New("disk full")}
	d.runOverrunGuard(f.seams())
	if len(f.usageWrites) != 1 {
		t.Fatalf("usage writes after the first tick = %d, want 1", len(f.usageWrites))
	}
	// The next tick resumes the stop at the step that failed and finishes it.
	f.seats, f.calls, f.failOn = nil, nil, nil
	f.now = f.now.Add(time.Minute)
	d.runOverrunGuard(f.seams())
	if len(f.usageWrites) != 1 {
		t.Errorf("usage writes after the retried tick = %d, want 1: the stop must remember the step ran", len(f.usageWrites))
	}
	if st, _ := readOverrunState(d.config.TownRoot, stopSeat.Bead); st.StoppedAt.IsZero() {
		t.Error("the retried tick did not finish the stop")
	}
}

// TestOverrunStopUsageOnceOldStateRuns: a stop state saved before the usage
// stamp existed has no usage_written_at key. It decodes with the zero time
// rather than reading as already written, so the resumed stop runs the step and
// stamps it.
func TestOverrunStopUsageOnceOldStateRuns(t *testing.T) {
	t.Parallel()
	d, _ := newOverrunDaemon(t, false)
	f := newOverrunFake(21 * time.Minute) // the stop resumes from its state

	path, err := overrunStatePath(d.config.TownRoot, stopSeat.Bead)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	// The pre-change progress: begun, session stopped, no usage stamp.
	at := overrunSlung.Format(time.RFC3339Nano)
	old, err := json.Marshal(map[string]string{
		"bead": stopSeat.Bead, "rig": stopSeat.Rig, "polecat": stopSeat.Polecat,
		"stop_began_at": at, "session_stopped_at": at,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, old, 0o644); err != nil {
		t.Fatal(err)
	}
	if st, err := readOverrunState(d.config.TownRoot, stopSeat.Bead); err != nil || !st.UsageWrittenAt.IsZero() {
		t.Fatalf("old state decoded (err %v, stamp %v), want the zero time", err, st.UsageWrittenAt)
	}

	d.runOverrunGuard(f.seams())

	if len(f.usageWrites) != 1 {
		t.Fatalf("usage writes = %d, want 1: an old state leaves the step to run", len(f.usageWrites))
	}
	if st, err := readOverrunState(d.config.TownRoot, stopSeat.Bead); err != nil || st.UsageWrittenAt.IsZero() {
		t.Errorf("stamp after the stop (err %v) = %v, want the write recorded", err, st.UsageWrittenAt)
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
