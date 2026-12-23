package daemon

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestRunEscalationClosePass(t *testing.T) {
	t.Parallel()

	const skipLine = "escalation_close: skipped, a patrol_scan tick is running"

	t.Run("patrol active and flag free runs the pass, returns true and releases the flag", func(t *testing.T) {
		t.Parallel()
		var flag atomic.Bool
		runs := 0
		var logs []string
		got := runEscalationClosePass(&flag,
			func() bool { return true },
			func() {
				runs++
				if !flag.Load() {
					t.Errorf("flag = false while the pass runs, want held")
				}
			},
			func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
		)
		if !got {
			t.Fatalf("runEscalationClosePass = false, want true for an active patrol and a free flag")
		}
		if runs != 1 {
			t.Fatalf("pass ran %d times, want 1", runs)
		}
		if flag.Load() {
			t.Fatalf("flag still held after the pass, want released")
		}
		if len(logs) != 0 {
			t.Fatalf("logged %q, want nothing", logs)
		}
	})

	t.Run("patrol inactive runs nothing, logs nothing and returns false", func(t *testing.T) {
		t.Parallel()
		var flag atomic.Bool
		runs := 0
		var logs []string
		got := runEscalationClosePass(&flag,
			func() bool { return false },
			func() { runs++ },
			func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
		)
		if got {
			t.Fatalf("runEscalationClosePass = true, want false for an inactive patrol")
		}
		if runs != 0 {
			t.Fatalf("pass ran %d times for an inactive patrol, want 0", runs)
		}
		if len(logs) != 0 {
			t.Fatalf("logged %q for an inactive patrol, want nothing", logs)
		}
		if flag.Load() {
			t.Fatalf("flag taken by an inactive patrol, want free")
		}
	})

	t.Run("flag held logs the skip, runs nothing and returns false", func(t *testing.T) {
		t.Parallel()
		var flag atomic.Bool
		flag.Store(true)
		runs := 0
		var logs []string
		got := runEscalationClosePass(&flag,
			func() bool { return true },
			func() { runs++ },
			func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
		)
		if got {
			t.Fatalf("runEscalationClosePass = true, want false for a held flag")
		}
		if runs != 0 {
			t.Fatalf("pass ran %d times under a held flag, want 0", runs)
		}
		if len(logs) != 1 || logs[0] != skipLine {
			t.Fatalf("logs = %q, want exactly [%q]", logs, skipLine)
		}
		if !flag.Load() {
			t.Fatalf("flag released by a caller that never took it, want still held")
		}
	})
}

// A panic in the close pass ends the pass, not the daemon: it is recorded as
// patrol:escalation_close_pass and the running flag is free (gt-5s29no). The
// trigger binds the live daemon, so it has no injectable seam. A daemon with no
// config panics in the active gate (patrolScanDue reads d.config.TownRoot)
// before the flag is taken or any I/O runs.
func TestPatrolGuardEscalationClosePass(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		d := &Daemon{
			logger: discardLogger,
			patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{
				PatrolScan: &PatrolScanConfig{Enabled: true},
			}},
		}
		before := d.clk().Now()

		d.triggerEscalationClosePass()
		synctest.Wait()

		if d.patrolScanRunning.Load() {
			t.Error("patrolScanRunning is still true after the pass ended")
		}
		recs := d.heartbeatPanics.since(before)
		if len(recs) != 1 || recs[0].step != "patrol:escalation_close_pass" {
			t.Errorf("heartbeat panics = %+v, want one patrol:escalation_close_pass record", recs)
		}
	})
}

// TestEscalationCloseWanted pins the close pass's yield to a due patrol_scan
// pass (gt-832yyv): only an active patrol whose next pass is not due is wanted.
func TestEscalationCloseWanted(t *testing.T) {
	t.Parallel()

	const dueLine = "escalation_close: skipped, the patrol_scan pass is due"
	now := time.Date(2026, 11, 28, 16, 13, 16, 0, time.UTC)
	const interval = 10 * time.Minute

	for _, tc := range []struct {
		name     string
		enabled  bool
		since    time.Duration
		want     bool
		wantLine string
	}{
		{"run inside the interval is wanted", true, 3 * time.Minute, true, ""},
		{"run a full interval ago is not wanted and logs the due line", true, interval, false, dueLine},
		{"inactive patrol is not wanted and logs nothing", false, interval, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			townRoot := patrolDueTown(t)
			savePatrolLastRunForTest(t, townRoot, now.Add(-tc.since))
			d, logs := newTestDaemon(townRoot)
			d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{PatrolScan: &PatrolScanConfig{Enabled: tc.enabled, IntervalStr: interval.String()}}}

			if got := d.escalationCloseWanted(now); got != tc.want {
				t.Errorf("escalationCloseWanted = %v, want %v", got, tc.want)
			}
			if got := strings.TrimSpace(logs.String()); got != tc.wantLine {
				t.Errorf("logged %q, want %q", got, tc.wantLine)
			}
		})
	}
}
