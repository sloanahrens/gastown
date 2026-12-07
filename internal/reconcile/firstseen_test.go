package reconcile

import (
	"maps"
	"testing"
	"time"
)

func TestReconcileUpdateFirstSeen(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 6, 19, 4, 0, 0, time.UTC)
	old := now.Add(-72 * time.Hour)
	older := now.Add(-240 * time.Hour)
	tests := []struct {
		name      string
		prior     map[string]time.Time
		known     bool
		databases []string
		want      map[string]time.Time
	}{
		{"first run", map[string]time.Time{"gt": old}, false, []string{"gt", "hm"}, map[string]time.Time{"gt": {}, "hm": {}}},
		{"new database", map[string]time.Time{"gt": old}, true, []string{"gt", "rehearsal"}, map[string]time.Time{"gt": old, "rehearsal": now}},
		{"old entry kept", map[string]time.Time{"gt": older}, true, []string{"gt"}, map[string]time.Time{"gt": older}},
		{"unlisted kept", map[string]time.Time{"gt": old, "hm": older}, true, []string{"gt"}, map[string]time.Time{"gt": old, "hm": older}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			before := maps.Clone(tt.prior)
			got := UpdateFirstSeen(tt.prior, tt.known, tt.databases, now)
			if !maps.Equal(got, tt.want) {
				t.Fatalf("UpdateFirstSeen = %v, want %v", got, tt.want)
			}
			if !maps.Equal(tt.prior, before) {
				t.Fatalf("UpdateFirstSeen changed prior to %v, was %v", tt.prior, before)
			}
		})
	}
}
