package daemon

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/config"
)

func TestPatrolsSwitchedOn(t *testing.T) {
	t.Parallel()
	on := &PatrolsConfig{DeepSeekBalance: &config.DeepSeekBalanceConfig{Enabled: true}}
	off := &DaemonPatrolConfig{Patrols: &PatrolsConfig{}}
	tests := []struct {
		name     string
		old, now *DaemonPatrolConfig
		want     []string
	}{
		{"off to on", off, &DaemonPatrolConfig{Patrols: on}, []string{"deepseek_balance"}},
		{"on to on", &DaemonPatrolConfig{Patrols: on}, &DaemonPatrolConfig{Patrols: on}, nil},
		{"on to off", &DaemonPatrolConfig{Patrols: on}, off, nil},
		{"off to off", off, off, nil},
		{"nil old with the patrol on", nil, &DaemonPatrolConfig{Patrols: on}, []string{"deepseek_balance"}},
		// Struct order is disk_maintenance then cloud_check; the result is sorted.
		{"two patrols sorted", off, &DaemonPatrolConfig{Patrols: &PatrolsConfig{
			DiskMaintenance: &DiskMaintenanceConfig{Enabled: true},
			CloudCheck:      &config.CloudCheckConfig{Enabled: true},
		}}, []string{"cloud_check", "disk_maintenance"}},
	}
	for _, tt := range tests {
		if got := patrolsSwitchedOn(tt.old, tt.now); !slices.Equal(got, tt.want) {
			t.Errorf("%s: patrolsSwitchedOn(...) = %v, want %v", tt.name, got, tt.want)
		}
	}
}

// TestPatrolConfigReloadLogsSwitchedOn writes the settings the reload reads
// through the helper's replaced seam and checks the log for the switched-on line.
func TestPatrolConfigReloadLogsSwitchedOn(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		file    string
		want    string // the switched-on line, or "" for none
		wantLog string // the reload branch this row drives
	}{
		{"switches deepseek_balance on",
			`{"daemon":{"type":"daemon-patrol-config","version":1,"patrols":{"deepseek_balance":{"enabled":true}}}}`,
			"patrol deepseek_balance is switched on by this reload", "reloaded from"},
		{"switches nothing on",
			`{"daemon":{"type":"daemon-patrol-config","version":1,"patrols":{"deepseek_balance":{"enabled":false}}}}`,
			"", "reloaded from"},
		{"fails to load", `{"daemon": { broken`, "", "did not reload"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d, logs, _ := patrolReloadTown(t)
			settings := filepath.Join(d.config.TownRoot, "settings", "config.json")
			if err := os.WriteFile(settings, []byte(tt.file), 0o600); err != nil {
				t.Fatal(err)
			}
			patrolConfigStep(t)(d)
			out := logs.String()
			if !strings.Contains(out, tt.wantLog) {
				t.Fatalf("log %q does not hold %q: the reload branch under test did not run", out, tt.wantLog)
			}
			has := strings.Contains(out, "is switched on by this reload")
			if has != (tt.want != "") {
				t.Errorf("log %q: switched-on line present = %v, want %q", out, has, tt.want)
			}
			if tt.want != "" && !strings.Contains(out, tt.want) {
				t.Errorf("log %q does not hold %q", out, tt.want)
			}
		})
	}
}
