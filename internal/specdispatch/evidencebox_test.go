package specdispatch

import (
	"strings"
	"testing"
)

// evidenceBoxFix is the sentence a refusal ends with.
const evidenceBoxFix = "delete the evidence clause and keep the behavior and its test command"

// TestEvidenceBox refuses every phrasing that asks for pasted or recorded
// evidence of a run, naming the box, and accepts a command-only or red-change
// box (gt-7qtrif).
func TestEvidenceBox(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		box     string
		refused bool
	}{
		{"", "PASTE the output", true},
		{"", "the red line is in the commit body", true},
		{"", "the failing line is in the commit body", true},
		{"", "the commit body shows the output", true},
		{"", "the commit message holds the error tail", true},
		{"", "the bead note states the failure", true},
		{"", "the bead comment records the result", true},
		{"", "go test ./internal/specdispatch -run TestEvidenceBox -count=1 passes", false},
		{"", "removing the guard turns TestEvidenceBoxRefusesRedLine red", false},
		{"", "the commit message states which change turns TestEvidenceBoxRefusesPaste red", false},
		{"recording_verb_refused", "the commit body names the mutation and the result", true},
		{"reversed_order_refused", "the test output is in the commit body", true},
		{"reason_explained_allowed", "the commit message says why the error is wrapped", false},
		{"dropped_line_allowed", "the log line is dropped and the commit body explains the choice", false},
	} {
		name := tc.name
		if name == "" {
			name = tc.box
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			v := lintAcceptance("- [ ] " + tc.box)
			if (v.Route == RouteRefuse) != tc.refused {
				t.Fatalf("%q: Lint = %+v, refused = %v", tc.box, v, v.Route == RouteRefuse)
			}
			if !tc.refused {
				return
			}
			r, blocked := evidenceBoxRefusal("- [ ] " + tc.box)
			if !blocked || r.Field != acceptanceBoxField {
				t.Errorf("%q: evidenceBoxRefusal = %+v, blocked = %v, want a refusal on %s", tc.box, r, blocked, acceptanceBoxField)
			}
			if !strings.Contains(v.Reason, tc.box) || !strings.Contains(v.Reason, evidenceBoxFix) {
				t.Errorf("%q: reason %q does not name the box and the fix", tc.box, v.Reason)
			}
		})
	}
}
