package squashrehearsal

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

func TestSquashRehearseBDLoop(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ticks, stop, r, none := make(chan time.Time, 2), make(chan struct{}), TrafficResult{}, TrafficResult{}
		round := func(_ context.Context, n int) (BDWrite, error) { return BDWrite{Round: n}, nil }
		go tickRounds(t.Context(), round, ticks, stop, &r)
		ticks <- time.Time{}
		ticks <- time.Time{}
		synctest.Wait()
		close(stop)
		synctest.Wait()
		tickRounds(t.Context(), round, ticks, stop, &none)
		if r.During != 2 || len(r.Writes) != 2 || r.Writes[0].Round != 1 || r.Writes[1].Round != 2 || none.During != 0 || len(none.Writes) != 0 {
			t.Fatalf("tickRounds recorded %+v, want rounds 1 and 2; a closed stop recorded %+v, want none", r, none)
		}
	})
}
