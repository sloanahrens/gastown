package squashrehearsal

import "context"

func tickOnce(ctx context.Context, round func(context.Context, int) (BDWrite, error), n int, stop <-chan struct{}, r *TrafficResult) bool {
	select {
	case <-stop:
		return false
	default:
	}
	write, err := round(ctx, n)
	r.add(n, write, err, true)
	return true
}
