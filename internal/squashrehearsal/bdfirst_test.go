package squashrehearsal

import (
	"context"
	"errors"
	"slices"
	"testing"
)

// TestSquashRehearseBDFirst holds firstRound to running round 0 outside the run, recording it and returning its failure.
func TestSquashRehearseBDFirst(t *testing.T) {
	t.Parallel()
	failed := errors.New("the create call failed; bd's output is withheld")
	cases := []struct {
		name    string
		err     error
		want    TrafficResult
		wantErr error
	}{
		{"success", nil, TrafficResult{Writes: []BDWrite{{Round: 0, ID: "gt-r0"}}}, nil},
		{"failure", failed, TrafficResult{Failures: []string{"round 0: the create call failed; bd's output is withheld"}}, failed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			round := func(_ context.Context, n int) (BDWrite, error) { return BDWrite{Round: n, ID: "gt-r0"}, tc.err }
			var r TrafficResult
			err := firstRound(t.Context(), round, &r)
			if err != tc.wantErr {
				t.Fatalf("firstRound() = %v, want %v", err, tc.wantErr)
			}
			if !slices.Equal(r.Writes, tc.want.Writes) || r.During != tc.want.During || !slices.Equal(r.Failures, tc.want.Failures) {
				t.Fatalf("firstRound() recorded %+v, want %+v", r, tc.want)
			}
		})
	}
}
