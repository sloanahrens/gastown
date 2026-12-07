package specdispatch

import (
	"strings"

	"github.com/steveyegge/gastown/internal/revertwaiver"
)

// deletesBySpecReason names both forms the revert waiver matches.
const deletesBySpecReason = "the description names no path the revert waiver can match: name a file (README.md) or a directory with its trailing slash and at least two components (internal/old/)"

// deletesBySpecRefusal refuses a deletes-by-spec bead naming nothing
// revertwaiver.Paths matches, so the miss shows at filing (gt-5ewgov).
func deletesBySpecRefusal(description string) (Refusal, bool) {
	if namesWaivablePath(description) {
		return Refusal{}, false
	}
	return Refusal{Field: revertwaiver.Label, Reason: deletesBySpecReason}, true
}

// namesWaivablePath reports whether description holds a file name with an
// extension or a slashed directory at least two components deep.
func namesWaivablePath(description string) bool {
	for _, field := range strings.Fields(description) {
		token := strings.TrimRight(strings.Trim(field, ",;:()[]<>\"'`!?*"), ".")
		if strings.HasSuffix(token, "/") && strings.Contains(strings.Trim(token, "/"), "/") {
			return true
		}
		name := token[strings.LastIndexByte(token, '/')+1:]
		if dot := strings.LastIndexByte(name, '.'); dot > 0 && dot < len(name)-1 {
			return true
		}
	}
	return false
}
