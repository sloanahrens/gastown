package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"

	agentconfig "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/notify/notifyfake"
)

// TestLibrarySeedBlockedReport drives its four rows: raise, clear, read and send.
func TestLibrarySeedBlockedReport(t *testing.T) {
	t.Parallel()
	profiles := map[string]agentconfig.SandboxProfile{"polecat-default": {Driver: agentconfig.SandboxDriverKubernetes,
		KubernetesCacheClaim: cacheTrimClaimName, CacheLibraries: &agentconfig.SandboxCacheLibraries{Proxy: "http://forgejo:3000/go"}}}
	for _, tc := range []struct {
		name                               string
		mode                               string
		openFirst, readErr, sendErr, apply bool
		wantOpen, wantClears               int
		wantLog                            string
	}{
		{"raise", "bogus", false, false, false, false, 1, 0, `mode is "invalid"`},
		{"clear", "", true, false, false, true, 0, 1, "can be seeded"},
		{"read", "", true, true, false, false, 1, 0, "could not be read"},
		{"send", "", false, false, true, false, 0, 0, "was not sent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newCacheTrimFixture(t, tc.mode, nil) // the seed is configured but cannot run at the start
			rec := notifyfake.New()
			f.d.notifier = rec
			f.setProfiles(profiles)
			if tc.openFirst {
				f.d.reportLibrarySeedBlocked(context.Background()) // open the item the row acts on
			}
			if tc.readErr {
				f.d.diskMaint.sandboxes = func() (map[string]agentconfig.SandboxProfile, error) {
					return nil, errors.New("settings unreadable")
				}
			}
			if tc.sendErr {
				rec.Fail(notifyfake.KindEscalate, errors.New("escalation store down"))
			}
			if tc.apply {
				f.d.patrolConfig = diskMaintEnabled("", agentconfig.DiskMaintenanceModeApply)
			}
			f.d.reportLibrarySeedBlocked(context.Background())
			if n := len(rec.OpenEscalations(librarySeedBlockedKey)); n != tc.wantOpen {
				t.Errorf("open items = %d, want %d", n, tc.wantOpen)
			}
			if n := len(rec.Escalations()); n != 1 {
				t.Errorf("escalations = %d, want one", n)
			}
			if n := len(rec.Clears()); n != tc.wantClears {
				t.Errorf("clears = %d, want %d", n, tc.wantClears)
			}
			if !strings.Contains(f.log.String(), tc.wantLog) {
				t.Errorf("log does not hold %q: %q", tc.wantLog, f.log.String())
			}
		})
	}
}
