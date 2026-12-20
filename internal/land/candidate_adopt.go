package land

import (
	"fmt"
	"strings"
)

// remoteCandidateTip returns the commit refs/heads/<branch> holds on remote,
// fetching and verifying it when the worktree lacks it; a refusal returns an
// empty tip and the reason for "not adopted:" (gt-wxdb38).
func remoteCandidateTip(wt Repo, remote, branch string) (tip, why string) {
	if !validCandidateBranch(branch) {
		return "", fmt.Sprintf("the candidate branch is not a valid name: %q", branch)
	}
	tip, err := wt.PushRemoteBranchTip(remote, branch)
	if err != nil {
		return "", fmt.Sprintf("the remote branch could not be read: %v", err)
	}
	if tip == "" {
		return "", "no candidate branch on the remote"
	}
	held, err := wt.HasObject(tip)
	if err != nil {
		return "", fmt.Sprintf("the remote candidate could not be fetched: %v", err)
	}
	if held {
		return tip, ""
	}
	if err := wt.FetchRefspecWithTimeout(remote, "refs/heads/"+branch, fetchTimeout); err != nil {
		return "", fmt.Sprintf("the remote candidate could not be fetched: %v", err)
	}
	held, err = wt.HasObject(tip)
	if err != nil {
		return "", fmt.Sprintf("the remote candidate could not be fetched: %v", err)
	}
	if !held {
		return "", "the remote candidate tip is not held after the fetch"
	}
	return tip, ""
}

// validCandidateBranch applies the git check-ref-format --branch rules so
// branch cannot alter the refspec or option (gt-wxdb38).
func validCandidateBranch(branch string) bool {
	if branch == "" || branch == "HEAD" || branch == "@" || strings.HasPrefix(branch, "-") ||
		strings.ContainsFunc(branch, func(r rune) bool { return r < 0x20 || r == 0x7f || strings.ContainsRune(" ~^:?*[\\", r) }) {
		return false
	}
	if strings.Contains(branch, "..") || strings.Contains(branch, "//") || strings.Contains(branch, "@{") ||
		strings.HasPrefix(branch, "/") || strings.HasSuffix(branch, "/") || strings.HasSuffix(branch, ".") {
		return false
	}
	for _, part := range strings.Split(branch, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}
