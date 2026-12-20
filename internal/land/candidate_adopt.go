package land

import (
	"fmt"
	"slices"
	"strings"
)

// adoptableCandidate says whether the remote candidate under branch is the
// merge the landing rebuilt: the same parents and tree, under any sha
// (gt-ot88mz). An empty why means it may be adopted; otherwise sha is empty.
func adoptableCandidate(wt Repo, remote, branch, merged string) (sha, why string) {
	tip, why := remoteCandidateTip(wt, remote, branch)
	if tip == "" {
		return "", why
	}
	if tip == merged {
		return tip, ""
	}
	tipParents, err := wt.Parents(tip)
	if err != nil {
		return "", fmt.Sprintf("the parents of %s could not be read: %v", shortSHA(tip), err)
	}
	mergedParents, err := wt.Parents(merged)
	if err != nil {
		return "", fmt.Sprintf("the parents of %s could not be read: %v", shortSHA(merged), err)
	}
	if !slices.Equal(tipParents, mergedParents) {
		return "", fmt.Sprintf("the parents differ: %s against %s", strings.Join(tipParents, " "), strings.Join(mergedParents, " "))
	}
	same, err := wt.TreesIdentical(tip, merged)
	if err != nil {
		return "", fmt.Sprintf("the trees could not be compared: %v", err)
	}
	if !same {
		return "", "the trees differ"
	}
	return tip, ""
}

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
