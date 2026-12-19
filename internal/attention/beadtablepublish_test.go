package attention

import (
	"strings"
	"testing"
	"time"
)

// TestHostBeadTablePublishTables pins the judge's kind, rule, flags and owner (gt-9twyk1).
func TestHostBeadTablePublishTables(t *testing.T) {
	t.Parallel()

	listed := false
	for _, k := range Kinds() {
		listed = listed || k == KindHostBeadTablePublish
	}
	if !listed {
		t.Errorf("Kinds() does not list %q", KindHostBeadTablePublish)
	}
	if got := RuleFor(Item{Kind: KindHostBeadTablePublish}); got != RuleHostBeadTablePublish {
		t.Errorf("RuleFor(%q) = %q, want %q", KindHostBeadTablePublish, got, RuleHostBeadTablePublish)
	}
	if f, ok := Flags(RuleHostBeadTablePublish); !ok || f != flagsAsk {
		t.Errorf("Flags(%q) = %+v (found %v), want flagsAsk", RuleHostBeadTablePublish, f, ok)
	}
	if got := RuleOwner(RuleHostBeadTablePublish); got != OwnerOverseer {
		t.Errorf("RuleOwner(%q) = %q, want %q", RuleHostBeadTablePublish, got, OwnerOverseer)
	}
}

// TestBeadTablePublishItems is the freshness arithmetic (gt-9twyk1).
func TestBeadTablePublishItems(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		failure  string
		lastGood time.Time
		carries  string
		raises   bool
	}{
		{"failed", "write to mango failed", time.Time{}, "write to mango failed", true},
		{"failed overrides a fresh publish", "timed out", now.Add(-time.Hour), "timed out", true},
		{"never published", "", time.Time{}, "no bead-table publish has completed", true},
		{"49 hours old", "", now.Add(-49 * time.Hour), "49h0m0s", true},
		{"exactly 48 hours", "", now.Add(-48 * time.Hour), "", false},
		{"1 hour old", "", now.Add(-time.Hour), "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			items := BeadTablePublishItems(tc.failure, tc.lastGood, now)
			if !tc.raises {
				if len(items) != 0 {
					t.Fatalf("items = %+v, want none", items)
				}
				return
			}
			if len(items) != 1 {
				t.Fatalf("items = %+v, want one", items)
			}
			it := items[0]
			if it.Key != RuleHostBeadTablePublish || it.Kind != KindHostBeadTablePublish || it.Severity != SeverityLow {
				t.Errorf("item = %+v, want a low %q item keyed %q", it, KindHostBeadTablePublish, RuleHostBeadTablePublish)
			}
			if !strings.Contains(it.Summary, tc.carries) {
				t.Errorf("Summary = %q, want it to carry %q", it.Summary, tc.carries)
			}
			if !strings.Contains(it.Summary, "the bead table is not being published to mango") {
				t.Errorf("Summary = %q, want it to say the bead table is not being published to mango", it.Summary)
			}
		})
	}
}
