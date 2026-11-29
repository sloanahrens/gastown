package squashrehearsal

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

// TestSquashRehearseBDTraffic drives rounds before, per tick during and after a run.
func TestSquashRehearseBDTraffic(t *testing.T) {
	t.Parallel()
	failed, runErr := errors.New("the create call failed; bd's output is withheld"), errors.New("the squash failed")
	var order []int
	newRound := func(failAt int) func(context.Context, int) (BDWrite, error) {
		return func(_ context.Context, n int) (BDWrite, error) {
			order = append(order, n)
			if n == failAt {
				return BDWrite{}, failed
			}
			return BDWrite{Round: n, ID: "gt-r"}, nil
		}
	}
	take := func() []int { o := order; order = nil; return o }
	synctest.Test(t, func(t *testing.T) {
		ticks := make(chan time.Time, 2)
		run := func(context.Context) error {
			ticks <- time.Time{}
			ticks <- time.Time{}
			synctest.Wait()
			return runErr
		}
		r, err := DriveTraffic(t.Context(), newRound(99), ticks, run)
		if !errors.Is(err, runErr) || !slices.Equal(take(), []int{0, 1, 2, -1}) || r.During != 2 || len(r.Failures) != 0 {
			t.Fatalf("rounds around the run: got %+v, %v", r, err)
		}
		r, err = DriveTraffic(t.Context(), newRound(0), nil, func(context.Context) error {
			t.Fatal("run called after a failed first round")
			return nil
		})
		if !errors.Is(err, failed) || !slices.Equal(take(), []int{0}) || !slices.Equal(r.Failures, []string{"round 0: " + failed.Error()}) {
			t.Fatalf("failed first round: got %+v, %v", r, err)
		}
		r, err = DriveTraffic(t.Context(), newRound(-1), nil, func(context.Context) error { return runErr })
		if !errors.Is(err, runErr) || !slices.Equal(take(), []int{0, -1}) || !slices.Equal(r.Failures, []string{"round -1: " + failed.Error()}) {
			t.Fatalf("failed final round: got %+v, %v", r, err)
		}
	})
}
