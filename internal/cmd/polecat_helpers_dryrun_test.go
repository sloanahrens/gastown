package cmd

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/rig"
)

// A reusable seat is still refused, but its verdict names what the refusal
// preserves instead of the bare "blocked" it used to print; every other result
// prints as before (gt-9sklei).
func TestDryRunVerdict(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		result  *SafetyCheckResult
		want    string
		notWant string
	}{
		{
			name:    "reusable seat",
			result:  &SafetyCheckResult{Blocked: true, Reusable: true, Reasons: []string{"cleanup_status=<missing>"}},
			want:    "reusable, not nuked: the bead is open",
			notWant: "blocked",
		},
		{
			name:   "blocked",
			result: &SafetyCheckResult{Blocked: true, Reasons: []string{"has open MR (mr-1)"}},
			want:   "blocked",
		},
		{name: "clear", result: &SafetyCheckResult{}, want: "clear"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			displayDryRunSafetyCheckTo(&out, dryRunVerdictTarget(t), tt.result, dryRunSafetyReads{
				get: func(string) (*polecat.Polecat, error) { return nil, errors.New("no such polecat") },
				bd:  beadsfake.New(),
			})
			text := out.String()
			if !strings.Contains(text, tt.want) {
				t.Errorf("dry-run safety listing lacks %q:\n%s", tt.want, text)
			}
			if tt.notWant != "" && strings.Contains(text, tt.notWant) {
				t.Errorf("dry-run safety listing still prints %q:\n%s", tt.notWant, text)
			}
		})
	}
}

// dryRunVerdictTarget is a target whose listing needs no manager or town: the
// reads are injected and only the rig's path labels the agent bead.
func dryRunVerdictTarget(t *testing.T) polecatTarget {
	t.Helper()
	return polecatTarget{rigName: "gastown", polecatName: "ember", r: &rig.Rig{Name: "gastown", Path: t.TempDir()}}
}
