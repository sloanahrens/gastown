package cmd

import (
	"errors"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/polecat"
)

// TestAgentBeadRetireRecoveryBatchSilent sends a seat to the full check when its
// record alone cannot clear it. Each row removes one guard of the shortcut.
func TestAgentBeadRetireRecoveryBatchSilent(t *testing.T) {
	t.Parallel()
	clean := &beads.AgentFields{AgentState: string(beads.AgentStateIdle), CleanupStatus: string(polecat.CleanupClean)}
	live := polecatSessionSet{polecatSessionKey("gastown", "toast"): polecatSessionEntry{Name: "gt-toast"}}
	tests := []struct {
		name       string
		issue      string
		sessions   polecatSessionSet
		fields     *beads.AgentFields
		err        error
		forbidCall bool
		reason     string
	}{
		{name: "silent record"},
		{name: "record error", fields: clean, err: errors.New("record unreadable")},
		{name: "hooked work bead", issue: "gt-abc", forbidCall: true},
		{name: "live session", sessions: live, fields: clean, reason: "record-state-idle"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			record := func(string, string, *beads.AgentFields) (*beads.AgentFields, error) {
				if tt.forbidCall {
					t.Fatal("record read for a seat with a hooked work bead")
				}
				return tt.fields, tt.err
			}
			p := &polecat.Polecat{Name: "toast", Issue: tt.issue}
			status, ok := recoveryBatchRecordShortcut(tt.sessions, "gastown", "toast", p, record)
			if ok {
				t.Fatalf("recoveryBatchRecordShortcut ok = true, want the seat sent to the full check")
			}
			if status.Reason != tt.reason {
				t.Fatalf("recoveryBatchRecordShortcut reason = %q, want %q", status.Reason, tt.reason)
			}
		})
	}
}
