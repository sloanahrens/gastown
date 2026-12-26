package tiersweep

import (
	"slices"
	"testing"
)

func TestJudgeBudget(t *testing.T) {
	t.Parallel()
	const (
		firmCPU    = "BUDGET: internal/a used 11s user CPU (sys 1s, wall 12s) (limit 10s user CPU); slowest: TestX 2s\n"
		reported   = "BUDGET (reported only, CPU idle 3.0% < 6.2% (one of 16 cores); GATE_STRICT_BUDGET=1 enforces): internal/b used 12s user CPU (sys 1s, wall 13s) (limit 10s user CPU); slowest:\n"
		wall13     = "TIER: internal/c took 13.9s of wall time, over the unit tier's 5s per package\n"
		wall45     = "TIER: internal/z took 45s of wall time, over the unit tier's 5s per package\n"
		wall60     = "TIER: internal/m took 60s of wall time, over the unit tier's 5s per package\n"
		cpu20      = "BUDGET: internal/k used 20s user CPU (sys 1s, wall 21s) (limit 10s user CPU); slowest:\n"
		unmeasured = "BUDGET: internal/u passed but its CPU time was not recorded (wall 99s); the budget cannot judge it\n"
		unreadOne  = "TIER: internal/d took slow of wall time, over the unit tier's 5s per package\n"
		unreadTwo  = "BUDGET: internal/e used fast user CPU\n"
	)
	cases := []struct {
		name       string
		log        string
		exit       int
		prev       BudgetRecord
		wantOver   []BudgetOver
		wantUnread string
	}{
		{"wall unconfirmed on first run", wall13, 0, BudgetRecord{}, []BudgetOver{{Package: "internal/c", Kind: "wall", Seconds: 13.9}}, ""},
		{"wall confirmed by prev", wall13, 0, BudgetRecord{Over: []BudgetOver{{Package: "internal/c", Kind: "wall"}}}, []BudgetOver{{Package: "internal/c", Kind: "wall", Confirmed: true, Seconds: 13.9}}, ""},
		{"prev same package other kind", wall13, 0, BudgetRecord{Over: []BudgetOver{{Package: "internal/c", Kind: "cpu"}}}, []BudgetOver{{Package: "internal/c", Kind: "wall", Seconds: 13.9}}, ""},
		{"firm cpu confirmed at once", firmCPU, 0, BudgetRecord{}, []BudgetOver{{Package: "internal/a", Kind: "cpu", Firm: true, Confirmed: true, Seconds: 11}}, ""},
		{"worst ratio first", reported + wall45, 0, BudgetRecord{}, []BudgetOver{{Package: "internal/z", Kind: "wall", Seconds: 45}, {Package: "internal/b", Kind: "cpu", Seconds: 12}}, ""},
		{"ratio tie by package, unmeasured last", wall60 + cpu20 + unmeasured, 0, BudgetRecord{}, []BudgetOver{{Package: "internal/k", Kind: "cpu", Firm: true, Confirmed: true, Seconds: 20}, {Package: "internal/m", Kind: "wall", Seconds: 60}, {Package: "internal/u", Kind: "unmeasured", Seconds: 99}}, ""},
		{"non-zero exit with no overrun", "FAIL\n", 1, BudgetRecord{}, nil, "budget exited 1 with no overrun line"},
		{"unread alarm at exit 0", unreadOne, 0, BudgetRecord{}, nil, `1 unread budget line(s), first: "TIER: internal/d took slow of wall time, over the unit tier's 5s per package"`},
		{"unread alarm beside a good overrun", firmCPU + unreadOne, 0, BudgetRecord{}, []BudgetOver{{Package: "internal/a", Kind: "cpu", Firm: true, Confirmed: true, Seconds: 11}}, `1 unread budget line(s), first: "TIER: internal/d took slow of wall time, over the unit tier's 5s per package"`},
		{"non-zero exit with an overrun read", firmCPU, 1, BudgetRecord{}, []BudgetOver{{Package: "internal/a", Kind: "cpu", Firm: true, Confirmed: true, Seconds: 11}}, ""},
		{"two unread lines count and quote first", unreadOne + unreadTwo, 0, BudgetRecord{}, nil, `2 unread budget line(s), first: "TIER: internal/d took slow of wall time, over the unit tier's 5s per package"`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got := JudgeBudget(c.log, c.exit, c.prev)
			if !slices.Equal(got.Over, c.wantOver) {
				t.Errorf("Over = %+v, want %+v", got.Over, c.wantOver)
			}
			if got.Unreadable != c.wantUnread {
				t.Errorf("Unreadable = %q, want %q", got.Unreadable, c.wantUnread)
			}
		})
	}
}
