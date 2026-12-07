package done

import "github.com/steveyegge/gastown/internal/git"

// RecoverRefusedPush replaces origin's tip for branch with local HEAD when only
// a rebase separates them, so a file-mode seat's refused non-fast-forward push of
// a rebased rework recovers instead of failing (gt-1d9w09); base is the local
// base ref name ("main").
func RecoverRefusedPush(g *git.Git, branch, base string) (recovered bool, diagnosis string, err error) {
	return recoverDivergedPush(g, "origin", "refs/heads/"+branch+":refs/heads/"+branch, branch, "origin/"+base, reworkPush{})
}
