package csrapprove

import (
	"context"
	"errors"
)

// Run lists once and acts on each request in order; a failed call does not stop
// the next. A list error is returned with no outcomes and no further call.
func Run(ctx context.Context, api API) ([]Outcome, error) {
	reqs, err := api.List(ctx)
	if err != nil {
		return nil, err
	}
	var outcomes []Outcome
	var errs []error
	for _, r := range reqs {
		o, ok := Act(ctx, api, r)
		if !ok {
			continue
		}
		outcomes = append(outcomes, o)
		errs = append(errs, o.Err)
	}
	return outcomes, errors.Join(errs...)
}
