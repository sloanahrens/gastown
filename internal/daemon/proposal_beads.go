package daemon

import (
	"context"
	"path/filepath"

	"github.com/steveyegge/gastown/internal/beads"
)

// Labels on a proposal bead. The operator rules on a proposal by adding
// proposalApprovedLabel to approve it, or by closing it without that label to refuse it.
const (
	proposalLabel         = "pe-proposal"
	proposalNeedsLabel    = "needs-operator"
	proposalApprovedLabel = "operator-approved"
	proposalSettledLabel  = "decision-posted"
)

// beadsProposalFiler is the production proposal filer: it files proposal beads
// on the town's beads, so the daemon, which has bd, files them.
type beadsProposalFiler struct {
	client beads.Client
}

// fileProposal creates one proposal bead awaiting the operator's ruling and returns its id.
func (b beadsProposalFiler) fileProposal(_ context.Context, title, description string) (string, error) {
	is, err := b.client.Create(beads.CreateOptions{
		Title: title, Description: description,
		Labels: []string{proposalLabel, proposalNeedsLabel}, Priority: 2, Actor: "daemon/proposals",
	})
	if err != nil {
		return "", err
	}
	return is.ID, nil
}

// newBeadsProposalFiler returns a proposal filer on the town's beads at townRoot, run through bdPath.
func newBeadsProposalFiler(townRoot, bdPath string) *beadsProposalFiler {
	return &beadsProposalFiler{client: beads.NewPinned(filepath.Join(townRoot, ".beads"), beads.WithBin(bdPath))}
}
