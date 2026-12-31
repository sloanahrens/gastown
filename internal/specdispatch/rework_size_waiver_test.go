package specdispatch

import "testing"

// A rework whose kept branch adds at most 400 lines is waived for both the
// story-point size gate and the change budget, without size-ok; a rework over
// 400, with no branch or count, and a bead without rework keep the unchanged
// refusal. AutoWaived is true only for the over-limit rework without size-ok.
func TestReworkSizeWaiver(t *testing.T) {
	t.Parallel()
	size := workerSizeWithBudget("Change: at most 450 added lines in 3 files.")
	base := sizedSpec(size, "sp-minutes:40")
	reworkOnly := []string{"rework", "sp-minutes:40"}
	reworkOK := []string{"rework", "size-ok", "sp-minutes:40"}
	cases := []struct {
		name       string
		labels     []string
		kept       int
		refuse     bool
		autoWaived bool
	}{
		{"rework at the 400-line bound", reworkOnly, 400, false, true},
		{"rework over the bound", reworkOnly, 401, true, false},
		{"rework with no branch or count", reworkOnly, 0, true, false},
		{"a bead without rework", []string{"sp-minutes:40"}, 400, true, false},
		{"rework and size-ok with no count", reworkOK, 0, false, false},
		{"rework and size-ok with a large count", reworkOK, 5000, false, false},
	}
	for _, tc := range cases {
		for _, gate := range []struct {
			name string
			opts LintOptions
		}{
			{"story points", LintOptions{LintOverMinutes: 11}},
			{"change budget", LintOptions{BudgetMaxLines: 300}},
		} {
			t.Run(tc.name+"/"+gate.name, func(t *testing.T) {
				t.Parallel()
				s := sizedSpec(size, tc.labels...)
				s.KeptBranchAdded = tc.kept
				v := LintWith(s, defaultTemplate(), gate.opts)
				if tc.refuse {
					ref := LintWith(base, defaultTemplate(), gate.opts)
					if v.Route != RouteRefuse || v.Field != "size" || v.Reason != ref.Reason {
						t.Fatalf("LintWith = %s, want the unchanged size refusal %s", v.Line(s.ID), ref.Line(base.ID))
					}
				} else if !v.Clean() {
					t.Fatalf("LintWith refused: %s", v.Line(s.ID))
				}
				if got := AutoWaived(s, Sections(s.Description)["size"], gate.opts); got != tc.autoWaived {
					t.Errorf("AutoWaived = %t, want %t", got, tc.autoWaived)
				}
			})
		}
	}
}
