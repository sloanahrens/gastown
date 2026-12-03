package cmd

import (
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/polecat"
)

// TestAgentBeadRetireRecoveryBatchIdle: the batch's record-only shortcut clears
// an idle clean seat from its record alone, with no preloaded agent bead and no
// session, and refuses a record that says working, naming its state. The file
// does not build on the base commit, where recoveryBatchRecordShortcut does not
// exist, which is the red for both rows.
func TestAgentBeadRetireRecoveryBatchIdle(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		fields     beads.AgentFields
		wantOK     bool
		wantReason string
	}{
		{
			name:       "idle clean seat is reported idle",
			fields:     beads.AgentFields{AgentState: string(beads.AgentStateIdle), CleanupStatus: string(polecat.CleanupClean)},
			wantOK:     true,
			wantReason: "idle-from-agent-bead",
		},
		{
			name:       "working record is not cleared",
			fields:     beads.AgentFields{AgentState: string(beads.AgentStateWorking), CleanupStatus: string(polecat.CleanupClean)},
			wantOK:     false,
			wantReason: "record-state-working",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			record := func(_, _ string, _ *beads.AgentFields) (*beads.AgentFields, error) {
				f := tt.fields
				return &f, nil
			}
			status, ok := recoveryBatchRecordShortcut(nil, "gastown", "toast", &polecat.Polecat{Name: "toast"}, record)
			if ok != tt.wantOK || status.Reason != tt.wantReason {
				t.Fatalf("recoveryBatchRecordShortcut ok = %v, reason = %q; want ok = %v, reason = %q", ok, status.Reason, tt.wantOK, tt.wantReason)
			}
		})
	}
}
