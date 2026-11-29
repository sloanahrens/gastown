package squashrehearsal

import (
	"context"
	"errors"
	"time"
)

type endRecord struct {
	Clean bool   `json:"clean"`
	Error string `json:"error,omitempty"`
}

// RunSteps runs steps in order, stopping at the first error, then writes one "end" record; it returns the step error joined with the end write error.
func RunSteps(ctx context.Context, steps []Step, now func() time.Time, write func(kind string, data any) error) error {
	var runErr error
	for _, s := range steps {
		if runErr = RunStep(ctx, s, now, write); runErr != nil {
			break
		}
	}
	if runErr == nil {
		return write("end", endRecord{Clean: true})
	}
	end := endRecord{Error: runErr.Error()}
	return errors.Join(runErr, write("end", end))
}
