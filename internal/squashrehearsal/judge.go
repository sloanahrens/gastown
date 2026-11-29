package squashrehearsal

import (
	"fmt"

	"github.com/steveyegge/gastown/internal/doltsquash"
)

// JudgeSquash fails a run that held (the copy already holds a swap) or whose
// swap conflicted (the old main stands). Its message keeps the "squash
// rehearsal:" prefix so a rehearsal failure is recognizable.
func JudgeSquash(r doltsquash.RunResult) error {
	if r.Held {
		return fmt.Errorf("squash rehearsal: the run held, so no step ran")
	}
	if r.Swap.Conflict != nil {
		return fmt.Errorf("squash rehearsal: %s", r.Swap.Conflict)
	}
	return nil
}

// JudgeRetain fails a retention check that kept the old branches, naming the
// failure when it carries no reason, behind the "squash rehearsal:" prefix.
func JudgeRetain(r doltsquash.RetainResult) error {
	if r.Dropped {
		return nil
	}
	reason := r.Reason
	if reason == "" {
		reason = "the old branches were not dropped"
	}
	return fmt.Errorf("squash rehearsal: %s", reason)
}
