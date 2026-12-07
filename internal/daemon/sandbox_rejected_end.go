package daemon

import (
	"strings"

	"github.com/steveyegge/gastown/internal/authorkind"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/patrolscan"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/seatfacts"
	"github.com/steveyegge/gastown/internal/session"
)

// rejectedBranchEnd returns the end deleteHeldSandbox runs for a rejected
// seat's held sandbox: the sandbox goes only while its record still names the
// rejected branch. An empty branch and a record naming another branch both keep
// the sandbox, with a reason naming both branches: a pool seat reuses the
// polecat's name, so the record may be a later seat's whose sandbox is not the
// rejected seat's. Every other answer is endHeldSandboxWith with the outbox
// copied, whose refusals stand (gt-5fld0g); a hook naming bead does not keep
// the seat (gt-8vko7e).
func (h *patrolScanHost) rejectedBranchEnd(branch, bead string) func(caller, name string, rec session.SandboxRecord) string {
	want := strings.TrimSpace(branch)
	return func(caller, name string, rec session.SandboxRecord) string {
		have := strings.TrimSpace(rec.Branch)
		if want == "" || have != want {
			return "branch=" + orMissingText(have) + " rejected_branch=" + orMissingText(want) + ": the sandbox record does not name the rejected branch"
		}
		return h.endHeldSandboxWith(caller, name, rec, true, bead)
	}
}

// rejectedSandboxSeat names the polecat seat a rejected work belongs to: the
// trimmed Worker, and true only while it passes the guard startSandboxSeatEnd
// applies before it names a step by the seat — a non-empty worker that is one
// safe path segment, on a branch that is not a crew's. A crew branch, an empty
// worker and a worker no seat name may hold each answer "" and false, because
// the landing is not that seat's to end (gt-q9hdm3).
func rejectedSandboxSeat(rigName string, w land.Work) (string, bool) {
	name := strings.TrimSpace(w.Worker)
	if name == "" || polecat.CheckSandboxSeatNames(rigName, name) != nil || strings.HasPrefix(w.Branch, authorkind.CrewPrefix) {
		return "", false
	}
	return name, true
}

// endRejectedSeatSandbox ends a rejected seat's held sandbox at the rejection,
// so its record does not outlive the rejection and hold up the seat's next
// dispatch. rejectedSeatRecord answers the record only when the seat's session
// is not live, and deleteHeldSandbox then deletes the sandbox under the seat
// lock with rejectedBranchEnd, which ends it only while the record still names
// the rejected branch, frees a seat whose hook names bead, and removes the
// record on success, then ClearStaleHook releases the seat's claim where its
// conditions hold (gt-nayme0). A seat with no sandbox record left releases its
// claim only (gt-3omogk). A keep writes one log line naming the seat and the
// reason; no kept record is written and no host directory is removed
// (gt-l6ekgh).
func (h *patrolScanHost) endRejectedSeatSandbox(rig, name, branch, bead string) {
	rec, ok, absent := h.rejectedSeatRecord(rig, name)
	if !ok {
		if absent {
			h.releaseRejectedSeatClaim(rig, name, bead)
		}
		return // the seat keeps its record for the patrol, with its own reason
	}
	dropped, why := h.deleteHeldSandbox(h.sessionName(rig, name), rec, h.rejectedBranchEnd(branch, bead))
	if why != "" {
		h.d.logger.Printf("patrol_scan: rejected seat %s/%s: kept its held sandbox: %s", rig, name, why)
		return
	}
	if dropped {
		h.d.logger.Printf("patrol_scan: rejected seat %s/%s: deleted its held sandbox at the rejection", rig, name)
		if _, err := h.ClearStaleHook(rig, name); err != nil {
			h.d.logger.Printf("patrol_scan: rejected seat %s/%s: cannot clear its claim after deleting its sandbox: %v", rig, name, err)
		}
		h.recordRejectedCleanStatus(rig, name)
	}
}

// releaseRejectedSeatClaim releases a rejected seat's claim when its sandbox
// record is already gone, running the delete path's two calls in its order.
// Only a record still hooking the rejected bead is released; another hook, none
// and a record that cannot be read all change nothing (gt-3omogk).
func (h *patrolScanHost) releaseRejectedSeatClaim(rig, name, bead string) {
	bead = strings.TrimSpace(bead)
	if bead == "" {
		return // an unknown bead is no claim to release
	}
	facts, err := seatfacts.Read(h.town(), intent.Seat{Rig: rig, Role: constants.RolePolecat, Name: name})
	if err != nil {
		h.d.logger.Printf("patrol_scan: rejected seat %s/%s: cannot read its intent record to release its claim: %v", rig, name, err)
		return
	}
	if _, hook, _ := seatfacts.State(facts); strings.TrimSpace(hook) != bead {
		return // the seat holds no claim on the rejected bead
	}
	if _, err := h.ClearStaleHook(rig, name); err != nil {
		h.d.logger.Printf("patrol_scan: rejected seat %s/%s: cannot clear its claim after deleting its sandbox: %v", rig, name, err)
	}
	h.recordRejectedCleanStatus(rig, name)
}

// recordRejectedCleanStatus records clean as a rejected seat's cleanup status
// once its sandbox is deleted (gt-e60dy6): a files-mode seat never records one,
// so the reuse decision reads it cleanup-unknown. Clean is true because the
// rejected head was pushed and submitted, and a files-mode gt done refuses
// uncommitted work before its push, so the seat left no uncommitted work. It
// writes no turn state (ClearClaim refuses one), keeps a status already
// recorded, and builds no absent record (gt-zgl13s).
func (h *patrolScanHost) recordRejectedCleanStatus(rig, name string) {
	seat := intent.Seat{Rig: rig, Role: constants.RolePolecat, Name: name}
	exists, err := intent.Exists(h.town(), seat)
	var rec intent.Record
	if err == nil && exists {
		rec, err = intent.Read(h.town(), seat)
	}
	if err != nil {
		h.d.logger.Printf("patrol_scan: rejected seat %s/%s: cannot read its intent record to record its cleanup status: %v", rig, name, err)
		return
	}
	if !exists || rec.CleanupStatus != "" {
		return
	}
	write := h.setCleanupStatus
	if write == nil {
		write = intent.SetCleanupStatus
	}
	if err := write(h.town(), seat, string(polecat.CleanupClean), patrolscan.Actor, h.d.clk().Now()); err != nil {
		h.d.logger.Printf("patrol_scan: rejected seat %s/%s: cannot record its cleanup status in its intent record: %v", rig, name, err)
	}
}

// rejectedSandboxEnder is the end a rejected seat's held sandbox runs:
// endRejectedSeatSandbox unless the daemon was given one.
func (d *Daemon) rejectedSandboxEnder() func(rig, name, branch, bead string) {
	if d.endRejectedSandbox != nil {
		return d.endRejectedSandbox
	}
	return d.sandboxSeatEndHost().endRejectedSeatSandbox
}

// startRejectedSandboxEnd starts a rejected seat's sandbox end off the landing's
// goroutine through the seat-end accounting: a stopping daemon starts none, and a
// failure never takes the landing down. It returns at once and never fails its
// caller. The landing's bead id goes with the seat, so the end frees a seat still
// hooked to the rejected bead (gt-i1hxzr, gt-8vko7e).
func (d *Daemon) startRejectedSandboxEnd(rigName string, w land.Work) {
	name, ok := rejectedSandboxSeat(rigName, w)
	if !ok {
		return
	}
	d.startSandboxSeatEndStep(rigName+"/"+name, func() {
		d.rejectedSandboxEnder()(rigName, name, w.Branch, w.BeadID)
	})
}

// rejectedSeatRecord answers whether a rejected seat has a sandbox record the
// patrol may judge now: that record and true only when no session is live and
// the record reads. A live session, an unanswerable probe and an unreadable
// record answer false with absent false and log why; no record answers false
// with absent true, the one answer the seat end releases the claim on
// (gt-a6dc64, gt-3omogk).
func (h *patrolScanHost) rejectedSeatRecord(rig, name string) (rec session.SandboxRecord, ok, absent bool) {
	sessionName := h.sessionName(rig, name)
	live, err := h.sandboxSeatSessionLive(sessionName)
	switch {
	case err != nil:
		h.d.logger.Printf("patrol_scan: rejected seat %s/%s: cannot ask tmux whether its session is live, so its record is not read: %v", rig, name, err)
		return session.SandboxRecord{}, false, false
	case live:
		h.d.logger.Printf("patrol_scan: rejected seat %s/%s: its session is still live, so its record is not read", rig, name)
		return session.SandboxRecord{}, false, false
	}
	rec, ok, err = h.d.readSandboxRecordFor(h.town(), sessionName)
	if err != nil {
		h.d.logger.Printf("patrol_scan: rejected seat %s/%s: its sandbox record cannot be read: %v", rig, name, err)
		return session.SandboxRecord{}, false, false
	}
	return rec, ok, !ok
}
