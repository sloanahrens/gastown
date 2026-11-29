package squashrehearsal

import (
	"context"

	"github.com/steveyegge/gastown/internal/doltsquash"
)

type gcResult struct {
	Record   doltsquash.Before `json:"record"`
	Compared bool              `json:"compared"`
}

// Plan returns SquashSteps, then "retain" (Retain, then JudgeRetain) and "gc"
// (GC, then Record, then CompareAfterGC against the record after-swap kept).
func Plan(e Engine) []Step {
	kept := doltsquash.Before{}
	return append(SquashSteps(e, &kept),
		Step{Name: "retain", Do: func(ctx context.Context) (any, error) {
			r, err := e.Retain(ctx)
			if err != nil {
				return nil, err
			}
			if err := JudgeRetain(r); err != nil {
				return nil, err
			}
			return r, nil
		}},
		Step{Name: "gc", Do: func(ctx context.Context) (any, error) {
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
		}},
	)
}
