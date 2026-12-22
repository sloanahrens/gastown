package daemon

import (
	"context"
	"errors"
	"fmt"
)

// proposalBead is a proposal bead not yet settled, and the proposal it carries.
type proposalBead struct {
	ID         string
	ProposalID string
}

// proposalBeads is the beads surface settleGoneProposals needs: the proposal
// beads not yet settled, open or closed, and one settle per bead.
type proposalBeads interface {
	unsettled(ctx context.Context) ([]proposalBead, error)
	// settle records the note, marks the bead settled and closes it if it is
	// open. settleGoneProposals calls it once for each bead whose proposal is no
	// longer held.
	settle(ctx context.Context, beadID, note string) error
}

// settleGoneProposals settles each unsettled proposal bead whose proposal is no
// longer held, whatever became of the bead: open, closed or labeled. It posts
// nothing for it, so a gone proposal is recorded and never retried. held holds
// the proposal ids still waiting for an answer, and a bead whose proposal is
// held is left alone. A failed settle is kept and the loop goes on past it; the
// kept errors are joined.
func settleGoneProposals(ctx context.Context, b proposalBeads, held map[string]bool) error {
	beads, err := b.unsettled(ctx)
	if err != nil {
		return fmt.Errorf("proposal_decider: list proposal beads: %w", err)
	}
	var errs []error
	for _, p := range beads {
		if held[p.ProposalID] {
			continue
		}
		if err := b.settle(ctx, p.ID, "no longer held: decided or expired, nothing posted"); err != nil {
			errs = append(errs, fmt.Errorf("proposal_decider: settle %s: %w", p.ID, err))
		}
	}
	return errors.Join(errs...)
}
