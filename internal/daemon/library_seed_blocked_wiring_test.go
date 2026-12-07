package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	agentconfig "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/notify/notifyfake"
)

// TestLibrarySeedBlockedWiring runs each row through runDiskMaintenance with
// the town settings a running daemon reads: the tick raises the alert when a
// profile sets cache_libraries and the patrol is off, reports at most once per
// cache trim interval (its default when the setting is unreadable), says
// nothing for a town with no cache_libraries, clears an item whose block is
// gone, and logs a profile read that fails, an invalid mode and a failed send
// (gt-xgqbe4).
func TestLibrarySeedBlockedWiring(t *testing.T) {
	t.Parallel()
	seeded := map[string]agentconfig.SandboxProfile{"polecat-default": {Driver: agentconfig.SandboxDriverKubernetes,
		KubernetesCacheClaim: cacheTrimClaimName, CacheLibraries: &agentconfig.SandboxCacheLibraries{Proxy: "http://forgejo:3000/go"}}}
	for _, tc := range []struct {
		name      string
		profiles  map[string]agentconfig.SandboxProfile // the town's sandboxes
		enabled   bool                                  // patrols.disk_maintenance.enabled
		mode      string                                // patrols.disk_maintenance.mode
		interval  string                                // cache_trim_interval
		readErr   bool                                  // the settings do not parse
		sendErr   bool                                  // the escalation send fails
		openFirst bool                                  // the item is already open
		ticks     []time.Duration                       // when each tick runs, from diskMaintNow
		wantRuns  int
		wantOpen  int
		wantClear int
		wantLog   string
	}{
		{"disabled", seeded, false, "", "2h", false, false, false, []time.Duration{0}, 1, 1, 0, "is not active"},
		{"throttle", seeded, false, "", "2h", false, false, false, []time.Duration{0, time.Hour}, 1, 1, 0, ""},
		{"default", seeded, false, "", "bogus", false, false, false, []time.Duration{0, 10 * time.Minute}, 1, 1, 0, ""},
		{"default-elapsed", seeded, false, "", "bogus", false, false, false, []time.Duration{0, 15 * time.Minute}, 2, 1, 0, ""},
		{"unset", nil, false, "", "2h", false, false, false, []time.Duration{0}, 0, 0, 0, ""},
		{"clear", nil, false, "", "2h", false, false, true, []time.Duration{0}, 1, 0, 1, "can be seeded"},
		{"read", seeded, false, "", "2h", true, false, false, []time.Duration{0}, 0, 0, 0, "could not be read"},
		{"invalid", seeded, true, "bogus", "2h", false, false, false, []time.Duration{0}, 1, 1, 0, `mode is "invalid"`},
		{"send", seeded, false, "", "2h", false, true, false, []time.Duration{0}, 1, 0, 0, "was not sent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, logs, f := diskMaintTestDaemon(t)
			d.patrolConfig.Patrols.DiskMaintenance.Enabled = tc.enabled
			d.patrolConfig.Patrols.DiskMaintenance.Mode = tc.mode
			d.patrolConfig.Patrols.DiskMaintenance.CacheTrimInterval = tc.interval
			writeLibrarySeedSettings(t, d.config.TownRoot, tc.profiles, tc.readErr)
			if tc.sendErr {
				f.notify.Fail(notifyfake.KindEscalate, errors.New("escalation store down"))
			}
			if tc.openFirst {
				d.cacheTrimNoOp.markAlertOpen(librarySeedBlockedKey)
			}
			runs := 0
			d.diskMaint.dispatch = func(fn func()) { runs++; fn() }
			for _, off := range tc.ticks {
				d.diskMaint.now = func() time.Time { return diskMaintNow.Add(off) }
				d.runDiskMaintenance()
			}
			if runs != tc.wantRuns {
				t.Errorf("dispatched %d reports over %d ticks, want %d", runs, len(tc.ticks), tc.wantRuns)
			}
			if n := len(f.notify.OpenEscalations(librarySeedBlockedKey)); n != tc.wantOpen {
				t.Errorf("open items = %d, want %d", n, tc.wantOpen)
			}
			if n := len(f.notify.Clears()); n != tc.wantClear {
				t.Errorf("clears = %d, want %d", n, tc.wantClear)
			}
			if tc.wantLog != "" && !strings.Contains(logs.String(), tc.wantLog) {
				t.Errorf("log does not hold %q: %q", tc.wantLog, logs.String())
			}
		})
	}
}

// writeLibrarySeedSettings writes the town settings the tick reads. readErr
// writes a document the decoder refuses, so the tick's own read is the one that
// fails.
func writeLibrarySeedSettings(t *testing.T, townRoot string, profiles map[string]agentconfig.SandboxProfile, readErr bool) {
	t.Helper()
	path := agentconfig.TownSettingsPath(townRoot)
	if readErr {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("creating the settings directory: %v", err)
		}
		if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
			t.Fatalf("writing the unreadable settings: %v", err)
		}
		return
	}
	ts := agentconfig.NewTownSettings()
	ts.Sandboxes = profiles
	if err := agentconfig.SaveTownSettings(path, ts); err != nil {
		t.Fatalf("saving the town settings: %v", err)
	}
}
