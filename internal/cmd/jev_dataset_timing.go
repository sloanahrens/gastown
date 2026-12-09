package cmd

import (
	"context"
	"io"
	"time"
)

// datasetTiming is where a dataset export prints each battery's times, and the
// clock they are measured on, which the caller supplies.
type datasetTiming struct {
	out io.Writer
	now func() time.Time
}

type datasetTimingKey struct{}

// withDatasetTiming returns ctx carrying a timing that prints to out on now. A
// nil out or nil now carries no timing, so an export never prints to a nil
// writer or reads a nil clock.
func withDatasetTiming(ctx context.Context, out io.Writer, now func() time.Time) context.Context {
	if out == nil || now == nil {
		return ctx
	}
	return context.WithValue(ctx, datasetTimingKey{}, datasetTiming{out: out, now: now})
}

// datasetTimingFrom is the timing ctx carries, and whether it carries one.
func datasetTimingFrom(ctx context.Context) (datasetTiming, bool) {
	t, ok := ctx.Value(datasetTimingKey{}).(datasetTiming)
	return t, ok
}
