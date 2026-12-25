package daemon

import (
	"testing"
	"time"
)

// TestLandingQueuedItemsOnePerRunner: two beads on ci-aux and one on ci-base
// give two items with their counts, keys and longest waits; no entries give
// none (gt-ae34tg, gt-0w5441).
func TestLandingQueuedItemsOnePerRunner(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	now := at.Add(10 * time.Minute)
	got := landingQueuedItems([]landingQueuedEntry{
		{bead: "gt-a", runner: "ci-aux", since: at},
		{bead: "gt-b", runner: "ci-base", since: at.Add(time.Minute)},
		{bead: "gt-c", runner: "ci-aux", since: at.Add(2 * time.Minute)},
	}, now)
	if len(got) != 2 {
		t.Fatalf("landingQueuedItems returned %d items, want 2: %+v", len(got), got)
	}
	want := []struct{ key, summary string }{
		{"landing-queued:ci-aux", "2 landings past alarm_after waiting for the ci-aux runner, longest 10m: gt-a, gt-c"},
		{"landing-queued:ci-base", "1 landings past alarm_after waiting for the ci-base runner, longest 9m: gt-b"},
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
	if none := landingQueuedItems(nil, now); len(none) != 0 {
		t.Errorf("landingQueuedItems(nil) = %+v, want no items", none)
	}
}

// TestLandingQueuedItemsSixBeads: six beads on one runner name the longest
// wait and the five longest-waiting beads, newest omitted; the key stays the
// same as the count and minutes change (gt-0w5441).
func TestLandingQueuedItemsSixBeads(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	entries := []landingQueuedEntry{
		{bead: "gt-f", runner: "ci-aux", since: at.Add(5 * time.Minute)},
		{bead: "gt-b", runner: "ci-aux", since: at.Add(time.Minute)},
		{bead: "gt-e", runner: "ci-aux", since: at.Add(4 * time.Minute)},
		{bead: "gt-a", runner: "ci-aux", since: at},
		{bead: "gt-d", runner: "ci-aux", since: at.Add(3 * time.Minute)},
		{bead: "gt-c", runner: "ci-aux", since: at.Add(2 * time.Minute)},
	}
	got := landingQueuedItems(entries, at.Add(20*time.Minute))
	if len(got) != 1 {
		t.Fatalf("landingQueuedItems returned %d items, want 1: %+v", len(got), got)
	}
	want := "6 landings past alarm_after waiting for the ci-aux runner, longest 20m: gt-a, gt-b, gt-c, gt-d, gt-e"
	if got[0].Key != "landing-queued:ci-aux" || got[0].Summary != want {
		t.Errorf("item = %+v, want key landing-queued:ci-aux summary %q", got[0], want)
	}
	more := append([]landingQueuedEntry{{bead: "gt-g", runner: "ci-aux", since: at.Add(6 * time.Minute)}}, entries...)
	later := landingQueuedItems(more, at.Add(35*time.Minute))
	if len(later) != 1 || later[0].Key != got[0].Key {
		t.Fatalf("item at +35m = %+v, want key %q unchanged", later, got[0].Key)
	}
	if wantLater := "7 landings past alarm_after waiting for the ci-aux runner, longest 35m: gt-a, gt-b, gt-c, gt-d, gt-e"; later[0].Summary != wantLater {
		t.Errorf("item at +35m summary = %q, want %q", later[0].Summary, wantLater)
	}
}

// TestLandingQueuedRecord: adding a bead twice keeps one entry with the first
// since, remove drops it leaving no items, and removing an unknown bead leaves
// the queue unchanged (gt-56w8tv).
func TestLandingQueuedRecord(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	var rec landingQueuedRecord
	rec.add("gt-a", "ci-aux", at)
	rec.add("gt-a", "ci-aux", at.Add(5*time.Minute))
	got := rec.items(at.Add(10 * time.Minute))
	if len(got) != 1 {
		t.Fatalf("after adding gt-a twice, items = %d, want 1: %+v", len(got), got)
	}
	want := "1 landings past alarm_after waiting for the ci-aux runner, longest 10m: gt-a"
	if got[0].Summary != want {
		t.Errorf("summary = %q, want %q (first since kept)", got[0].Summary, want)
	}
	rec.remove("gt-a")
	if none := rec.items(at.Add(10 * time.Minute)); len(none) != 0 {
		t.Errorf("after removing gt-a, items = %+v, want none", none)
	}
	rec.add("gt-b", "ci-base", at)
	rec.remove("gt-unknown")
	if left := rec.items(at.Add(10 * time.Minute)); len(left) != 1 || left[0].Key != "landing-queued:ci-base" {
		t.Errorf("after removing unknown bead, items = %+v, want only landing-queued:ci-base", left)
	}
}
