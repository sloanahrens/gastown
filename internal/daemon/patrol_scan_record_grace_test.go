package daemon

import (
	"testing"
	"time"
)

// TestRecordUnderGrace pins each case of the grace: a young record is skipped
// only while no dead sample exists, and the skip ends at the grace.
func TestRecordUnderGrace(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name        string
		created     time.Time
		deadSamples int
		want        bool
	}{
		{"young with no dead sample", now.Add(-time.Minute), 0, true},
		{"young with one dead sample", now.Add(-time.Minute), 1, false},
		{"exactly at the grace", now.Add(-sandboxRecordGrace), 0, false},
		{"old with no dead sample", now.Add(-sandboxRecordGrace - time.Second), 0, false},
		{"zero creation time", time.Time{}, 0, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := recordUnderGrace(now, c.created, c.deadSamples); got != c.want {
				t.Fatalf("recordUnderGrace(now, %v, %d) = %v, want %v", c.created, c.deadSamples, got, c.want)
			}
		})
	}
}
