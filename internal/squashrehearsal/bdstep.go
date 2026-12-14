package squashrehearsal

import (
	"context"
	"errors"
	"time"
)

// Traffic is the bd activity a step runs around itself: one round per tick,
// the tick source and the stop that ends it, and the check a survived write
// must pass.
type Traffic struct {
	Round  func(context.Context, int) (BDWrite, error)
	Ticks  func() (<-chan time.Time, func())
	Verify func(context.Context, BDWrite) error
}

type trafficStepResult struct {
	Squash  any           `json:"squash"`
	Traffic TrafficResult `json:"traffic"`
	Lost    []string      `json:"lost"`
}

// WithTraffic wraps s so bd rounds run before, during and after its Do, then
// judges them; the result keeps Do's result, the traffic and the lost writes
// even on error, and the error joins the step's with the check's.
func WithTraffic(s Step, tr Traffic) Step {
	return Step{Name: s.Name, Do: func(ctx context.Context) (any, error) {
		ticks, stop := tr.Ticks()
		defer stop()
		var squash any
		result, runErr := DriveTraffic(ctx, tr.Round, ticks, func(ctx context.Context) error {
			var err error
			squash, err = s.Do(ctx)
			return err
		})
		lost, checkErr := CheckTraffic(ctx, result, tr.Verify)
		return trafficStepResult{Squash: squash, Traffic: result, Lost: lost}, errors.Join(runErr, checkErr)
	}, Longest: s.Longest}
}
