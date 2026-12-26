package dashboard

import (
	"context"
	"errors"

	"github.com/steveyegge/gastown/internal/peopleeater"
)

// ErrNoWeeklyReport is returned when no weekly report has been recorded yet.
var ErrNoWeeklyReport = errors.New("no weekly report recorded yet")

// ExecutiveReader reads the recorded weekly people-eater report for the executive view.
type ExecutiveReader struct {
	fetch func(ctx context.Context) (peopleeater.WeeklyRecord, error)
}

// NewExecutiveReader returns a reader that reads the report with fetch.
func NewExecutiveReader(fetch func(ctx context.Context) (peopleeater.WeeklyRecord, error)) *ExecutiveReader {
	return &ExecutiveReader{fetch: fetch}
}

// Read calls the fetch once and returns its view with FetchedAt set to the record's time, or an unknown view whose note says the read failed.
// It sets no deadline of its own, so the caller's ctx bounds the fetch.
func (r *ExecutiveReader) Read(ctx context.Context) *Executive {
	if r == nil || r.fetch == nil {
		return UnknownExecutive("not configured")
	}
	rec, err := r.fetch(ctx)
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return UnknownExecutive("reading failed: timed out")
	case errors.Is(err, context.Canceled):
		return UnknownExecutive("reading failed: canceled")
	case errors.Is(err, ErrNoWeeklyReport):
		return UnknownExecutive("no weekly report recorded yet")
	case err != nil:
		return UnknownExecutive("reading failed: " + err.Error())
	}
	e := NewExecutive(rec.Weekly)
	e.FetchedAt = rec.At
	return e
}
