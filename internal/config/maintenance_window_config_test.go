package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A retired maintenance window still loads with its value kept, and the load
// writes one line naming the key; a block without one writes nothing, and a
// config with both retired window keys writes one line for each.
func TestLoadDaemonPatrolConfigWarnsRetiredMaintenanceWindow(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, patrols, wantWindow string
		wantKeys                  []string
	}{
		{"window set", `{"scheduled_maintenance":{"enabled":true,"window":"03:00"}}`, "03:00", []string{MaintenanceWindowKey}},
		{"window absent", `{"scheduled_maintenance":{"enabled":true}}`, "", nil},
		{"both retired windows", `{"scheduled_maintenance":{"enabled":true,"window":"03:00"},"update":{"enabled":true,"window":"04:30"}}`, "03:00", []string{MaintenanceWindowKey, UpdateWindowKey}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "daemon.json")
			raw := `{"type":"daemon-patrol-config","version":1,"patrols":` + tt.patrols + `}`
			if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
				t.Fatal(err)
			}

			var warn strings.Builder
			cfg, err := loadDaemonPatrolConfig(path, &warn)
			if err != nil {
				t.Fatalf("loadDaemonPatrolConfig: %v", err)
			}
			if got := cfg.Patrols.ScheduledMaintenance.Window; got != tt.wantWindow {
				t.Errorf("Window = %q, want %q kept", got, tt.wantWindow)
			}
			if n := strings.Count(warn.String(), "\n"); n != len(tt.wantKeys) {
				t.Errorf("warning = %q, want %d line(s)", warn.String(), len(tt.wantKeys))
			}
			for _, key := range tt.wantKeys {
				if !strings.Contains(warn.String(), key) {
					t.Errorf("warning = %q, want it to name %s", warn.String(), key)
				}
			}
		})
	}
}
