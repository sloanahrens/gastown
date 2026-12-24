package daemon

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
)

func TestBeadEventsHeavyCollector(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 30, 0, 0, time.UTC)
	hour := func(at time.Time) string { return at.UTC().Truncate(time.Hour).Format(time.RFC3339) }
	recent, recent2, old := hour(now.Add(-2*time.Hour)), hour(now.Add(-time.Hour)), hour(now.Add(-25*time.Hour))
	collect := func(t *testing.T, town string) ([]attention.Item, error) {
		s := &attentionSources{d: &Daemon{config: &Config{TownRoot: town}}, now: now}
		return collectorFor(t, s, attention.KindBeadEventsHeavy).collect(context.Background())
	}
	write := func(t *testing.T, town, db, body string) {
		writeEventsWeight(t, filepath.Join(town, ".runtime", "events-weight", db+".json"), body)
	}
	t.Run("over the cap raises one item keyed db/bead naming bead, megabytes and fix", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		write(t, town, "gt", fmt.Sprintf(`{"hours":{%q:{"gt-1":2000000,"gt-2":5000000},%q:{"gt-1":3100000},%q:{"gt-1":100000,"gt-3":9000000}}}`, recent, recent2, old))
		items, err := collect(t, town)
		if err != nil || len(items) != 1 {
			t.Fatalf("collect = %d items, %v; want 1, nil", len(items), err)
		}
		it := items[0]
		if it.Kind != attention.KindBeadEventsHeavy || it.Key != "gt/gt-1" {
			t.Errorf("item = %q %q, want %q gt/gt-1", it.Kind, it.Key, attention.KindBeadEventsHeavy)
		}
		if !strings.Contains(it.Summary, "gt-1") || !strings.Contains(it.Summary, "5.1 MB") || !strings.Contains(it.Summary, "overwrite its notes with a short block and stop appending") {
			t.Errorf("summary %q lacks the bead, megabytes or fix", it.Summary)
		}
	})
	for _, tc := range []struct{ name, body string }{
		{"at the cap raises none", fmt.Sprintf(`{"hours":{%q:{"gt-2":5000000}}}`, recent)},
		{"buckets older than 24 hours raise none", fmt.Sprintf(`{"hours":{%q:{"gt-3":9000000}}}`, old)},
		{"no record directory raises none", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			if tc.body != "" {
				write(t, town, "gt", tc.body)
			}
			if items, err := collect(t, town); err != nil || len(items) != 0 {
				t.Fatalf("collect = %+v, %v; want no items and no error", items, err)
			}
		})
	}
	t.Run("one unreadable record leaves the other database's heavy item raised", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		write(t, town, "gt", "{")
		write(t, town, "hq", fmt.Sprintf(`{"hours":{%q:{"hq-1":6000000}}}`, recent))
		items, err := collect(t, town)
		if err != nil || len(items) != 1 || items[0].Kind != attention.KindBeadEventsHeavy || items[0].Key != "hq/hq-1" {
			t.Fatalf("collect = %+v, %v; want the hq/hq-1 heavy item and no error (gt-ic48c4)", items, err)
		}
	})
	t.Run("no daemon raises none", func(t *testing.T) {
		t.Parallel()
		if items, err := (&attentionSources{}).collectBeadEventsHeavy(context.Background()); err != nil || len(items) != 0 {
			t.Fatalf("collect = %+v, %v; want no items and no error", items, err)
		}
	})
	t.Run("unreadable record directory returns an error naming it", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		seed := filepath.Join(".runtime", "events-weight")
		writeEventsWeight(t, filepath.Join(town, seed), "{")
		want := filepath.Join(town, seed)
		items, err := collect(t, town)
		if items != nil || err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("collect = %+v, %v; want error naming %s", items, err, want)
		}
	})
}

// TestEventsWeightUnreadableCollector drives the registered kind's collector:
// an unreadable record, a stale counted_at and a missing record with the export
// patrol on each raise it, one row each (gt-ic48c4).
func TestEventsWeightUnreadableCollector(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 30, 0, 0, time.UTC)
	stamp := func(d time.Duration) string { return now.Add(d).UTC().Format(time.RFC3339) }
	on := func(string) bool { return false }
	collect := func(t *testing.T, town string, patrolOff func(string) bool) ([]attention.Item, error) {
		s := &attentionSources{d: &Daemon{config: &Config{TownRoot: town}}, now: now, patrolOff: patrolOff}
		return collectorFor(t, s, attention.KindEventsWeightUnreadable).collect(context.Background())
	}
	write := func(t *testing.T, town, db, body string) {
		writeEventsWeight(t, filepath.Join(town, ".runtime", "events-weight", db+".json"), body)
	}
	for _, tc := range []struct {
		name, body, wantKey, wantSummary string
		patrolOff                        func(string) bool
	}{
		{"unreadable record raises one item keyed by database", "{", "events-weight-unreadable:gt", "could not be read", on},
		{"counted_at over one hour old raises one item keyed by database", fmt.Sprintf(`{"counted_at":%q,"hours":{}}`, stamp(-time.Hour-time.Second)), "events-weight-unreadable:gt", "counted_at", on},
		{"counted_at exactly one hour old raises none", fmt.Sprintf(`{"counted_at":%q,"hours":{}}`, stamp(-time.Hour)), "", "", on},
		{"fresh counted_at raises none", fmt.Sprintf(`{"counted_at":%q,"hours":{}}`, stamp(-time.Minute)), "", "", on},
		{"no record with export patrol on raises one item", "", "events-weight-unreadable:no-record", "no events-weight record", on},
		{"no record with export patrol off raises none", "", "", "", func(string) bool { return true }},
		{"no record with no patrol wiring raises one item", "", "events-weight-unreadable:no-record", "no events-weight record", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			if tc.body != "" {
				write(t, town, "gt", tc.body)
			}
			items, err := collect(t, town, tc.patrolOff)
			want := 0
			if tc.wantKey != "" {
				want = 1
			}
			if err != nil || len(items) != want {
				t.Fatalf("collect = %+v, %v; want %d items and no error", items, err, want)
			}
			if want == 1 {
				it := items[0]
				if it.Kind != attention.KindEventsWeightUnreadable || it.Key != tc.wantKey || it.Severity != attention.SeverityMedium || !strings.Contains(it.Summary, tc.wantSummary) {
					t.Errorf("item = %+v, want a medium %q item keyed %q with %q in its summary", it, attention.KindEventsWeightUnreadable, tc.wantKey, tc.wantSummary)
				}
			}
		})
	}
	t.Run("unreadable record directory returns an error naming it", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		seed := filepath.Join(".runtime", "events-weight")
		writeEventsWeight(t, filepath.Join(town, seed), "{")
		want := filepath.Join(town, seed)
		items, err := collect(t, town, on)
		if items != nil || err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("collect = %+v, %v; want error naming %s", items, err, want)
		}
	})
	t.Run("no daemon raises none", func(t *testing.T) {
		t.Parallel()
		if items, err := (&attentionSources{}).collectEventsWeightUnreadable(context.Background()); err != nil || len(items) != 0 {
			t.Fatalf("collect = %+v, %v; want no items and no error", items, err)
		}
	})
}
