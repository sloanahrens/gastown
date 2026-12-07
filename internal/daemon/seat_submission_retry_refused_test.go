package daemon

import (
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/stretchr/testify/require"
)

// unreadableRetryClient is the town's bead store failing every read of the bead.
type unreadableRetryClient struct{ beads.Client }

func (unreadableRetryClient) Show(string) (*beads.Issue, error) {
	return nil, errors.New("dolt unavailable")
}

// TestSeatRetryRefused (gt-21con4): a retry pass of a kept submission rechecks
// the branch for reverted work. A refusal gets no READY TO LAND block and one
// escalation from the seat's address; a failed escalation or bead read keeps
// the seat with the ready step pending.
func TestSeatRetryRefused(t *testing.T) {
	t.Parallel()
	const refusal = "the revert check could not run, so the branch is refused"
	seatAddress := endRig + "/polecats/" + endPolecat
	createErr := errors.New("dolt create refused")
	tests := []struct {
		name         string
		retry        func(f *seatEndFake) beads.Client
		wantReason   string
		wantEscalate int
		wantReady    bool
	}{
		{"a refusal", func(f *seatEndFake) beads.Client { return f.agentDB }, "", 1, true},
		{"a failed escalation", func(f *seatEndFake) beads.Client {
			return refusalCreateClient{Client: f.agentDB, err: createErr}
		}, outboxReadyReason + ": filing the escalation: " + createErr.Error(), 0, false},
		{"a failed bead read", func(f *seatEndFake) beads.Client {
			return unreadableRetryClient{Client: f.agentDB}
		}, outboxNotReadReason + ": cannot read its bead: dolt unavailable", 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newSeatEndFake(t)
			seedSeatBead(t, f, "")
			writeSeatOutbox(t, f.town, seatOutboxSubmission(), "")
			firstPass := &refusedOnceReadyClient{Client: f.agentDB}
			f.host.openRecoveryBeads = func([]string) beads.Client { return firstPass }
			require.True(t, strings.HasPrefix(f.host.applySeatOutbox(endRig, endPolecat, endBead), outboxReadyReason), "the first pass must keep the seat with the ready step pending")

			// The retry is the pass that meets the reverting branch: the first
			// pass met a store that refused its ready write with origin
			// confirming the submission, so the first pass raises no refusal
			// (gt-t1ymbo).
			f.origin.mergeBaseErr = errors.New("no merge base")
			f.host.openRecoveryBeads = func([]string) beads.Client { return tt.retry(f) }
			require.Equal(t, tt.wantReason, f.host.applySeatOutbox(endRig, endPolecat, endBead))
			issue, err := f.agentDB.Show(endBead)
			require.NoError(t, err)
			require.Zero(t, strings.Count(issue.Notes, land.ReadyNoteMarker), "a refused submission gets no READY TO LAND block")
			escalations, err := beads.ListEscalations(f.agentDB)
			require.NoError(t, err)
			require.Len(t, escalations, tt.wantEscalate)
			for _, esc := range escalations {
				fields := beads.ParseEscalationFields(esc.Description)
				require.Equal(t, seatAddress, fields.EscalatedBy)
				require.Contains(t, fields.Reason, refusal)
				require.Equal(t, endBead, fields.RelatedBead)
			}
			rec, _, err := readAppliedSeatOutbox(f.town, endRig, endPolecat)
			require.NoError(t, err)
			require.Equal(t, tt.wantReady, rec.Ready, "the ready step must be pending after a failed escalation or read")
		})
	}
}
