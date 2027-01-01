package attention

import (
	"fmt"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/hostprobe"
)

// macTestsCommitGrace is how long a run for another commit is tolerated after
// startedAt, the time the result was first unmatched, before it raises the item.
const macTestsCommitGrace = 2 * time.Hour

// macTestsNameLimit is the most test names a summary lists; the rest are counted.
const macTestsNameLimit = 5

// MacTestsItems returns one low host-mac-tests item naming why the Mac test run
// is red or has no result for this commit. It lists up to five test names, and
// a commit that does not prefix-match ownCommit (either may be abbreviated)
// raises only once startedAt, the time the result was first unmatched, is more
// than two hours before now. The caller keeps that time across daemon restarts.
func MacTestsItems(failure string, run hostprobe.MacTests, ownCommit string, startedAt, now time.Time) []Item {
	if failure != "" {
		return []Item{macTestsItem("Mac test run failed: " + failure)}
	}
	var reasons []string
	if names := macTestsRedNames(run); names != "" {
		reasons = append(reasons, "Mac tests red: "+names)
	}
	if !MacTestsCommitMatches(run.Commit, ownCommit) && now.Sub(startedAt) > macTestsCommitGrace {
		age := now.Sub(startedAt).Truncate(time.Minute)
		reason := fmt.Sprintf("Mac test result is for commit %q, not %q", run.Commit, ownCommit)
		if run.Commit == "" {
			reason = fmt.Sprintf("no Mac test result for commit %q", ownCommit)
		}
		reasons = append(reasons, fmt.Sprintf("%s (for %s)", reason, age))
	}
	if len(reasons) == 0 {
		return nil
	}
	return []Item{macTestsItem(strings.Join(reasons, "; "))}
}

func macTestsItem(summary string) Item {
	return Item{Key: RuleHostMacTests, Kind: KindHostMacTests, Severity: SeverityLow, Summary: summary}
}

// MacTestsCommitMatches treats two commits as one when both are non-empty and
// one is a prefix of the other, since either may be abbreviated.
func MacTestsCommitMatches(commit, ownCommit string) bool {
	if commit == "" || ownCommit == "" {
		return false
	}
	return strings.HasPrefix(commit, ownCommit) || strings.HasPrefix(ownCommit, commit)
}

// macTestsRedNames lists failed, skipped and missing names, at most
// macTestsNameLimit in all, and counts the rest.
func macTestsRedNames(run hostprobe.MacTests) string {
	var parts []string
	remaining, more := macTestsNameLimit, 0
	for _, g := range []struct {
		label string
		names []string
	}{{"failed", run.Failed}, {"skipped", run.Skipped}, {"missing", run.Missing}} {
		if len(g.names) == 0 {
			continue
		}
		shown := g.names[:min(len(g.names), remaining)]
		remaining -= len(shown)
		more += len(g.names) - len(shown)
		if len(shown) > 0 {
			parts = append(parts, g.label+": "+strings.Join(shown, ", "))
		}
	}
	if more > 0 {
		parts[len(parts)-1] += fmt.Sprintf(" (+%d more)", more)
	}
	return strings.Join(parts, "; ")
}
