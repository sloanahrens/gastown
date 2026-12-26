package tiersweep

import (
	"slices"
	"testing"
)

func TestParseBudgetOvers(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		log  string
		want []BudgetOver
	}{
		{"firm cpu", "BUDGET: internal/a used 11s user CPU (sys 1s, wall 12s) (limit 10s user CPU); slowest: TestX 2s\n",
			[]BudgetOver{{Package: "internal/a", Kind: "cpu", Firm: true, Seconds: 11}}},
		{"reported only cpu", "BUDGET (reported only, CPU idle 3.0% < 6.2% (one of 16 cores); GATE_STRICT_BUDGET=1 enforces): internal/a used 12.5s user CPU (sys 1s, wall 13s) (limit 10s user CPU); slowest:\n",
			[]BudgetOver{{Package: "internal/a", Kind: "cpu", Seconds: 12.5}}},
		{"unmeasured", "BUDGET: internal/b passed but its CPU time was not recorded (wall 1.234s); the budget cannot judge it\n",
			[]BudgetOver{{Package: "internal/b", Kind: "unmeasured", Seconds: 1.234}}},
		{"wall", "TIER: internal/c took 13.9s of wall time, over the unit tier's 5s per package (warning only, since wall time depends on host load and a landing never fails on it; make tier-check does). Make its tests faster: there is no slow tier to move it to (gt-ik4a1.9)\n",
			[]BudgetOver{{Package: "internal/c", Kind: "wall", Seconds: 13.9}}},
		{"tracked and ordinary output", "over budget (tracked, limit 10s user CPU):\n" +
			"  internal/a used 11s user CPU (sys 1s, wall 12s) (gt-abc)\n" +
			"over 10s of wall time (reported only; the budget is on user CPU):\n" +
			"  internal/a used 11s user CPU (sys 1s, wall 12s)\n" +
			"TIER: reading package summaries: boom\n" +
			"ok  \tgithub.com/steveyegge/gastown/internal/a\t1.2s\n" +
			"--- FAIL: TestX (0.01s)\n", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := ParseBudgetOvers(c.log); !slices.Equal(got, c.want) {
				t.Errorf("ParseBudgetOvers(%q) = %+v, want %+v", c.log, got, c.want)
			}
		})
	}
}
