package doltsquash

import (
	"context"
	"fmt"
)

// SwapResult is what design steps 7 and 8 did.
type SwapResult struct {
	// SwappedTip is the tip the new main held at the swap: compact-work's tip,
	// read before either rename.
	SwappedTip string
	// OldTip is the tip main-pre-squash holds, read after the swap: the old
	// main's last tip.
	OldTip string
	// Tail is how many commits the old main held after the verified tip.
	Tail int
	// Reason is the run's log line for steps 7 and 8.
	Reason string
}

// onBranch refuses a session that is not on want, so a pick cannot land on a
// branch the step did not choose.
func (s *designStep) onBranch(ctx context.Context, want, why string) error {
	branch, err := s.scalar(ctx, "SELECT active_branch()")
	if err != nil {
		return err
	}
	if branch != want {
		return fmt.Errorf("doltsquash: statement %d (SELECT active_branch()) answered %q, want %s: %s",
			s.n, branch, want, why)
	}
	return nil
}

// mainPreSquashCount counts the branches named main-pre-squash. The swap's
// first rename is forced, so it would overwrite a branch that already holds
// that name; the count must be zero before the renames.
const mainPreSquashCount = "SELECT COUNT(*) FROM dolt_branches WHERE name = 'main-pre-squash'"
