package daemon

import (
	"context"
	"testing"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/update"
)

// TestUpdateMaintenanceAttention drives the registered collector: a kept
// timed-out outcome raises one item; a done, no kept or no-daemon one none (gt-b3dag7).
func TestUpdateMaintenanceAttention(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		noD, set bool
		out      string
		want     int
	}{
		{"a source without a daemon raises nothing", true, false, "", 0},
		{"no outcome kept yet raises nothing", false, false, "", 0},
		{"a done outcome raises nothing", false, true, update.MaintenanceDone, 0},
		{"a timed-out outcome raises one item", false, true, update.MaintenanceTimedOut, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			src := &attentionSources{}
			if !tc.noD {
				src.d = &Daemon{rollMaint: update.MaintenanceOutcome{Outcome: tc.out}, rollMaintSet: tc.set}
			}
			items, err := collectorFor(t, src, attention.KindUpdateMaintenance).collect(context.Background())
			if err != nil {
				t.Fatalf("collect: %v", err)
			}
			if len(items) != tc.want {
				t.Fatalf("items = %+v, want %d", items, tc.want)
			}
			if tc.want == 1 {
				key := "update-maintenance:" + update.MaintenanceTimedOut
				if it := items[0]; it.Key != key || it.Kind != attention.KindUpdateMaintenance || it.Severity != attention.SeverityLow || it.Summary == "" {
					t.Errorf("item = %+v, want key %q, kind %q, low severity and a summary", it, key, attention.KindUpdateMaintenance)
				}
			}
		})
	}
}
