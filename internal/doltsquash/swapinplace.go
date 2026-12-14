package doltsquash

import (
	"context"
	"fmt"
)

// SwapInPlace moves main to the squashed history with no branch rename: a copy
// of main is kept as main-pre-squash, a soft reset moves main to compact-work,
// and compact-work is deleted. The default branch and the ignored tables stay
// on main. The swap never changes data, only history: it sends no --hard reset
// and no commit, so the working set, which holds what landed after verifiedTip,
// is kept and the next writer's commit takes it. Commits landed after
// verifiedTip keep their content but lose their own history entries; Tail
// counts them. A failed statement returns its error with the result so far and
// sends nothing more.
func SwapInPlace(ctx context.Context, ex Exec, verifiedTip string) (SwapResult, error) {
	if err := checkCommitHash("the verified tip", verifiedTip); err != nil {
		return SwapResult{}, err
	}
	s := &designStep{ex: ex}
	if _, err := s.exec(ctx, "CALL DOLT_CHECKOUT('main')"); err != nil {
		return SwapResult{}, err
	}
	if err := s.onBranch(ctx, "main", "the soft reset moves main"); err != nil {
		return SwapResult{}, err
	}
	for _, statement := range []string{
		"SET @@dolt_force_transaction_commit = 0",
		"SET @@dolt_allow_commit_conflicts = 0",
	} {
		if _, err := s.exec(ctx, statement); err != nil {
			return SwapResult{}, err
		}
	}
	swappedTip, err := s.scalar(ctx, "SELECT dolt_hashof('compact-work')")
	if err != nil {
		return SwapResult{}, err
	}
	result := SwapResult{SwappedTip: swappedTip}
	if err := checkCommitHash("compact-work's tip", swappedTip); err != nil {
		return result, err
	}
	occupied, err := s.number(ctx, mainPreSquashCount)
	if err != nil {
		return result, err
	}
	if occupied != 0 {
		return result, fmt.Errorf("doltsquash: %d branches named main-pre-squash, want none: the copy would overwrite it", occupied)
	}
	for _, statement := range []string{
		"CALL DOLT_BRANCH('main-pre-squash', 'main')",
		"CALL DOLT_RESET('--soft', 'compact-work')",
	} {
		if _, err := s.exec(ctx, statement); err != nil {
			return result, err
		}
	}
	oldTip, err := s.scalar(ctx, "SELECT dolt_hashof('main-pre-squash')")
	if err != nil {
		return result, err
	}
	if err := checkCommitHash("main-pre-squash's tip", oldTip); err != nil {
		return result, err
	}
	result.OldTip = oldTip
	if _, err := s.exec(ctx, "CALL DOLT_BRANCH('-D', 'compact-work')"); err != nil {
		return result, err
	}
	if oldTip != verifiedTip {
		tail, err := s.column(ctx, tailStatement(verifiedTip, oldTip))
		if err != nil {
			return result, err
		}
		result.Tail = len(tail)
	}
	result.Reason = fmt.Sprintf("swapped in place: Tail %d, the commits the old main gained after the verified tip", result.Tail)
	return result, nil
}
