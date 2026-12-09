package daemon

import (
	"context"
	"testing"

	"github.com/steveyegge/gastown/internal/attention"
)

// TestCollectUpdateJobParked: a held park raises exactly one item keyed by the
// commit's twelve-character form, and an unparked town or no daemon raises none.
func TestCollectUpdateJobParked(t *testing.T) {
	t.Parallel()
	const sha = "0123456789abcdef0123456789abcdef01234567"
	d := &Daemon{}
	d.noteUpdateJobFailure(sha, "the cluster refused the Job")
	items, err := collectorFor(t, &attentionSources{d: d}, attention.KindUpdateJobParked).collect(context.Background())
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	wantKey := "update-job-parked:" + sha12(sha)
	if len(items) != 1 || items[0].Key != wantKey || items[0].Kind != attention.KindUpdateJobParked {
		t.Fatalf("items = %+v, want one %q item keyed %q", items, attention.KindUpdateJobParked, wantKey)
	}
	for _, src := range []*attentionSources{{d: &Daemon{}}, {}} {
		parked, err := collectorFor(t, src, attention.KindUpdateJobParked).collect(context.Background())
		if err != nil || len(parked) != 0 {
			t.Fatalf("collect unparked = %+v, %v; want no items", parked, err)
		}
	}
}

// TestCollectUpdateJobParkedClearsWithThePark: the pass after the park clears
// raises nothing, so the queue drops the item the held park raised (gt-76vc7o).
func TestCollectUpdateJobParkedClearsWithThePark(t *testing.T) {
	t.Parallel()
	const sha = "0123456789abcdef0123456789abcdef01234567"
	d := &Daemon{}
	d.noteUpdateJobFailure(sha, "the cluster refused the Job")
	c := collectorFor(t, &attentionSources{d: d}, attention.KindUpdateJobParked)

	first, err := c.collect(context.Background())
	if err != nil || len(first) != 1 {
		t.Fatalf("tick with the park held = %+v, %v; want the one parked item", first, err)
	}

	d.clearUpdateJobPark()
	got := collectAttention(context.Background(), attention.State{Items: first}, []attentionCollector{c}, func(string, ...any) {})
	if len(got) != 0 {
		t.Fatalf("items after the park cleared = %+v, want none", got)
	}
}
