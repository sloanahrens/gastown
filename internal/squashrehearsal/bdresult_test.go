package squashrehearsal

import (
	"errors"
	"slices"
	"testing"
)

// TestSquashRehearseBDResult holds add to recording writes and failures and to counting only during rounds.
func TestSquashRehearseBDResult(t *testing.T) {
	t.Parallel()
	write := BDWrite{Round: 3, ID: "gt-r3", Marker: "squash-rehearsal-marker-3", Millis: 4}
	failed := errors.New("the create call failed; bd's output is withheld")
	cases := []struct {
		name   string
		n      int
		w      BDWrite
		err    error
		during bool
		want   TrafficResult
	}{
		{"success during the run", 3, write, nil, true, TrafficResult{Writes: []BDWrite{write}, During: 1}},
		{"failure during the run", 4, BDWrite{}, failed, true, TrafficResult{During: 1, Failures: []string{"round 4: the create call failed; bd's output is withheld"}}},
		{"success outside the run", 0, write, nil, false, TrafficResult{Writes: []BDWrite{write}}},
		{"failure outside the run", -1, BDWrite{}, failed, false, TrafficResult{Failures: []string{"round -1: the create call failed; bd's output is withheld"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var r TrafficResult
			r.add(tc.n, tc.w, tc.err, tc.during)
			if !slices.Equal(r.Writes, tc.want.Writes) || r.During != tc.want.During || !slices.Equal(r.Failures, tc.want.Failures) {
				t.Fatalf("add() gave %+v, want %+v", r, tc.want)
			}
		})
	}
}
