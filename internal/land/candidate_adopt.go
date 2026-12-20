package land

import "fmt"

// remoteCandidateTip returns the commit refs/heads/<branch> holds on remote,
// fetching it when the worktree lacks it. A refusal returns an empty tip and the reason (gt-wxdb38).
func remoteCandidateTip(wt Repo, remote, branch string) (tip, why string) {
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
	return tip, ""
}
