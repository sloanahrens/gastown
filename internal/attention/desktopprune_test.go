package attention

import (
	"testing"
	"time"
)

// TestHostDesktopPruneTables pins the judge's kind, rule, flags and owner (gt-xweapi).
func TestHostDesktopPruneTables(t *testing.T) {
	t.Parallel()

	listed := false
	for _, k := range Kinds() {
		listed = listed || k == KindHostDesktopPrune
	}
	if !listed {
		t.Errorf("Kinds() does not list %q", KindHostDesktopPrune)
	}
	if got := RuleFor(Item{Kind: KindHostDesktopPrune}); got != RuleHostDesktopPrune {
		t.Errorf("RuleFor(%q) = %q, want %q", KindHostDesktopPrune, got, RuleHostDesktopPrune)
	}
	if f, ok := Flags(RuleHostDesktopPrune); !ok || f != flagsAsk {
		t.Errorf("Flags(%q) = %+v (found %v), want flagsAsk", RuleHostDesktopPrune, f, ok)
	}
	if got := RuleOwner(RuleHostDesktopPrune); got != OwnerOverseer {
		t.Errorf("RuleOwner(%q) = %q, want %q", RuleHostDesktopPrune, got, OwnerOverseer)
	}
}

// TestDesktopPruneItems is the freshness arithmetic (gt-xweapi).
func TestDesktopPruneItems(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		failure  string
		lastGood time.Time
		summary  string
	}{
		{"failure", "exit 1", time.Time{}, "Docker Desktop cleanup failed: exit 1; Docker Desktop is not being cleaned"},
		{"failure overrides a fresh cleanup", "timed out", now.Add(-time.Hour), "Docker Desktop cleanup failed: timed out; Docker Desktop is not being cleaned"},
		{"no cleanup has completed", "", time.Time{}, "no Docker Desktop cleanup has completed; Docker Desktop is not being cleaned"},
		{"stale", "", now.Add(-73 * time.Hour), "last Docker Desktop cleanup completed 73h0m0s ago; Docker Desktop is not being cleaned"},
		{"exactly 72 hours", "", now.Add(-72 * time.Hour), ""},
		{"newer", "", now.Add(-time.Hour), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			items := DesktopPruneItems(tc.failure, tc.lastGood, now)
			if tc.summary == "" {
				if len(items) != 0 {
					t.Fatalf("items = %+v, want none", items)
				}
				return
			}
			if len(items) != 1 {
				t.Fatalf("items = %+v, want one", items)
			}
			it := items[0]
			if it.Kind != KindHostDesktopPrune || it.Severity != SeverityLow || it.Key != RuleHostDesktopPrune {
				t.Errorf("item = %+v, want a low %q item keyed %q", it, KindHostDesktopPrune, RuleHostDesktopPrune)
			}
			if it.Summary != tc.summary {
				t.Errorf("Summary = %q, want %q", it.Summary, tc.summary)
			}
		})
	}
}
