package daemon

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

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

// filedProposalIDs returns the proposal ids of the proposal beads, open or closed
// and settled ones included, so the filer never files one twice. A bead whose
// first description line is not "Proposal: <id>" is left out, and so is a bead
// without proposalLabel. A failed list returns its error and a nil map.
func (b beadsProposalFiler) filedProposalIDs(context.Context) (map[string]bool, error) {
	issues, err := b.client.List(beads.ListOptions{Labels: []string{proposalLabel}, Status: "all"})
	if err != nil {
		return nil, err
	}
	filed := map[string]bool{}
	for _, is := range issues {
		first, _, _ := strings.Cut(is.Description, "\n")
		if pid, ok := strings.CutPrefix(first, "Proposal: "); ok {
			filed[strings.TrimSpace(pid)] = true
		}
	}
	return filed, nil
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

// unsettled lists the proposal beads not yet settled, open or closed. A bead
// carrying proposalSettledLabel is left out, and so is one whose first
// description line is not "Proposal: <id>". ProposalID is that id; Closed is the
// bead's status, and Approved is whether it carries proposalApprovedLabel. A
// bead whose Proposal: line names no id is an error, so the caller sees it.
func (b beadsProposalFiler) unsettled(context.Context) ([]proposalBead, error) {
	issues, err := b.client.List(beads.ListOptions{Labels: []string{proposalLabel}, Status: "all"})
	if err != nil {
		return nil, err
	}
	var out []proposalBead
	for _, is := range issues {
		if slices.Contains(is.Labels, proposalSettledLabel) {
			continue
		}
		first, _, _ := strings.Cut(is.Description, "\n")
		pid, ok := strings.CutPrefix(first, "Proposal: ")
		if !ok {
			continue
		}
		pid = strings.TrimSpace(pid)
		if pid == "" {
			return nil, fmt.Errorf("proposal_beads: bead %s has no proposal id on its Proposal: line", is.ID)
		}
		out = append(out, proposalBead{
			ID:         is.ID,
			ProposalID: pid,
			Closed:     is.Status == string(beads.StatusClosed),
			Approved:   slices.Contains(is.Labels, proposalApprovedLabel),
		})
	}
	return out, nil
}

// settle records note on the proposal bead beadID as a comment by daemon/proposals,
// adds proposalSettledLabel, then closes the bead with note as its reason. Show
// runs first, so a bead already closed is not closed again, and a failed read
// writes nothing. Each failed step returns its error wrapped with the step's
// name and stops there, so the label is never added when the comment failed.
func (b beadsProposalFiler) settle(_ context.Context, beadID, note string) error {
	is, err := b.client.Show(beadID)
	if err != nil {
		return fmt.Errorf("proposal_beads: settle %s: show: %w", beadID, err)
	}
	if err := b.client.AddCommentAs(beadID, "daemon/proposals", note); err != nil {
		return fmt.Errorf("proposal_beads: settle %s: comment: %w", beadID, err)
	}
	if err := b.client.Update(beadID, beads.UpdateOptions{AddLabels: []string{proposalSettledLabel}}); err != nil {
		return fmt.Errorf("proposal_beads: settle %s: label: %w", beadID, err)
	}
	if is.Status == string(beads.StatusClosed) {
		return nil
	}
	if err := b.client.CloseWithReason(note, beadID); err != nil {
		return fmt.Errorf("proposal_beads: settle %s: close: %w", beadID, err)
	}
	return nil
}

// newBeadsProposalFiler returns a proposal filer on the town's beads at townRoot, run through bdPath.
func newBeadsProposalFiler(townRoot, bdPath string) *beadsProposalFiler {
	return &beadsProposalFiler{client: beads.NewPinned(filepath.Join(townRoot, ".beads"), beads.WithBin(bdPath))}
}
