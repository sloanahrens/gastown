package dashboard

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/peopleeater"
)

func TestExecutiveReader(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 25, 20, 0, 0, 0, time.UTC)
	report := peopleeater.Weekly{Month: "2026-12", CommittedMicros: 20_000_000, CapMicros: 50_000_000, Cards: peopleeater.WeeklyCards{Approved: 3, Rejected: 2}}
	recorded := NewExecutive(report)
	recorded.FetchedAt = at
	failing := func(err error) func(context.Context) (peopleeater.WeeklyRecord, error) {
		return func(context.Context) (peopleeater.WeeklyRecord, error) { return peopleeater.WeeklyRecord{}, err }
	}
	cases := []struct {
		name  string
		fetch func(context.Context) (peopleeater.WeeklyRecord, error)
		want  *Executive
	}{
		{"a recorded report gives the view of NewExecutive with its fetched_at", func(context.Context) (peopleeater.WeeklyRecord, error) {
			return peopleeater.WeeklyRecord{At: at, Weekly: report}, nil
		}, recorded},
		{"an error gives only a reading failed note", failing(errors.New("token rejected")), UnknownExecutive("reading failed: token rejected")},
		{"a deadline error reads as timed out", failing(context.DeadlineExceeded), UnknownExecutive("reading failed: timed out")},
		{"a wrapped deadline error reads as timed out", failing(fmt.Errorf("poll: %w", context.DeadlineExceeded)), UnknownExecutive("reading failed: timed out")},
		{"a canceled error reads as canceled", failing(context.Canceled), UnknownExecutive("reading failed: canceled")},
		{"the no weekly report sentinel gives the no report note", failing(ErrNoWeeklyReport), UnknownExecutive("no weekly report recorded yet")},
		{"a wrapped no weekly report sentinel gives the no report note", failing(fmt.Errorf("read week: %w", ErrNoWeeklyReport)), UnknownExecutive("no weekly report recorded yet")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			calls := 0
			fetch := func(ctx context.Context) (peopleeater.WeeklyRecord, error) {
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
