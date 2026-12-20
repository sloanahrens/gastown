package dashboard

import (
	"context"
	"errors"

	"github.com/steveyegge/gastown/internal/peopleeater"
)

// ExecutiveReader reads the weekly people-eater report for the executive view.
type ExecutiveReader struct {
	fetch func(ctx context.Context) (peopleeater.Weekly, error)
}

// NewExecutiveReader returns a reader that reads the report with fetch.
func NewExecutiveReader(fetch func(ctx context.Context) (peopleeater.Weekly, error)) *ExecutiveReader {
	return &ExecutiveReader{fetch: fetch}
}

// Read calls the fetch once and returns its view, or an unknown view whose note says the read failed.
// It sets no deadline of its own, so the caller's ctx bounds the fetch.
func (r *ExecutiveReader) Read(ctx context.Context) *Executive {
	if r == nil || r.fetch == nil {
		return UnknownExecutive("not configured")
	}
	w, err := r.fetch(ctx)
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return UnknownExecutive("reading failed: timed out")
	case errors.Is(err, context.Canceled):
		return UnknownExecutive("reading failed: canceled")
	case err != nil:
		return UnknownExecutive("reading failed: " + err.Error())
	}
	return NewExecutive(w)
}
