package land

import "fmt"

// tryPinCopy makes the pin commit for a red candidate when the switch is on,
// returning its sha or one "pin copy not applied: " line (dv-2t4cs, option A2).
// It runs no gate and changes no car state: the second gate run is the caller's.
func (l *Lander) tryPinCopy(c *car, candidate CandidateResult) (newCommit, refusal string) {
	bead := c.w.BeadID
	if l.PinCopy == nil {
		return "", ""
	}
	if c.stored != nil {
		l.logf("%s: pin copy skipped: gated-ahead run, no job log to read", bead)
		return "", ""
	}
	if candidate.State != CandidateFailed {
		return "", l.pinCopyRefusal(bead, fmt.Errorf("the candidate gate was not red (state %d)", candidate.State))
	}
	if candidate.Tail == "" {
		return "", l.pinCopyRefusal(bead, fmt.Errorf("the candidate gate log tail is empty, so there are no digests to copy"))
	}
	p := PinCopy{Dir: c.dir, Base: c.base, Merged: c.merged, TrustPaths: l.PinCopy.TrustPaths, Bead: bead}
	if l.pinGit == nil {
		p.Git = RevertGit(c.dir)
	} else {
		p.Git = l.pinGit(c.dir)
	}
	plan, err := CheckPinCopy(p, candidate.Tail)
	if err != nil {
		return "", l.pinCopyRefusal(bead, err)
	}
	sha, err := MakePinCommit(p, plan)
	if err != nil {
		// MakePinCommit has already reset the worktree to p.Merged.
		return "", l.pinCopyRefusal(bead, err)
	}
	return sha, ""
}

// pinCopyRefusal logs a refusal once and returns the rejection line it carries.
func (l *Lander) pinCopyRefusal(bead string, err error) string {
	l.logf("%s: pin copy not applied: %v", bead, err)
	return "pin copy not applied: " + err.Error()
}
