package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUpdateConfigDefaults(t *testing.T) {
	t.Parallel()

	defaults := UpdateSettings{MinInterval: 3 * time.Hour, MaxRuntime: 2 * time.Hour}
	tests := []struct {
		name string
		c    *UpdateConfig
		want UpdateSettings
	}{
		{"nil config", nil, defaults},
		{"empty config", &UpdateConfig{}, defaults},
		{"retired window is not read", &UpdateConfig{Window: "25:00"}, defaults},
		{
			name: "explicit values",
			c:    &UpdateConfig{Enabled: true, Window: "04:30", MinInterval: "6h", MaxRuntime: "1h30m"},
			want: UpdateSettings{Enabled: true, MinInterval: 6 * time.Hour, MaxRuntime: 90 * time.Minute},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := tt.c.Settings()
			if err != nil {
				t.Fatalf("Settings() error = %v", err)
			}
			if got != tt.want {
				t.Errorf("Settings() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestUpdateConfigRefusals(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		c       *UpdateConfig
		wantKey string
	}{
		{"min_interval below floor", &UpdateConfig{MinInterval: "10m"}, UpdateMinIntervalKey},
		{"min_interval above ceiling", &UpdateConfig{MinInterval: "48h"}, UpdateMinIntervalKey},
		{"min_interval unparsable", &UpdateConfig{MinInterval: "soon"}, UpdateMinIntervalKey},
		{"max_runtime below floor", &UpdateConfig{MaxRuntime: "5m"}, UpdateMaxRuntimeKey},
		{"max_runtime above ceiling", &UpdateConfig{MaxRuntime: "24h"}, UpdateMaxRuntimeKey},
		{"max_runtime unparsable", &UpdateConfig{MaxRuntime: "2 hours"}, UpdateMaxRuntimeKey},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := tt.c.Settings()
			if err == nil {
				t.Fatalf("Settings() accepted %+v, want an error naming %s", tt.c, tt.wantKey)
			}
			if !strings.Contains(err.Error(), tt.wantKey) {
				t.Errorf("Settings() error = %q, want it to name %s", err, tt.wantKey)
			}
		})
	}
}

func TestUpdateConfigBoundaries(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		c    *UpdateConfig
		want UpdateSettings
	}{
		{"shortest durations", &UpdateConfig{MinInterval: "30m", MaxRuntime: "10m"}, UpdateSettings{MinInterval: 30 * time.Minute, MaxRuntime: 10 * time.Minute}},
		{"longest durations", &UpdateConfig{MinInterval: "24h", MaxRuntime: "12h"}, UpdateSettings{MinInterval: 24 * time.Hour, MaxRuntime: 12 * time.Hour}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := tt.c.Settings()
			if err != nil {
				t.Fatalf("Settings() error = %v", err)
			}
			if got != tt.want {
				t.Errorf("Settings() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// A retired window still loads with its value kept, and the load writes one
// line naming the key; a block without one writes nothing.
func TestLoadDaemonPatrolConfigWarnsRetiredUpdateWindow(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, update, wantWindow string
		wantLines                int
	}{
		{"window set", `{"enabled":true,"window":"04:30"}`, "04:30", 1},
		{"window absent", `{"enabled":true}`, "", 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "daemon.json")
			raw := `{"type":"daemon-patrol-config","version":1,"patrols":{"update":` + tt.update + `}}`
			if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
				t.Fatal(err)
			}

			var warn strings.Builder
			cfg, err := loadDaemonPatrolConfig(path, &warn)
			if err != nil {
				t.Fatalf("loadDaemonPatrolConfig: %v", err)
			}
			if got := cfg.Patrols.Update.Window; got != tt.wantWindow {
				t.Errorf("Window = %q, want %q kept", got, tt.wantWindow)
			}
			if n := strings.Count(warn.String(), "\n"); n != tt.wantLines || (n == 1 && !strings.Contains(warn.String(), UpdateWindowKey)) {
				t.Errorf("warning = %q, want %d line(s) naming %s", warn.String(), tt.wantLines, UpdateWindowKey)
			}
		})
	}
}
