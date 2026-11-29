package squashrehearsal

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

func TestSquashRehearseBDTick(t *testing.T) {
	t.Parallel()
	closed := make(chan struct{})
	close(closed)
	cases := []struct {
		name string
		stop <-chan struct{}
		err  error
		want TrafficResult
	}{
		{"open stop runs and records", nil, nil, TrafficResult{Writes: []BDWrite{{Round: 5, ID: "gt-r5", Marker: "squash-rehearsal-marker-5"}}, During: 1}},
		{"a failed round is recorded and true", nil, errors.New("the create call failed; bd's output is withheld"), TrafficResult{During: 1, Failures: []string{"round 5: the create call failed; bd's output is withheld"}}},
		{"closed stop runs nothing", closed, nil, TrafficResult{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			round := func(_ context.Context, n int) (BDWrite, error) {
				return BDWrite{Round: n, ID: "gt-r5", Marker: "squash-rehearsal-marker-5"}, tc.err
			}
			var r TrafficResult
			if ticked := tickOnce(t.Context(), round, 5, tc.stop, &r); ticked != (tc.stop == nil) || !reflect.DeepEqual(r, tc.want) {
				t.Fatalf("tickOnce() = %v recording %+v, want tick=%v recording %+v", ticked, r, tc.stop == nil, tc.want)
			}
		})
	}
}
