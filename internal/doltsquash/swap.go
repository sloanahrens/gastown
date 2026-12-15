package doltsquash

import (
	"context"
	"fmt"
	"strings"
)

// SwapConflict is the pick that left conflicts while the reconcile replayed
// the old main's tail onto the new main.
type SwapConflict struct {
	// Commit is the tail commit whose pick left conflicts.
	Commit string
	// Unpicked holds the tail commits that are not on the new main, oldest
	// first: Commit and every commit after it. A run that keeps the new main
	// names them, because main-pre-squash is the branch that holds them.
	Unpicked []string
	// Landed holds the commits that reached the new main from a writer since
	// the swap, oldest first. A non-empty Landed is why the branches were kept:
	// renaming back would move those commits off main onto compact-work.
	Landed []string
}

// String renders the conflict as the line the item raised from it carries.
func (c SwapConflict) String() string {
	landed := "no commit landed on the new main since the swap"
	if len(c.Landed) > 0 {
		landed = fmt.Sprintf("%d commits landed on the new main since the swap (%s)",
			len(c.Landed), strings.Join(c.Landed, ", "))
	}
	return fmt.Sprintf("the pick of %s left conflicts, %d tail commits are not on the new main (%s), and %s",
		c.Commit, len(c.Unpicked), strings.Join(c.Unpicked, ", "), landed)
}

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
	// Replayed is how many of the tail's picks the replay attempted, the one a
	// conflict stopped included.
	Replayed int
	// Retries is how many waits the replay spent on picks that reported
	// uncommitted changes.
	Retries int
	// Cleared is how many foreign key violations the picks cleared.
	Cleared int64
	// Conflict is the pick that left conflicts, nil when every pick applied.
	Conflict *SwapConflict
	// RenamedBack reports that a conflict renamed the two branches back, so
	// main is the old main again and the squashed branch is compact-work.
	RenamedBack bool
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
