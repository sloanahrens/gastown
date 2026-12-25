package attention

import (
	"slices"
	"testing"
	"time"
)

// TestUpdateRollHeldItem pins the medium item for an update roll the maintenance
// flag holds too long: its summary names the holder, step and age (gt-kyhgkv).
func TestUpdateRollHeldItem(t *testing.T) {
	t.Parallel()

	const head = "no update roll can start: the maintenance flag is held by "
	for _, tc := range []struct{ name, holder, step, summary string }{
		{"a named step", "gt-hold1", "build", head + "gt-hold1, running step build, for 1h30m0s"},
		{"an empty step", "gt-hold1", "", head + "gt-hold1, running step not recorded, for 1h30m0s"},
		{"an empty holder", "", "build", head + "unknown, running step build, for 1h30m0s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			item := UpdateRollHeldItem(tc.holder, tc.step, 90*time.Minute)
			if item.Key != "update-roll-held:maintenance" || item.Kind != KindUpdateRollHeld || item.Severity != SeverityMedium {
				t.Errorf("Key, Kind, Severity = %q, %q, %q", item.Key, item.Kind, item.Severity)
			}
			if item.Summary != tc.summary {
				t.Errorf("Summary = %q, want %q", item.Summary, tc.summary)
			}
		})
	}
}

// TestUpdateRollHeldKindWakesTheOverseer: the kind is listed, its item maps to a
// rule that wakes, and the overseer owns that rule (gt-kyhgkv).
func TestUpdateRollHeldKindWakesTheOverseer(t *testing.T) {
	t.Parallel()

	listed := slices.Contains(Kinds(), KindUpdateRollHeld)
	rule := RuleFor(UpdateRollHeldItem("gt-hold1", "build", time.Minute))
	f, ok := Flags(rule)
	if !listed || rule != RuleUpdateRollHeld || !ok || f != flagsWake || RuleOwner(rule) != OwnerOverseer {
		t.Errorf("listed %v, rule %q, flags %+v (%v), owner %q; want %q, %+v, %q", listed, rule, f, ok, RuleOwner(rule), RuleUpdateRollHeld, flagsWake, OwnerOverseer)
	}
}
