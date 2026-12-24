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
	t.Run("no daemon raises none", func(t *testing.T) {
		t.Parallel()
		if items, err := (&attentionSources{}).collectBeadEventsHeavy(context.Background()); err != nil || len(items) != 0 {
			t.Fatalf("collect = %+v, %v; want no items and no error", items, err)
		}
	})
	for _, tc := range []struct{ name, seed string }{
		{"unreadable record returns an error naming its file", filepath.Join(".runtime", "events-weight", "gt.json")},
		{"unreadable record directory returns an error naming it", filepath.Join(".runtime", "events-weight")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			writeEventsWeight(t, filepath.Join(town, tc.seed), "{")
			want := filepath.Join(town, tc.seed)
			items, err := collect(t, town)
			if items != nil || err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("collect = %+v, %v; want error naming %s", items, err, want)
			}
		})
	}
}
