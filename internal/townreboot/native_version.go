package townreboot

import "strings"

// nativeRebuildFix is the repair for a gt-native that trails the pod's commit (gt-paixr6).
const nativeRebuildFix = "rebuild gt-native at the pod's commit: make build in a gastown clone " +
	"checked out at it, keep the old binary as ~/go/bin/gt-native.bak-<date>-<sha>, " +
	"copy bin/gt to ~/go/bin/gt-native"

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
