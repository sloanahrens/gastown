package daemon

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/patrolscan"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/seatship"
	"github.com/steveyegge/gastown/internal/session"
)

const (
	// sandboxRecordGrace is how old a registry record must be before the reap
	// may judge its sandbox gone. A record is written when a launch's Prepare
	// ends; the grace keeps a sandbox still coming up from being judged.
	sandboxRecordGrace = 5 * time.Minute
	// sandboxRecordsPerTick bounds the records one tick checks.
	sandboxRecordsPerTick = 20
	// gatewayAsksPerTickFactor is how many gateway questions a tick may ask for
	// each record it may check: the existence question and the phase question.
	gatewayAsksPerTickFactor = 2
)

// gatewayAskBudget bounds the gateway questions the record walk and the
// kept-record drop pass ask in one patrol tick. The walk spends from it as it
// asks, at most twice per record it checks (the existence and phase questions).
// A young record's ended-marker question (youngSeatEnded) is outside it: the
// walk asks at most one per record it checks, because a young record it probes
// for the marker counts as checked whether or not that marker is set. The drop
// pass takes what is left: the budget is sized as the walk's most plus a
// reserve, so a busy walk cannot starve the drop pass. A completion
// (completeKeptSeatEnd) is outside it too: it follows a record the walk has just
// removed, so it cannot wait for a later tick, and its seat end asks the
// gateway at most four questions (existence, phase, outbox copy,
// errored-sandbox removal). A tick's gateway questions are therefore at most
// the budget plus four per checked record, plus one ended-marker question per
// young record checked.
type gatewayAskBudget struct {
	left  int
	asked int
}

// newGatewayAskBudget sizes the tick's budget for a walk of at most records
// records, each of which may ask the gateway twice, plus a reserve of half as
// many questions that only the drop pass may spend.
func newGatewayAskBudget(records int) *gatewayAskBudget {
	return &gatewayAskBudget{left: records*gatewayAsksPerTickFactor + max(1, records/2)}
}

// spend counts one question the record walk asks.
func (b *gatewayAskBudget) spend() {
	b.left--
	b.asked++
}

// takeDrop spends one question for the kept-record drop pass, or reports that
// the tick's budget is gone.
func (b *gatewayAskBudget) takeDrop() bool {
	if b.left <= 0 {
		return false
	}
	b.spend()
	return true
}

// patrolScanSandboxRecords removes the registry record of every sandbox the
// gateway no longer has. A sandbox created with --no-keep deletes itself when
// its main process exits, and its record would otherwise keep the pinned seat
// looking occupied. A record is removed only when all hold, and any one that
// cannot be answered leaves it:
//   - it is at least sandboxRecordGrace old, unless a dead sample of its seat
//     lifts the grace (gt-svowzx), or its session is not live and its ended
//     marker is set: a young record that has ended is judged too (gt-6eb78g);
//   - no live session answers to its name (the routed tmux client asks the
//     sandbox itself, so a running sandboxed seat is live). A tmux error is no
//     proof the session is gone, so the gateway's phase decides it: a Stopped
//     sandbox is ended as one (see below), and every other answer, or a gateway
//     that cannot give the phase, keeps the record and logs that the session
//     could not be asked;
//   - the gateway the record names reports no sandbox of that name (an
//     unreachable gateway or any other error is not "gone").
//
// A sandbox the gateway still has is held: its seat ended and its sandbox stays
// up for the hold, with an ended marker in it (gt-yck7hz). Such a record is
// ended here only when no live session answers to its name and the sandbox says
// its marker is set, and then through a deleter, which copies the seat's
// transcripts before it deletes the sandbox. The delete and the record's
// removal run under the seat lock the landing's own end takes, and the record is
// re-read under it, so the landing and this pass cannot both delete one sandbox
// (gt-0vb2fy). A marker that is absent, an exec that fails, a deleter that
// fails, and a town with no deleter linked each keep the record, so a seat still
// starting is never deleted by this path. A finish whose stop deletes the
// sandbox removes the record too, so by then there is no record for this path to
// find.
//
// A held sandbox the gateway reports Stopped is ended on its phase, not its
// marker, and only when its seat's end is recorded with landing facts that prove
// the work landed and its intent record records that work as safe. A Stopped
// sandbox whose work is not proven landed is kept with the reason
// stoppedUnlandedReason (gt-7h38pd), and one whose intent record records an
// unsafe cleanup status is kept with that reason (gt-nb2xnw). A
// gateway that does not answer,
// for the existence question or the phase question, is a retry on the next tick:
// a seat whose end is recorded counts the tick in its kept record, whose reason
// names the time of the last try, and nothing else is recorded for it.
//
// At most sandboxRecordsPerTick records are checked per tick, live ones
// included, and each tick continues after the record the last one ended on, so
// every record is judged within a bounded number of ticks. A young record the
// walk probes for its ended marker counts as checked whether or not the marker
// is set, so at most sandboxRecordsPerTick markers are asked in a tick. The
// walk's existence and phase questions, at most two per checked record, and
// those of the kept-record drop pass come out of one per-tick budget
// (gatewayAskBudget); the ended-marker question is outside that budget and
// bounded by the records checked. Completion questions (completeKeptSeatEnd)
// are outside it too, at most four per removed record.
// A failed removal is logged and the pass goes on.
//
// A seat the end kept is only released once its sandbox is gone, and a pass
// that removes the record has just made that true; no later pass sees the seat
// again, so this one completes it (gt-cz5tdz). See completeKeptSeatEnd.
func (h *patrolScanHost) patrolScanSandboxRecords() {
	budget := h.sandboxRecordBudget
	if budget <= 0 {
		budget = sandboxRecordsPerTick
	}
	h.asks = newGatewayAskBudget(budget)
	names := session.ListSandboxSessions(h.town())
	if len(names) == 0 {
		h.dropKeptSandboxSeatsWithoutRecord()
		return
	}
	now := h.d.clk().Now()
	n := len(names)
	cursor := h.d.sandboxRecordCursor
	start := sort.Search(n, func(i int) bool { return names[i] > cursor }) % n
	checked := 0
	podOOMUnread := 0
	for i := 0; i < n && checked < budget; i++ {
		name := names[(start+i)%n]
		h.d.sandboxRecordCursor = name
		rec, ok, err := session.ReadSandboxRecord(h.town(), name)
		if err != nil || !ok {
			continue
		}
		// A young record is judged only when its seat has ended (gt-6eb78g); it
		// counts as checked once it is asked its marker, whether or not it is set.
		young := recordUnderGrace(now, rec.CreatedAt, h.sandboxDeadSamples(rec))
		if !young {
			checked++
		}
		// A tmux error is no proof the session is gone: the same fail-closed rule
		// the landing path follows (gt-0vb2fy). A Stopped sandbox cannot answer the
		// probe at all, so its gateway phase decides it here, as it does for a held
		// sandbox below; every other answer keeps the record for the next tick
		// (gt-94q4eh).
		live, err := h.sandboxSeatSessionLive(name)
		if err != nil {
			// A probe error may be an OOM-killed pod: read it before the walk
			// decides, while the tick's pod-read allowance is left. The call
			// changes nothing the walk does next: the same records are skipped,
			// ended and kept, whether or not a row is written (gt-nel7b4).
			if h.allowPodOOMRead() {
				h.recordPodOOM(name, rec)
			} else {
				podOOMUnread++
			}
			if young {
				continue // a young record with a probe error is skipped, Stopped or not
			}
			if h.probeErrorStopped(rec) {
				h.endListedSandbox(name, rec, h.endStoppedSandbox)
				continue
			}
			h.d.logger.Printf("patrol_scan: sandbox record %s kept: cannot ask tmux whether the session is live: %v", name, err)
			continue
		}
		if live {
			continue
		}
		if young {
			// Asking the marker counts the record: the question is outside the budget.
			checked++
			if !h.youngSeatEnded(name, rec) {
				continue
			}
		}
		h.asks.spend()
		exists, err := h.sandboxStillExists(rec.Gateway, name)
		if err != nil {
			h.countGatewayTry(rec)
			h.d.logger.Printf("patrol_scan: sandbox record %s kept: cannot ask gateway %q: %v", name, rec.Gateway, err)
			continue
		}
		if exists {
			// A gateway that cannot give the phase is silent for this tick too
			// (gt-7h38pd). A Stopped sandbox cannot answer the ended-marker
			// question, so it is ended on its phase and seat, not its marker.
			h.asks.spend()
			phase, err := h.sandboxPhase(rec.Gateway, name)
			if err != nil {
				h.countGatewayTry(rec)
				h.d.logger.Printf("patrol_scan: sandbox record %s kept: cannot ask gateway %q for its phase: %v", name, rec.Gateway, err)
				continue
			}
			// Both questions were answered, so the gateway is no longer silent.
			h.d.clearGatewayTally(rec.Rig, rec.Polecat)
			end := h.endHeldSandboxCopyingOutbox
			if isStoppedPhase(phase) {
				end = h.endStoppedSandbox
			}
			h.endListedSandbox(name, rec, end)
			continue
		}
		// A nil deleter drops the record and the routed client and leaves the
		// sandbox alone: there is none. The gateway answered that it has no
		// sandbox, so it is no longer silent.
		h.d.clearGatewayTally(rec.Rig, rec.Polecat)
		if err := h.removeRecord(name); err != nil {
			h.d.logger.Printf("patrol_scan: sandbox record %s: removing it failed: %v", name, err)
			continue
		}
		h.d.logger.Printf("patrol_scan: sandbox record %s removed: the gateway has no such sandbox (%s/%s)", name, rec.Rig, rec.Polecat)
		h.completeKeptSeatEnd(rec)
		if rec.Rig == "" || rec.Polecat == "" {
			continue // no seat, no claim
		}
		if _, err := h.ClearStaleHook(rec.Rig, rec.Polecat); err != nil {
			h.d.logger.Printf("patrol_scan: sandbox seat %s/%s: cannot clear its claim after its sandbox was removed: %v", rec.Rig, rec.Polecat, err)
		}
	}
	if podOOMUnread > 0 {
		h.d.logger.Printf("patrol_scan: %d seat pods unread: the record walk's pod read allowance of %d is spent", podOOMUnread, podOOMReadsPerHost)
	}
	h.dropKeptSandboxSeatsWithoutRecord()
}

// endListedSandbox runs the record walk's steps for a sandbox the gateway still
// lists: end decides whether the sandbox goes, and deleteHeldSandbox deletes it
// under the seat lock. A keep is settled with settleGatewayKeep and logged, and a
// record the landing removed first is a quiet return. When the record is dropped,
// the seat's kept end is completed (completeKeptSeatEnd), then its claim is
// released where ClearStaleHook finds it stale (gt-bueyfj). The method itself asks
// the gateway nothing: the caller has already judged the sandbox, by the walk's
// existence and phase questions or, when the session probe errored, by the phase
// question alone, and the end it runs asks its own.
func (h *patrolScanHost) endListedSandbox(name string, rec session.SandboxRecord, end func(caller, name string, rec session.SandboxRecord) string) {
	dropped, why := h.deleteHeldSandbox(name, rec, end)
	if why != "" {
		h.settleGatewayKeep(rec, why)
		h.d.logger.Printf("patrol_scan: sandbox record %s kept: %s (%s/%s)", name, why, rec.Rig, rec.Polecat)
		return
	}
	if !dropped {
		return // the landing removed the record first: nothing left here
	}
	h.completeKeptSeatEnd(rec)
	if rec.Rig == "" || rec.Polecat == "" {
		return // no seat, no claim
	}
	if _, err := h.ClearStaleHook(rec.Rig, rec.Polecat); err != nil {
		h.d.logger.Printf("patrol_scan: sandbox seat %s/%s: cannot clear its claim after its sandbox was deleted: %v", rec.Rig, rec.Polecat, err)
	}
}

// dropKeptSandboxSeatsWithoutRecord settles the gateway-silent kept record of a
// seat whose sandbox record is gone and whose sandbox its own gateway no longer
// has (gt-5lel7f). A keep for another reason is left, and so is a record whose
// seat or gateway cannot be resolved or whose gateway does not answer. Its
// gateway questions come out of the tick's shared budget, and a later tick
// continues where this one stopped.
//
// A record that holds landing facts is released by running the seat end with
// them (completeKeptSeatEnd), which writes the usage record the drop would lose;
// the end clears the kept record, and the drop is logged once it is gone
// (gt-q6qkso). A record with no landing facts has no end to run, so the keep
// stands, logged once, and keeps its bead id for the usage record (gt-u51j2s).
func (h *patrolScanHost) dropKeptSandboxSeatsWithoutRecord() {
	seats, _, err := KeptSandboxSeats(h.town())
	if err != nil {
		h.d.logger.Printf("patrol_scan: the kept-seat records cannot be read, so none is dropped: %v", err)
		return
	}
	cursor := h.d.keptDropCursor
	n := len(seats)
	start := sort.Search(n, func(i int) bool { return seats[i].Rig+"/"+seats[i].Name > cursor }) % max(n, 1)
	h.d.keptDropCursor = ""
	for i := 0; i < n; i++ {
		seat := seats[(start+i)%n]
		if !isGatewayNoAnswerKeep(seat.Reason) {
			continue
		}
		name := h.sessionName(seat.Rig, seat.Name)
		if _, ok, err := h.readSandboxRecord(name); err != nil || ok {
			continue
		}
		key := seat.Rig + "/" + seat.Name
		// No landing facts means no end to run, so nothing is asked of the gateway (gt-u51j2s).
		if kept, ok, err := h.readKeptSeatFor(seat.Rig, seat.Name); err == nil && ok && kept.Landing == nil {
			h.keptDropLogOnce(key, keptDropNoLandingFactsLine(key))
			continue
		}
		info, sandboxed, err := h.openshellSeat(seat.Rig, seat.Name)
		if err != nil {
			h.keptDropLogOnce(key, fmt.Sprintf("patrol_scan: kept record of %s kept: cannot resolve its gateway: %v", key, err))
			continue
		}
		if !sandboxed {
			h.keptDropLogOnce(key, fmt.Sprintf("patrol_scan: kept record of %s kept: its agent is not a sandbox seat, so its gateway is unknown", key))
			continue
		}
		if !h.asks.takeDrop() {
			h.keptDropLogOnce(keptDropBudgetKey, "patrol_scan: kept-record drop pass stopped at the tick's gateway budget; the rest wait for the next tick")
			return
		}
		h.d.keptDropCursor = key
		exists, err := h.sandboxStillExists(info.gateway, name)
		if err != nil {
			h.keptDropLogOnce(key, fmt.Sprintf("patrol_scan: kept record of %s kept: cannot ask gateway %q whether it has its sandbox: %v", key, info.gateway, err))
			continue
		}
		if exists {
			// The keep for the old reason is over, so a later one is logged again.
			delete(h.d.keptDropLogged, key)
			continue
		}
		var endTheSeat bool
		err = h.withSeatLock(seat.Rig, seat.Name, func() error {
			// A sling that wrote the seat's sandbox record since this pass read
			// it owns the seat again, so the walk decides it.
			_, ok, err := h.readSandboxRecord(name)
			if err != nil {
				return fmt.Errorf("its sandbox record cannot be re-read: %w", err)
			}
			if ok {
				return nil
			}
			kept, ok, err := h.readKeptSeatFor(seat.Rig, seat.Name)
			if err != nil {
				return fmt.Errorf("its kept record cannot be read: %w", err)
			}
			if !ok {
				return nil // an earlier pass dropped it
			}
			if kept.Landing != nil {
				endTheSeat = true
				return nil
			}
			// The facts are gone since the pass read the record: still no end to run (gt-u51j2s).
			h.keptDropLogOnce(key, keptDropNoLandingFactsLine(key))
			return nil
		})
		if err != nil {
			h.keptDropLogOnce(key, fmt.Sprintf("patrol_scan: kept record of %s kept: %v", key, err))
			continue
		}
		if !endTheSeat {
			continue
		}
		h.completeKeptSeatEnd(session.SandboxRecord{Session: name, Rig: seat.Rig, Polecat: seat.Name})
		// The end clears the kept record when it lets the seat go; the drop is
		// logged once it is gone.
		if _, ok, err := h.readKeptSeatFor(seat.Rig, seat.Name); err != nil {
			h.keptDropLogOnce(key, fmt.Sprintf("patrol_scan: kept record of %s: cannot re-read it after its seat end: %v", key, err))
		} else if !ok {
			h.d.clearGatewayTally(seat.Rig, seat.Name)
			delete(h.d.keptDropLogged, key)
			h.d.logger.Printf("patrol_scan: kept record of %s dropped: its sandbox record is gone and the gateway has no sandbox", key)
		}
	}
	// The pass ran to its end, so the next backlog is logged again.
	delete(h.d.keptDropLogged, keptDropBudgetKey)
}

// readSandboxRecord reads a seat's sandbox registry record: session.ReadSandboxRecord
// when no seam is set.
func (h *patrolScanHost) readSandboxRecord(name string) (session.SandboxRecord, bool, error) {
	if h.sandboxRecordRead != nil {
		return h.sandboxRecordRead(h.town(), name)
	}
	return session.ReadSandboxRecord(h.town(), name)
}

// keptDropBudgetKey is the keptDropLogged key of the budget-stop line, which is
// not a seat's.
const keptDropBudgetKey = "\x00budget"

// keptDropNoLandingFactsLine is the keep line of a record whose end cannot run (gt-u51j2s).
func keptDropNoLandingFactsLine(key string) string {
	return "patrol_scan: kept record of " + key + " kept: no landing facts, so its end cannot run; the keep stands"
}

// keptDropLogOnce logs a keep once per record until the reason changes, so a
// seat that stays unresolved is not logged again every tick.
func (h *patrolScanHost) keptDropLogOnce(key, msg string) {
	if h.d.keptDropLogged[key] == msg {
		return
	}
	if h.d.keptDropLogged == nil {
		h.d.keptDropLogged = map[string]string{}
	}
	h.d.keptDropLogged[key] = msg
	h.d.logger.Print(msg)
}

// removeKeptSeatRecord removes a seat's kept record: removeKeptSandboxSeat when
// no seam is set.
func (h *patrolScanHost) removeKeptSeatRecord(rig, name string) error {
	if h.removeKeptSeat != nil {
		return h.removeKeptSeat(h.town(), rig, name)
	}
	return removeKeptSandboxSeat(h.town(), rig, name)
}

// completeKeptSeatEnd offers the end of a seat the end kept once the patrol has
// deleted the sandbox that kept it and removed its record (gt-cz5tdz). The end
// runs again through Daemon.sandboxSeatEnder with the landing facts the kept
// record holds, so it measures the sandbox gone and every other guard afresh:
// a seat whose work is unlanded or unpushed stays kept, with that reason
// rewritten into its record, and only a seat every guard lets go is released.
// The patrol never clears the record or releases the seat itself.
//
// A record without landing facts, one that cannot be read, and an end that does
// not complete are each logged with the seat's name, and the pass goes on to the
// next record. An end that does not complete is logged with the reason its kept
// record holds after it: a record the end rewrote, removed or made unreadable is
// read again, never the reason read before it. The gateway questions the end
// asks are outside the walk's record budget (see patrolScanSandboxRecords).
func (h *patrolScanHost) completeKeptSeatEnd(rec session.SandboxRecord) {
	if rec.Rig == "" || rec.Polecat == "" {
		return // a record that names no seat has no kept record to complete
	}
	path, err := keptSandboxSeatPath(h.town(), rec.Rig, rec.Polecat)
	if err != nil {
		h.d.logger.Printf("patrol_scan: sandbox record %s: no kept record of %s/%s can be read: %v", rec.Session, rec.Rig, rec.Polecat, err)
		return
	}
	kept, err := readKeptSandboxSeatRecord(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return // the seat was not kept
	case err != nil:
		h.d.logger.Printf("patrol_scan: sandbox seat end %s/%s: its kept record is unreadable, so its seat end is not completed; the keep stands: %v", rec.Rig, rec.Polecat, err)
		return
	case kept.Landing == nil:
		h.d.logger.Printf("patrol_scan: sandbox seat end %s/%s: its kept record names no landing facts, so its seat end cannot be completed; the keep stands (%s)", rec.Rig, rec.Polecat, kept.Reason)
		return
	}
	if !h.d.sandboxSeatEnder()(rec.Rig, rec.Polecat, *kept.Landing) {
		// The re-run rewrites the kept record with the reason it decided on now
		// (recordKeptSeat), so the reason read before it is stale: read the
		// record again, and a record the re-run removed or left unreadable is
		// named instead of printing a reason it no longer holds.
		kept, err = readKeptSandboxSeatRecord(path)
		switch {
		case errors.Is(err, os.ErrNotExist):
			h.d.logger.Printf("patrol_scan: sandbox seat end %s/%s: its seat end did not complete after its sandbox was deleted; its keep is gone (its kept record is not there)", rec.Rig, rec.Polecat)
		case err != nil:
			h.d.logger.Printf("patrol_scan: sandbox seat end %s/%s: its seat end did not complete after its sandbox was deleted, and its kept record cannot be read: %v", rec.Rig, rec.Polecat, err)
		default:
			h.d.logger.Printf("patrol_scan: sandbox seat end %s/%s: its seat end did not complete after its sandbox was deleted; the keep stands (%s)", rec.Rig, rec.Polecat, kept.Reason)
		}
	}
}

// sandboxSeatSessionLive asks tmux whether a session answers to the sandbox's
// name. The routed tmux client asks the sandbox itself, so a running sandboxed
// seat answers live, and a set ended marker alone does not prove that session
// has ended. It returns the tmux error rather than a verdict: a caller decides
// what an unknown answer means (gt-0vb2fy).
func (h *patrolScanHost) sandboxSeatSessionLive(name string) (bool, error) {
	return h.d.tmux.HasSession(name)
}

// deleteHeldSandbox deletes a held sandbox the patrol's pass found, under the
// seat lock the landing's own end takes, so a landing that removed the record
// first is seen and neither path deletes the sandbox twice (gt-0vb2fy). It
// re-reads the record under the lock. It reports whether the record is gone
// (true: the patrol completes the seat's end) and, when the sandbox is kept,
// why. A record removed between the pass's read and this lock is a quiet skip:
// not kept, and no deleter is called. end decides whether the sandbox goes:
// endHeldSandbox for a running sandbox, endStoppedSandbox for a Stopped one.
func (h *patrolScanHost) deleteHeldSandbox(name string, rec session.SandboxRecord, end func(caller, name string, rec session.SandboxRecord) string) (dropped bool, why string) {
	if err := polecat.CheckSandboxSeatNames(rec.Rig, rec.Polecat); err != nil {
		return false, err.Error()
	}
	err := h.withSeatLock(rec.Rig, rec.Polecat, func() error {
		current, ok, err := session.ReadSandboxRecord(h.town(), name)
		if err != nil {
			why = "cannot re-read its sandbox record under its seat lock: " + err.Error()
			return nil
		}
		if !ok {
			return nil // the landing removed it first: nothing to delete here
		}
		if why = end("patrol_scan", name, current); why != "" {
			return nil
		}
		if err := h.removeRecord(name); err != nil {
			why = "its sandbox is deleted but its record could not be removed: " + err.Error()
			return nil
		}
		dropped = true
		return nil
	})
	if err != nil {
		return false, "its seat lock could not be taken: " + err.Error()
	}
	return dropped, why
}

// withSeatLock runs fn under the seat lock of rig/name: the sandboxSeatLock seam
// when set, else polecat.WithSandboxSeatLock. A lock that is not free in time is
// an error, and fn does not run.
func (h *patrolScanHost) withSeatLock(rig, name string, fn func() error) error {
	lock := h.sandboxSeatLock
	if lock == nil {
		lock = polecat.WithSandboxSeatLock
	}
	return lock(filepath.Join(h.town(), rig), name, fn)
}

// endHeldSandboxCopyingOutbox is the patrol pass's end of a held sandbox: it
// copies the seat's outbox to the host first (gt-qem69c). The landing's own end
// copies the outbox before it gets here, so it calls endHeldSandbox, which does
// not.
func (h *patrolScanHost) endHeldSandboxCopyingOutbox(caller, name string, rec session.SandboxRecord) string {
	return h.endHeldSandboxWith(caller, name, rec, true, "")
}

func (h *patrolScanHost) endHeldSandbox(caller, name string, rec session.SandboxRecord) string {
	return h.endHeldSandboxWith(caller, name, rec, false, "")
}

// endHeldSandboxWith ends a held sandbox the gateway still has, whose seat has
// ended: the sandbox answers whether its ended marker is set, and when it is,
// the outbox is copied first when copyOutbox is set, then the record deleter
// copies the seat's transcripts and deletes the sandbox and its seat token. It returns the reason the sandbox and its record are kept, or
// "" when the sandbox is deleted. Every answer short of a set marker, every
// failure, and a binary with no deleter linked keep the sandbox and its record,
// so a seat still starting or crashed is never deleted here. With copyOutbox,
// the patrol's own path, a seat whose intent record still hooks a bead copies
// its outbox and applies it. Once the apply succeeds, the submitted-seat end
// deletes the sandbox and its record when the hooked bead wears
// gt:ready-to-land (gt-6lzzae), keeping the seat's hook for the landing. A
// failed copy or apply, an end that keeps, and an unreadable record keep both
// (gt-oxahwh). A hook naming rejectedBead, the bead a rejected landing left the
// seat on, is ended as one with no hook (gt-hcccy1); an empty rejectedBead keeps
// a hook no landing rejected (gt-dd66pj). caller labels the delete it logs,
// since both the record pass and the landing's end call it.
// A seat that stopped on an escalation keeps its sandbox for the resume (gt-kf9bfo),
// unless the bead it ended on is closed, open, or assigned to another seat
// (gt-87c7k2, gt-a73e6v).
func (h *patrolScanHost) endHeldSandboxWith(caller, name string, rec session.SandboxRecord, copyOutbox bool, rejectedBead string) string {
	ended, err := h.sandboxEndedMarkerSet(rec.Gateway, name)
	if err != nil {
		return "cannot ask its sandbox for its ended marker: " + err.Error()
	}
	if !ended {
		return "its ended marker is not set"
	}
	deleter := h.recordDeleter()
	if deleter == nil {
		// Dropping the record without a deleter would leave the sandbox behind
		// with nothing left to name it, so it is kept for the operator.
		return "no sandbox deleter is linked, so its ended sandbox cannot be deleted"
	}
	// A files-mode seat's result lives only in its outbox, which the deleter
	// does not copy, so the patrol copies it first from the record it holds, with
	// no second read of the record; a copy that fails keeps the sandbox with the
	// copy's reason (gt-qem69c). A record that names no seat has no outbox to read.
	if copyOutbox && rec.Rig != "" && rec.Polecat != "" {
		// A seat that still hooks a bead may hold work nothing saved: the overrun
		// stop that left it hooked could not push it, so the patrol keeps the
		// seat's sandbox and record as the landing's own end does (gt-oxahwh). An
		// intent record that cannot be read keeps them too: the hook is unknown,
		// never clear. The read comes before the outbox copy and the delete.
		fields, err := h.seatAgentFields(rec.Rig, rec.Polecat)
		if err != nil {
			return err.Error()
		}
		// A rejection's end can be lost at a restart (gt-dd66pj): ask the hook bead.
		if fields != nil && rejectedBead == "" {
			rejected, keep := h.hookWasRejected(fields.HookBead)
			if keep != "" {
				return keep
			}
			if rejected {
				rejectedBead = fields.HookBead
			}
		}
		// A stopped-on-escalation seat keeps its sandbox for the resume (gt-kf9bfo).
		// An ESCALATED turn end stores its bead in last_work_bead, not
		// work_bead, and a bead the seat no longer holds is not kept: closed,
		// open, or assigned to another seat (gt-87c7k2, gt-a73e6v).
		if fields != nil && rejectedBead == "" {
			asked := fields.HookBead
			if asked == "" {
				asked = fields.LastSourceIssue
			}
			verdict, keep := h.seatEscalationVerdict(rec.Rig, rec.Polecat, asked)
			if keep == "" {
				keep = sandboxEscalationKeep(verdict, asked)
			}
			if keep != "" && !h.escalationBeadReleased(asked, rec.Rig+"/polecats/"+rec.Polecat) {
				return keep
			}
		}
		if fields != nil && rejectedSeatHookKeeps(fields.HookBead, rejectedBead) {
			// A seat that ended after a good gt done still hooks its bead until it
			// lands, and a file-mode seat's submission reaches the bead only by this
			// apply: without it the bead never gets its ready-to-land label and the
			// scan restarts the seat as dead (gt-soi3ie, gt-jzn2z4). The caller
			// holds the seat lock (endHeldSandbox), as the landing's end does. Once
			// the apply succeeds, the submitted-seat end deletes the sandbox and its
			// record at submission and the hook stays (gt-6lzzae); a failed copy or
			// apply, and an end that keeps, keep both (gt-1r2ey0). A rejection's end
			// holds the rejected run's sandbox, whose outbox belongs to the rejected
			// bead, not to the bead this seat now hooks, so only the patrol's own
			// end (no rejected bead) applies it (gt-bjyfgz).
			if rejectedBead == "" {
				outboxSeat := rec.Rig + "/" + rec.Polecat
				if reason := h.applyEndedSeatOutbox(rec, fields.HookBead); reason != "" {
					h.d.logger.Printf("patrol_scan: sandbox record %s: its ended seat's outbox is not applied: %s", name, reason)
					// The no-bead refusal is not an apply failure, so it records nothing (gt-79rmji).
					if reason != endedSeatOutboxNoBeadReason {
						h.d.noteOutboxApplyFailed(rec.Rig, outboxSeat, fields.HookBead, reason)
					}
				} else {
					// A successful apply clears the failure; a deleted record does not, as the result is still owed (gt-79rmji).
					h.d.clearOutboxApplyFailed(outboxSeat)
					if keep := h.submittedSeatEnd(rec, fields.HookBead, h.submittedSeatDeleter()); keep != "" {
						// The submitted seat's sandbox goes before its landing (gt-6lzzae).
						h.d.logger.Printf("patrol_scan: sandbox record %s: its submitted seat's end keeps the sandbox: %s", name, keep)
					} else {
						return ""
					}
				}
			}
			return "hook_bead=" + fields.HookBead + " is still set"
		}
		if reason := h.copySeatOutboxFor(rec); reason != "" {
			return reason
		}
	}
	if err := deleter(h.town(), rec); err != nil {
		return "its ended sandbox could not be deleted: " + err.Error()
	}
	h.d.logger.Printf("%s: sandbox record %s deleted: its seat ended and the sandbox's ended marker is set; its outbox and transcripts are copied before the delete, and a failed transcript copy is warned (%s/%s)", caller, name, rec.Rig, rec.Polecat)
	return ""
}

// sandboxEscalationKeep says whether an ended sandbox is kept for the resume of
// a seat that stopped on an escalation (gt-kf9bfo), from a verdict the caller
// read with patrolscan.SeatEscalationHold: an open, or closed but not yet
// resumed, escalation keeps it, and a resumed, released or unnamed seat answers
// "". It reads nothing.
func sandboxEscalationKeep(v patrolscan.SeatEscalation, hookBead string) string {
	if hookBead == "" {
		return ""
	}
	switch v.Verdict {
	case patrolscan.EscalationPending:
		return "its seat stopped on an escalation (" + v.ID + ") that is still open; its sandbox is kept for the resume"
	case patrolscan.EscalationResolved:
		return "its seat stopped on an escalation (" + v.ID + ") that is closed; its sandbox is kept until the seat resumes"
	}
	return ""
}

// escalationBeadReleased reports whether the bead an escalated seat stopped on
// no longer belongs to that seat: it reads with a terminal status, it is open,
// or it names another assignee (gt-87c7k2, gt-a73e6v). A missing bead, a nil
// issue and a failed read all answer false, so the sandbox is kept.
func (h *patrolScanHost) escalationBeadReleased(bead, seat string) bool {
	issue, err := h.recoveryBeads().Show(bead)
	if err != nil || issue == nil {
		return false
	}
	status := beads.IssueStatus(strings.TrimSpace(issue.Status))
	if status.IsTerminal() || status == beads.StatusOpen {
		return true
	}
	return strings.TrimSpace(issue.Assignee) != seat
}

// seatEscalationVerdict reads an ended seat's escalation verdict, or a keep naming
// the failed read; an empty hookBead reads nothing (gt-08u2ka).
func (h *patrolScanHost) seatEscalationVerdict(rig, polecat, hookBead string) (v patrolscan.SeatEscalation, keep string) {
	if hookBead == "" {
		return patrolscan.SeatEscalation{}, ""
	}
	rec, err := h.AgentRecord(rig, polecat)
	if err != nil {
		return patrolscan.SeatEscalation{}, "cannot read its agent record: " + err.Error()
	}
	readRaised := h.readEscalations
	if readRaised == nil {
		readRaised = h.PolecatEscalations
	}
	v, err = patrolscan.SeatEscalationHold(rec, rig, polecat, hookBead, func() ([]patrolscan.Escalation, error) {
		return readRaised(rig)
	})
	if err != nil {
		return patrolscan.SeatEscalation{}, "cannot read its escalations: " + err.Error()
	}
	return v, ""
}

// endStoppedSandbox ends a held sandbox the gateway reports Stopped, with no
// ended-marker read: a Stopped sandbox cannot answer that question, so the
// marker never decides it. The sandbox is deleted through the record deleter
// only when the seat's end is recorded with landing facts, the landing record
// proves the work landed, the seat still holds that landed bead and branch
// (staleStoppedKeep), and the seat's intent record records its work as safe
// (stoppedCleanupKeep). The transcripts may not be copied out of a stopped
// sandbox, so the delete is warned, naming the seat, and goes on. A seat whose
// work is not proven landed stays, kept with stoppedUnlandedReason. The intent
// record's ended state is deliberately not an alternative: only a kept record with
// landing facts, bound to the seat's current bead and branch, authorizes the
// delete. It returns the reason the sandbox is kept, or "" when it was deleted
// (gt-7h38pd, gt-nb2xnw).
// A Stopped sandbox cannot answer an exec, so its outbox cannot be copied out
// either: the delete below goes on without it, warned like the transcripts.
func (h *patrolScanHost) endStoppedSandbox(caller, name string, rec session.SandboxRecord) string {
	if rec.Rig == "" || rec.Polecat == "" {
		return "its record names no seat, so its seat's end cannot be read"
	}
	seat := rec.Rig + "/" + rec.Polecat
	kept, ok, err := h.readKeptSeatFor(rec.Rig, rec.Polecat)
	switch {
	case err != nil:
		return "its kept record cannot be read: " + err.Error()
	case !ok:
		return "its seat's end is not recorded"
	case kept.Landing == nil:
		return "its kept record names no landing facts"
	case !kept.Landing.Landed:
		h.recordKeptSeat(rec.Rig, rec.Polecat, *kept.Landing, stoppedUnlandedReason)
		return stoppedUnlandedReason
	}
	if stale := h.staleStoppedKeep(rec.Rig, rec.Polecat, *kept.Landing); stale != "" {
		return stale
	}
	if unsafe := h.stoppedCleanupKeep(rec.Rig, rec.Polecat, *kept.Landing); unsafe != "" {
		return unsafe
	}
	deleter := h.recordDeleter()
	if deleter == nil {
		return "no sandbox deleter is linked, so its stopped sandbox cannot be deleted"
	}
	h.d.logger.Printf("%s: warning: sandbox record %s is Stopped, so its transcripts may not be copied out before the delete (%s)", caller, name, seat)
	if err := deleter(h.town(), rec); err != nil {
		return "its stopped sandbox could not be deleted: " + err.Error()
	}
	h.d.logger.Printf("%s: sandbox record %s deleted: it is Stopped and its seat's work landed (%s)", caller, name, seat)
	return ""
}

// staleStoppedKeep checks that a seat's landing facts still describe the seat
// before a Stopped sandbox is deleted on them. The landing proved the bead and
// branch it names, and a seat slung again since then holds another bead or
// branch: its hook names a different bead, or its branch is not the landed one.
// A seat whose hook is clear and whose branch is the landed one passes, which is
// what gt done leaves after a landing. A mismatch keeps the sandbox, records the
// keep with sandboxKeptRecordStaleReason, and returns it. A seat whose intent
// record cannot be read is kept with the read's error and nothing recorded. It
// returns "" when the facts describe the seat (gt-7h38pd).
//
// A same-bead sling with the same branch name is not told apart here: the intent
// record carries no sling time, and the sling helper the landing path uses
// (land.SlungAtIn) answers per bead, not per seat.
func (h *patrolScanHost) staleStoppedKeep(rig, name string, landing sandboxSeatLanding) string {
	fields, err := h.seatAgentFields(rig, name)
	switch {
	case err != nil:
		return err.Error()
	case fields == nil:
		return "its seat record is silent"
	}
	hook := strings.TrimSpace(fields.HookBead)
	branch := strings.TrimSpace(fields.Branch)
	landedBranch := strings.TrimSpace(landing.Branch)
	if (hook == "" || hook == landing.BeadID) && landedBranch != "" && branch == landedBranch {
		return ""
	}
	reason := fmt.Sprintf(sandboxKeptRecordStaleReason,
		orMissingText(landing.BeadID), orMissingText(landedBranch), orMissingText(hook), orMissingText(branch))
	h.recordKeptSeat(rig, name, landing, reason)
	return reason
}

// stoppedCleanupKeep checks that the seat's intent record records its work as
// safe before a Stopped sandbox is deleted on its landing facts. The landing
// proves the bead the seat's record names landed, but a seat whose branch landed
// from another branch, with its own commits unpushed, leaves work only the
// sandbox volume holds: a cleanup_status polecat.CleanupStatus.IsSafe does not
// accept keeps the sandbox and its record, with a reason naming the
// value, so gt-nb2xnw cannot lose that work. An intent record that cannot be
// read or is silent keeps the sandbox with the read's reason and records
// nothing, as staleStoppedKeep does. It returns "" when the record records safe
// work (gt-nb2xnw).
func (h *patrolScanHost) stoppedCleanupKeep(rig, name string, landing sandboxSeatLanding) string {
	fields, err := h.seatAgentFields(rig, name)
	switch {
	case err != nil:
		return err.Error()
	case fields == nil:
		return "its seat record is silent"
	}
	if status := polecat.CleanupStatus(fields.CleanupStatus); !status.IsSafe() {
		reason := stoppedUnsafeCleanupReason(status)
		h.recordKeptSeat(rig, name, landing, reason)
		return reason
	}
	return ""
}

// stoppedUnsafeCleanupReason is the keep reason of a Stopped sandbox whose seat's
// intent record records a cleanup status that IsSafe does not accept, the same
// text the landing's end gives the keep. A status nothing recorded renders
// <missing> (gt-nb2xnw).
func stoppedUnsafeCleanupReason(status polecat.CleanupStatus) string {
	return "cleanup_status=" + orMissing(status) + ": unpushed or unrecorded work keeps the seat"
}

// submittedSeatDeleter is the deleter a submitted seat's sandbox is deleted
// through: the seam when set, else session.SandboxDeleterStoppingOnCopyFailure,
// or nil when the binary linked no deleter.
func (h *patrolScanHost) submittedSeatDeleter() func(townRoot string, rec session.SandboxRecord) error {
	if h.sandboxSubmittedDeleter != nil {
		return h.sandboxSubmittedDeleter
	}
	if h.noSandboxDeleterLinked {
		return nil
	}
	return session.SandboxDeleterStoppingOnCopyFailure
}

// recordDeleter is the record deleter a held sandbox is deleted through: the
// seam when one is set, else session.SandboxDeleter. It is nil when the binary
// linked no deleter and the unit tier has said so.
func (h *patrolScanHost) recordDeleter() func(townRoot string, rec session.SandboxRecord) error {
	if h.sandboxDeleter != nil {
		return h.sandboxDeleter
	}
	if h.noSandboxDeleterLinked {
		return nil
	}
	return session.SandboxDeleter
}

// sandboxPhase asks the gateway for the phase of the sandbox called name: the
// sandboxStatus seam when set, else session.GatewaySandboxPhase. A gateway that
// cannot answer is an error, never a phase.
func (h *patrolScanHost) sandboxPhase(gateway, name string) (string, error) {
	status := h.sandboxStatus
	if status == nil {
		status = session.GatewaySandboxPhase
	}
	st, err := status(gateway, name)
	if err != nil {
		return "", err
	}
	return st.Phase, nil
}

// sandboxEndedMarkerSet asks the sandbox called name on gateway whether its
// ended marker is set: session.SandboxEndedMarkerPresent when no seam is set.
func (h *patrolScanHost) sandboxEndedMarkerSet(gateway, name string) (bool, error) {
	if h.sandboxEndedMarker != nil {
		return h.sandboxEndedMarker(gateway, name)
	}
	return session.SandboxEndedMarkerPresent(gateway, name)
}

// removeRecord drops a sandbox's registry record and routed client.
func (h *patrolScanHost) removeRecord(name string) error {
	if h.removeSandboxRecord != nil {
		return h.removeSandboxRecord(h.town(), name)
	}
	return session.CleanupSandboxWith(nil, h.town(), name)
}

// seatEndRecord reads the newest SEAT-END comment the seat shipped on its bead,
// found false when the bead carries none. A bead whose comments cannot be read
// is returned, never read as a seat with no record: the caller runs the pull.
// A landing that names no bead has no record to read.
func (h *patrolScanHost) seatEndRecord(rig, name, bead string) (seatship.Payload, bool, error) {
	if bead == "" {
		return seatship.Payload{}, false, nil
	}
	return readSeatEndRecord(h.recoveryBeads(), rig, name, bead)
}
