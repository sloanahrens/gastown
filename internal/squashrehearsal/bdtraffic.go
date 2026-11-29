package squashrehearsal

import (
	"context"
	"time"
)

// DriveTraffic drives bd rounds before, per tick during and after run; a failed
// first round returns without calling run, and the final round is numbered -1.
func DriveTraffic(ctx context.Context, round func(context.Context, int) (BDWrite, error), ticks <-chan time.Time, run func(context.Context) error) (TrafficResult, error) {
	var r TrafficResult
	if err := firstRound(ctx, round, &r); err != nil {
		return r, err
	}
	runErr := alongside(ctx, run, func(stop <-chan struct{}) { tickRounds(ctx, round, ticks, stop, &r) })
	write, err := round(ctx, -1)
	r.add(-1, write, err, false)
	return r, runErr
}
