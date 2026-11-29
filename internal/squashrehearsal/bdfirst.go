package squashrehearsal

import "context"

// firstRound runs round 0 before the run, records it as not during the run and
// returns its error.
func firstRound(ctx context.Context, round func(context.Context, int) (BDWrite, error), r *TrafficResult) error {
	write, err := round(ctx, 0)
	r.add(0, write, err, false)
	return err
}
