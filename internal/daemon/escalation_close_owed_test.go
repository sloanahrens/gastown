package daemon

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/steveyegge/gastown/internal/session"
)

// TestEscalationCloseOwed pins that the escalation-close pass runs no
// between-pass sweep when none is owed and none when the patrol_scan flag is
// held (gt-wpigb5), and runs the owed sweep as soon as it releases the flag
// (gt-ibwibu). A pass that runs the sweep removes the stale registry record, so
// a record still registered afterwards is a sweep that did not run; the held
// row's owed sweep must survive for a release that actually happens.
func TestEscalationCloseOwed(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name                    string
		owed, patrolScanRunning bool
		wantLeft                int
		wantOwed                bool
	}{
		{name: "not owed", wantLeft: 1},
		{name: "flag held", owed: true, patrolScanRunning: true, wantLeft: 1, wantOwed: true},
		{name: "owed", owed: true, wantLeft: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRecordReap(t, recordReapOpts{age: sandboxRecordGrace + time.Minute, gateway: "gw1"})
				town := r.town
				d := r.host.d
				d.sandboxExists = r.host.sandboxExists
				d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{
					PatrolScan: &PatrolScanConfig{Enabled: true},
				}}
				// A run inside the interval, or the close pass yields to a due
				// full patrol_scan pass and never reaches the flag.
				savePatrolLastRunForTest(t, town, time.Now())
				d.patrolScanRunning.Store(tc.patrolScanRunning)
				d.patrolScanSweepOwed.Store(tc.owed)

				d.triggerEscalationClosePass()
				synctest.Wait()

				if left := len(session.ListSandboxSessions(town)); left != tc.wantLeft {
					t.Errorf("registry records left = %d, want %d: the owed sweep removes the stale record", left, tc.wantLeft)
				}
				if got := d.patrolScanSweepOwed.Load(); got != tc.wantOwed {
					t.Errorf("patrolScanSweepOwed = %v after the pass, want %v", got, tc.wantOwed)
				}
			})
		})
	}
}
