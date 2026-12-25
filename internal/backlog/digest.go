// Package backlog builds the weekly backlog digest: for each rig, the open work
// beads nobody has touched for a number of days, oldest first, with their count
// by priority. Build is pure.
package backlog

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
)

// RigBeads is one rig's open beads.
type RigBeads struct {
	Rig   string
	Beads []*beads.Issue
}

// Entry is one stale bead. A bead with no update time is Unknown and sorts as
// the oldest.
type Entry struct {
	ID       string
	Priority int
	Assignee string
	Title    string
	AgeDays  int
	Unknown  bool
}

// Age is the entry's age as text: "unknown" or "<n>d".
func (e Entry) Age() string {
	if e.Unknown {
		return "unknown"
	}
	return fmt.Sprintf("%dd", e.AgeDays)
}

// RigDigest is one rig's stale beads, oldest first, and their count by priority.
// Beads holds at most maxListed of them; Count and ByPriority cover every stale
// bead of the rig.
type RigDigest struct {
	Rig        string
	Count      int
	ByPriority map[int]int
	Beads      []Entry
}

// maxListed is the most beads one rig lists. The count by priority is not
// capped: a rig with 25 stale beads lists 20 and counts 25.
const maxListed = 20

// Digest is the digest of every rig given, in the order given.
type Digest struct {
	Rigs []RigDigest
}

// Build keeps, per rig, the open work beads (task, bug or feature; not a crew
// seat's bead or an agent bead) last updated more than days ago, and counts
// them by priority.
// Each rig lists at most maxListed of them, the oldest first; the count and the
// count by priority cover every stale bead. now is a parameter: Build reads no
// clock. A bead with no update time is listed as the oldest, never skipped.
func Build(rigs []RigBeads, now time.Time, days int) Digest {
	d := Digest{Rigs: make([]RigDigest, 0, len(rigs))}
	for _, r := range rigs {
		rd := RigDigest{Rig: r.Rig, ByPriority: map[int]int{}}
		for _, b := range r.Beads {
			if b == nil || !isWorkType(b.Type) || isCrewSeat(b.ID) || beads.IsAgentBead(b) {
				continue
			}
			e := Entry{ID: b.ID, Priority: b.Priority, Assignee: b.Assignee, Title: b.Title}
			if updated := beads.ParseIssueTime(b.UpdatedAt); updated.IsZero() {
				e.Unknown = true
			} else if age := now.Sub(updated); age > time.Duration(days)*24*time.Hour {
				e.AgeDays = int(age / (24 * time.Hour))
			} else {
				continue
			}
			rd.Beads = append(rd.Beads, e)
			rd.ByPriority[b.Priority]++
		}
		rd.Count = len(rd.Beads)
		slices.SortFunc(rd.Beads, func(a, b Entry) int {
			if a.Unknown != b.Unknown {
				if a.Unknown {
					return -1
				}
				return 1
			}
			if a.AgeDays != b.AgeDays {
				return b.AgeDays - a.AgeDays
			}
			return strings.Compare(a.ID, b.ID)
		})
		if len(rd.Beads) > maxListed {
			rd.Beads = rd.Beads[:maxListed]
		}
		d.Rigs = append(d.Rigs, rd)
	}
	return d
}

// isCrewSeat reports whether a bead ID names a crew seat's task bead,
// "<prefix>-crew-<name>": the marker counts only in the second segment, so a
// work bead such as gt-fix-crew-1 is still listed.
func isCrewSeat(id string) bool {
	_, rest, ok := strings.Cut(id, "-")
	return ok && strings.HasPrefix(rest, "crew-") && len(rest) > len("crew-")
}

// workTypes are the issue types the digest reads. Every other type (rig,
// molecule, agent, epic, wisp, and whatever the beads package marks
// infrastructure) is bookkeeping, not work. An allowlist keeps a type added
// later out of the read until it is named here.
var workTypes = []string{"task", "bug", "feature"}

// isWorkType reports whether an issue type is one the digest reads: task, bug
// or feature.
func isWorkType(issueType string) bool {
	t := strings.ToLower(strings.TrimSpace(issueType))
	for _, w := range workTypes {
		if t == w {
			return true
		}
	}
	return false
}
