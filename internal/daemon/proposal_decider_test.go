package daemon

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

// fakeProposalBeads records the settles expireProposals makes as [beadID, note].
// listErr fails unsettled; settleErr fails settle for failSettleID.
type fakeProposalBeads struct {
	beads        []proposalBead
	listErr      error
	failSettleID string
	settleErr    error
	settled      [][2]string
}

func (f *fakeProposalBeads) unsettled(context.Context) ([]proposalBead, error) {
	return f.beads, f.listErr
}

func (f *fakeProposalBeads) settle(_ context.Context, beadID, note string) error {
	f.settled = append(f.settled, [2]string{beadID, note})
	if f.settleErr != nil && beadID == f.failSettleID {
		return f.settleErr
	}
	return nil
}

func TestExpireProposals(t *testing.T) {
	t.Parallel()
	boom := errors.New("bd failed")
	const expired = "expired: no longer held, nothing posted"
	open := proposalBead{ID: "hq-b1", ProposalID: "p1"}
	openTwo := proposalBead{ID: "hq-b4", ProposalID: "p4"}
	closed := proposalBead{ID: "hq-b2", ProposalID: "p2", Closed: true}
	approved := proposalBead{ID: "hq-b3", ProposalID: "p3", Approved: true}
	tests := []struct {
		name        string
		beads       []proposalBead
		held        map[string]bool
		listErr     error
		failSettle  string
		settleErr   error
		wantSettled [][2]string
		wantErr     string
	}{
		{name: "an open unapproved bead whose proposal is not held is settled as expired",
			beads:       []proposalBead{open},
			wantSettled: [][2]string{{"hq-b1", expired}}},
		{name: "an open unapproved bead whose proposal is still held is left alone",
			beads: []proposalBead{open},
			held:  map[string]bool{"p1": true}},
		{name: "a closed bead whose proposal is not held is left alone",
			beads: []proposalBead{closed}},
		{name: "an approved bead whose proposal is not held is left alone",
			beads: []proposalBead{approved}},
		{name: "a failed list settles nothing",
			beads:   []proposalBead{open},
			listErr: boom,
			wantErr: "proposal_decider: list proposal beads: bd failed"},
		{name: "a failed settle is returned and the next bead is still handled",
			beads:       []proposalBead{open, openTwo},
			failSettle:  "hq-b1",
			settleErr:   boom,
			wantSettled: [][2]string{{"hq-b1", expired}, {"hq-b4", expired}},
			wantErr:     "proposal_decider: settle hq-b1: bd failed"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := &fakeProposalBeads{
				beads:        tc.beads,
				listErr:      tc.listErr,
				failSettleID: tc.failSettle,
				settleErr:    tc.settleErr,
			}
			err := expireProposals(context.Background(), f, tc.held)
			if !reflect.DeepEqual(f.settled, tc.wantSettled) {
				t.Errorf("settle calls = %q; want %q", f.settled, tc.wantSettled)
			}
			got := ""
			if err != nil {
				got = err.Error()
			}
			if got != tc.wantErr {
				t.Errorf("expireProposals error = %q; want %q", got, tc.wantErr)
			}
		})
	}
}
