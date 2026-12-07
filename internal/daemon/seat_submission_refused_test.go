package daemon

import (
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/stretchr/testify/require"
)

// TestSeatSubmissionRefused (gt-t1ymbo): a first-pass submission whose branch
// reverts merged work gets no READY TO LAND block and one escalation from the
// seat's address carrying the refusal. A failed escalation keeps the seat with
// the ready step unsettled, and the next pass raises it.
func TestSeatSubmissionRefused(t *testing.T) {
	t.Parallel()
	const refusal = "the revert check could not run, so the branch is refused"
	seatAddress := endRig + "/polecats/" + endPolecat
	createErr := errors.New("dolt create refused")
	tests := []struct {
		name          string
		escalationErr error
		wantReason    string
		wantEscalate  int
		wantReady     bool
	}{
		{"a refusal", nil, "", 1, true},
		{"a failed escalation", createErr, outboxReadyReason + ": filing the escalation: " + createErr.Error(), 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newSeatEndFake(t)
			seedSeatBead(t, f, "")
			writeSeatOutbox(t, f.town, seatOutboxSubmission(), "")
			f.origin.mergeBaseErr = errors.New("no merge base")
			if tt.escalationErr != nil {
				f.host.openRecoveryBeads = func([]string) beads.Client {
					return failingEscalationClient{Client: f.agentDB, err: tt.escalationErr}
				}
			}
			require.Equal(t, tt.wantReason, f.host.applySeatOutbox(endRig, endPolecat, endBead))
			escalations, err := beads.ListEscalations(f.agentDB)
			require.NoError(t, err)
			require.Len(t, escalations, tt.wantEscalate)
			rec, _, err := readAppliedSeatOutbox(f.town, endRig, endPolecat)
			require.NoError(t, err)
			require.Equal(t, tt.wantReady, rec.Ready, "a failed escalation leaves the ready step unsettled")
			// The next pass finds the bead store sound, so a refusal the first
			// pass could not raise is raised there.
			f.host.openRecoveryBeads = func([]string) beads.Client { return f.agentDB }
			require.Empty(t, f.host.applySeatOutbox(endRig, endPolecat, endBead), "the next pass must not keep the seat")
			escalations, err = beads.ListEscalations(f.agentDB)
			require.NoError(t, err)
			require.Len(t, escalations, 1, "the next pass must raise the escalation")
			fields := beads.ParseEscalationFields(escalations[0].Description)
			require.Equal(t, seatAddress, fields.EscalatedBy)
			require.Contains(t, fields.Reason, refusal)
			require.Equal(t, endBead, fields.RelatedBead)
			issue, err := f.agentDB.Show(endBead)
			require.NoError(t, err)
			require.Zero(t, strings.Count(issue.Notes, land.ReadyNoteMarker), "a refused submission gets no READY TO LAND block")
		})
	}
}
