package daemonimage

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/polecat/bdbuild"
)

// oldestMissingCommitTime reads the committer time of the oldest commit main
// has that pin lacks: the smallest of the times `git log --format=%ct
// pin..main` prints, whatever order git lists them in. A failed log, a line
// that is not a number and a list with no commit in it are errors: an empty
// list means main is not ahead of the pin, so there is no oldest commit to
// measure how long the pin has trailed from (gt-136ek8).
func oldestMissingCommitTime(git bdbuild.Git, dir, pin, main string) (time.Time, error) {
	out, err := git(dir, "log", "--format=%ct", pin+".."+main)
	if err != nil {
		return time.Time{}, fmt.Errorf("cannot read the commit times in %s..%s: %w", pin, main, err)
	}
	var oldest int64
	seen := false
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		secs, err := strconv.ParseInt(line, 10, 64)
		if err != nil {
			return time.Time{}, fmt.Errorf("git answered the commit times in %s..%s with a non-number", pin, main)
		}
		if !seen || secs < oldest {
			oldest = secs
			seen = true
		}
	}
	if !seen {
		return time.Time{}, fmt.Errorf("git listed no commit in %s..%s: main is not ahead of the pin", pin, main)
	}
	return time.Unix(oldest, 0), nil
}
