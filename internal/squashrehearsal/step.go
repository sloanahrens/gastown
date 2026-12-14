package squashrehearsal

import (
	"context"
	"errors"
	"time"
)

// Step is one named unit of rehearsal work; Do returns what the record keeps.
type Step struct {
	Name string
	Do   func(context.Context) (any, error)

	Longest func() *longestStatement
}

type stepRecord struct {
	Name    string `json:"name"`
	Started string `json:"started"`
	Millis  int64  `json:"millis"`
	Result  any    `json:"result"`
	Error   string `json:"error,omitempty"`

	Longest *longestStatement `json:"longest,omitempty"`
}

// RunStep runs s.Do, writes a "step" record for it and returns the step error
// joined with a write error. The start is read before Do so the milliseconds
// cover Do alone.
func RunStep(ctx context.Context, s Step, now func() time.Time, write func(kind string, data any) error) error {
	started := now()
	result, stepErr := s.Do(ctx)
	rec := stepRecord{Name: s.Name, Started: started.UTC().Format(time.RFC3339Nano), Millis: now().Sub(started).Milliseconds(), Result: result}
	if s.Longest != nil {
		rec.Longest = s.Longest()
	}
	if stepErr != nil {
		rec.Error = stepErr.Error()
	}
	return errors.Join(stepErr, write("step", rec))
}
