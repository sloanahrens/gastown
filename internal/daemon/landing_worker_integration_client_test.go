package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/notify/notifyfake"
)

// TestLandingIntegrationClient: a rig that names the landed-integration status
// context but holds no Forgejo client is refused by construction, naming the
// rig and the setting; a context with a stored client, or no context, builds as
// before (gt-c0haja).
func TestLandingIntegrationClient(t *testing.T) {
	t.Parallel()
	const status = "post-land-integration / check (push)"
	for _, tc := range []struct {
		name, status string
		noBlock      bool
	}{
		{"context with no client is refused", status, true},
		{"context with a stored client builds", status, false},
		{"no context builds", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			townRoot := t.TempDir()
			rigPath := filepath.Join(townRoot, "gastown")
			var d *Daemon
			if tc.noBlock {
				if err := os.MkdirAll(filepath.Join(rigPath, ".repo.git"), 0o755); err != nil {
					t.Fatal(err)
				}
				writeDaemonRigConfigFile(t, rigPath, `{"type":"rig","version":1,"name":"gastown","default_branch":"main"}`)
				d = &Daemon{logger: discardLogger, config: &Config{TownRoot: townRoot}, notifier: notifyfake.New()}
				useGitfake(t, d).InitBare(t, filepath.Join(rigPath, ".repo.git"))
			} else {
				promoteRigConfig(t, townRoot, "gastown", filepath.Join(t.TempDir(), "promote-gastown.key"))
				writeRigsJSON(t, townRoot, []string{"gastown"})
				d = newForgejoPromoteDaemon(t, townRoot, "")
			}
			if tc.status != "" {
				postLandIntegrationSettingsTestWrite(t, rigPath, `{"type":"rig-settings","version":1,"merge_queue":{"post_land_integration_status_context":"`+tc.status+`"}}`)
			}
			w, err := d.newRigLandingWorker("gastown")
			if tc.noBlock {
				if err == nil || !strings.Contains(err.Error(), "gastown") || !strings.Contains(err.Error(), status) {
					t.Fatalf("newRigLandingWorker = %v; want a refusal naming rig gastown and %q", err, status)
				}
				esc := d.notifier.(*notifyfake.Recorder).Escalations()
				if len(esc) != 1 || esc[0].Escalation.Fingerprint != "landing-integration-client:gastown" {
					t.Errorf("alarms = %+v; want one keyed landing-integration-client:gastown", esc)
				}
				return
			}
			if err != nil {
				t.Fatalf("newRigLandingWorker: %v", err)
			}
			if got := w.PostLandIntegration.StatusContext(); got != tc.status {
				t.Errorf("runner status context = %q, want %q", got, tc.status)
			}
		})
	}
}
