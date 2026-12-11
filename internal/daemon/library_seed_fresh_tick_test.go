package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	agentconfig "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/polecat/cachevol"
)

// TestLibrarySeedFreshTick pins the cadence gate, each gate that stops the tick
// with nothing to list, and the two read failures that log one line. Every row
// is a town where only its own gate can stop the tick.
func TestLibrarySeedFreshTick(t *testing.T) {
	t.Parallel()
	seeded := librarySeedProfiles("http://forgejo:3000/go", "gt.local/devops")
	key := cachevol.VersionsKey(map[string][]string{"gt.local/devops": {"v1.0.0"}})
	apply := agentconfig.DiskMaintenanceModeApply
	for _, tc := range []struct {
		name     string
		profiles map[string]agentconfig.SandboxProfile
		mode     string
		active   bool // patrols.disk_maintenance.enabled
		trim     bool // diskMaintTrimRunning
		readErr  bool // the town settings do not parse
		at       []time.Duration
		want     []int // listings each tick adds
		wantRun  bool  // the tick records a run
		wantLogs int   // lines the tick logs
	}{
		{"inside the cadence lists nothing, at the cadence lists once", seeded, apply, true, false, false, []time.Duration{0, time.Minute, 2 * time.Minute}, []int{1, 0, 1}, true, 0},
		{"a town with no seeded claim lists nothing and records no run", nil, apply, true, false, false, []time.Duration{0}, []int{0}, false, 0},
		{"dry run lists nothing", seeded, agentconfig.DiskMaintenanceModeDryRun, true, false, false, []time.Duration{0}, []int{0}, false, 0},
		{"an inactive patrol lists nothing", seeded, apply, false, false, false, []time.Duration{0}, []int{0}, false, 0},
		{"a trim pass in flight lists nothing", seeded, apply, true, true, false, []time.Duration{0}, []int{0}, false, 0},
		{"an unreadable profile read logs once and records the run", seeded, apply, true, false, true, []time.Duration{0, time.Minute}, []int{0, 0}, true, 1},
		{"an invalid mode logs once and records the run", seeded, "bogus", true, false, false, []time.Duration{0, time.Minute}, []int{0, 0}, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newCacheTrimFixture(t, tc.mode, nil)
			f.d.diskMaint.dispatch = func(fn func()) { fn() } // the listing is counted before the tick returns
			f.d.patrolConfig.Patrols.DiskMaintenance.Enabled = tc.active
			f.d.diskMaintTrimRunning.Store(tc.trim)
			f.d.diskMaintenanceRun.record(diskMaintNow)
			f.d.diskMaintSchedule.record(diskMaintCacheTrimName, diskMaintNow)
			f.d.setLibraryKnownKey(key)
			writeLibrarySeedSettings(t, f.d.config.TownRoot, tc.profiles, tc.readErr)
			calls := 0
			f.d.diskMaint.libraryVersions = func(context.Context, string, string) ([]string, error) {
				calls++
				return []string{"v1.0.0"}, nil
			}
			for i, off := range tc.at {
				before, now := calls, diskMaintNow.Add(off)
				f.d.diskMaint.now = func() time.Time { return now }
				f.d.runDiskMaintenance()
				if n := calls - before; n != tc.want[i] {
					t.Errorf("the tick at %s listed %d time(s), want %d", off, n, tc.want[i])
				}
			}
			forced := f.d.diskMaintSchedule.cacheTrimDue(diskMaintNow.Add(time.Minute), time.Hour)
			if ran := len(f.cli.recorded()); forced || ran != 0 {
				t.Errorf("forced the trim: %v; ran %d kubectl call(s)", forced, ran)
			}
			if got := !f.d.diskMaintSchedule.lastRunAt(librarySeedFreshName).IsZero(); got != tc.wantRun {
				t.Errorf("recorded a run: %v, want %v", got, tc.wantRun)
			}
			if got := strings.Count(f.log.String(), "library seed freshness not checked"); got != tc.wantLogs {
				t.Errorf("logged the freshness line %d time(s), want %d: %q", got, tc.wantLogs, f.log.String())
			}
		})
	}
}
