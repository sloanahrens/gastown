package daemon

import (
	"errors"
	"strings"

	"github.com/steveyegge/gastown/internal/beads"
)

// hookWasRejected reports whether a landing rejection handed back a seat's hook bead (gt-tia14a).
func (h *patrolScanHost) hookWasRejected(hook string) (rejected bool, keep string) {
	if strings.TrimSpace(hook) == "" {
		return false, ""
	}
	issue, err := h.recoveryBeads().Show(hook)
	switch {
	case errors.Is(err, beads.ErrNotFound):
		return false, ""
	case err != nil:
		return false, "cannot read its hook bead " + hook + ": " + err.Error()
	}
	return rejectedHookStale(issue), ""
}
