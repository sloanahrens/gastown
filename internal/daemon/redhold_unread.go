package daemon

import (
	"slices"
	"strings"

	"github.com/steveyegge/gastown/internal/dispatch"
)

// redHoldKeepUnread carries into next the previous reasons an unreadable sweep
// record can still answer for: the sweep reasons (sweep-red, sweep-no-result,
// green-stale) of an unread rig, a town-scope sweep reason when gastown's own
// record is unread, and images-failed, which is counted across every sweep
// record. A reason of a readable rig is not carried, and neither are the kinds
// read by other sources (behind-main, main-red, roll-failed, pair-stuck). A
// reason next already holds is left as next has it. The result is sorted by
// kind, then rig. With no unread rig, next is returned unchanged.
func redHoldKeepUnread(next, prev dispatch.RedHoldRecord, unknown []string) dispatch.RedHoldRecord {
	if len(unknown) == 0 {
		return next
	}
	out := dispatch.RedHoldRecord{Reasons: slices.Clone(next.Reasons)}
	held := make(map[[2]string]bool, len(out.Reasons))
	for _, r := range out.Reasons {
		held[[2]string{r.Kind, r.Rig}] = true
	}
	townUnread := slices.Contains(unknown, rebuildGTSourceRig)
	for _, r := range prev.Reasons {
		key := [2]string{r.Kind, r.Rig}
		if held[key] {
			continue
		}
		switch r.Kind {
		case dispatch.RedHoldImagesFailed:
			// Counted across every sweep record, so any unread rig can hide it.
		case dispatch.RedHoldSweepRed, dispatch.RedHoldSweepNoResult, dispatch.RedHoldGreenStale:
			if (r.Rig == "" && !townUnread) || (r.Rig != "" && !slices.Contains(unknown, r.Rig)) {
				continue
			}
		default:
			continue
		}
		out.Reasons = append(out.Reasons, r)
		held[key] = true
	}
	slices.SortFunc(out.Reasons, func(a, b dispatch.RedHoldReason) int {
		if c := strings.Compare(a.Kind, b.Kind); c != 0 {
			return c
		}
		return strings.Compare(a.Rig, b.Rig)
	})
	return out
}
