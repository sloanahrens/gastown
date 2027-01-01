package done

import (
	"fmt"
	"io"
	"strings"

	"github.com/steveyegge/gastown/internal/specdispatch"
	"github.com/steveyegge/gastown/internal/taskfile"
)

// noLimitLine is what the check prints when the bead declares no added-line
// limit, so the skipped check is visible rather than silent.
const noLimitLine = "no limit declared in the bead's Size or Constraints: the added-line check did not run"

// overLimitLine is what a refusal past the limit tells a finished seat to
// do: push the commit first so it outlives the seat,
// report the measured added lines and the limit, and stop for the
// overseer to decide whether to raise the limit or split the bead.
const overLimitLine = "The measured added lines are over the limit the gate applies. Lock files are not counted. Push the branch first with a plain git push origin HEAD:refs/heads/<your branch> (never --force), read git ls-remote origin <your branch> and check the tip is your HEAD, then comment both shas, the measured added lines and the limit on the bead and stop: the overseer decides whether to raise the limit or split the bead. Do not propose a split and do not run gt done again with the same change. gt done ends your turn as ESCALATED."

// RefusalThreshold is twice the larger of declared and floor; a first pass is
// refused past the smaller of it and the town's maximum.
func RefusalThreshold(declared, floor int) int {
	return 2 * max(declared, floor)
}

// lineLimitVerdict decides whether added is too many for the limit the gate
// applies — the larger of the limits the bead declares (the largest of several
// numbers) and floor, the band median specdispatch.LineFloor reads for the
// bead's estimate — and returns the lines to print. A first pass is refused
// past twice the limit or the town's maximum, whichever is smaller; a rework
// is refused only past the rework maximum unless specdispatch.ReworkWaived
// waives it. A bead that declares no limit skips the check, floor or not.
func lineLimitVerdict(limits []int, floor, added int, labels []string) (refuse bool, lines []string) {
	if len(limits) == 0 {
		return false, []string{noLimitLine}
	}
	declared := limits[0]
	for _, l := range limits[1:] {
		if l > declared {
			declared = l
		}
	}
	limit := declared
	stated := ""
	if len(limits) > 1 {
		parts := make([]string, len(limits))
		for i, l := range limits {
			parts[i] = fmt.Sprint(l)
		}
		stated = "the bead states " + strings.Join(parts, " and ") + "; "
	}
	if floor > declared {
		limit = floor
		stated += fmt.Sprintf("the sp-minutes band floor of %d is the larger; ", floor)
	}
	spec := specdispatch.Spec{Labels: labels, KeptBranchAdded: added}
	if spec.HasLabel(specdispatch.ReworkLabel) {
		line := fmt.Sprintf("Change exceeds the %d-added-line constraint: %d added lines against %d declared (%sa rework is refused past %d added lines).",
			limit, added, declared, stated, taskfile.MaxReworkAddedLines)
		if added > taskfile.MaxReworkAddedLines && !specdispatch.ReworkWaived(spec) {
			return true, []string{line, overLimitLine}
		}
		if added > limit {
			return false, []string{line}
		}
		return false, nil
	}
	twice := RefusalThreshold(declared, floor)
	townMax := min(twice, taskfile.MaxAddedLines)
	refusal := "the refusal is at twice the limit"
	if townMax < twice {
		refusal = fmt.Sprintf("the refusal is past the town's maximum of %d added lines", townMax)
	}
	line := fmt.Sprintf("Change exceeds the %d-added-line constraint: %d added lines against %d declared (%s%s).",
		limit, added, declared, stated, refusal)
	if added > townMax {
		if townMax < twice {
			line = fmt.Sprintf("Change is over the town's maximum of %d added lines: %d added lines against %d declared.", townMax, added, declared)
		}
		return true, []string{line, overLimitLine}
	}
	if added > limit {
		return false, []string{line}
	}
	return false, nil
}

// sizeRefusalError is the refusal of a polecat past twice the declared limit,
// apart from the unreadable added-line count that also stops a run: a caller
// that acts on the refusal alone asks errors.As for it.
type sizeRefusalError string

func (e sizeRefusalError) Error() string { return string(e) }

// pushedRefusal ends a size refusal with the line naming where origin now holds
// a sandbox seat's work, so the seat and the overseer read the sha.
func pushedRefusal(refusal sizeRefusalError, sha, branch string) sizeRefusalError {
	return sizeRefusalError(string(refusal) + "\n" + fmt.Sprintf("your work is pushed at %s on %s", ShortSHA(sha), branch))
}

// unpushedRefusal ends a size refusal with the line saying the work is not
// pushed and the error that stopped the push, so the seat and the overseer know
// the sandbox holds the only copy. The push error can span several
// lines, so it is joined into one: the shape of the refusal is its last line.
func unpushedRefusal(refusal sizeRefusalError, pushErr error) sizeRefusalError {
	reason := strings.Join(strings.Fields(pushErr.Error()), " ")
	return sizeRefusalError(string(refusal) + "\n" + fmt.Sprintf("your work is NOT pushed: %s; the sandbox holds the only copy", reason))
}

// crewWarningPrefix marks a crew's over-limit lines apart from a polecat refusal.
const crewWarningPrefix = "warning (crew branch, not refused): "

// reportLineLimit prints the added-line check's verdict and returns the refusal
// for a polecat past the limit the gate applies;
// a crew branch is warned on errOut instead, an unreadable count is an error,
// and no declared limit skips the count and the floor alike.
func reportLineLimit(out, errOut io.Writer, count func() (int, error), description string, labels []string, polecat bool) error {
	limits := DeclaredLineLimits(description)
	if len(limits) == 0 {
		_, lines := lineLimitVerdict(limits, 0, 0, labels)
		fmt.Fprintln(out, lines[0])
		return nil
	}
	var floor int
	if f, ok := specdispatch.LineFloor(labels); ok {
		floor = f
	}
	added, err := count()
	if err != nil {
		return fmt.Errorf("added-line check: %w", err)
	}
	refuse, lines := lineLimitVerdict(limits, floor, added, labels)
	if refuse && !polecat {
		for _, line := range lines {
			fmt.Fprintln(errOut, crewWarningPrefix+line)
		}
		return nil
	}
	for _, line := range lines {
		fmt.Fprintln(out, line)
	}
	if refuse {
		return sizeRefusalError(strings.Join(lines, "\n"))
	}
	return nil
}

// SeatLineLimit is the added-line check for a file-mode seat, which has the
// numbers but no bead: it refuses past the limit the gate applies, with only
// the measured line, since the seat has already pushed and its
// gt done submits or returns the bead for a split; a declared 0 prints the
// no-limit line without calling count. labels carries the rework label when the
// seat's task file is a rework's.
func SeatLineLimit(out io.Writer, count func() (int, error), declared, floor int, labels []string) error {
	if declared < 0 || floor < 0 {
		return fmt.Errorf("added-line check: declared limit %d or band floor %d is negative", declared, floor)
	}
	if declared == 0 {
		fmt.Fprintln(out, noLimitLine)
		return nil
	}
	added, err := count()
	if err != nil {
		return fmt.Errorf("added-line check: %w", err)
	}
	refuse, lines := lineLimitVerdict([]int{declared}, floor, added, labels)
	if refuse {
		// overLimitLine is the host path's push-and-stop instruction and does
		// not apply to a file-mode seat.
		fmt.Fprintln(out, lines[0])
		return sizeRefusalError(lines[0])
	}
	for _, line := range lines {
		fmt.Fprintln(out, line)
	}
	return nil
}
