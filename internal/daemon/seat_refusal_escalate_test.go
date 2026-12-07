package daemon

import (
	"errors"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/outbox"
	"github.com/stretchr/testify/require"
)

// refusalCreateClient is the bead client of a town whose create errors: every
// read is the fixture's own, and an escalation bead cannot be filed (gt-ezxl3r).
type refusalCreateClient struct {
	beads.Client
	err error
}

func (c refusalCreateClient) Create(beads.CreateOptions) (*beads.Issue, error) {
	return nil, c.err
}

// TestEscalateSeatRefusal (gt-ezxl3r): a host refusal raises one escalation from
// the actor carrying its text, origin's own refusal (no text) raises none, and an
// escalation the bead client cannot file returns the create's error.
func TestEscalateSeatRefusal(t *testing.T) {
	t.Parallel()
	const refusal = "the host refuses the submission: origin's tip is not the reported head"
	seatAddress := endRig + "/polecats/" + endPolecat
	createErr := errors.New("bd create: database locked")
	tests := []struct {
		name      string
		refusal   string
		createErr error
		want      int
		wantErr   error
	}{
		{"a refusal raises one escalation", refusal, nil, 1, nil},
		{"an empty refusal raises none", "", nil, 0, nil},
		{"a failed escalation returns its error", refusal, createErr, 0, createErr},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newSeatEndFake(t)
			if tc.createErr != nil {
				f.host.openRecoveryBeads = func([]string) beads.Client {
					return refusalCreateClient{Client: f.agentDB, err: tc.createErr}
				}
			}
			err := f.host.escalateSeatRefusal(endBead, seatAddress, outbox.OriginTip{Refusal: tc.refusal})
			require.ErrorIs(t, err, tc.wantErr)
			escalations, listErr := beads.ListEscalations(f.agentDB)
			require.NoError(t, listErr)
			require.Len(t, escalations, tc.want)
			for _, esc := range escalations {
				fields := beads.ParseEscalationFields(esc.Description)
				require.Equal(t, seatAddress, fields.EscalatedBy)
				require.Equal(t, tc.refusal, fields.Reason)
				require.Equal(t, endBead, fields.RelatedBead)
			}
		})
	}
}
