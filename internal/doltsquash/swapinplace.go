package doltsquash

import (
	"context"
	"fmt"
)

// SwapInPlace moves main onto the squashed history with no rename, no --hard
// reset and no commit, so the working set stays. The swap never changes data,
// only history: commits landed after verifiedTip keep their content but lose
// their own history entries, which Tail counts.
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
	// The kept copy is made before the reset, with no --force: a copy left by an
	// earlier failure stops the swap before main moves. Every error after it leaves
	// main-pre-squash-kept, removed only once the check passed or there was no tail.
	for _, statement := range []string{
		"CALL DOLT_BRANCH('main-pre-squash', 'main')",
		"CALL DOLT_BRANCH('main-pre-squash-kept', 'main-pre-squash')",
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
		if err := s.checkWindowChanges(ctx, verifiedTip, oldTip, swappedTip); err != nil {
			return result, err
		}
	}
	// Reached only when the check passed or there was no tail to check.
	if _, err := s.exec(ctx, "CALL DOLT_BRANCH('-D', 'main-pre-squash-kept')"); err != nil {
		return result, err
	}
	result.Reason = fmt.Sprintf("swapped in place: Tail %d, the commits the old main gained after the verified tip", result.Tail)
	return result, nil
}

// checkWindowChanges checks the swap's premise: DOLT_RESET('--soft',
// 'compact-work') moves only the branch ref, so main's working set stays and
// writers only add differences; each table the window changed still differs
// from swappedTip. TestIntegrationSwapWindowCommitPassesTheCheck runs that on a
// real Dolt server. The one false refusal is a writer that undoes a window
// change (deletes the row a window commit added), which empties that table's
// difference. It errs toward safety: a loud error and no loss. The refusal
// leaves main-pre-squash-kept, the copy SwapInPlace made before the reset, which
// retention never drops.
func (s *designStep) checkWindowChanges(ctx context.Context, verifiedTip, oldTip, swappedTip string) error {
	tables, err := s.column(ctx, fmt.Sprintf(
		"SELECT COALESCE(NULLIF(to_table_name, ''), from_table_name) FROM dolt_diff_summary(%s, %s)",
		quoteLiteral(verifiedTip), quoteLiteral(oldTip)))
	if err != nil {
		return err
	}
	for _, table := range tables {
		count, err := s.number(ctx, fmt.Sprintf(
			"SELECT COUNT(*) FROM dolt_diff_summary(%s, 'WORKING', %s)", quoteLiteral(swappedTip), quoteLiteral(table)))
		if err != nil {
			return err
		}
		if count > 0 {
			continue
		}
		return fmt.Errorf("doltsquash: a window change is no longer in the working set: %s; the copy of the old main is main-pre-squash-kept", table)
	}
	return nil
}
