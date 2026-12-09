package land

import (
	"errors"
	"fmt"
)

// MakePinCommit makes the pin commit on the merged tree, proves it and returns
// its sha (dv-2t4cs, option A2). Every failure resets the worktree to p.Merged
// so the caller falls back to the plain gate rejection; a reset that also fails
// is joined with the step's cause.
func MakePinCommit(p PinCopy, plan PinCopyPlan) (string, error) {
	msg := fmt.Sprintf("land %s: copy the gt-apply build digests into the pin", p.Bead)
	sha, err := WritePinCommit(p.Dir, p.Git, plan.New, msg)
	if err != nil {
		return "", pinMakeReset(p, fmt.Errorf("make the pin commit: %w", err))
	}
	if err := VerifyPinCommit(p.Git, p.Merged, sha, plan.New); err != nil {
		return "", pinMakeReset(p, fmt.Errorf("prove the pin commit: %w", err))
	}
	return sha, nil
}

// pinMakeReset restores p.Merged, joining a failed reset with the step's cause.
func pinMakeReset(p PinCopy, cause error) error {
	if err := p.Git.ResetHard(p.Merged); err != nil {
		return errors.Join(cause, fmt.Errorf("reset the worktree to %s: %w", p.Merged, err))
	}
	return cause
}
