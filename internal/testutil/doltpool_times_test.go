package testutil

import (
	"testing"
	"time"
)

func TestDoltPoolTimesLine(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		times doltPoolTimes
		want  string
	}{
		// A dropped field, even a zero one, shortens the line.
		{"all zero names every field", doltPoolTimes{}, "built 0s, leases waited 0s, 0 resets took 0s"},
		{"built only names built", doltPoolTimes{built: 1200 * time.Millisecond}, "built 1.2s, leases waited 0s, 0 resets took 0s"},
		// 1.23456789s rounds to 1.23s; a swap of built, waited or reset, or a
		// dropped resets, changes the line.
		{"all four fields stay apart", doltPoolTimes{
			built: 1234567890 * time.Nanosecond, waited: 400 * time.Millisecond, resets: 25, reset: 6100 * time.Millisecond,
		}, "built 1.23s, leases waited 400ms, 25 resets took 6.1s"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.times.line(); got != tc.want {
				t.Errorf("%s: line() = %q, want %q", tc.name, got, tc.want)
			}
		})
	}
}
