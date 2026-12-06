package daemon

import "strings"

// rejectedSeatHookKeeps reports whether a seat's hook keeps the sandbox of a
// seat whose landing was rejected (gt-hcccy1). A seat that submitted still
// hooks the bead the landing rejected, so only a hook naming that bead lets
// the rejection end free the sandbox; any other non-empty hook keeps it.
//
// An empty or blank rejectedBead keeps the sandbox for any non-empty hook.
// The function never frees a seat it cannot name.
func rejectedSeatHookKeeps(hook, rejectedBead string) bool {
	hook = strings.TrimSpace(hook)
	if hook == "" {
		return false
	}
	rejectedBead = strings.TrimSpace(rejectedBead)
	return rejectedBead == "" || hook != rejectedBead
}
