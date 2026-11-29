package daemon

import (
	"strings"
	"testing"
	"time"
)

// A gc tick refused while a squash run holds maintenanceGCRunning names the
// squash run and its database. One refused while a gc cycle holds it keeps the
// present line (gt-bsanyx).
func TestMaintenanceGCRefusedNames(t *testing.T) {
	t.Parallel()
	const gcCycleLine = "scheduled_maintenance: previous gc cycle still running — skipping this tick"
	tests := []struct {
		name   string
		holder string
		want   string
	}{
		{
			name:   "squash run hold names the squash run and its database",
			holder: "squash run of hq",
			want:   "scheduled_maintenance: the maintenance flag is held by squash run of hq — skipping this tick",
		},
		{
			name: "gc cycle hold keeps the present line",
			want: gcCycleLine,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d, logs := gcTestDaemon(t)
			d.maintenanceGCRunning.Store(true)
			if tt.holder != "" {
				d.maintenanceFlagHolder.Store(tt.holder)
			}

			d.startMaintenanceGC([]string{"hq"}, gcTestNow.Add(time.Hour), nil, true)

			if got := strings.TrimSpace(logs.String()); got != tt.want {
				t.Errorf("refused tick logged %q, want %q", got, tt.want)
			}
		})
	}
}
