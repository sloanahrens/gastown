package daemon

import (
	"testing"
	"time"

	agentconfig "github.com/steveyegge/gastown/internal/config"
)

// TestLibrarySeedBlockedWiring runs each row with the patrol off, so the report
// is all a tick does: the alert is raised, and the report runs at most once per
// cache trim interval, the default when the setting is unreadable (gt-xgqbe4).
func TestLibrarySeedBlockedWiring(t *testing.T) {
	t.Parallel()
	seeded := map[string]agentconfig.SandboxProfile{"polecat-default": {Driver: agentconfig.SandboxDriverKubernetes,
		KubernetesCacheClaim: cacheTrimClaimName, CacheLibraries: &agentconfig.SandboxCacheLibraries{Proxy: "http://forgejo:3000/go"}}}
	for _, tc := range []struct {
		name, interval string          // cache_trim_interval
		ticks          []time.Duration // when each tick runs, from diskMaintNow
		wantRuns       int
	}{
		{"disabled", "2h", []time.Duration{0}, 1},
		{"throttle", "2h", []time.Duration{0, time.Hour}, 1},
		{"interval", "2h", []time.Duration{0, 2 * time.Hour}, 2},
		{"default", "bogus", []time.Duration{0, 10 * time.Minute}, 1},
		{"default-elapsed", "bogus", []time.Duration{0, 15 * time.Minute}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, _, f := diskMaintTestDaemon(t)
			d.patrolConfig.Patrols.DiskMaintenance.Enabled = false
			d.patrolConfig.Patrols.DiskMaintenance.CacheTrimInterval = tc.interval
			reports := 0
			d.diskMaint.sandboxes = func() (map[string]agentconfig.SandboxProfile, error) {
				reports++
				return seeded, nil
			}
			for _, off := range tc.ticks {
				d.diskMaint.now = func() time.Time { return diskMaintNow.Add(off) }
				d.runDiskMaintenance()
			}
			if reports != tc.wantRuns {
				t.Errorf("report ran %d times over %d ticks, want %d", reports, len(tc.ticks), tc.wantRuns)
			}
			if len(f.notify.OpenEscalations(librarySeedBlockedKey)) == 0 {
				t.Error("no alert raised for cache_libraries with the patrol off")
			}
		})
	}
}
