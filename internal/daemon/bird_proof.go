package daemon

import (
	"regexp"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
)

// birdProofLine captures the whole hash word of a handoff proof line.
var birdProofLine = regexp.MustCompile(`Directives: sha256 (\w+)`)

const birdProofWindow = 7 * 24 * time.Hour

// staleBirdProofs returns, in list order, the in-progress birds updated within
// birdProofWindow of now with no proof line in current, or whose updated_at is
// empty or unparseable (named "<name> (updated_at unreadable)").
func staleBirdProofs(list []*beads.Issue, current map[string]bool, now time.Time) []string {
	var stale []string
	for _, issue := range list {
		if issue == nil || issue.Status != "in_progress" {
			continue
		}
		name := issue.Assignee
		if i := strings.LastIndex(name, "/"); i >= 0 {
			name = name[i+1:]
		}
		if name == "" || name == "overseer" || issue.ID != "gt-"+name {
			continue
		}
		updated := beads.ParseIssueTime(issue.UpdatedAt)
		if updated.IsZero() {
			stale = append(stale, name+" (updated_at unreadable)")
			continue
		}
		if now.Sub(updated) > birdProofWindow {
			continue
		}
		proved := false
		for _, m := range birdProofLine.FindAllStringSubmatch(issue.Notes, -1) {
			if current[m[1]] {
				proved = true
				break
			}
		}
		if !proved {
			stale = append(stale, name)
		}
	}
	return stale
}
