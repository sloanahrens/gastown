package specdispatch

import (
	"strings"
	"testing"
)

// errbranchSpec is goodSpec with Constraints replaced, its paths on main and the acceptance field set.
func errbranchSpec(constraints, acceptance string) Spec {
	s := goodSpec()
	s.Description = strings.Replace(s.Description, "Go only.", constraints, 1)
	s.Acceptance = acceptance
	s.Target = targetOf(constraintFilePaths(constraints)...)
	return s
}

// The tests call Lint, the call site. Rows with want name errbranchWarnText exactly; the rest hold no warning.
func TestErrbranchWarnRows(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, constraints, acceptance string
		want                          bool
	}{
		{"no row words", "Returns an error when the file is unreadable.", goodAcceptance, true},
		{"returns the error", "Pass it on: returns the error unchanged.", goodAcceptance, true},
		{"error return", "Keep the signature; the error return stays.", goodAcceptance, true},
		{"error row in constraints", "Returns an error when unreadable; an error row covers it.", goodAcceptance, false},
		{"error case in acceptance", "Returns an error when unreadable.", "- [ ] one\n- [ ] error case: unreadable\n- [ ] three", false},
		{"failing fake in acceptance", "Returns an error when unreadable.", "- [ ] one\n- [ ] a failing fake\n- [ ] three", false},
		{"fails when in constraints", "Returns an error; a fake fails when denied.", goodAcceptance, false},
		{"no return words", "Go only; keep the signature.", goodAcceptance, false},
		{"no error return added", "No error return is added.", goodAcceptance, false},
		{"adds no error return", "Adds no error return.", goodAcceptance, false},
		{"does not return an error", "It does not return an error.", goodAcceptance, false},
		{"never returns an error", "Never returns an error; the signature is unchanged.", goodAcceptance, false},
		{"without an error return", "The change is made without an error return.", goodAcceptance, false},
		{"negation in a later sentence", "Returns an error when unreadable. No other change.", goodAcceptance, true},
		{"nothing is not a negation", "The error return stays; nothing else is negated.", goodAcceptance, true},
		{"negated and plain phrase", "No error return is added to A. B returns an error when unreadable.", goodAcceptance, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := Lint(errbranchSpec(tc.constraints, tc.acceptance), defaultTemplate())
			if !tc.want && len(v.Warnings) != 0 {
				t.Errorf("warnings = %q, want none", v.Warnings)
			}
			if tc.want && (len(v.Warnings) != 1 || v.Warnings[0] != errbranchWarnText) {
				t.Errorf("warnings = %q, want exactly %q", v.Warnings, errbranchWarnText)
			}
		})
	}
}

// The warning is advice: the warned bead and the same bead with an error row get the same route, field, refusals and line.
// A warning that refuses or moves the route turns this red.
func TestErrbranchWarnKeepsRoute(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, size string }{{"clean bead", "one worker, one MR"}, {"refused bead", "three workers, one MR"}}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			warn := errbranchSpec("Returns an error when the file is unreadable.", goodAcceptance)
			plain := errbranchSpec("Returns an error when the file is unreadable; an error row covers it.", goodAcceptance)
			warn.Description = strings.Replace(warn.Description, "one worker, one MR", tc.size, 1)
			plain.Description = strings.Replace(plain.Description, "one worker, one MR", tc.size, 1)
			v, base := Lint(warn, defaultTemplate()), Lint(plain, defaultTemplate())
			if len(v.Warnings) != 1 || len(base.Warnings) != 0 {
				t.Fatalf("warnings = %q / %q, want one on the warned bead and none on the covered one", v.Warnings, base.Warnings)
			}
			if v.Route != base.Route || v.Field != base.Field || len(v.Refusals) != len(base.Refusals) || v.Line(warn.ID) != base.Line(warn.ID) {
				t.Errorf("warned = %s %q %q, covered = %s %q %q", v.Route, v.Field, v.Line(warn.ID), base.Route, base.Field, base.Line(warn.ID))
			}
		})
	}
}
