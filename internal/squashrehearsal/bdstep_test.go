package squashrehearsal

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// TestSquashRehearseBDStep holds the wrapped step to running bd traffic around
// the squash and recording its result, the traffic and every lost write, and
// to failing when the step or the traffic fails.
func TestSquashRehearseBDStep(t *testing.T) {
	t.Parallel()
	stepErr := errors.New("the squash failed")
	lostErr := errors.New(`verify round 1: no comment on gt-1 holds marker "m1"`)
	cases := []struct {
		name       string
		doErr      error
		failFirst  bool
		verify     map[string]error
		wantSquash any
		wantLost   []string
		wantErr    []string
		wantRounds []int
		wantRan    bool
	}{
		{name: "clean", wantSquash: "squashed", wantRounds: []int{0, 1, -1}, wantRan: true},
		{name: "step error", doErr: stepErr, wantSquash: "partial", wantErr: []string{stepErr.Error()}, wantRounds: []int{0, 1, -1}, wantRan: true},
		{name: "a lost write", verify: map[string]error{"gt-1": lostErr}, wantSquash: "squashed", wantLost: []string{"gt-1: " + lostErr.Error()}, wantErr: []string{"lost write gt-1"}, wantRounds: []int{0, 1, -1}, wantRan: true},
		{name: "a failed first round never runs the step", failFirst: true, wantErr: []string{"round 0: the create call failed; bd's output is withheld"}, wantRounds: []int{0}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var rounds []int
				stopped, ran := false, false
				ticks := make(chan time.Time, 2)
				tr := Traffic{
					Round: func(_ context.Context, n int) (BDWrite, error) {
						rounds = append(rounds, n)
						if tc.failFirst && n == 0 {
							return BDWrite{}, errors.New("the create call failed; bd's output is withheld")
						}
						return BDWrite{Round: n, ID: fmt.Sprintf("gt-%d", n), Marker: fmt.Sprintf("m%d", n)}, nil
					},
					Ticks:  func() (<-chan time.Time, func()) { return ticks, func() { stopped = true } },
					Verify: func(_ context.Context, w BDWrite) error { return tc.verify[w.ID] },
				}
				s := Step{Name: "squash", Do: func(context.Context) (any, error) {
					ran = true
					ticks <- time.Time{}
					synctest.Wait()
					return tc.wantSquash, tc.doErr
				}}
				got, err := WithTraffic(s, tr).Do(t.Context())
				if !stopped {
					t.Fatal("Ticks' stop was not called after the run")
				}
				if ran != tc.wantRan {
					t.Fatalf("step ran = %v, want %v", ran, tc.wantRan)
				}
				if !slices.Equal(rounds, tc.wantRounds) {
					t.Fatalf("rounds run = %v, want %v", rounds, tc.wantRounds)
				}
				res, ok := got.(trafficStepResult)
				if !ok {
					t.Fatalf("result = %T, want trafficStepResult", got)
				}
				if res.Squash != tc.wantSquash {
					t.Fatalf("recorded squash = %v, want %v", res.Squash, tc.wantSquash)
				}
				if !slices.Equal(res.Lost, tc.wantLost) {
					t.Fatalf("recorded lost = %q, want %q", res.Lost, tc.wantLost)
				}
				if tc.wantRan && (res.Traffic.During != 1 || len(res.Traffic.Writes) != 3) {
					t.Fatalf("recorded traffic = %+v, want 1 round during the squash and 3 writes", res.Traffic)
				}
				if len(tc.wantErr) == 0 {
					if err != nil {
						t.Fatalf("Do() = %v, want nil", err)
					}
					return
				}
				if err == nil {
					t.Fatalf("Do() = nil, want an error holding %q", tc.wantErr)
				}
				for _, want := range tc.wantErr {
					if !strings.Contains(err.Error(), want) {
						t.Fatalf("Do() = %q, want it to hold %q", err, want)
					}
				}
			})
		})
	}
}
