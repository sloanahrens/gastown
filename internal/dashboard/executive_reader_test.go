package dashboard

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/steveyegge/gastown/internal/peopleeater"
)

func TestExecutiveReader(t *testing.T) {
	t.Parallel()
	report := peopleeater.Weekly{Month: "2026-12", CommittedMicros: 20_000_000, CapMicros: 50_000_000, Cards: peopleeater.WeeklyCards{Approved: 3, Rejected: 2}}
	failing := func(err error) func(context.Context) (peopleeater.Weekly, error) {
		return func(context.Context) (peopleeater.Weekly, error) { return peopleeater.Weekly{}, err }
	}
	cases := []struct {
		name  string
		fetch func(context.Context) (peopleeater.Weekly, error)
		want  *Executive
	}{
		{"a report gives the view of NewExecutive", func(context.Context) (peopleeater.Weekly, error) { return report, nil }, NewExecutive(report)},
		{"an error gives only a reading failed note", failing(errors.New("token rejected")), UnknownExecutive("reading failed: token rejected")},
		{"a deadline error reads as timed out", failing(context.DeadlineExceeded), UnknownExecutive("reading failed: timed out")},
		{"a wrapped deadline error reads as timed out", failing(fmt.Errorf("poll: %w", context.DeadlineExceeded)), UnknownExecutive("reading failed: timed out")},
		{"a canceled error reads as canceled", failing(context.Canceled), UnknownExecutive("reading failed: canceled")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			calls := 0
			fetch := func(ctx context.Context) (peopleeater.Weekly, error) {
				calls++
				return tc.fetch(ctx)
			}
			got := NewExecutiveReader(fetch).Read(context.Background())
			execEq(t, "view", got, tc.want)
			execEq(t, "fetch calls", calls, 1)
		})
	}
}

func TestExecutiveReaderNotConfigured(t *testing.T) {
	t.Parallel()
	want := UnknownExecutive("not configured")
	execEq(t, "nil reader", (*ExecutiveReader)(nil).Read(context.Background()), want)
	execEq(t, "nil fetch", NewExecutiveReader(nil).Read(context.Background()), want)
}
