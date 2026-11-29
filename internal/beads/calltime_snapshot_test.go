package beads

import (
	"slices"
	"testing"
	"time"
)

// TestCallTimeSnapshotKeepsEveryCall records calls one at a time and takes
// snapshots at the points in snapAfter (a snapshot after that many calls have
// been recorded). The calls read across all snapshots must add up to the calls
// recorded, however the snapshots fall between them.
func TestCallTimeSnapshotKeepsEveryCall(t *testing.T) {
	tests := []struct {
		name      string
		calls     int   // calls recorded, one millisecond each
		snapAfter []int // snapshot taken once this many calls are recorded
	}{
		{
			name:  "no snapshot until the end",
			calls: 3,
		},
		{
			name:      "snapshot before the first call",
			calls:     3,
			snapAfter: []int{0},
		},
		{
			name:      "snapshot after every call",
			calls:     3,
			snapAfter: []int{1, 2, 3},
		},
		{
			name:      "snapshots at uneven points",
			calls:     5,
			snapAfter: []int{1, 4},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetCallTime(t)

			counted := 0
			for recorded := 0; recorded <= tt.calls; recorded++ {
				if slices.Contains(tt.snapAfter, recorded) {
					calls, _, _ := CallTimeSnapshotAndReset()
					counted += calls
				}
				if recorded < tt.calls {
					CallTimeRecord(time.Millisecond)
				}
			}
			calls, _, _ := CallTimeSnapshotAndReset()
			counted += calls

			if counted != tt.calls {
				t.Fatalf("snapshots counted %d calls across %d snapshots; want %d recorded", counted, len(tt.snapAfter)+1, tt.calls)
			}
		})
	}
}
