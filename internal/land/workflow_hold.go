package land

import (
	"fmt"
	"strings"
)

// workflowHoldRejection refuses a landing from a branch other than crew/ that
// changes a path under .forgejo/, whose files decide what the gate runs
// (gt-zjvcka). A crew member can push the same head to a crew/ branch, so Rework
// is false: the author's branch is not what is wrong.
func (l *Lander) workflowHoldRejection(g Repo, base, merged string, w Work) *Rejection {
	if IsCrewBranch(w.Branch) {
		return nil
	}
	paths, err := g.DiffNameOnly(base, merged)
	if err != nil {
		l.logf("%s: reading the paths this landing changes for the .forgejo/ check: %v", w.BeadID, err)
		return forgejoHoldRefusal("the paths this landing changes could not be read, so it cannot be shown to leave .forgejo/ alone", w)
	}
	if held := heldForgejoPaths(paths); len(held) > 0 {
		return forgejoHoldRefusal("this landing changes "+quotePaths(held), w)
	}
	return nil
}

// quotePaths renders paths for a reason, each collapsed to one line.
func quotePaths(paths []string) string {
	q := make([]string, len(paths))
	for i, p := range paths {
		q[i] = fmt.Sprintf("%q", NoteField(p))
	}
	return strings.Join(q, ", ")
}

func forgejoHoldRefusal(what string, w Work) *Rejection {
	return &Rejection{Kind: RejectPolicy, Rework: false, Reason: fmt.Sprintf(
		"%s; the files under .forgejo/ decide what the gate runs, so head %s on branch %s lands only from a crew/ branch, pushed by an account the workflow hook admits",
		what, NoteField(w.Head), NoteField(w.Branch))}
}
