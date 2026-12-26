package attention

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/tiersweep"
)

// TestTierBudgetItem pins the item's cases: confirmed overruns in record order
// cut after ten, unreadable runs alone and beside confirmed overruns, and no
// item for empty or unconfirmed records (hq-jk295).
func TestTierBudgetItem(t *testing.T) {
	t.Parallel()
	over := func(pkg, kind string, secs float64, ok bool) tiersweep.BudgetOver {
		return tiersweep.BudgetOver{Package: pkg, Kind: kind, Seconds: secs, Confirmed: ok}
	}
	var many []tiersweep.BudgetOver
	var wantParts []string
	for i := 1; i <= 12; i++ {
		pkg := fmt.Sprintf("internal/p%02d", i)
		many = append(many, over(pkg, "cpu", float64(i), true))
		if i <= 10 {
			wantParts = append(wantParts, fmt.Sprintf("%s (cpu %ds)", pkg, i))
		}
	}
	cases := []struct {
		name    string
		rec     tiersweep.BudgetRecord
		ok      bool
		summary string
	}{
		{"empty", tiersweep.BudgetRecord{}, false, ""},
		{"unconfirmed only", tiersweep.BudgetRecord{Over: []tiersweep.BudgetOver{over("internal/a", "cpu", 11, false)}}, false, ""},
		{"confirmed order", tiersweep.BudgetRecord{Over: []tiersweep.BudgetOver{over("internal/a", "cpu", 11, true), over("internal/b", "wall", 13.5, true)}}, true,
			"unit tier time budget: 2 packages over: internal/a (cpu 11s), internal/b (wall 13.5s)"},
		{"cut after ten", tiersweep.BudgetRecord{Over: many}, true,
			"unit tier time budget: 12 packages over: " + strings.Join(wantParts, ", ") + ", and 2 more"},
		{"unreadable", tiersweep.BudgetRecord{Unreadable: "budget.log: permission denied"}, true,
			"unit tier time budget: nothing was judged: budget.log: permission denied"},
		{"confirmed and unreadable", tiersweep.BudgetRecord{Over: []tiersweep.BudgetOver{over("internal/a", "cpu", 11, true)}, Unreadable: "budget exited 2 after the overruns"}, true,
			"unit tier time budget: 1 package over: internal/a (cpu 11s); that part of the run could not be read: budget exited 2 after the overruns"},
		{"unconfirmed and unreadable", tiersweep.BudgetRecord{Over: []tiersweep.BudgetOver{over("internal/a", "cpu", 11, false)}, Unreadable: "budget exited 2 with no overrun line"}, true,
			"unit tier time budget: that part of the run could not be read: budget exited 2 with no overrun line"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			item, ok := TierBudgetItem(tc.rec)
			if ok != tc.ok || item.Summary != tc.summary {
				t.Fatalf("TierBudgetItem ok=%v summary=%q, want ok=%v summary=%q", ok, item.Summary, tc.ok, tc.summary)
			}
			if tc.ok && (item.Key != "tier-budget:over" || item.Kind != KindTierBudgetOver || item.Severity != SeverityLow) {
				t.Errorf("item = %+v, want key tier-budget:over, kind %q, severity %q", item, KindTierBudgetOver, SeverityLow)
			}
		})
	}
	if !slices.Contains(Kinds(), KindTierBudgetOver) || RuleFor(Item{Kind: KindTierBudgetOver}) != RuleTierBudgetOver {
		t.Errorf("kind %q does not resolve to rule %q", KindTierBudgetOver, RuleTierBudgetOver)
	}
	if f, ok := Flags(RuleTierBudgetOver); !ok || f != flagsAsk || ruleOwners[RuleTierBudgetOver] != OwnerOverseer {
		t.Errorf("Flags=%+v (%v), owner=%q, want %+v and %q", f, ok, ruleOwners[RuleTierBudgetOver], flagsAsk, OwnerOverseer)
	}
}

// TestTierBudgetStaleItem pins the stale-check cases (hq-jk295).
func TestTierBudgetStaleItem(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	old := now.Add(-73 * time.Hour)
	cases := []struct {
		name    string
		rec     tiersweep.BudgetRecord
		ok      bool
		key     string
		summary string
	}{
		{"zero time", tiersweep.BudgetRecord{}, true, "tier-budget:stale", "unit tier time budget: no check has finished yet"},
		{"71 hours old", tiersweep.BudgetRecord{At: now.Add(-71 * time.Hour)}, false, "", ""},
		{"exactly 72 hours", tiersweep.BudgetRecord{At: now.Add(-72 * time.Hour)}, false, "", ""},
		{"73 hours old", tiersweep.BudgetRecord{At: old}, true, "tier-budget:stale", "unit tier time budget: no check has finished since " + old.Format(time.RFC3339)},
		{"old unreadable", tiersweep.BudgetRecord{At: old, Unreadable: "budget.log: permission denied"}, false, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			item, ok := TierBudgetStaleItem(tc.rec, now)
			if ok != tc.ok || item.Key != tc.key || item.Summary != tc.summary || tc.ok && (item.Kind != KindTierBudgetOver || item.Severity != SeverityLow) {
				t.Fatalf("TierBudgetStaleItem = %+v (ok=%v), want ok=%v key=%q summary=%q kind %q severity %q",
					item, ok, tc.ok, tc.key, tc.summary, KindTierBudgetOver, SeverityLow)
			}
		})
	}
}
