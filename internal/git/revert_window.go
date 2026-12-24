package git

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// revertWindowSlack reaches a day before the branch's cut, so a commit whose
// committer date sits just before the cut (clocks that disagree, a rebase that
// kept old dates) is still inside the window.
const revertWindowSlack = 24 * time.Hour

// CommitsSinceCut counts the commits reachable from target whose committer time
// is no older than the branch's cut less revertWindowSlack. The cut is the
// earlier of mergeBase's committer time and the oldest committer time among the
// commits of target..head, so the window covers the branch wherever its own
// history says it was cut.
func (g *Git) CommitsSinceCut(target, head, mergeBase string) (int, error) {
	cut, err := g.CommitTime(mergeBase)
	if err != nil {
		return 0, fmt.Errorf("reading committer time of %s: %w", mergeBase, err)
	}
	out, err := g.run("log", "--format=%cI", target+".."+head)
	if err != nil {
		return 0, fmt.Errorf("reading commits of %s..%s: %w", target, head, err)
	}
	for _, line := range strings.Fields(out) {
		t, err := time.Parse(time.RFC3339, line)
		if err != nil {
			return 0, fmt.Errorf("parsing committer time in %s..%s: %w", target, head, err)
		}
		if t.Before(cut) {
			cut = t
		}
	}
	since := cut.Add(-revertWindowSlack).Format(time.RFC3339)
	out, err = g.run("rev-list", "--count", "--since="+since, target)
	if err != nil {
		return 0, fmt.Errorf("counting commits of %s since %s: %w", target, since, err)
	}
	n, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil {
		return 0, fmt.Errorf("parsing commit count of %s: %w", target, err)
	}
	return n, nil
}
