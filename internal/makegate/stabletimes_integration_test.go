//go:build integration

package makegate

import (
	"strings"
	"testing"
)

// TestIntegrationGateStableTimesInCI checks "gate-test runs stabletimes before the build only when
// GITHUB_ACTIONS is true, and a failure warns and the gate goes on".
// Mutation: drop the GITHUB_ACTIONS guard, and the false run warns; drop the warning's `||`, and
// the failing run stops at stabletimes and never prints the build line.
func TestIntegrationGateStableTimesInCI(t *testing.T) {
	const warning = "gate: WARNING: could not set stable file times; the gate continues"
	for _, tc := range []struct {
		name     string
		ci       string
		wantWarn bool
	}{
		{"GITHUB_ACTIONS=true warns and continues", "true", true},
		{"GITHUB_ACTIONS=false does not run it", "false", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newGateSandbox(t).runTarget("gate-test", []string{"-o", "lint"},
				"GITHUB_ACTIONS="+tc.ci, "STUB_GO_FAIL=run")
			if got := strings.Contains(r.Stderr, warning); got != tc.wantWarn {
				t.Fatalf("warning line present = %v, want %v\nstderr:\n%s", got, tc.wantWarn, r.Stderr)
			}
			if r.Code == 0 || !strings.Contains(r.Stderr, "gate: build (") {
				t.Fatalf("gate-test exited %d and did not go on past stabletimes to the build stage\nstderr:\n%s", r.Code, r.Stderr)
			}
			if strings.Contains(r.Stderr, "gate: FAILED at stabletimes") {
				t.Fatalf("gate-test stopped at stabletimes instead of continuing\nstderr:\n%s", r.Stderr)
			}
		})
	}
}
