package landings

import (
	"testing"
	"time"
)

// TestInWindow: InWindow is the half-open window (after, upTo]: an instant
// exactly at upTo counts, one exactly at after or outside either end does not.
func TestInWindow(t *testing.T) {
	t.Parallel()
	after := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	upTo := after.Add(24 * time.Hour)
	cases := []struct {
		name string
		at   time.Time
		want bool
	}{
		{"inside counts", after.Add(time.Hour), true},
		{"exactly at upTo counts", upTo, true},
		{"exactly at after does not", after, false},
		{"before after does not", after.Add(-time.Second), false},
		{"after upTo does not", upTo.Add(time.Second), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := InWindow(tc.at, after, upTo); got != tc.want {
				t.Errorf("InWindow(%v) = %t, want %t", tc.at, got, tc.want)
			}
		})
	}
}
