package daemon

import (
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/patrolscan"
)

func TestSeatStartingUp(t *testing.T) {
	t.Parallel()
	// now is one minute past the zero time. now.Sub saturates across centuries,
	// so with a 2026 clock an unset time reads as stale even without the IsZero
	// guards, and the zero-time rows could not tell a dropped guard from a kept one.
	now := time.Time{}.Add(time.Minute)
	for _, tt := range []struct {
		name, state string
		rec, work   time.Time
		want        bool
	}{
		{"working, both 100s old", "working", now.Add(-100 * time.Second), now.Add(-100 * time.Second), true},
		{"spawning, both fresh", "spawning", now.Add(-time.Second), now.Add(-time.Second), true},
		{"working, record exactly at the grace", "working", now.Add(-polecatSpawnGrace), now.Add(-time.Second), false},
		{"working, work bead exactly at the grace", "working", now.Add(-time.Second), now.Add(-polecatSpawnGrace), false},
		{"working, work bead past the grace", "working", now.Add(-time.Second), now.Add(-6 * time.Minute), false},
		{"working, record past the grace", "working", now.Add(-6 * time.Minute), now.Add(-time.Second), false},
		{"done, both fresh", "done", now.Add(-time.Second), now.Add(-time.Second), false},
		{"empty state, both fresh", "", now.Add(-time.Second), now.Add(-time.Second), false},
		{"working, zero record time", "working", time.Time{}, now.Add(-time.Second), false},
		{"working, zero work-bead time", "working", now.Add(-time.Second), time.Time{}, false},
		{"working with spaces", " Working ", now.Add(-time.Second), now.Add(-time.Second), true},
		{"working, record dated after now", "working", now.Add(time.Second), now.Add(-time.Second), false},
		{"working, work bead dated after now", "working", now.Add(-time.Second), now.Add(time.Second), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rec := patrolscan.AgentRecord{State: tt.state, UpdatedAt: tt.rec}
			if got := seatStartingUp(rec, tt.work, now); got != tt.want {
				t.Fatalf("%s: seatStartingUp = %v, want %v", tt.name, got, tt.want)
			}
		})
	}
}
