package cmd

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

// TestRigSettingsRestartNotice pins the restart line a set or unset prints for
// the merge_queue follow-up keys, which the daemon reads once. landing.followups,
// read at each landing, and theme.name print none.
func TestRigSettingsRestartNotice(t *testing.T) {
	t.Parallel()
	const notice = "takes effect at the next daemon restart"
	for _, tc := range []struct {
		keyPath, value string
		want           bool
	}{
		{"landing.followups", "true", false},
		{"merge_queue.followup_backpressure", "12", true},
		{"merge_queue.followup_budget_percent", "25", true},
		{"theme.name", "forest", false},
	} {
		t.Run(tc.keyPath, func(t *testing.T) {
			t.Parallel()
			townRoot, rigName := setupTestRigForSettings(t)
			var setOut, unsetOut bytes.Buffer
			if err := rigSettingsSet(townRigCmdEnv(townRoot, &setOut, io.Discard), []string{rigName, tc.keyPath, tc.value}); err != nil {
				t.Fatalf("set %s: %v", tc.keyPath, err)
			}
			if got := strings.Contains(setOut.String(), notice); got != tc.want {
				t.Errorf("set %s: restart notice = %v, want %v", tc.keyPath, got, tc.want)
			}
			if err := rigSettingsUnset(townRigCmdEnv(townRoot, &unsetOut, io.Discard), []string{rigName, tc.keyPath}); err != nil {
				t.Fatalf("unset %s: %v", tc.keyPath, err)
			}
			if got := strings.Contains(unsetOut.String(), notice); got != tc.want {
				t.Errorf("unset %s: restart notice = %v, want %v", tc.keyPath, got, tc.want)
			}
		})
	}
}
