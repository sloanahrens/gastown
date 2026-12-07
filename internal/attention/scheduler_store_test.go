package attention

import (
	"strings"
	"testing"
)

// TestSchedulerStoreUnreadableRegistered pins the kind, its rule, the flags and
// the owner row of a store the scheduler skipped (gt-janll6).
func TestSchedulerStoreUnreadableRegistered(t *testing.T) {
	t.Parallel()

	listed := false
	for _, k := range Kinds() {
		listed = listed || k == KindSchedulerStoreUnreadable
	}
	if !listed {
		t.Errorf("Kinds() does not list %q", KindSchedulerStoreUnreadable)
	}
	if got := RuleFor(Item{Kind: KindSchedulerStoreUnreadable}); got != RuleSchedulerStoreUnreadable {
		t.Errorf("RuleFor(%q) = %q, want %q", KindSchedulerStoreUnreadable, got, RuleSchedulerStoreUnreadable)
	}
	if f, ok := Flags(RuleSchedulerStoreUnreadable); !ok || f != flagsWake {
		t.Errorf("Flags(%q) = %+v (found %v), want flagsWake", RuleSchedulerStoreUnreadable, f, ok)
	}
	// RuleOwner falls back to the overseer, so the row itself is read.
	if owner, ok := ruleOwners[RuleSchedulerStoreUnreadable]; !ok || owner != OwnerOverseer {
		t.Errorf("ruleOwners[%q] = %q (present %v), want %q", RuleSchedulerStoreUnreadable, owner, ok, OwnerOverseer)
	}
}

// TestSchedulerStoreItems is the one-item-per-skipped-store mapping: no store
// raises none, and two raise two items whose keys name their directories
// (gt-janll6).
func TestSchedulerStoreItems(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		skipped []string
		want    []string
	}{
		{"no skipped store", nil, nil},
		{"one skipped store", []string{"/town/gastown"}, []string{"/town/gastown"}},
		{"two skipped stores", []string{"/town/gastown", "/town/beads"}, []string{"/town/gastown", "/town/beads"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			items := SchedulerStoreItems(tc.skipped)
			if len(items) != len(tc.want) {
				t.Fatalf("items = %+v, want %d", items, len(tc.want))
			}
			keys := make(map[string]bool, len(items))
			for i, it := range items {
				wantKey := RuleSchedulerStoreUnreadable + ":" + tc.want[i]
				if it.Key != wantKey || it.Kind != KindSchedulerStoreUnreadable || it.Severity != SeverityMedium {
					t.Errorf("item = %+v, want a medium %q item keyed %q", it, KindSchedulerStoreUnreadable, wantKey)
				}
				if !strings.Contains(it.Summary, tc.want[i]) {
					t.Errorf("Summary = %q, want it to name %q", it.Summary, tc.want[i])
				}
				if keys[it.Key] {
					t.Errorf("duplicate key %q", it.Key)
				}
				keys[it.Key] = true
			}
		})
	}
}
