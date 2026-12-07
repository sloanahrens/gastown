package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/schedulerrun"
)

// schedulerStoreItems ticks the daemon's collector set at now and returns the
// scheduler.store_unreadable items it raises. Going through the set
// attentionSources builds also proves the record is wired to the collector
// (gt-5jgv7r).
func schedulerStoreItems(t *testing.T, d *Daemon, now time.Time) []attention.Item {
	t.Helper()
	for _, c := range d.attentionSources(now).collectors() {
		if c.kind != attention.KindSchedulerStoreUnreadable {
			continue
		}
		items, err := c.collect(t.Context())
		if err != nil {
			t.Fatalf("collect %q: %v", attention.KindSchedulerStoreUnreadable, err)
		}
		return items
	}
	t.Fatalf("the collector set does not raise %q", attention.KindSchedulerStoreUnreadable)
	return nil
}

// TestSchedulerStorePassSeam drives dispatchScheduledWork through the pass
// function: a report that skipped a store raises its item, and a following
// report that read every store clears it.
func TestSchedulerStorePassSeam(t *testing.T) {
	t.Parallel()

	const skipped = "/town/alpha/.beads"
	key := attention.RuleSchedulerStoreUnreadable + ":" + skipped

	rows := []struct {
		name    string
		reports []schedulerrun.Report
		want    []string
	}{
		{
			name:    "a skipped store raises its item",
			reports: []schedulerrun.Report{{SkippedStores: []string{skipped}}},
			want:    []string{key},
		},
		{
			name:    "a following full pass clears it",
			reports: []schedulerrun.Report{{SkippedStores: []string{skipped}}, {}},
			want:    nil,
		},
	}
	for _, row := range rows {
		row := row
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()

			f := newAttentionFixture(t, refusalsTick)
			f.d.schedulerDeps = schedulerDepsForTest()
			next := 0
			f.d.schedulerPass = func(context.Context, schedulerrun.Options, schedulerrun.Deps) (schedulerrun.Report, error) {
				r := row.reports[next]
				next++
				return r, nil
			}
			for i := 0; i < len(row.reports); i++ {
				f.d.dispatchScheduledWork(t.Context())
			}

			items := schedulerStoreItems(t, f.d, refusalsTick)
			if len(items) != len(row.want) {
				t.Fatalf("items = %+v, want keys %v", items, row.want)
			}
			for i := 0; i < len(row.want); i++ {
				if items[i].Key != row.want[i] {
					t.Fatalf("items = %+v, want keys %v", items, row.want)
				}
			}
		})
	}
}

// TestSchedulerStoreFailedPassKeepsItems: a pass that fails outright records
// nothing, so the stores the previous pass skipped stay raised.
func TestSchedulerStoreFailedPassKeepsItems(t *testing.T) {
	t.Parallel()

	const skipped = "/town/alpha/.beads"
	f := newAttentionFixture(t, refusalsTick)
	f.d.schedulerDeps = schedulerDepsForTest()
	f.d.schedulerPass = func(context.Context, schedulerrun.Options, schedulerrun.Deps) (schedulerrun.Report, error) {
		return schedulerrun.Report{SkippedStores: []string{skipped}}, nil
	}
	f.d.dispatchScheduledWork(t.Context())
	if items := schedulerStoreItems(t, f.d, refusalsTick); len(items) != 1 {
		t.Fatalf("after the skipped pass: items = %+v, want one for %q", items, skipped)
	}

	f.d.schedulerPass = func(context.Context, schedulerrun.Options, schedulerrun.Deps) (schedulerrun.Report, error) {
		return schedulerrun.Report{}, errors.New("store read failed")
	}
	f.d.dispatchScheduledWork(t.Context())

	items := schedulerStoreItems(t, f.d, refusalsTick)
	if len(items) != 1 || items[0].Key != attention.RuleSchedulerStoreUnreadable+":"+skipped {
		t.Fatalf("after the failed pass: items = %+v, want the previous skipped store kept", items)
	}
}
