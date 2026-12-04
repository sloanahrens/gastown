package daemon

import (
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
)

// TestHandedBackReason pins the rule reapStaleSandboxHook reads: each reason,
// and each live-work state, which must answer "" even with padded assignees.
func TestHandedBackReason(t *testing.T) {
	t.Parallel()
	const seatRig, seatName = "gastown", "furiosa"
	tests := []struct {
		name     string
		status   string
		assignee string
		want     string
	}{
		{"closed_is_closed", "closed", "", "the work is closed"},
		{"closed_wins_over_another_seat", "closed", "gastown/polecats/capable", "the work is closed"},
		{"in_progress_for_another_seat", "in_progress", "gastown/polecats/capable", "the work went to another seat"},
		{"open_unassigned_was_handed_back", "open", "", "the work was handed back"},
		{"open_blank_assignee_was_handed_back", "open", "   ", "the work was handed back"},
		{"in_progress_for_this_seat_is_live", "in_progress", "gastown/polecats/furiosa", ""},
		{"hooked_unassigned_is_live", "hooked", "", ""},
		{"open_for_this_seat_is_live", "open", "gastown/polecats/furiosa", ""},
		{"open_padded_for_this_seat_is_live", "open", "  gastown/polecats/furiosa ", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			issue := &beads.Issue{Status: tt.status, Assignee: tt.assignee}
			if got := handedBackReason(issue, seatRig, seatName); got != tt.want {
				t.Errorf("handedBackReason(status %q, assignee %q) = %q, want %q", tt.status, tt.assignee, got, tt.want)
			}
		})
	}
}
