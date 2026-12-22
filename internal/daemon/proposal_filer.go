package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/steveyegge/gastown/internal/peopleeater"
)

// proposalFiler is the beads surface fileProposals needs: the proposal ids already
// filed, open or closed, and one create.
type proposalFiler interface {
	filedProposalIDs(ctx context.Context) (map[string]bool, error)
	fileProposal(ctx context.Context, title, description string) (string, error)
}

// fileProposals files each proposal whose id is not yet filed and returns the new
// bead ids in order. A proposal with an empty id is skipped, and a repeated id is
// filed once. A failed file is kept and the loop goes on.
func fileProposals(ctx context.Context, f proposalFiler, ps []peopleeater.Proposal) ([]string, error) {
	if len(ps) == 0 {
		return nil, nil
	}
	filed, err := f.filedProposalIDs(ctx)
	if err != nil {
		return nil, fmt.Errorf("proposal_filer: list filed proposals: %w", err)
	}
	if filed == nil {
		filed = map[string]bool{}
	}
	var ids []string
	var errs []error
	for _, p := range ps {
		if p.ID == "" || filed[p.ID] {
			continue
		}
		title, description := peopleeater.ProposalBeadText(p)
		id, err := f.fileProposal(ctx, title, description)
		if err != nil {
			errs = append(errs, fmt.Errorf("proposal_filer: file %s: %w", p.ID, err))
			continue
		}
		filed[p.ID] = true
		ids = append(ids, id)
	}
	return ids, errors.Join(errs...)
}
