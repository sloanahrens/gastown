package attention

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/tiersweep"
)

// TestTierBudgetItem pins the item's cases: confirmed overruns cut after ten,
// wall overruns listed apart, unconfirmed CPU, unmeasured and other-kind
// overruns named, unreadable runs, and no item only when empty.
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
		{"unconfirmed cpu only", tiersweep.BudgetRecord{Over: []tiersweep.BudgetOver{over("internal/a", "cpu", 11, false)}}, true,
			"unit tier time budget: CPU over once, not confirmed: internal/a 11s"},
		{"unconfirmed unmeasured only", tiersweep.BudgetRecord{Over: []tiersweep.BudgetOver{over("internal/a", "unmeasured", 11, false)}}, true,
			"unit tier time budget: unmeasured once, not confirmed: internal/a"},
		{"unconfirmed other kind only", tiersweep.BudgetRecord{Over: []tiersweep.BudgetOver{over("internal/m", "mem", 7.5, false)}}, true,
			"unit tier time budget: mem over once, not confirmed: internal/m 7.5s"},
		{"confirmed cpu and wall", tiersweep.BudgetRecord{Over: []tiersweep.BudgetOver{over("internal/a", "cpu", 11, true), over("internal/b", "wall", 13.5, true)}}, true,
			"unit tier time budget: 1 package over: internal/a (cpu 11s); internal/b wall 13.5s, user CPU not recorded, load not recorded"},
		{"cut after ten", tiersweep.BudgetRecord{Over: many}, true,
			"unit tier time budget: 12 packages over: " + strings.Join(wantParts, ", ") + ", and 2 more"},
		{"unreadable", tiersweep.BudgetRecord{Unreadable: "budget.log: permission denied"}, true,
			"unit tier time budget: nothing was judged: budget.log: permission denied"},
		{"confirmed and unreadable", tiersweep.BudgetRecord{Over: []tiersweep.BudgetOver{over("internal/a", "cpu", 11, true)}, Unreadable: "budget exited 2 after the overruns"}, true,
			"unit tier time budget: 1 package over: internal/a (cpu 11s); that part of the run could not be read: budget exited 2 after the overruns"},
		{"unconfirmed and unreadable", tiersweep.BudgetRecord{Over: []tiersweep.BudgetOver{over("internal/a", "cpu", 11, false)}, Unreadable: "budget exited 2 with no overrun line"}, true,
			"unit tier time budget: CPU over once, not confirmed: internal/a 11s; that part of the run could not be read: budget exited 2 with no overrun line"},
		{"excused cpu only", tiersweep.BudgetRecord{Over: []tiersweep.BudgetOver{{Package: "internal/a", Kind: "cpu", Firm: true, Excused: true, Seconds: 14}}}, false, ""},
		{"excused cpu with confirmed cpu", tiersweep.BudgetRecord{Over: []tiersweep.BudgetOver{{Package: "internal/a", Kind: "cpu", Firm: true, Excused: true, Seconds: 14}, over("internal/b", "cpu", 11, true)}}, true,
			"unit tier time budget: 1 package over: internal/b (cpu 11s)"},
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

// TestTierBudgetWallItem pins the wall-only and unconfirmed lists: every wall
// overrun of a package with no confirmed CPU overrun is listed, confirmed CPUs
// apart, unconfirmed non-wall overruns named, and each list cut after ten.
func TestTierBudgetWallItem(t *testing.T) {
	t.Parallel()
	over := func(pkg, kind string, secs float64, ok bool) tiersweep.BudgetOver {
		return tiersweep.BudgetOver{Package: pkg, Kind: kind, Seconds: secs, Confirmed: ok}
	}
	var cpu, wall, once []tiersweep.BudgetOver
	var wantCPU, wantWall, wantOnce []string
	for i := 1; i <= 11; i++ {
		pc, pw, po := fmt.Sprintf("internal/c%02d", i), fmt.Sprintf("internal/w%02d", i), fmt.Sprintf("internal/o%02d", i)
		cpu = append(cpu, over(pc, "cpu", float64(i), true))
		wall = append(wall, over(pw, "wall", float64(i), i%2 == 0))
		once = append(once, over(po, "cpu", float64(i), false))
		if i <= tierBudgetListMax {
			wantCPU = append(wantCPU, fmt.Sprintf("%s (cpu %ds)", pc, i))
			wantWall = append(wantWall, fmt.Sprintf("%s wall %ds, user CPU not recorded, load not recorded", pw, i))
			wantOnce = append(wantOnce, fmt.Sprintf("CPU over once, not confirmed: %s %ds", po, i))
		}
	}
	cases := []struct {
		name    string
		rec     tiersweep.BudgetRecord
		ok      bool
		summary string
	}{
		{"unconfirmed wall alone", tiersweep.BudgetRecord{Over: []tiersweep.BudgetOver{over("internal/w", "wall", 13.5, false)}}, true,
			"unit tier time budget: internal/w wall 13.5s, user CPU not recorded, load not recorded"},
		{"confirmed wall alone", tiersweep.BudgetRecord{Over: []tiersweep.BudgetOver{over("internal/w", "wall", 13.5, true)}}, true,
			"unit tier time budget: internal/w wall 13.5s, user CPU not recorded, load not recorded"},
		{"wall with unconfirmed cpu", tiersweep.BudgetRecord{Over: []tiersweep.BudgetOver{over("internal/a", "cpu", 11, false), over("internal/a", "wall", 13.5, true)}}, true,
			"unit tier time budget: internal/a wall 13.5s, user CPU not recorded, load not recorded; CPU over once, not confirmed: internal/a 11s"},
		{"wall with confirmed cpu", tiersweep.BudgetRecord{Over: []tiersweep.BudgetOver{over("internal/a", "cpu", 11, true), over("internal/a", "wall", 13.5, true)}}, true,
			"unit tier time budget: 1 package over: internal/a (cpu 11s)"},
		{"unconfirmed wall with confirmed cpu", tiersweep.BudgetRecord{Over: []tiersweep.BudgetOver{over("internal/a", "cpu", 11, true), over("internal/a", "wall", 13.5, false)}}, true,
			"unit tier time budget: 1 package over: internal/a (cpu 11s)"},
		{"unconfirmed cpu alone", tiersweep.BudgetRecord{Over: []tiersweep.BudgetOver{over("internal/a", "cpu", 11, false)}}, true,
			"unit tier time budget: CPU over once, not confirmed: internal/a 11s"},
		{"each list cut after ten", tiersweep.BudgetRecord{Over: append(append(cpu, wall...), once...)}, true,
			"unit tier time budget: 11 packages over: " + strings.Join(wantCPU, ", ") + ", and 1 more; " + strings.Join(wantWall, ", ") + ", and 1 more; " + strings.Join(wantOnce, ", ") + ", and 1 more"},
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
}

// TestTierBudgetWallFigures pins the wall list text: wall, user CPU and load,
// with not recorded for a zero figure.
func TestTierBudgetWallFigures(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		cpu, load float64
		figures   string
	}{
		{2.5, 7.4, "user CPU 2.5s, load 7.4"},
		{0, 7.4, "user CPU not recorded, load 7.4"},
		{2.5, 0, "user CPU 2.5s, load not recorded"},
	} {
		item, ok := TierBudgetItem(tiersweep.BudgetRecord{Over: []tiersweep.BudgetOver{{Package: "internal/w", Kind: "wall", Seconds: 13.5, CPUSeconds: c.cpu, Load1: c.load}}})
		want := "unit tier time budget: internal/w wall 13.5s, " + c.figures
		if !ok || item.Summary != want {
			t.Errorf("TierBudgetItem = %q (ok=%v), want %q", item.Summary, ok, want)
		}
	}
}

// TestTierBudgetStaleItem pins the stale-check cases.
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
