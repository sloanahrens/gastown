package townreboot

import (
	"context"
	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
	"strings"
)

// nativeRebuildFix is the repair for a gt-native that differs from the pod's commit (gt-paixr6).
const nativeRebuildFix = "rebuild gt-native at the pod's commit: make build in a gastown clone " +
	"checked out at it, keep the old binary as ~/go/bin/gt-native.bak-<date>-<sha>, " +
	"copy ./gt to ~/go/bin/gt-native"

// podCommit reads the commit after the last ": " in the parentheses, and after the "@" when there is one.
func podCommit(line string) (string, bool) {
	open, closing := strings.Index(line, "("), strings.LastIndex(line, ")")
	if open < 0 || closing < open {
		return "", false
	}
	inner := line[open+1 : closing]
	at := strings.LastIndex(inner, ": ")
	if at < 0 {
		return "", false
	}
	commit := inner[at+len(": "):]
	commit = strings.TrimSpace(commit[strings.LastIndex(commit, "@")+1:])
	return commit, commit != ""
}

// commitsAgree reports whether both commits are set and one is a prefix of the other.
func commitsAgree(native, pod string) bool {
	if native == "" || pod == "" {
		return false
	}
	return strings.HasPrefix(pod, native) || strings.HasPrefix(native, pod)
}

// NativeVersionCheck passes when gt-native at commit is the commit the daemon pod runs (gt-80ekg1).
func NativeVersionCheck(run Runner, commit string) Check {
	return Check{Name: "11 native gt", Run: func(ctx context.Context) Result {
		if run == nil {
			return Result{Detail: "no runner configured", Fix: nativeRebuildFix}
		}
		out, err := run(ctx, "kubectl", "--context", "colima-gt-control", "-n", k8sdaemon.DefaultNamespace,
			"exec", "deploy/daemon", "-c", "daemon", "--", "gt", "version")
		if err != nil {
			return Result{Detail: "exec gt version in the daemon pod: " + err.Error(), Fix: nativeRebuildFix}
		}
		pod, ok := podCommit(string(out))
		if !ok {
			return Result{Detail: "the daemon pod's gt version line names no commit", Fix: nativeRebuildFix}
		}
		if !commitsAgree(commit, pod) {
			return Result{Detail: "gt-native " + commit + " differs from the daemon pod's " + pod + ": rebuild gt-native when the pod is newer, or wait for the roll when gt-native is newer", Fix: nativeRebuildFix}
		}
		return Result{OK: true, Detail: "gt-native " + commit + " matches the pod's " + pod}
	}}
}
