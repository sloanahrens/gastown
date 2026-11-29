package squashrehearsal

import (
	"context"
	"time"
)

func tickRounds(ctx context.Context, round func(context.Context, int) (BDWrite, error), ticks <-chan time.Time, stop <-chan struct{}, r *TrafficResult) {
	for n := 1; ; n++ {
		select {
		case <-stop:
			return
		case <-ticks:
			if !tickOnce(ctx, round, n, stop, r) {
				return
			}
		}
	}
}
