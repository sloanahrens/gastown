package tiersweep

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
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

func cpuPkgLines(lo, hi int, d string) string {
	var b strings.Builder
	for i := lo; i < hi; i++ {
		fmt.Fprintf(&b, "CPU: internal/p%02d %s\n", i, d)
	}
	return b.String()
}

func runMap(n int, d float64) map[string]float64 {
	m := map[string]float64{}
	for i := range n {
		m[fmt.Sprintf("internal/p%02d", i)] = d
	}
	return m
}

// TestJudgeBudgetLoad covers the daily load factor, the excused CPU overruns
// and the CPU history the record keeps across runs.
func TestJudgeBudgetLoad(t *testing.T) {
	t.Parallel()
	kept := []map[string]float64{{"internal/a": 1}, {"internal/a": 2}}
	cases := []struct {
		name         string
		log          string
		prev         BudgetRecord
		wantOver     []BudgetOver
		wantFactor   float64
		wantCompared int
		wantRuns     []map[string]float64 // skipped when nil
	}{
		{"loaded run excuses a firm overrun", "CPU: internal/p00 5s\n" + cpuPkgLines(1, 11, "1.5s") + "CPU: internal/a 14s\nBUDGET: internal/a used 14s user CPU (sys 1s, wall 99s) (limit 10s user CPU); slowest:\n", BudgetRecord{Runs: []map[string]float64{runMap(11, 1)}}, []BudgetOver{{Package: "internal/a", Kind: "cpu", Firm: true, Excused: true, Seconds: 14}}, 1.5, 11, nil},
		{"still over after the factor stays confirmed", cpuPkgLines(0, 10, "2s") + "CPU: internal/a 25s\nBUDGET: internal/a used 25s user CPU (sys 1s, wall 99s) (limit 10s user CPU); slowest:\n", BudgetRecord{Runs: []map[string]float64{runMap(10, 1)}}, []BudgetOver{{Package: "internal/a", Kind: "cpu", Firm: true, Confirmed: true, Seconds: 25}}, 2, 10, nil},
		{"fewer than 10 packages gives factor 1", cpuPkgLines(0, 2, "2s") + "CPU: internal/a 12s\nBUDGET: internal/a used 12s user CPU (sys 1s, wall 99s) (limit 10s user CPU); slowest:\n", BudgetRecord{Runs: []map[string]float64{runMap(2, 1)}}, []BudgetOver{{Package: "internal/a", Kind: "cpu", Firm: true, Confirmed: true, Seconds: 12}}, 1, 2, nil},
		{"the factor stops at 2", cpuPkgLines(0, 10, "3s"), BudgetRecord{Runs: []map[string]float64{runMap(10, 1)}}, nil, 2, 10, nil},
		{"a quiet run never goes below 1", cpuPkgLines(0, 10, "1s"), BudgetRecord{Runs: []map[string]float64{runMap(10, 2)}}, nil, 1, 10, nil},
		{"seven earlier runs are trimmed", "CPU: internal/a 8s\n", BudgetRecord{Runs: []map[string]float64{{"internal/a": 1}, {"internal/a": 2}, {"internal/a": 3}, {"internal/a": 4}, {"internal/a": 5}, {"internal/a": 6}, {"internal/a": 7}}}, nil, 1, 1, []map[string]float64{{"internal/a": 2}, {"internal/a": 3}, {"internal/a": 4}, {"internal/a": 5}, {"internal/a": 6}, {"internal/a": 7}, {"internal/a": 8}}},
		{"no CPU line keeps the earlier runs", "TIER: internal/c took 13.9s of wall time, over the unit tier's 5s per package\n", BudgetRecord{Runs: kept}, []BudgetOver{{Package: "internal/c", Kind: "wall", Seconds: 13.9}}, 0, 0, kept},
		{"an excused earlier overrun confirms nothing", "BUDGET (reported only, CPU idle 3.0% < 6.2% (one of 16 cores); GATE_STRICT_BUDGET=1 enforces): internal/b used 12s user CPU (sys 1s, wall 13s) (limit 10s user CPU); slowest:\n", BudgetRecord{Over: []BudgetOver{{Package: "internal/b", Kind: "cpu", Excused: true}}}, []BudgetOver{{Package: "internal/b", Kind: "cpu", Seconds: 12}}, 0, 0, nil},
		{"unparseable CPU line skipped", "CPU: internal/a fast\nCPU: internal/b 1s\nCPU: internal/c -2s\nCPU: internal/d\nCPU: internal/z 300ms\nCPU: internal/e 500ms\n", BudgetRecord{}, nil, 0, 0, []map[string]float64{{"internal/b": 1, "internal/e": 0.5}}},
		{"zero reference not compared", "CPU: internal/a 2s\nCPU: internal/b 2s\nCPU: internal/d 2s\n", BudgetRecord{Runs: []map[string]float64{{"internal/a": 0, "internal/b": 1, "internal/d": -1}}}, nil, 1, 1, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got := JudgeBudget(c.log, 0, c.prev)
			if !slices.Equal(got.Over, c.wantOver) {
				t.Errorf("Over = %+v, want %+v", got.Over, c.wantOver)
			}
			if got.Factor != c.wantFactor || got.Compared != c.wantCompared {
				t.Errorf("Factor, Compared = %v, %d; want %v, %d", got.Factor, got.Compared, c.wantFactor, c.wantCompared)
			}
			if c.wantRuns != nil && !reflect.DeepEqual(got.Runs, c.wantRuns) {
				t.Errorf("Runs = %v, want %v", got.Runs, c.wantRuns)
			}
		})
	}
}
