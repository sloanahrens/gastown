package daemon

import (
	"fmt"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/session"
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
		h.keptDropLogOnce(movedOnLogPrefix+rig+"/"+name, h.closedBeadStillThereLine(rig, name, rec.Bead, since, fields))
		return false, "", nil
	}
	return true, fmt.Sprintf("bead %s is closed, kept since %s, the seat holds %s", rec.Bead, since, held), nil
}

// closedBeadStillThereLine names why a closed bead's keep stays: the seat counts
// as there, with the facts its record holds and whether its sandbox record is
// there. A sandbox record that cannot be read is named in the line, and the
// keep does not change (gt-uvppo3).
func (h *patrolScanHost) closedBeadStillThereLine(rig, name, bead, since string, fields *beads.AgentFields) string {
	hook, lastIssue := "", ""
	if fields != nil {
		hook, lastIssue = strings.TrimSpace(fields.HookBead), strings.TrimSpace(fields.LastSourceIssue)
	}
	seat := fmt.Sprintf("hook %q, last source issue %q", hook, lastIssue)
	if fields == nil {
		seat += ", no seat record read"
	}
	sandbox := "absent"
	if _, ok, err := session.ReadSandboxRecord(h.town(), h.sessionName(rig, name)); err != nil {
		sandbox = "unreadable: " + err.Error()
	} else if ok {
		sandbox = "present"
	}
	return fmt.Sprintf("patrol_scan: kept record of %s/%s kept: bead %s is closed, kept since %s, but the seat still counts as there (%s, sandbox record %s)", rig, name, bead, since, seat, sandbox)
}
