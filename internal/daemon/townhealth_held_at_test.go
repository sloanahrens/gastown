package daemon

import (
	"testing"
	"time"
)

// The dispatch record carries when the ticker last returned on a town hold, and
// zero when none is stored, so a lifted hold reads apart from silence (gt-w61yng).
func TestTownHealthHeldAt(t *testing.T) {
	t.Parallel()
	stored := time.Date(2026, 12, 7, 9, 50, 4, 0, time.UTC)
	for _, tc := range []struct {
		name string
		held *time.Time
		want time.Time
	}{{"stored", &stored, stored}, {"none", nil, time.Time{}}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := upgradeTestDaemon(t)
			d.specDispatchHeldAt.Store(tc.held)
			rec, err := (&healthSources{d: d}).Dispatch()
			if err != nil {
				t.Fatalf("Dispatch: %v", err)
			}
			if !rec.HeldAt.Equal(tc.want) {
				t.Errorf("HeldAt = %v, want %v", rec.HeldAt, tc.want)
			}
		})
	}
}
