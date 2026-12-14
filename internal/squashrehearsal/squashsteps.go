package squashrehearsal

import (
	"context"

	"github.com/steveyegge/gastown/internal/doltsquash"
)

// Engine is the rehearsal's calls into the restored copy, supplied by the
// caller so a test replaces each with a fake.
type Engine struct {
	Squash  func(context.Context) (doltsquash.RunResult, error)
	Record  func(context.Context) (doltsquash.Before, error)
	Retain  func(context.Context) (doltsquash.RetainResult, error)
	GC      func(context.Context) error
	Longest func() *longestStatement
}

// SquashSteps returns the "squash" step, which swaps the copy and judges the
// run, and the "after-swap" step, which records main into kept for the gc step.
// The squash step returns the run result beside its error, so the record keeps
// the before-state a failed run had read.
func SquashSteps(e Engine, kept *doltsquash.Before) []Step {
	return []Step{
		{Name: "squash", Do: func(ctx context.Context) (any, error) {
			r, err := e.Squash(ctx)
			if err != nil {
				return r, err
			}
			if err := JudgeSquash(r); err != nil {
				return r, err
			}
			return r, nil
		}, Longest: e.Longest},
		{Name: "after-swap", Do: func(ctx context.Context) (any, error) {
			b, err := e.Record(ctx)
			if err != nil {
				return nil, err
			}
			*kept = b
			return b, nil
		}, Longest: e.Longest},
	}
}
