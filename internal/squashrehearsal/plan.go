package squashrehearsal

import (
	"context"
	"errors"

	"github.com/steveyegge/gastown/internal/doltsquash"
)

type gcResult struct {
	Record   doltsquash.Before `json:"record"`
	Compared bool              `json:"compared"`
}

// Plan returns SquashSteps, then "retain" (Retain, then JudgeRetain) and "gc"
// (GC, then Record, then CompareAfterGC against the record after-swap kept); gc
// refuses when after-swap has not recorded, since a zero record compares nothing.
func Plan(e Engine) []Step {
	var kept doltsquash.Before
	recorded := false
	steps := SquashSteps(e, &kept)
	for i, s := range steps {
		if s.Name == "after-swap" {
			steps[i].Do = func(ctx context.Context) (any, error) {
				v, err := s.Do(ctx)
				recorded = err == nil
				return v, err
			}
		}
	}
	return append(steps, Step{Name: "retain", Do: func(ctx context.Context) (any, error) {
		r, err := e.Retain(ctx)
		if err != nil {
			return nil, err
		}
		if err := JudgeRetain(r); err != nil {
			return nil, err
		}
		return r, nil
	}, Longest: e.Longest}, Step{Name: "gc", Do: func(ctx context.Context) (any, error) {
		if !recorded {
			return nil, errors.New("squashrehearsal: gc needs after-swap's record")
		}
		if err := e.GC(ctx); err != nil {
			return nil, err
		}
		post, err := e.Record(ctx)
		if err != nil {
			return nil, err
		}
		compared, err := CompareAfterGC(kept, post)
		if err != nil {
			return nil, err
		}
		return gcResult{Record: post, Compared: compared}, nil
	}, Longest: e.Longest})
}
