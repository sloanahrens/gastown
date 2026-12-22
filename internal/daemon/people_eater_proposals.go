package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/steveyegge/gastown/internal/peopleeater"
)

// proposalSeams are the held-proposal fetch, the filer and the settler; fields, so a test can fake them.
type proposalSeams struct {
	fetch  func(ctx context.Context, token string) ([]peopleeater.Proposal, error)
	file   func(ctx context.Context, ps []peopleeater.Proposal) error
	settle func(ctx context.Context, held map[string]bool) error
}

// runProposals files a tick's held proposals, then settles the ones no longer held. The
// held set is the ids of the fetched list. A failed fetch stops the step; a failed file
// does not stop settle, and both errors are returned joined.
func runProposals(ctx context.Context, s proposalSeams, token string) error {
	ps, err := s.fetch(ctx, token)
	if err != nil {
		return fmt.Errorf("people_eater: proposals: %w", err)
	}
	var errs []error
	if err := s.file(ctx, ps); err != nil {
		errs = append(errs, fmt.Errorf("people_eater: file proposals: %w", err))
	}
	held := make(map[string]bool, len(ps))
	for _, p := range ps {
		held[p.ID] = true
	}
	if err := s.settle(ctx, held); err != nil {
		errs = append(errs, fmt.Errorf("people_eater: settle proposals: %w", err))
	}
	return errors.Join(errs...)
}
