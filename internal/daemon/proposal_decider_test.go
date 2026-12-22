package daemon

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/steveyegge/gastown/internal/peopleeater"
)

// fakeProposalBeads records the posts decideProposals makes as [proposalID,
// decision] and the settles as [beadID, note]. listErr fails unsettled; postErr
// fails post for failPostID; settleErr fails settle for failSettleID.
type fakeProposalBeads struct {
	beads        []proposalBead
	listErr      error
	failPostID   string
	postErr      error
	failSettleID string
	settleErr    error
	posted       [][2]string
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

func (f *fakeProposalBeads) post(_ context.Context, id, decision string) error {
	f.posted = append(f.posted, [2]string{id, decision})
	if f.postErr != nil && id == f.failPostID {
		return f.postErr
	}
	return nil
}

func TestDecideProposals(t *testing.T) {
	t.Parallel()
	boom := errors.New("bd failed")
	notHeld := fmt.Errorf("%w: HTTP 404", peopleeater.ErrSettled)
	const notRecorded = "not recorded: the proposal was no longer held (expired or already decided)"
	approved := proposalBead{ID: "hq-b1", ProposalID: "p1", Approved: true}
	closed := proposalBead{ID: "hq-b2", ProposalID: "p2", Closed: true}
	tests := []struct {
		name        string
		beads       []proposalBead
		listErr     error
		failPost    string
		postErr     error
		failSettle  string
		settleErr   error
		wantPosts   [][2]string
		wantSettled [][2]string
		wantErr     string
	}{
		{name: "an approved bead posts approved once and settles with approved recorded",
			beads:       []proposalBead{approved},
			wantPosts:   [][2]string{{"p1", "approved"}},
			wantSettled: [][2]string{{"hq-b1", "approved recorded"}}},
		{name: "a closed bead without the label posts rejected and settles",
			beads:       []proposalBead{closed},
			wantPosts:   [][2]string{{"p2", "rejected"}},
			wantSettled: [][2]string{{"hq-b2", "rejected recorded"}}},
		{name: "a bead both closed and approved posts approved",
			beads:       []proposalBead{{ID: "hq-b3", ProposalID: "p3", Closed: true, Approved: true}},
			wantPosts:   [][2]string{{"p3", "approved"}},
			wantSettled: [][2]string{{"hq-b3", "approved recorded"}}},
		{name: "an open bead without the label posts and settles nothing",
			beads: []proposalBead{{ID: "hq-b4", ProposalID: "p4"}}},
		{name: "decides each answered bead in order and leaves the open one alone",
			beads:       []proposalBead{approved, {ID: "hq-b4", ProposalID: "p4"}, closed},
			wantPosts:   [][2]string{{"p1", "approved"}, {"p2", "rejected"}},
			wantSettled: [][2]string{{"hq-b1", "approved recorded"}, {"hq-b2", "rejected recorded"}}},
		{name: "a failed list posts nothing",
			beads:   []proposalBead{approved},
			listErr: boom,
			wantErr: "proposal_decider: list proposal beads: bd failed"},
		{name: "a failed post leaves its bead unsettled and the next bead is still decided",
			beads:       []proposalBead{approved, closed},
			failPost:    "p1",
			postErr:     boom,
			wantPosts:   [][2]string{{"p1", "approved"}, {"p2", "rejected"}},
			wantSettled: [][2]string{{"hq-b2", "rejected recorded"}},
			wantErr:     "proposal_decider: post approved for p1: bd failed"},
		{name: "a failed settle is returned and the next bead is still handled",
			beads:       []proposalBead{approved, closed},
			failSettle:  "hq-b1",
			settleErr:   boom,
			wantPosts:   [][2]string{{"p1", "approved"}, {"p2", "rejected"}},
			wantSettled: [][2]string{{"hq-b1", "approved recorded"}, {"hq-b2", "rejected recorded"}},
			wantErr:     "proposal_decider: settle hq-b1: bd failed"},
		{name: "a post answered as no longer held settles an approved bead as not recorded and returns no error",
			beads:       []proposalBead{approved},
			failPost:    "p1",
			postErr:     notHeld,
			wantPosts:   [][2]string{{"p1", "approved"}},
			wantSettled: [][2]string{{"hq-b1", notRecorded}}},
		{name: "a post answered as no longer held settles a closed bead as not recorded and returns no error",
			beads:       []proposalBead{closed},
			failPost:    "p2",
			postErr:     notHeld,
			wantPosts:   [][2]string{{"p2", "rejected"}},
			wantSettled: [][2]string{{"hq-b2", notRecorded}}},
		{name: "a post answered as no longer held does not stop the next bead being decided",
			beads:       []proposalBead{approved, closed},
			failPost:    "p1",
			postErr:     notHeld,
			wantPosts:   [][2]string{{"p1", "approved"}, {"p2", "rejected"}},
			wantSettled: [][2]string{{"hq-b1", notRecorded}, {"hq-b2", "rejected recorded"}}},
		{name: "a failed settle after a post answered as no longer held is returned with the settle text",
			beads:       []proposalBead{approved},
			failPost:    "p1",
			postErr:     notHeld,
			failSettle:  "hq-b1",
			settleErr:   boom,
			wantPosts:   [][2]string{{"p1", "approved"}},
			wantSettled: [][2]string{{"hq-b1", notRecorded}},
			wantErr:     "proposal_decider: settle hq-b1: bd failed"},
		{name: "a post error with the text of the not-held answer but not wrapping it leaves its bead unsettled",
			beads:     []proposalBead{approved},
			failPost:  "p1",
			postErr:   errors.New(peopleeater.ErrSettled.Error()),
			wantPosts: [][2]string{{"p1", "approved"}},
			wantErr:   "proposal_decider: post approved for p1: peopleeater: proposal is not held"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := &fakeProposalBeads{
				beads:        tc.beads,
				listErr:      tc.listErr,
				failPostID:   tc.failPost,
				postErr:      tc.postErr,
				failSettleID: tc.failSettle,
				settleErr:    tc.settleErr,
			}
			err := decideProposals(context.Background(), f, f.post)
			if !reflect.DeepEqual(f.posted, tc.wantPosts) {
				t.Errorf("post calls = %q; want %q", f.posted, tc.wantPosts)
			}
			if !reflect.DeepEqual(f.settled, tc.wantSettled) {
				t.Errorf("settle calls = %q; want %q", f.settled, tc.wantSettled)
			}
			got := ""
			if err != nil {
				got = err.Error()
			}
			if got != tc.wantErr {
				t.Errorf("decideProposals error = %q; want %q", got, tc.wantErr)
			}
		})
	}
}

func TestDecideProposalsKeepsUnauthorized(t *testing.T) {
	t.Parallel()
	unauth := fmt.Errorf("%w: decision endpoint answered HTTP 403", peopleeater.ErrUnauthorized)
	rows := []struct {
		name      string
		postErr   error
		settleErr error
		wantErr   string
	}{
		{name: "a post refusal keeps the typed refusal and its text", postErr: unauth,
			wantErr: "proposal_decider: post approved for p1: peopleeater: token refused: decision endpoint answered HTTP 403"},
		{name: "a settle refusal keeps the typed refusal and its text", settleErr: unauth,
			wantErr: "proposal_decider: settle hq-b1: peopleeater: token refused: decision endpoint answered HTTP 403"},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := &fakeProposalBeads{
				beads:        []proposalBead{{ID: "hq-b1", ProposalID: "p1", Approved: true}},
				failPostID:   "p1",
				postErr:      tc.postErr,
				failSettleID: "hq-b1",
				settleErr:    tc.settleErr,
			}
			err := decideProposals(context.Background(), f, f.post)
			if !errors.Is(err, peopleeater.ErrUnauthorized) {
				t.Fatalf("decideProposals() = %v; want it to wrap peopleeater.ErrUnauthorized", err)
			}
			if got := err.Error(); got != tc.wantErr {
				t.Fatalf("decideProposals() = %q; want %q", got, tc.wantErr)
			}
		})
	}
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
