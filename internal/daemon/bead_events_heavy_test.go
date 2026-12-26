package daemon

import (
	"context"
	"fmt"
	"os"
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
// an unreadable record, a stale counted_at, a missing record and an unreadable
// record directory with the export patrol on each raise it, and with the patrol
// off nothing does, one row each (gt-ic48c4).
func TestEventsWeightUnreadableCollector(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 30, 0, 0, time.UTC)
	stamp := func(d time.Duration) string { return now.Add(d).UTC().Format(time.RFC3339) }
	neverOff := func(string) bool { return false }
	off := func(string) bool { return true }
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
		{"unreadable record raises one item keyed by database", "{", "events-weight-unreadable:gt", "could not be read", neverOff},
		{"counted_at over one hour old raises one item keyed by database", fmt.Sprintf(`{"counted_at":%q,"hours":{}}`, stamp(-time.Hour-time.Second)), "events-weight-unreadable:gt", "counted_at", neverOff},
		{"counted_at exactly one hour old raises none", fmt.Sprintf(`{"counted_at":%q,"hours":{}}`, stamp(-time.Hour)), "", "", neverOff},
		{"fresh counted_at raises none", fmt.Sprintf(`{"counted_at":%q,"hours":{}}`, stamp(-time.Minute)), "", "", neverOff},
		{"no record with export patrol on raises one item", "", "events-weight-unreadable:no-record", "no events-weight record", neverOff},
		{"no record with export patrol off raises none", "", "", "", off},
		{"unreadable record with export patrol off raises none", "{", "", "", off},
		{"stale record with export patrol off raises none", fmt.Sprintf(`{"counted_at":%q,"hours":{}}`, stamp(-time.Hour-time.Second)), "", "", off},
		{"no record with no patrol wiring raises none", "", "", "", nil},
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
	t.Run("unreadable record directory raises one item naming its path", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		seed := filepath.Join(".runtime", "events-weight")
		writeEventsWeight(t, filepath.Join(town, seed), "{")
		want := filepath.Join(town, seed)
		items, err := collect(t, town, neverOff)
		if err != nil || len(items) != 1 {
			t.Fatalf("collect = %+v, %v; want one item and no error", items, err)
		}
		it := items[0]
		if it.Kind != attention.KindEventsWeightUnreadable || it.Key != "events-weight-unreadable:directory" || !strings.Contains(it.Summary, want) {
			t.Errorf("item = %+v, want a %q item keyed events-weight-unreadable:directory naming %s", it, attention.KindEventsWeightUnreadable, want)
		}
	})
	t.Run("unreadable record directory with export patrol off raises none", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		writeEventsWeight(t, filepath.Join(town, ".runtime", "events-weight"), "{")
		if items, err := collect(t, town, off); err != nil || len(items) != 0 {
			t.Fatalf("collect = %+v, %v; want no items and no error", items, err)
		}
	})
	t.Run("no daemon raises none", func(t *testing.T) {
		t.Parallel()
		if items, err := (&attentionSources{}).collectEventsWeightUnreadable(context.Background()); err != nil || len(items) != 0 {
			t.Fatalf("collect = %+v, %v; want no items and no error", items, err)
		}
	})
}

// TestEventsWeightFullPass drives the events-weight-unreadable collector for a
// stale record beside its database's export state: a moving pass stays quiet
// within the allowance and raises an item naming the stall or the wait, while
// a completed, missing or unreadable state reads as before (gt-jrj8x1).
func TestEventsWeightFullPass(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 30, 0, 0, time.UTC)
	stamp := func(d time.Duration) string { return now.Add(d).UTC().Format(time.RFC3339) }
	base := func(countedAt time.Duration) string {
		return "events weight for database gt cannot be trusted: its counted_at " + stamp(countedAt) + " is over " + eventsWeightStaleAfter.String() + " old"
	}
	inProgress := string(eventsExportStateJSON(eventsExportState{Version: eventsExportStateVersion, FullStartedAt: now.Add(-4 * time.Hour)}))
	completed := string(eventsExportStateJSON(eventsExportState{Version: eventsExportStateVersion, FullStartedAt: now.Add(-4 * time.Hour), FullExportedAt: now.Add(-time.Hour)}))
	stalled := -eventsWeightStaleAfter - time.Second
	over := -eventsWeightFullPassAllowance - time.Second
	for _, tc := range []struct {
		name      string
		countedAt time.Duration
		body      string // "" leaves no state file
		movedAt   time.Duration
		want      string // "" wants no item
	}{
		{"moving full pass within the hour and allowance raises none", -2 * time.Hour, inProgress, -time.Minute, ""},
		{"moving full pass at exactly the allowance raises none", -eventsWeightFullPassAllowance, inProgress, -time.Minute, ""},
		{"checkpoint not moved for over an hour raises item naming when it stopped", -2 * time.Hour, inProgress, stalled,
			base(-2*time.Hour) + "; a full pass is in progress and its checkpoint has not moved since " + stamp(stalled)},
		{"counted_at over the allowance with a moving checkpoint raises item naming the wait", over, inProgress, -time.Minute,
			base(over) + "; a full pass is in progress and has not completed in " + eventsWeightFullPassAllowance.String()},
		{"completed state raises today's item", -2 * time.Hour, completed, -time.Minute, base(-2 * time.Hour)},
		{"no state file raises today's item", -2 * time.Hour, "", 0, base(-2 * time.Hour)},
		{"unreadable state raises today's item", -2 * time.Hour, "not json\n", 0, base(-2 * time.Hour)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			writeEventsWeight(t, filepath.Join(town, ".runtime", "events-weight", "gt.json"), fmt.Sprintf(`{"counted_at":%q,"hours":{}}`, stamp(tc.countedAt)))
			if tc.body != "" {
				repo, _ := JsonlBackupRepo(town, nil)
				dir := filepath.Join(repo, "gt")
				writeEventsWeight(t, filepath.Join(dir, eventsExportStateName), tc.body)
				at := now.Add(tc.movedAt)
				if err := os.Chtimes(eventsExportStatePath(dir), at, at); err != nil {
					t.Fatalf("chtimes state: %v", err)
				}
			}
			s := &attentionSources{d: &Daemon{config: &Config{TownRoot: town}}, now: now, patrolOff: func(string) bool { return false }}
			items, err := collectorFor(t, s, attention.KindEventsWeightUnreadable).collect(context.Background())
			if err != nil {
				t.Fatalf("collect: %v", err)
			}
			if tc.want == "" {
				if len(items) != 0 {
					t.Fatalf("collect = %+v, want no items", items)
				}
			} else if len(items) != 1 || items[0].Key != "events-weight-unreadable:gt" || items[0].Summary != tc.want {
				t.Errorf("item = %+v, want one item keyed events-weight-unreadable:gt with summary %q", items, tc.want)
			}
		})
	}
}
