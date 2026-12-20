package daemon

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/supervisor"
)

// movedOnLogPrefix namespaces this pass's keep-log keys: the gateway-silent
// drop pass logs a seat's keep under its bare rig/name, and one seat's line
// must not suppress the other pass's.
const movedOnLogPrefix = "moved-on\x00"

// movedOnKeepReason reports whether a keep reason is one this pass judges: the
// branch guard's keep of a seat working its own branch, or the gateway-silent
// keep, since a seat slung to another bead leaves either one unsatisfiable.
func movedOnKeepReason(reason string) bool {
	return strings.HasPrefix(reason, seatWorksKeepPrefix) || isGatewayNoAnswerKeep(reason)
}

// movedOnKeep reports whether rec is a keep this pass may drop: work that
// landed, for one of the reasons movedOnKeepReason judges (gt-i72us8,
// gt-29kb5p).
func movedOnKeep(rec keptSandboxSeatRecord) bool {
	return rec.Landing != nil && rec.Landing.Landed && movedOnKeepReason(rec.Reason)
}

// movedOnSeat reads the kept record at path and the seat's intent record and
// reports whether the seat works another bead than the one that landed, and
// which bead landed. A record an earlier pass removed, one for another keep,
// and a record that cannot be read are no moved-on keep; an error is a read
// that failed, never a keep.
func (h *patrolScanHost) movedOnSeat(rig, name, path string) (movedOn bool, landed string, err error) {
	rec, err := readKeptSandboxSeatRecord(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, "", nil // an earlier pass or the seat's end dropped it
		}
		return false, "", fmt.Errorf("cannot re-read its kept record: %w", err)
	}
	if !movedOnKeep(rec) {
		return false, "", nil
	}
	fields, err := h.seatAgentFields(rig, name)
	if err != nil {
		return false, "", err
	}
	if fields == nil {
		return false, rec.Landing.BeadID, nil
	}
	if branch := strings.TrimSpace(fields.Branch); branch != "" {
		return seatMovedOn(branch, rec.Landing.BeadID), rec.Landing.BeadID, nil
	}
	// A sandbox record that names no branch tells nothing, so the seat stays
	// kept. A sandbox record that is gone (the patrol removes it once the gateway
	// holds no such sandbox) took the seat's branch with it, and the intent
	// record's bead answers instead: a seat whose record holds a bead other than
	// the landed one, as its hook or the bead its last turn ended on, has moved
	// on (gt-42okop).
	if _, ok, err := session.ReadSandboxRecord(h.town(), h.sessionName(rig, name)); err != nil || ok {
		return false, rec.Landing.BeadID, err
	}
	other := strings.TrimSpace(fields.HookBead)
	if other == "" {
		other = strings.TrimSpace(fields.LastSourceIssue)
	}
	return other != "" && rec.Landing.BeadID != "" && other != rec.Landing.BeadID, rec.Landing.BeadID, nil
}

// movedOnAfter reports whether seat sorts after the rig/name cursor in the order
// KeptSandboxSeats returns seats: by rig, then by name. Comparing the joined
// key would disagree with that order when one rig name prefixes another
// ("gastown" and "gastown-2": '-' sorts before '/'), and the search over the
// seats would then start behind the cursor's record (gt-qo9sb5).
func movedOnAfter(seat KeptSandboxSeat, cursor string) bool {
	rig, name, _ := strings.Cut(cursor, "/")
	if seat.Rig != rig {
		return seat.Rig > rig
	}
	return seat.Name > name
}

// dropMovedOnKeptSeats drops the kept record of every seat that has moved on
// to another bead (gt-qrzhot, gt-i72us8). The branch guard keeps a landed seat
// while it works its own polecat branch rather than the branch that landed, and
// a gateway-silent keep holds a landed seat whose gateway did not answer; a seat
// slung to another bead afterwards never lands the kept bead, so its record can
// never be satisfied and would keep raising an attention item for a seat that is
// gone (gt-29kb5p). A record this pass does not drop keeps it: one for another
// reason, one whose landing is unlanded, a seat still on the landed bead (a
// takeover), a record that cannot be read, and a removal that fails. A
// cleanup_status keep on a closed bead whose seat moved on or is gone is
// archived instead, and one whose bead is open or whose lookup or archive fails
// keeps its record (gt-gc08u3).
//
// Every record is judged twice: here, and again inside the seat lock the sling
// and the seat's end take, where the record and the intent record are re-read. A
// seat taken over to the landed bead in between therefore keeps its record.
//
// One tick reads at most the record walk's budget of kept records, so a town
// with many moved-on keeps does not ask the agent store for every seat in one
// tick. The records it does not reach wait for the next tick, and the stop is
// logged with the budget spent (gt-52noj3).
//
// The tick starts at the first record after the one the last tick read, kept as
// Daemon.movedOnCursor, so a record the pass reads and leaves cannot hold the
// first read of every tick: the records behind it are still reached within a
// bounded number of ticks (gt-qo9sb5).
func (h *patrolScanHost) dropMovedOnKeptSeats() {
	seats, _, err := KeptSandboxSeats(h.town())
	if err != nil {
		h.d.logger.Printf("patrol_scan: the kept-seat records cannot be read, so none is dropped: %v", err)
		return
	}
	budget := h.sandboxRecordBudget
	if budget <= 0 {
		budget = sandboxRecordsPerTick
	}
	n := len(seats)
	// The start is the first seat after the last record the previous tick read,
	// wrapping. Searching the key rather than an index keeps the walk rotating
	// when the cursor's record was dropped since.
	start := sort.Search(n, func(i int) bool { return movedOnAfter(seats[i], h.d.movedOnCursor) }) % max(n, 1)
	read := 0
	for i := 0; i < n; i++ {
		seat := seats[(start+i)%n]
		if !movedOnKeepReason(seat.Reason) && !closedBeadKeepReason(seat.Reason) {
			continue
		}
		if read == budget {
			h.d.logger.Printf("patrol_scan: moved-on kept-record pass stopped at its budget of %d reads; the rest wait for the next tick", budget)
			return
		}
		read++
		h.d.movedOnCursor = seat.Rig + "/" + seat.Name
		h.dropMovedOnKeptSeat(seat.Rig, seat.Name, seat.Reason)
	}
}

// dropMovedOnKeptSeat judges one seat's kept record and, when the seat works
// another bead than the one that landed, drops it under the seat lock and
// clears the seat's silent-gateway tally, so a released seat raises no item on
// its own. A cleanup_status keep goes to dropClosedBeadKeptSeat for its own
// judgment. A keep it cannot settle logs once, so a seat whose intent record
// stays unreadable is not re-reported on every tick.
func (h *patrolScanHost) dropMovedOnKeptSeat(rig, name, reason string) {
	if closedBeadKeepReason(reason) {
		h.dropClosedBeadKeptSeat(rig, name)
		return
	}
	key := movedOnLogPrefix + rig + "/" + name
	path, err := keptSandboxSeatPath(h.town(), rig, name)
	if err != nil {
		return // KeptSandboxSeats refused this name, so it has no record to read
	}
	movedOn, _, err := h.movedOnSeat(rig, name, path)
	if err != nil {
		h.keptDropLogOnce(key, fmt.Sprintf("patrol_scan: kept record of %s/%s kept: %v", rig, name, err))
		return
	}
	if !movedOn {
		return
	}
	err = h.withSeatLock(rig, name, func() error {
		movedOn, landed, err := h.movedOnSeat(rig, name, path)
		if err != nil {
			return err
		}
		if !movedOn {
			return nil // gone, another keep, or a takeover: nothing to drop
		}
		if err := h.removeKeptSeatRecord(rig, name); err != nil {
			return fmt.Errorf("its record cannot be removed: %w", err)
		}
		// The seat is released, so its silent-gateway count ends with the
		// record; a tally left behind would raise the seat on its own.
		h.d.clearGatewayTally(rig, name)
		delete(h.d.keptDropLogged, key)
		h.d.logger.Printf("patrol_scan: kept record of %s/%s dropped: the seat works another bead than the landed %s", rig, name, landed)
		return nil
	})
	if err != nil {
		h.keptDropLogOnce(key, fmt.Sprintf("patrol_scan: kept record of %s/%s kept: %v", rig, name, err))
	}
}

// judgeClosedBeadKept reads the kept record at path and judges it as a closed
// bead keep; a record that is gone is no keep (gt-gc08u3).
func (h *patrolScanHost) judgeClosedBeadKept(rig, name, path string) (keptSandboxSeatRecord, bool, string, error) {
	rec, err := readKeptSandboxSeatRecord(path)
	if errors.Is(err, os.ErrNotExist) {
		return rec, false, "", nil
	}
	if err != nil {
		return rec, false, "", err
	}
	drop, evidence, err := h.closedBeadKeep(rig, name, rec)
	return rec, drop, evidence, err
}

// archiveClosedBeadKeep archives the kept record of rig/name kept since
// rec.Since. A partial archive an earlier pass left — the link made and the
// record not removed — already holds the record, so finishing it removes the
// record rather than failing on the archive that is there (gt-gc08u3). resumed
// reports that finish; a failed removal is named with the archive it left.
func (h *patrolScanHost) archiveClosedBeadKeep(remove func(string) error, rig, name, src string, rec keptSandboxSeatRecord) (path string, resumed bool, err error) {
	archived, err := archiveKeptSandboxSeatWith(remove, h.town(), rig, name, rec.Since)
	if err == nil || !errors.Is(err, os.ErrExist) {
		return archived, false, err
	}
	dst := keptSandboxSeatArchivePath(h.town(), rig, name, rec.Since)
	si, serr := os.Stat(src)
	di, derr := os.Stat(dst)
	if serr != nil || derr != nil || !os.SameFile(si, di) {
		return "", false, err
	}
	if rerr := remove(src); rerr != nil {
		return "", false, fmt.Errorf("removing the kept record %s, already archived at %s: %w", src, dst, rerr)
	}
	return dst, true, nil
}

// dropClosedBeadKeptSeat archives the kept record of a cleanup_status keep whose
// bead is closed and whose seat moved on or is gone, so the kept-seat item clears
// (gt-gc08u3). The seat lock judges it again, so a seat taken over in between
// keeps its record. An orphan seat's stale intent record is removed under the
// same lock before the archive (gt-m4h07i).
func (h *patrolScanHost) dropClosedBeadKeptSeat(rig, name string) {
	key := movedOnLogPrefix + rig + "/" + name
	path, err := keptSandboxSeatPath(h.town(), rig, name)
	if err != nil {
		return // KeptSandboxSeats refused this name, so it has no record to read
	}
	_, drop, _, err := h.judgeClosedBeadKept(rig, name, path)
	if err == nil && drop {
		err = h.withSeatLock(rig, name, func() error {
			rec, judged, evidence, err := h.judgeClosedBeadKept(rig, name, path)
			if err != nil || !judged {
				return err
			}
			orphan, err := h.orphanSubmittedSeat(rig, name, rec)
			if err != nil {
				return err
			}
			// The intent record goes first, so a failed archive leaves a seat keptSeatNuked
			// reads as gone and the next pass archives it without the orphan rule (gt-m4h07i).
			removed := ""
			if orphan {
				remove := h.removeSeatIntent
				if remove == nil {
					remove = intent.Remove
				}
				if err := remove(h.town(), supervisor.IntentSeat(h.seat(rig, name))); err != nil {
					return fmt.Errorf("removing its intent record: %w", err)
				}
				removed = "; removed its stale intent record"
			}
			archived, resumed, err := h.archiveClosedBeadKeep(os.Remove, rig, name, path, rec)
			if err != nil {
				return fmt.Errorf("its record cannot be archived: %w", err)
			}
			// The seat is released, so its silent-gateway count ends with the record.
			h.d.clearGatewayTally(rig, name)
			delete(h.d.keptDropLogged, key)
			if resumed {
				h.d.logger.Printf("patrol_scan: kept record of %s/%s archived: %s; completed an interrupted archive at %s%s", rig, name, evidence, archived, removed)
			} else {
				h.d.logger.Printf("patrol_scan: kept record of %s/%s archived: %s; archived to %s%s", rig, name, evidence, archived, removed)
			}
			return nil
		})
	}
	if err != nil {
		h.keptDropLogOnce(key, fmt.Sprintf("patrol_scan: kept record of %s/%s kept: %v", rig, name, err))
	}
}
