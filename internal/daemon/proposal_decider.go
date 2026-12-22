package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/steveyegge/gastown/internal/peopleeater"
)

// proposalNotRecorded is the note a bead carries when its post found the proposal
// no longer held: the ruling is not recorded, and the bead is never retried.
const proposalNotRecorded = "not recorded: the proposal was no longer held (expired or already decided)"

// proposalBead is a proposal bead the operator has answered or not yet. Approved
// wins over Closed: a bead that is both closed and approved is an approval.
type proposalBead struct {
	ID         string
	ProposalID string
	Closed     bool
	Approved   bool
}

// proposalBeads is the beads surface decideProposals needs: the proposal beads
// not yet settled, and one settle per bead. settle records the note, marks the
// bead settled and closes it if it is open.
type proposalBeads interface {
	unsettled(ctx context.Context) ([]proposalBead, error)
	settle(ctx context.Context, beadID, note string) error
}

// proposalDecision is the ruling a bead's status carries, or "" when the operator
// has not answered it yet.
func proposalDecision(p proposalBead) string {
	switch {
	case p.Approved:
		return "approved"
	case p.Closed:
		return "rejected"
	}
	return ""
}

// decideProposals posts the operator's ruling on each unsettled proposal bead
// and settles the bead once the post answers. A post that wraps
// peopleeater.ErrSettled settles the bead as not recorded and is not kept. A bead
// with no ruling is left alone. Any other failed post leaves its bead unsettled,
// a failed settle is kept, and the loop goes on past either; the kept errors are
// joined.
func decideProposals(ctx context.Context, b proposalBeads, post func(ctx context.Context, id, decision string) error) error {
	beads, err := b.unsettled(ctx)
	if err != nil {
		return fmt.Errorf("proposal_decider: list proposal beads: %w", err)
	}
	var errs []error
	for _, p := range beads {
		decision := proposalDecision(p)
		if decision == "" {
			continue
		}
		note := decision + " recorded"
		if err := post(ctx, p.ProposalID, decision); err != nil {
			if !errors.Is(err, peopleeater.ErrSettled) {
				errs = append(errs, fmt.Errorf("proposal_decider: post %s for %s: %w", decision, p.ProposalID, err))
				continue
			}
			note = proposalNotRecorded
		}
		if err := b.settle(ctx, p.ID, note); err != nil {
			errs = append(errs, fmt.Errorf("proposal_decider: settle %s: %w", p.ID, err))
		}
	}
	return errors.Join(errs...)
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
