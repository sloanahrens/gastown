package tiersweep

import (
	"slices"
	"testing"
)

// TestParseBudgetOversCPULoad pins the TIER wall note's CPU and load1 figures.
func TestParseBudgetOversCPULoad(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		note      string
		cpu, load float64
		bad       bool
	}{
		{" [user CPU 12.3s; load1 7.4 at start]", 12.3, 7.4, false},
		{"", 0, 0, false},
		{" [user CPU not measured; load1 unknown at start]", 0, 0, false},
		{" [user CPU fast; load1 7.4 at start]", 0, 0, true},
		{" [user CPU 12.3s; load1 heavy at start]", 0, 0, true},
		{" [user CPU 12.3s; load1 7.4]", 0, 0, true},
	} {
		line := "TIER: internal/c took 13.9s of wall time" + c.note
		got, unread := ParseBudgetOvers(line + "\n")
		if c.bad {
			if len(got) != 0 || !slices.Equal(unread, []string{line}) {
				t.Errorf("ParseBudgetOvers(%q) = %+v, unread %q; want the line unread", line, got, unread)
			}
			continue
		}
		want := []BudgetOver{{Package: "internal/c", Kind: "wall", Seconds: 13.9, CPUSeconds: c.cpu, Load1: c.load}}
		if !slices.Equal(got, want) || len(unread) != 0 {
			t.Errorf("ParseBudgetOvers(%q) = %+v, unread %q; want %+v", line, got, unread, want)
		}
	}
}

func TestParseBudgetOvers(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		log        string
		want       []BudgetOver
		wantUnread []string
	}{
		{"firm cpu", "BUDGET: internal/a used 11s user CPU (sys 1s, wall 12s) (limit 10s user CPU); slowest: TestX 2s\n", []BudgetOver{{Package: "internal/a", Kind: "cpu", Firm: true, Seconds: 11}}, nil},
		{"reported only cpu", "BUDGET (reported only, CPU idle 3.0% < 6.2% (one of 16 cores); GATE_STRICT_BUDGET=1 enforces): internal/a used 12.5s user CPU (sys 1s, wall 13s) (limit 10s user CPU); slowest:\n", []BudgetOver{{Package: "internal/a", Kind: "cpu", Seconds: 12.5}}, nil},
		{"unmeasured", "BUDGET: internal/b passed but its CPU time was not recorded (wall 1.234s); the budget cannot judge it\n", []BudgetOver{{Package: "internal/b", Kind: "unmeasured", Seconds: 1.234}}, nil},
		{"wall", "TIER: internal/c took 13.9s of wall time, over the unit tier's 5s per package (warning only, since wall time depends on host load and a landing never fails on it; make tier-check does). Make its tests faster: there is no slow tier to move it to (gt-ik4a1.9)\n", []BudgetOver{{Package: "internal/c", Kind: "wall", Seconds: 13.9}}, nil},
		{"tracked and ordinary output", "over budget (tracked, limit 10s user CPU):\n" +
			"  internal/a used 11s user CPU (sys 1s, wall 12s) (gt-abc)\n" +
			"over 10s of wall time (reported only; the budget is on user CPU):\n" +
			"  internal/a used 11s user CPU (sys 1s, wall 12s)\n" +
			"TIER: reading package summaries: boom\n" +
			"ok  \tgithub.com/steveyegge/gastown/internal/a\t1.2s\n" +
			"--- FAIL: TestX (0.01s)\n", nil, []string{"TIER: reading package summaries: boom"}},
		{"unparseable cpu duration", "BUDGET: internal/a used fast user CPU (limit 10s user CPU); slowest:\n", nil, []string{"BUDGET: internal/a used fast user CPU (limit 10s user CPU); slowest:"}},
		{"unparseable wall duration", "TIER: internal/c took slow of wall time, over the unit tier's 5s per package\n", nil, []string{"TIER: internal/c took slow of wall time, over the unit tier's 5s per package"}},
		{"unparseable unmeasured wall", "BUDGET: internal/b passed but its CPU time was not recorded (wall fast); the budget cannot judge it\n", nil, []string{"BUDGET: internal/b passed but its CPU time was not recorded (wall fast); the budget cannot judge it"}},
		{"one good and one bad", "BUDGET: internal/a used 11s user CPU (sys 1s, wall 12s) (limit 10s user CPU); slowest: TestX 2s\nTIER: internal/c took 13.9 of wall time\n", []BudgetOver{{Package: "internal/a", Kind: "cpu", Firm: true, Seconds: 11}}, []string{"TIER: internal/c took 13.9 of wall time"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, gotUnread := ParseBudgetOvers(c.log)
			if !slices.Equal(got, c.want) {
				t.Errorf("ParseBudgetOvers(%q) overs = %+v, want %+v", c.log, got, c.want)
			}
			if !slices.Equal(gotUnread, c.wantUnread) {
				t.Errorf("ParseBudgetOvers(%q) unread = %q, want %q", c.log, gotUnread, c.wantUnread)
			}
		})
	}
}
