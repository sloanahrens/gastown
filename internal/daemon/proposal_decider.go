package daemon

import (
	"context"
	"errors"
	"fmt"
)

// proposalBead is a proposal bead the operator has answered or not yet. Approved
// wins over Closed: a bead that is both closed and approved is an approval.
type proposalBead struct {
	ID         string
	ProposalID string
	Closed     bool
	Approved   bool
}

// proposalBeads is the beads surface expireProposals needs: the proposal beads
// not yet settled, and one settle per bead. settle records the note, marks the
// bead settled and closes it if it is open.
type proposalBeads interface {
	unsettled(ctx context.Context) ([]proposalBead, error)
	settle(ctx context.Context, beadID, note string) error
}

// expireProposals settles each unsettled proposal bead whose proposal is no
// longer held, and posts nothing for it, so an expired proposal is recorded and
// never retried. held holds the proposal ids still waiting for an answer. A
// closed bead or an approved one is left alone. A failed settle is kept and the
// loop goes on past it; the kept errors are joined.
func expireProposals(ctx context.Context, b proposalBeads, held map[string]bool) error {
	beads, err := b.unsettled(ctx)
	if err != nil {
		return fmt.Errorf("proposal_decider: list proposal beads: %w", err)
	}
	var errs []error
	for _, p := range beads {
		if p.Closed || p.Approved || held[p.ProposalID] {
			continue
		}
		if err := b.settle(ctx, p.ID, "expired: no longer held, nothing posted"); err != nil {
			errs = append(errs, fmt.Errorf("proposal_decider: settle %s: %w", p.ID, err))
		}
	}
	return errors.Join(errs...)
}
