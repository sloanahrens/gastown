package daemon

import (
	"testing"
	"time"
)

// TestLandingQueuedItemsOnePerRunner: two beads on ci-aux and one on ci-base
// give two items with their counts and keys; no entries give none
// (gt-ae34tg).
func TestLandingQueuedItemsOnePerRunner(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	got := landingQueuedItems([]landingQueuedEntry{
		{bead: "gt-a", runner: "ci-aux", since: at},
		{bead: "gt-b", runner: "ci-base", since: at.Add(time.Minute)},
		{bead: "gt-c", runner: "ci-aux", since: at.Add(2 * time.Minute)},
	})
	if len(got) != 2 {
		t.Fatalf("landingQueuedItems returned %d items, want 2: %+v", len(got), got)
	}
	want := []struct{ key, summary string }{
		{"landing-queued:ci-aux", "2 landings past alarm_after waiting for the ci-aux runner"},
		{"landing-queued:ci-base", "1 landings past alarm_after waiting for the ci-base runner"},
	}
	for i, w := range want {
		g := got[i]
		if g.Key != w.key || g.Summary != w.summary {
			t.Errorf("item %d = %+v, want key %q summary %q", i, g, w.key, w.summary)
		}
		if g.Kind != "landing-queued" || g.Severity != "low" {
			t.Errorf("item %d kind/severity = %q/%q, want landing-queued/low", i, g.Kind, g.Severity)
		}
	}
	if none := landingQueuedItems(nil); len(none) != 0 {
		t.Errorf("landingQueuedItems(nil) = %+v, want no items", none)
	}
}
