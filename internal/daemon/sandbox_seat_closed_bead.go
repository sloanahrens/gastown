package daemon

import (
	"fmt"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
)

// cleanupStatusKeepPrefix starts the reason sandbox_seat_end.go writes for a
// seat kept on its cleanup status.
const cleanupStatusKeepPrefix = "cleanup_status="

// closedBeadKeepReason reports whether reason is that cleanup status keep.
func closedBeadKeepReason(reason string) bool {
	return strings.HasPrefix(reason, cleanupStatusKeepPrefix)
}

// closedBeadKeep judges a cleanup status keep on a closed bead whose seat moved
// on or is gone; a failed read keeps and is returned as the error.
func (h *patrolScanHost) closedBeadKeep(rig, name string, rec keptSandboxSeatRecord) (drop bool, evidence string, err error) {
	if !closedBeadKeepReason(rec.Reason) || strings.TrimSpace(rec.Bead) == "" {
		return false, "", nil
	}
	issue, err := h.readBeads(rig).Show(rec.Bead)
	if err == nil && issue == nil {
		err = fmt.Errorf("bead %s reads as no bead", rec.Bead)
	}
	if err != nil || issue.Status != string(beads.StatusClosed) {
		return false, "", err
	}
	since := rec.Since.UTC().Format(time.RFC3339)
	var fields *beads.AgentFields
	gone, err := (&attentionSources{d: h.d}).keptSeatNuked(rig, name)
	if err == nil && !gone {
		fields, err = h.seatAgentFields(rig, name)
	}
	if err != nil {
		return false, "", err
	}
	if gone {
		return true, fmt.Sprintf("bead %s is closed, kept since %s, the seat is gone", rec.Bead, since), nil
	}
	held := ""
	if fields != nil {
		if held = strings.TrimSpace(fields.HookBead); held == "" {
			held = strings.TrimSpace(fields.LastSourceIssue)
		}
	}
	if held == "" || held == rec.Bead {
		return false, "", nil
	}
	return true, fmt.Sprintf("bead %s is closed, kept since %s, the seat holds %s", rec.Bead, since, held), nil
}
