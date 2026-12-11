package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	agentconfig "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/polecat/cachevol"
)

// TestLibrarySeedFreshTick pins the cadence gate, each nothing-to-list gate, and the two read failures that log one line.
func TestLibrarySeedFreshTick(t *testing.T) {
	t.Parallel()
	seeded := librarySeedProfiles("http://forgejo:3000/go", "gt.local/devops")
	key := cachevol.VersionsKey(map[string][]string{"gt.local/devops": {"v1.0.0"}})
	for _, tc := range []struct {
		name     string
		profiles map[string]agentconfig.SandboxProfile
		mode     string // "" is the dry-run default
		active   bool   // patrols.disk_maintenance.enabled
		trim     bool   // diskMaintTrimRunning
		readErr  bool   // the town settings do not parse
		at       []time.Duration
		want     []int  // listings each tick adds
		wantLog  string // a line the tick must log
	}{
		{"inside the cadence lists nothing, at the cadence lists once", seeded, agentconfig.DiskMaintenanceModeApply, true, false, false, []time.Duration{0, time.Minute, 2 * time.Minute}, []int{1, 0, 1}, ""},
		{"a town with no seeded claim lists nothing", nil, agentconfig.DiskMaintenanceModeApply, true, false, false, []time.Duration{0}, []int{0}, ""},
		{"dry run lists nothing", nil, "", true, false, false, []time.Duration{0}, []int{0}, ""},
		{"an inactive patrol lists nothing", nil, agentconfig.DiskMaintenanceModeApply, false, false, false, []time.Duration{0}, []int{0}, ""},
		{"a block named by librarySeedBlocked lists nothing", seeded, agentconfig.DiskMaintenanceModeApply, false, false, false, []time.Duration{0}, []int{0}, ""},
		{"a trim pass in flight lists nothing", seeded, agentconfig.DiskMaintenanceModeApply, true, true, false, []time.Duration{0}, []int{0}, ""},
		{"an unreadable profile read lists nothing", seeded, agentconfig.DiskMaintenanceModeApply, true, false, true, []time.Duration{0}, []int{0}, "library seed freshness not checked"},
		{"an invalid mode lists nothing", seeded, "bogus", true, false, false, []time.Duration{0}, []int{0}, "library seed freshness not checked"},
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
			forced, ran := f.d.diskMaintSchedule.cacheTrimDue(diskMaintNow.Add(time.Minute), time.Hour), len(f.cli.recorded())
			if forced || ran != 0 || (tc.wantLog != "" && !strings.Contains(f.log.String(), tc.wantLog)) {
				t.Errorf("forced the trim: %v; ran %d kubectl call(s); log %q", forced, ran, f.log.String())
			}
		})
	}
}
