package daemon

import (
	"fmt"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/supervisor"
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
		orphan, err := h.orphanSubmittedSeat(rig, name, rec)
		if err != nil {
			return false, "", err
		}
		if orphan {
			return true, fmt.Sprintf("bead %s is closed, kept since %s, the seat has no worktree and its record names no other bead", rec.Bead, since), nil
		}
		hook, lastIssue := "", ""
		if fields != nil {
			hook, lastIssue = fields.HookBead, fields.LastSourceIssue
		}
		head := fmt.Sprintf("patrol_scan: kept record of %s/%s kept: bead %s is closed, kept since %s, but the seat still counts as there (hook %q, last source issue %q", rig, name, rec.Bead, since, hook, lastIssue)
		if fields == nil {
			head += ", no seat record read"
		}
		key := movedOnLogPrefix + rig + "/" + name
		// Dedupe on the facts before reading the sandbox record; another message under the shared key still logs (gt-uvppo3).
		if prev, ok := h.d.keptDropLogged[key]; !ok || !strings.HasPrefix(prev, head) {
			h.keptDropLogOnce(key, head+", sandbox record "+h.sandboxRecordState(rig, name)+")")
		}
		return false, "", nil
	}
	return true, fmt.Sprintf("bead %s is closed, kept since %s, the seat holds %s", rec.Bead, since, held), nil
}

// orphanSubmittedSeat reports whether the landed keep's seat has no worktree and its intent record names no other bead; a failed worktree check or record read returns the error.
func (h *patrolScanHost) orphanSubmittedSeat(rig, name string, rec keptSandboxSeatRecord) (bool, error) {
	if rec.Landing == nil || !rec.Landing.Landed {
		return false, nil
	}
	exists, err := h.PolecatDirExists(rig, name)
	if err != nil {
		return false, fmt.Errorf("cannot check the seat's worktree: %w", err)
	}
	if exists {
		return false, nil
	}
	record, err := intent.Read(h.town(), supervisor.IntentSeat(h.seat(rig, name)))
	if err != nil {
		return false, fmt.Errorf("cannot read the seat's intent record: %w", err)
	}
	if (record.WorkBead != "" && record.WorkBead != rec.Bead) || (record.SlungBead != "" && record.SlungBead != rec.Bead) {
		return false, nil
	}
	return true, nil
}

// sandboxRecordState names the seat's sandbox record; a failed read is named in the line and never changes the keep (gt-uvppo3).
func (h *patrolScanHost) sandboxRecordState(rig, name string) string {
	if _, ok, err := session.ReadSandboxRecord(h.town(), h.sessionName(rig, name)); err != nil {
		return "unreadable: " + err.Error()
	} else if ok {
		return "present"
	}
	return "absent"
}
