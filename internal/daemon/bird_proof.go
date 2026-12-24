package daemon

import (
	"regexp"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
)

// A bird's handoff bead notes carry "Directives: sha256 <12> <date>", the hash
// the bird was started under. Pure: the caller reads the beads.

var birdProofLine = regexp.MustCompile(`Directives: sha256 ([0-9a-f]{12})`)

const birdProofWindow = 7 * 24 * time.Hour

// staleBirdProofs returns, in list order, the in-progress birds updated within
// birdProofWindow of now whose last proof line is missing or not in current.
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
		if updated.IsZero() || now.Sub(updated) > birdProofWindow {
			continue
		}
		matches := birdProofLine.FindAllStringSubmatch(issue.Notes, -1)
		if len(matches) > 0 && current[matches[len(matches)-1][1]] {
			continue
		}
		stale = append(stale, name)
	}
	return stale
}
