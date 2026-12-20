package csrapprove

import (
	"context"
	"errors"
	"fmt"
)

// Run lists once and acts on each request in order; a failed call does not stop
// the next. A list error is returned with no outcomes and no further call. A
// canceled context stops the loop before the next request, so a run killed at
// its deadline stops between requests, never inside one.
func Run(ctx context.Context, api API) ([]Outcome, error) {
	reqs, err := api.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("list signing requests: %w", err)
	}
	var outcomes []Outcome
	var errs []error
	for _, r := range reqs {
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			break
		}
		o, ok := Act(ctx, api, r)
		if !ok {
			continue
		}
		outcomes = append(outcomes, o)
		errs = append(errs, o.Err)
	}
	return outcomes, errors.Join(errs...)
}
