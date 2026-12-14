package doltsquash

import (
	"context"
	"fmt"
	"time"
)

// recoverMidSwap settles a run that died in the in-place swap, which leaves
// main, main-pre-squash and compact-work together: main's log holding
// compact-work's tip means the reset happened, main-pre-squash's tip means it
// did not and the copy is safe to drop, and neither means every branch is kept.
func (s *designStep) recoverMidSwap(ctx context.Context, cut time.Time, preTip, workTip string, hasBase bool) (*Recovery, error) {
	if _, err := s.exec(ctx, "CALL DOLT_CHECKOUT('main')"); err != nil {
		return nil, err
	}
	reset, err := s.number(ctx, fmt.Sprintf("SELECT COUNT(*) FROM dolt_log('main') WHERE commit_hash = %s", quoteLiteral(workTip)))
	if err != nil {
		return nil, err
	}
	if reset == 1 {
		rec := keptSwap(nil, nil, hasBase)
		if err := s.dropBranch(ctx, "compact-work", rec); err != nil {
			return nil, err
		}
		return rec, nil
	}
	onMain, err := s.number(ctx, fmt.Sprintf("SELECT COUNT(*) FROM dolt_log('main') WHERE commit_hash = %s", quoteLiteral(preTip)))
	if err != nil {
		return nil, err
	}
	if onMain != 1 {
		kept := []string{"compact-work", "main-pre-squash"}
		if hasBase {
			kept = []string{"compact-base", "compact-work", "main-pre-squash"}
		}
		return &Recovery{State: RecoveryBeforeSwap, Kept: kept, Reason: fmt.Sprintf("kept every branch: main does not hold main-pre-squash's tip %s", preTip)}, nil
	}
	dropped := &Recovery{}
	if err := s.dropBranch(ctx, "main-pre-squash", dropped); err != nil {
		return nil, err
	}
	rec, err := s.recoverBeforeSwap(ctx, cut, true, hasBase)
	if err != nil {
		return nil, err
	}
	rec.Dropped = append(dropped.Dropped, rec.Dropped...)
	return rec, nil
}
