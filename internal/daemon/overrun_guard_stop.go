package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/agentpause"
	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/estop"
	"github.com/steveyegge/gastown/internal/events"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/polecat/spans"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/supervisor"
)

const (
	// overrunActor signs the pause marker and the hand-back comment.
	overrunActor = "overrun_guard"
	// overrunPauseReason is the pause marker's reason.
	overrunPauseReason = "overrun (20 minute rule)"
	// overrunHandBackTimeout bounds the bd writes of one hand-back.
	overrunHandBackTimeout = 2 * time.Minute
)

// overrunStop is the 20-minute stop for one seat, in a fixed order, each step
// running only after the one before it has succeeded:
//
//  1. pause the seat, so patrol_scan does not restart it;
//  2. stop its session (a failed stop clears the pause again and does nothing
//     else: a live seat must not stay parked), then
//     remove its sandbox, pushing the commits first: a refused push keeps the
//     sandbox and holds the stop with the seat still paused, the next tick
//     trying again; a sandbox record that does not parse keeps the sandbox and
//     the stop goes on to hand the bead back with a note, the seat left paused
//     (step 6 is skipped);
//  3. checkpoint the worktree;
//  4. push the kept branch to origin; a failed push is retried every tick,
//     and the hand-back waits for it, so its comment never names a branch that
//     exists only in the worktree (see below for when the push is given up);
//  5. end the bead's run (events.TypeOverrunStop) and hand the bead back
//     (status open, assignee cleared, needs-split) so the roster no longer
//     counts the seat; a bead found closed or re-slung to another polecat is
//     left alone. The bead is read once more here, and the run's end is
//     recorded only while it is still this seat's, so the record cannot end a
//     run another polecat has since taken. The end is stamped with the session
//     stop's time and saved, so a stop retried on later ticks (a hand-back that
//     keeps failing) records it once, at the same time, instead of writing a
//     later end every tick that could creep past the dispatch it ends; the
//     dispatch after the hand-back is then a new run the guard polices afresh,
//     and a failed record fails the step, so the hand-back waits for it. When
//     the kept branch's head was already
//     origin's head for it before step 4's push, the checkpoint committed
//     nothing (so the worktree was clean: a commit would have moved the head),
//     and the seat committed that head after the sling began (a seat resumed
//     onto a branch already on origin produced none of it), the finished work
//     is on origin and the label is rework, not needs-split: the comment names
//     the commit and tells the next polecat to reuse the branch and run
//     gt done. A branch holding nothing beyond the rig's target is handed back
//     with needs-overseer, held for the overseer rather than slung again. Every
//     other stop (a checkpoint that committed or gave up, a push that gave up,
//     no branch on origin, an older or undated head) keeps needs-split.
//     The molecule the bead carried is ended with the hand-back
//     (handBackEndingMolecule), so the run leaves none open. The attention
//     item for the stop is derived from that hand-back
//     (collectOverrunStopped);
//  6. release the seat: record the cleanup status, then retire the seat — end
//     the pause and stop its record in the one write — so the polecat name and
//     its worktree can take new work and nothing reads the sessionless seat as
//     a running seat whose session died. No agent bead is written: giving back
//     the claim on the intent record is what frees the seat.
//     The kept branch is safe without the park: it is on origin and the bead's
//     comment names it. When the push is confirmed — origin, read back with
//     ls-remote, holds the worktree's HEAD or a history carrying every patch of
//     it, and the worktree holds nothing uncommitted — the release also resets
//     the worktree to origin's default branch, detached, and drops the local
//     branch (resetWorktree) when origin holds its commits, so that once another
//     seat lands the branch the retired seat does not read as unpushed work. A
//     readback that does not confirm leaves the worktree as it is. The claim on
//     the handed-back bead is given back after the retire ends the hold, and a
//     failed clear is reported like a failed reset.
//
// Between steps 1 and 2 the save step (overrunSaveWork, 1b) commits the seat's
// uncommitted work as one WIP commit named for the bead and pushes the kept
// branch, once per stop, before the session stops and before the sandbox is
// removed; a head origin refuses as diverged goes to a rescue branch instead.
// A refused save holds the stop with the seat paused, and the next
// tick saves again; after overrunSaveMaxAttempts consecutive refusals the stop
// gives up on the save: the sandbox is kept, the bead is handed back with the
// refusal named, and the seat stays parked. An unresolvable worktree is a
// refused save. Before the sandbox is removed (step 2a) the worktree is read
// again: one dirty since the save is saved once more, a refused re-save counts
// toward the same cap, and a worktree that cannot be read counts there too: at
// the cap the seat is parked with the late check named in the note. Whether that
// check runs is decided by overrunSandboxRecordState.
//
// submittedNow is read before step 1 and before step 4: a seat that has
// submitted (gt done running, or gt:ready-to-land) is not stopped, and a bead
// that gained gt:ready-to-land mid-stop is not handed back. An active e-stop
// (town or rig) is read before step 1 too: a stop that has not begun waits for
// it to lift and parks nothing, since the supervisor would refuse the kill.
//
// A refused checkpoint fails step 3 and is retried once per tick. After
// overrunCheckpointMaxAttempts failures the stop gives up on it: steps 4 and 5
// run (the push keeps what was committed), the comment carrying a note that the
// worktree may hold uncommitted work, and step 6 is skipped, so the seat stays
// paused (and the worktree unreused) until an operator looks. The push has the
// same shape: after overrunPushMaxAttempts failures, or at once when origin
// rejects the unforced push as non-fast-forward and the tip adds work origin
// lacks, the stop gives up on it, and the comment's note says the branch
// exists only in the worktree, names the path and says why the push failed;
// step 6 is skipped. A non-fast-forward refusal whose tip adds nothing origin
// lacks counts as a completed push, so step 6 releases the seat. The
// hand-back's needs-split label raises the attention item; a rework hand-back
// raises none. A resumed stop first checks the pause is still down, before it
// stops the session and again before step 3, where it also checks that no
// session runs on the seat; if not, the seat was taken back and the stop ends
// without a hand-back. Every stop looks again just before step 6, because the
// push and hand-back can outlast an operator resume and a new sling: a seat
// taken back by then keeps the bead handed back, and the release is left to its
// new holder.
//
// A stop the guard began for a reason of its own (seat.StopReason, the mid-run
// tripwire) hands that reason back as its first note sentence, saved with the
// stop so a tick that resumes it repeats the same reason; the needs-split
// attention item names it in place of the 20 minute wording. A stop with no
// reason writes both as they always were.
//
// Progress is saved after each step, so a step that fails is logged and
// retried from the failed step on the next tick, never from the top and never
// skipping ahead. StoppedAt is written last, and the run the stop ended is not
// stopped again: the guard's skip reads that run's recorded end
// (overrunState.stoppedInsideRun). It deletes a local branch only after origin
// is read back holding that exact commit, never removes a worktree and never
// nukes a seat.
func (d *Daemon) overrunStop(s overrunSeams, seat overrunSeat, st overrunState, elapsed time.Duration) {
	who := seat.Rig + "/" + seat.Polecat
	now := s.now()
	save := func() bool {
		if err := writeOverrunState(d.config.TownRoot, st); err != nil {
			d.logger.Printf("overrun_guard: WARNING: %s: cannot save stop progress for %s: %v", who, st.Bead, err)
			return false
		}
		return true
	}

	// A stop that already finished belongs to an earlier sling (the caller
	// checked): start this one clean, keeping what the nudge remembers.
	if !st.StoppedAt.IsZero() {
		st = overrunState{Bead: st.Bead, NudgedAt: st.NudgedAt}
	}
	if st.StopBeganAt.IsZero() {
		st.Rig, st.Polecat, st.Branch, st.Elapsed = seat.Rig, seat.Polecat, seat.Branch, elapsed
		// Saved with the stop's first step, so a stop resumed on a later tick
		// still dates the run its rework decision belongs to.
		st.SlingAt = seat.SlingAt
		// A stop that begins takes the seat's reason, and one that began on an
		// earlier tick keeps the saved one: a paused seat is off the seat list,
		// so the tick that resumes the stop reads none from it.
		st.StopReason = seat.StopReason
	}
	// A stop resumed from any saved progress may find the seat taken back, so
	// StopBeganAt decides, not SessionStoppedAt: a failed clearPause or save
	// leaves the stop begun with the session not yet recorded as stopped.
	resumed := !st.StopBeganAt.IsZero()
	branch := st.Branch
	if branch == "" {
		branch = "(unknown)"
	}
	elapsed = st.Elapsed

	// 1. Pause. The seat list is older than this call, so look again first: a
	// seat that has begun gt done since is not stopped.
	if st.StopBeganAt.IsZero() {
		// The e-stop is read before the park. The supervisor refuses the kill
		// under an e-stop, and the refusal clears the park, so parking first
		// would park and un-park the seat on every tick the e-stop is up.
		// Nothing is saved here, so the first tick after the
		// e-stop lifts starts the stop from the top.
		if on, err := estop.ActiveFor(d.config.TownRoot, seat.Rig); err != nil || on {
			if err != nil {
				d.logger.Printf("overrun_guard: stop %s on %s waits: cannot read the e-stop: %v", who, st.Bead, err)
			} else {
				d.logger.Printf("overrun_guard: stop %s on %s waits: e-stop active", who, st.Bead)
			}
			return
		}
		if s.submittedNow != nil && s.submittedNow(seat) {
			d.logger.Printf("overrun_guard: %s on %s submitted before the stop; leaving it", who, st.Bead)
			return
		}
		if err := s.pause(seat); err != nil {
			d.logger.Printf("overrun_guard: stop %s on %s: pause failed: %v", who, st.Bead, err)
			return
		}
		st.StopBeganAt = now
		if !save() {
			// A pause nobody remembers is a parked seat nobody will stop.
			if err := s.clearPause(seat); err != nil {
				d.logger.Printf("overrun_guard: WARNING: %s: pause marker not cleared: %v", who, err)
			}
			return
		}
	}

	// 2. Stop the session. A resumed stop looks first: an operator may have
	// lifted the pause and started a new session, which stopSession would kill.
	if st.SessionStoppedAt.IsZero() {
		if resumed && s.stopLapsed != nil {
			why, err := s.stopLapsed(seat, false)
			if err != nil {
				d.logger.Printf("overrun_guard: stop %s on %s: cannot re-check the seat: %v", who, st.Bead, err)
				return
			}
			if why != "" {
				d.logger.Printf("overrun_guard: %s on %s: %s; abandoning the stop, session left running", who, st.Bead, why)
				// A save that fails is only warned of: the next tick reads the
				// same seat and abandons again, and stops nothing meanwhile.
				st.StoppedAt = now
				save()
				return
			}
		}
		// 1b. Save the seat's work before the session stops and the sandbox
		// goes (overrunSaveWork): uncommitted edits become one WIP commit and
		// the kept branch is pushed, or its head is rescued to a sha-suffixed
		// branch when origin holds a different history for it. It runs after the
		// re-check above, so a seat taken back is never committed. A refusal
		// holds the stop with the seat paused and the session running, and the
		// next tick saves again, up to overrunSaveMaxAttempts refusals; the cap
		// then parks the seat, and the stop goes on with the sandbox kept and
		// the reason in the note. A hook's refusal (overrunHookRefused) parks at once.
		if st.SavedAt.IsZero() && s.saveWork != nil {
			saveSeat := seat
			saveSeat.Bead, saveSeat.Branch, saveSeat.SlingAt = st.Bead, st.Branch, st.SlingAt
			saved, err := s.saveWork(saveSeat)
			if err != nil {
				st.SaveFailures++
				st.SaveFailure, st.SaveFailedLate = pushFailureReason(err), false
				st.SaveStage = overrunFailedStage(err)
				if st.SaveFailures < overrunSaveMaxAttempts && !overrunHookRefused(err) {
					d.logger.Printf("overrun_guard: stop %s on %s: work not saved, retrying next tick (%d of %d): %v",
						who, st.Bead, st.SaveFailures, overrunSaveMaxAttempts, err)
					save()
					return
				}
				st.SavedAt, st.SaveGaveUp = now, true
				d.logger.Printf("overrun_guard: stop %s on %s: work not saved after %d attempts, sandbox kept: %v",
					who, st.Bead, st.SaveFailures, err)
			} else {
				st.SavedAt = now
				st.SaveFailure, st.SaveFailures, st.SaveFailedLate, st.SaveStage = "", 0, false, ""
				st.SavedHead, st.SaveCommitted, st.SaveRescue = saved.Head, saved.Committed, saved.Rescue
			}
			if !save() {
				return
			}
		}
		if err := s.stopSession(seat); err != nil {
			// A refusal is the brakes (an e-stop, or a hold this stop did not
			// write), logged with the supervisor's own text; anything else is
			// a stop that could not run. Both clear the pause: a live seat
			// must not stay parked, and the next tick starts the stop over.
			if errors.Is(err, supervisor.ErrRefused) {
				d.logRefusal(fmt.Sprintf("overrun_guard: stop %s on %s refused", who, st.Bead), err)
			} else {
				d.logger.Printf("overrun_guard: stop %s on %s: session stop failed: %v", who, st.Bead, err)
			}
			if cerr := s.clearPause(seat); cerr != nil {
				// Keep the stop pending: the next tick tries the stop again.
				d.logger.Printf("overrun_guard: WARNING: %s: pause marker not cleared: %v", who, cerr)
				return
			}
			st.StopBeganAt = time.Time{}
			if !save() {
				// The saved stop stays begun, and a begun stop with no pause
				// marker reads as an operator resume: put the pause back so the
				// two agree and the next tick stops the session again.
				if perr := s.pause(seat); perr != nil {
					d.logger.Printf("overrun_guard: WARNING: %s: pause marker not restored: %v", who, perr)
				}
			}
			return
		}
		st.SessionStoppedAt = now
		if !save() {
			return
		}
	}

	// A stop resumed after its session was stopped may find the seat taken
	// back: an operator lifted the pause, or a new session started on it.
	// Steps 3 to 5 then act on a bead that session holds, so the stop ends.
	if resumed && s.stopLapsed != nil {
		why, err := s.stopLapsed(seat, true)
		if err != nil {
			d.logger.Printf("overrun_guard: stop %s on %s: cannot re-check the seat: %v", who, st.Bead, err)
			return
		}
		if why != "" {
			// StoppedAt ends the stop for this sling; the bead stays with its holder.
			st.StoppedAt = now
			save()
			d.logger.Printf("overrun_guard: %s on %s: %s; abandoning the stop, bead not handed back", who, st.Bead, why)
			return
		}
	}

	// 2b. Remove the sandbox a sandboxed seat ran in, pushing its commits first.
	// It runs after the resumed-stop check above, so a seat taken back is never
	// swept. A refused push keeps the sandbox and its record, and the stop waits
	// here with the pause still held, so nothing restarts the seat while its
	// commits are unpushed. A record that does not parse cannot say whether the
	// seat ran in a sandbox, and no retry changes the file: the sandbox is left
	// as it is, and the stop goes on to hand the bead back with a note, the
	// seat left paused (sandboxKept). A host seat has no record and this does
	// nothing; a seat on a rig the registry does not list is found by its
	// record's rig and polecat, and a lookup that cannot tell holds the stop.
	// A save that gave up (SaveGaveUp, step 1b or 2a) keeps the sandbox too: its
	// work is not known to be on origin, so nothing removes it. A refusal short
	// of the cap holds the stop before the sandbox is touched. A push refused as
	// diverged is not held: the stop records it (SandboxDiverged), keeps the
	// sandbox, and hands the bead back once, because a later read that finds the
	// sandbox gone would otherwise delete the commits only it holds. A gone
	// sandbox whose origin read cannot be made counts the failure in
	// OriginReadFailures: short of overrunOriginReadMaxAttempts the stop holds
	// the bead and retries on the next tick, and a tick that leaves no read
	// pending — one that does not run this step, or whose step answered with no
	// read left to retry — clears the count; at the cap it gives up, because a
	// sustained outage would otherwise hold the bead forever — it keeps the
	// sandbox's record, raises the item at high severity, and hands the bead
	// back with a note, the seat left paused (originReadGaveUp).
	saveKept := st.SaveGaveUp
	// originReadGaveUp is the reason the stop gave up on the origin read at the
	// cap, for the hand-back note. It is set on every tick that reaches the cap:
	// the stop asks the gone sandbox again each tick, so a retried hand-back
	// recovers the reason it could not save.
	originReadGaveUp := ""
	// A sandbox whose push origin refused as diverged is kept for good: the
	// stop never asks it again, because a later read that finds it gone would
	// otherwise delete the commits only it holds (SandboxDiverged).
	sandboxKept := st.SandboxDiverged != ""
	if s.removeSandbox != nil && !saveKept && !sandboxKept {
		// 2a. Re-check the worktree before the sandbox goes: the save (1b) ran
		// before the session stop, so an edit made since is not in it. A check
		// that cannot read the worktree is refused like a save, toward the same
		// cap. A seat with no resolvable worktree is refused too, not read as
		// clean: its work cannot be seen, so the sandbox that may hold it stays.
		// overrunSandboxRecordState decides whether this check runs.
		if s.saveWork != nil && d.overrunSandboxRecordState(seat) == overrunRecordGone {
			// Step 2a runs only after the save step, so the save stands.
			d.logger.Printf("overrun_guard: stop %s on %s: the sandbox record is gone and the save stands; the state after the save was NOT read; skipping the late check", who, st.Bead)
		} else if s.saveWork != nil {
			dirty, err := d.overrunWorktreeDirty(seat)
			if err != nil {
				st.SaveFailures++
				st.SaveFailure, st.SaveFailedLate, st.SaveStage = pushFailureReason(err), true, ""
				if st.SaveFailures < overrunSaveMaxAttempts {
					d.logger.Printf("overrun_guard: stop %s on %s waits: late check of the worktree failed, retrying next tick (%d of %d), sandbox kept: %v",
						who, st.Bead, st.SaveFailures, overrunSaveMaxAttempts, err)
					save()
					return
				}
				st.SaveGaveUp, saveKept = true, true
				d.logger.Printf("overrun_guard: stop %s on %s: late check of the worktree failed after %d attempts, sandbox kept: %v",
					who, st.Bead, st.SaveFailures, err)
				if !save() {
					return
				}
			} else if dirty || st.SaveFailure != "" {
				// A refused save may have committed without pushing (the WIP commit
				// stays in the worktree), so a pending refusal saves again even when
				// the worktree now reads clean: the sandbox never goes on an unpushed
				// commit.
				saveSeat := seat
				saveSeat.Bead, saveSeat.Branch, saveSeat.SlingAt = st.Bead, st.Branch, st.SlingAt
				saved, err := s.saveWork(saveSeat)
				if err != nil {
					st.SaveFailures++
					st.SaveFailure, st.SaveFailedLate = pushFailureReason(err), false
					st.SaveStage = overrunFailedStage(err)
					if st.SaveFailures < overrunSaveMaxAttempts && !overrunHookRefused(err) {
						d.logger.Printf("overrun_guard: stop %s on %s waits: work edited after the save not saved, retrying next tick (%d of %d), sandbox kept: %v",
							who, st.Bead, st.SaveFailures, overrunSaveMaxAttempts, err)
						save()
						return
					}
					st.SaveGaveUp, saveKept = true, true
					d.logger.Printf("overrun_guard: stop %s on %s: work edited after the save not saved after %d attempts, sandbox kept: %v",
						who, st.Bead, st.SaveFailures, err)
				} else {
					st.SaveFailure, st.SaveFailures, st.SaveFailedLate, st.SaveStage = "", 0, false, ""
					if saved.Head != "" {
						st.SavedHead, st.SaveCommitted, st.SaveRescue = saved.Head, saved.Committed, saved.Rescue
					}
				}
				if !save() {
					return
				}
			}
		}
	}
	if s.removeSandbox != nil && !saveKept && !sandboxKept {
		err := s.removeSandbox(seat)
		var diverged *session.BranchDivergedError
		switch {
		case err == nil:
			// The sandbox step needed no read, or made one that answered: no
			// read is pending, and the count is cleared below.
		case errors.Is(err, errOriginReadUnknown):
			// Origin may hold the gone sandbox's work, and only it can say
			// whether it does: short of the cap the stop keeps the sandbox's
			// record and holds the bead, counting the failure so the persisted
			// state shows how long it has tried. The count stops at
			// the cap.
			if st.OriginReadFailures < overrunOriginReadMaxAttempts {
				st.OriginReadFailures++
			}
			if st.OriginReadFailures < overrunOriginReadMaxAttempts {
				if !save() {
					return
				}
				d.logger.Printf("overrun_guard: stop %s on %s waits: origin could not be read for the seat's branch after its sandbox was found gone, retrying next tick (%d of %d), sandbox record kept: %v",
					who, st.Bead, st.OriginReadFailures, overrunOriginReadMaxAttempts, err)
				return
			}
			// At the cap: a read that has failed every tick the stop has tried
			// is a sustained origin outage, and no later tick is owed a different
			// answer. The stop gives up on the read — keeps the sandbox's record,
			// since the commits may live only there, and hands the bead back with
			// the reason in the note. The item is raised at high
			// severity because the work may be nowhere, and raised before the
			// hand-back: a failed raise holds the stop for the next tick, so the
			// bead is never released without its item. That hold is bounded by
			// overrunOriginRaiseMaxAttempts, because an escalation store that
			// stays down would otherwise hold the bead for good.
			originReadGaveUp = oneLineReason(err)
			message := fmt.Sprintf("the overrun stop of %s on %s could not read origin for branch %s after %d attempts, and the seat's sandbox is gone: %s. The seat's commits may be nowhere; the sandbox record is kept and the seat stays paused.",
				who, st.Bead, branch, st.OriginReadFailures, originReadGaveUp)
			raiseErr := d.escalateAlertSeverity("HIGH", "overrun-sandbox-gone-unreadable:"+who+":"+st.Bead, overrunActor, message)
			if raiseErr != nil {
				if st.OriginReadRaiseFailures < overrunOriginRaiseMaxAttempts {
					st.OriginReadRaiseFailures++
				}
				if st.OriginReadRaiseFailures < overrunOriginRaiseMaxAttempts {
					d.logger.Printf("overrun_guard: WARNING: %s: the high-severity item for %s was not raised, so the bead is not handed back yet (%d of %d): %s",
						who, st.Bead, st.OriginReadRaiseFailures, overrunOriginRaiseMaxAttempts, oneLineReason(raiseErr))
					save()
					return
				}
				d.logger.Printf("overrun_guard: WARNING: %s: the high-severity item for %s was not raised after %d attempts, so the bead is handed back without it: %s",
					who, st.Bead, st.OriginReadRaiseFailures, oneLineReason(raiseErr))
			}
			sandboxKept = true
			if !save() {
				return
			}
			if raiseErr == nil {
				d.logger.Printf("overrun_guard: stop %s on %s: origin could not be read for branch %s after %d attempts, giving up; the sandbox record is kept and the bead is handed back with a high-severity item: %v",
					who, st.Bead, branch, st.OriginReadFailures, err)
			} else {
				d.logger.Printf("overrun_guard: stop %s on %s: origin could not be read for branch %s after %d attempts, giving up; the sandbox record is kept and the bead is handed back though no high-severity item could be raised: %v",
					who, st.Bead, branch, st.OriginReadFailures, err)
			}
		case errors.Is(err, errSandboxRecordCorrupt):
			sandboxKept = true
			d.logger.Printf("overrun_guard: WARNING: stop %s on %s: sandbox record unreadable, sandbox kept; handing the bead back with a note: %v", who, st.Bead, err)
		case errors.As(err, &diverged):
			// The sandbox holds commits origin lacks and origin holds commits it
			// lacks. Nothing is forced, so both are kept and the bead is handed
			// back once, with the note naming both heads; the seat stays paused.
			st.SandboxDiverged = overrunSandboxDivergedNote(diverged, who)
			sandboxKept = true
			d.logger.Printf("overrun_guard: stop %s on %s: sandbox %s diverged from origin, sandbox and worktree kept; handing the bead back with a note: %v",
				who, st.Bead, diverged.Sandbox, err)
			if !save() {
				return
			}
		default:
			d.logger.Printf("overrun_guard: stop %s on %s waits, sandbox kept: %v", who, st.Bead, err)
			return
		}
	}

	// The sandbox step has left the transcript copy and step 6's worktree
	// reset removes the worktree, so the run's usage is written between them.
	// The stamp is saved with the write (UsageWrittenAt); a save that fails
	// returns as the push's does. A failed write is saved as UsageLost, logged
	// once, and does not hold the stop: the usage record is evidence, so the
	// seat is pushed, handed back and released whatever the write did. The
	// saved UsageLost keeps a retried stop from calling the seam again.
	if s.writeUsage != nil && st.UsageWrittenAt.IsZero() && st.UsageLost == "" {
		usageSeat := seat
		// The stop has no submission: the seat's record was alive when it began.
		usageSeat.StopBeganAt = st.StopBeganAt
		if err := s.writeUsage(usageSeat); err != nil {
			st.UsageLost = err.Error()
			if !save() {
				return
			}
			d.logger.Printf("overrun_guard: WARNING: %s: usage record not written for %s: %v", who, st.Bead, err)
		} else {
			st.UsageWrittenAt = now
			if !save() {
				return
			}
		}
	}

	// The count is a read the stop is still retrying, so it is cleared on every
	// tick that leaves none pending: the step did not run at all (no sandbox
	// step, a save that gave up, a sandbox kept for good), or it left no read
	// to retry (origin answered, the record did not parse, the push diverged).
	// A count left by an earlier tick would otherwise outlive the read it was
	// counting. The failed raises of the item that count held are
	// cleared with it, for the same reason. The give-up at the cap
	// is the one exception: its hand-back note names how many attempts the stop
	// made, so both counts stay in the state it finishes with.
	if originReadGaveUp == "" && (st.OriginReadFailures != 0 || st.OriginReadRaiseFailures != 0) {
		st.OriginReadFailures, st.OriginReadRaiseFailures = 0, 0
		if !save() {
			return
		}
	}

	// 3. Checkpoint the worktree. A stop that gave up on the origin read skips
	// this and the push: the seat's sandbox is gone, so the handle they would
	// run on is the sandbox's, not a worktree that holds the seat's work, and
	// asking it again would hold a bead the cap has already answered.
	if st.CheckpointedAt.IsZero() && !st.CheckpointGaveUp && originReadGaveUp == "" {
		if err := s.checkpoint(seat); err != nil {
			st.CheckpointFailures++
			d.logger.Printf("overrun_guard: stop %s on %s: checkpoint failed (%d of %d): %v",
				who, st.Bead, st.CheckpointFailures, overrunCheckpointMaxAttempts, err)
			if st.CheckpointFailures < overrunCheckpointMaxAttempts {
				save()
				return
			}
			// The refusal has outlasted every retry and nothing changes the
			// worktree while the seat is stopped: hand the bead back without it.
			st.CheckpointGaveUp = true
			if !save() {
				return
			}
			d.logger.Printf("overrun_guard: stop %s on %s: giving up on the checkpoint; handing the bead back without it",
				who, st.Bead)
		} else {
			st.CheckpointedAt = now
			if !save() {
				return
			}
		}
	}

	// Steps 4 and 5 run unless the work was submitted while the stop ran: a
	// bead that is gt:ready-to-land must not also carry needs-split. The seat
	// is stopped and its work checkpointed, so release the pause and finish.
	if s.submittedNow != nil && s.submittedNow(seat) {
		if err := s.clearPause(seat); err != nil {
			d.logger.Printf("overrun_guard: WARNING: %s: pause marker not cleared: %v", who, err)
			return
		}
		st.StoppedAt = now
		save()
		d.logger.Printf("overrun_guard: %s on %s submitted during the stop; not handed back", who, st.Bead)
		return
	}

	// 4. Push the kept branch, so the comment below never names a branch that
	// exists only in the worktree and the seat reads recoverable. A failed
	// push is retried every tick: the hand-back waits for it, up to
	// overrunPushMaxAttempts; a non-fast-forward rejection, which no retry
	// changes, gives up at once. A stop that gave up on the origin read skips
	// it with the checkpoint above. A save that rescued a diverged head
	// (SaveRescue) skips it too: the seat's work is already on origin at the
	// rescue branch, the kept branch is left as origin has it, and pushing it
	// again could only be refused a second time and alarm the hand-back.
	if st.PushedAt.IsZero() && !st.PushGaveUp && s.push != nil && originReadGaveUp == "" && st.SaveRescue == "" {
		pushSeat := seat
		pushSeat.Bead, pushSeat.Branch, pushSeat.SlingAt = st.Bead, st.Branch, st.SlingAt
		// Read before the push: afterwards origin holds the head whatever it
		// held before. A checkpoint that gave up leaves work in the worktree,
		// which is no finished branch. The answer is saved before the push, so
		// a save that fails afterwards cannot lose it: the retry pushes again,
		// but keeps the decision instead of reading an origin the stop's own
		// push has already changed.
		if st.ReworkDecidedAt.IsZero() {
			onOrigin := ""
			if s.finishedOnOrigin != nil && !st.CheckpointGaveUp {
				onOrigin = s.finishedOnOrigin(pushSeat)
			}
			st.ReworkSHA, st.ReworkDecidedAt = onOrigin, now
			if !save() {
				return
			}
		}
		if err := s.push(pushSeat); err != nil {
			st.PushFailures++
			st.PushFailure = pushFailureReason(err)
			var diverged *overrunPushDivergedError
			if !errors.As(err, &diverged) && st.PushFailures < overrunPushMaxAttempts {
				d.logger.Printf("overrun_guard: stop %s on %s: push of branch %s failed, retrying next tick: %v (%d of %d)",
					who, st.Bead, branch, err, st.PushFailures, overrunPushMaxAttempts)
				save()
				return
			}
			// The push will not succeed while the seat is stopped: hand the
			// bead back with the branch named as living in the worktree only.
			st.PushGaveUp = true
			if !save() {
				return
			}
			d.logger.Printf("overrun_guard: stop %s on %s: giving up on the push of branch %s after %d attempt(s); handing the bead back with a note: %v",
				who, st.Bead, branch, st.PushFailures, err)
		} else {
			st.PushedAt = now
			if !save() {
				return
			}
		}
	}

	// 5. End the bead's run, then hand it back. The stop is what ended the
	// run, so it is recorded on the bead before the hand-back: the dispatch
	// after it is a new run, and the guard polices that run afresh instead of
	// reading it as this one, already stopped, and leaving it alone until a
	// done event the hand-back never writes. The record is written while the
	// bead is still hooked to the stopped seat, so no re-sling can land before
	// it. A failed write fails the step and the hand-back waits for the next
	// tick: failing open here would leave the handed-back bead unpoliced.
	handed := seat
	handed.Bead, handed.Branch = st.Bead, branch
	if !st.CheckpointGaveUp && !st.PushGaveUp && !sandboxKept && !saveKept {
		handed.ReworkSHA = st.ReworkSHA
		// No finished work and nothing held back: the branch may hold nothing
		// beyond the target, so the hand-back names it, not kept work.
		// A rescue or an unanswered origin read keeps needs-split.
		if st.ReworkSHA == "" && st.SaveRescue == "" && originReadGaveUp == "" {
			handed.EmptyBranchTarget = d.overrunEmptyBranchTarget(handed)
			// A seat resumed on a rejected head it added no commit to is
			// needs-overseer, not needs-split; an empty branch takes no-work below.
			if handed.EmptyBranchTarget == "" && s.unchangedOnOrigin != nil {
				handed.UnchangedSHA = s.unchangedOnOrigin(handed)
			}
			// The empty-branch answer is also the no-work one: the commit
			// origin holds for the branch, which the push above made its tip,
			// is one the target already contains, so the seat committed nothing
			// of its own. A checkpoint commit pushed the head beyond
			// the target, and a failed read answers "", so both keep needs-split
			// rather than reading as no-work.
			handed.NoWork = handed.EmptyBranchTarget != ""
		}
	}
	var notes []string
	if reason := overrunStopReasonSentence(st.StopReason); reason != "" {
		notes = append(notes, reason)
	}
	if st.SavedHead != "" {
		switch {
		case st.SaveRescue != "" && st.SaveCommitted:
			notes = append(notes, fmt.Sprintf("The seat's uncommitted work was saved before the stop as a WIP commit, and because origin holds a different history for branch %s that branch was left as it was: the saved head is on origin at the rescue branch %s, sha %s.",
				branch, st.SaveRescue, st.SavedHead))
		case st.SaveRescue != "":
			notes = append(notes, fmt.Sprintf("Because origin holds a different history for branch %s that branch was left as it was, and its saved head was pushed to the rescue branch %s, sha %s.",
				branch, st.SaveRescue, st.SavedHead))
		case st.SaveCommitted:
			notes = append(notes, fmt.Sprintf("The seat's uncommitted work was saved before the stop as a WIP commit, and branch %s was pushed at %s.",
				branch, st.SavedHead))
		default:
			notes = append(notes, fmt.Sprintf("Branch %s was pushed at %s before the stop.", branch, st.SavedHead))
		}
	}
	if saveKept && st.SaveFailedLate {
		notes = append(notes, fmt.Sprintf("The late check of the seat's worktree, made after the session stopped, failed (%s): branch %s may hold work origin lacks. "+
			"The sandbox is kept as it was, and %s stays paused until an operator checks it and runs gt agent resume.",
			st.SaveFailure, branch, who))
	} else if saveKept {
		notes = append(notes, fmt.Sprintf("The seat's work could not be saved before the stop (%s): branch %s may hold work origin lacks. "+
			"The sandbox is kept as it was, and %s stays paused until an operator checks it and runs gt agent resume.",
			st.SaveFailure, branch, who))
	}
	if saveKept {
		notes = append(notes, s.unsavedWorkNote(st, seat, branch))
	}
	if st.SandboxDiverged != "" {
		notes = append(notes, st.SandboxDiverged)
	} else if originReadGaveUp != "" {
		notes = append(notes, fmt.Sprintf("Origin could not be read for branch %s after %d attempts (%s), so whether the seat's gone sandbox got its work out is unknown: "+
			"the commits may be nowhere. The sandbox's record is kept as it was, and %s stays paused until an operator checks it and runs gt agent resume.",
			branch, st.OriginReadFailures, originReadGaveUp, who))
		if st.OriginReadRaiseFailures >= overrunOriginRaiseMaxAttempts {
			notes = append(notes, fmt.Sprintf("The high-severity item for this was not raised after %d attempts; the town feed holds a dropped-escalation record for it instead.",
				st.OriginReadRaiseFailures))
		}
	} else if sandboxKept {
		notes = append(notes, fmt.Sprintf("The seat's sandbox could not be removed: its record is unreadable, so it may hold commits that were never pushed. "+
			"The sandbox is kept as it was, and %s stays paused until an operator checks it and runs gt agent resume.", who))
	}
	if st.CheckpointGaveUp {
		notes = append(notes, fmt.Sprintf("The worktree could not be checkpointed after %d attempts and may hold uncommitted work; "+
			"it is left as it was, and %s stays paused until an operator checks it and runs gt agent resume.",
			st.CheckpointFailures, who))
	}
	if st.PushGaveUp {
		notes = append(notes, fmt.Sprintf("Branch %s exists only in the seat's worktree (%s): it could not be pushed to origin (%s); "+
			"%s stays paused until an operator pushes it and runs gt agent resume.",
			branch, d.overrunWorktreePath(seat), st.PushFailure, who))
	}
	if st.UsageLost != "" {
		notes = append(notes, fmt.Sprintf("The run's usage record could not be written (%s), so the run is recorded as usage-lost.", st.UsageLost))
	}
	// The run's end is recorded once per stop, and only while the bead is still
	// the stopped seat's. Both matter on a retry: a hand-back that keeps failing
	// runs this step every tick, and a record written under a later time each
	// time would creep past the dispatch it ends, leaving the bead dated from
	// the agent bead's write (which reads short). The time is the session stop's,
	// saved with the stop, so a repeated record carries the same end; and a bead
	// that closed or moved to another seat in between belongs to that holder, so
	// ending its run would date the new holder's clock by the old run.
	if s.endRun != nil && st.RunEndedAt.IsZero() {
		ours := true
		if s.stillOurs != nil {
			var err error
			ours, err = s.stillOurs(handed)
			if err != nil {
				d.logger.Printf("overrun_guard: stop %s on %s: cannot read the bead before ending its run: %v",
					who, st.Bead, err)
				return
			}
		}
		if ours {
			at := st.SessionStoppedAt
			if at.IsZero() {
				at = now
			}
			if err := s.endRun(handed, at); err != nil {
				d.logger.Printf("overrun_guard: stop %s on %s: the run's end could not be recorded, so the bead is not handed back yet: %v",
					who, st.Bead, err)
				return
			}
			st.RunEndedAt = at
			if !save() {
				return
			}
		} else {
			d.logger.Printf("overrun_guard: stop %s on %s: the bead is no longer this seat's; not ending its run", who, st.Bead)
		}
	}
	if err := s.handBack(handed, elapsed, strings.Join(notes, " ")); err != nil {
		d.logger.Printf("overrun_guard: stop %s on %s: hand-back failed: %v", who, st.Bead, err)
		return
	}
	// The run ended when the session was stopped, so the attempt is closed at
	// that time: the stop is what ended it, and the bead is handed back above.
	// An attempt left open would read as unfinished work in the bead's time.
	// It is a measurement, not a step: a failed write is logged and
	// the rest of the stop goes on.
	if s.spanEnd != nil {
		at := st.SessionStoppedAt
		if at.IsZero() {
			at = now
		}
		if err := s.spanEnd(handed, at); err != nil {
			d.logger.Printf("overrun_guard: WARNING: %s: span not closed for %s: %v", who, st.Bead, err)
		}
	}
	if st.CheckpointGaveUp || st.PushGaveUp || sandboxKept || saveKept {
		// 6 is skipped: the park is what keeps the name, and the worktree
		// under it, from taking new work while it holds state origin lacks
		// (or, for a kept sandbox, while its commits are unknown).
		st.StoppedAt = now
		if !save() {
			d.logger.Printf("overrun_guard: WARNING: %s: %s handed back but state not saved — the hand-back will be repeated", who, st.Bead)
			return
		}
		d.logger.Printf("overrun_guard: stopped %s on %s after %s; bead handed back with a note (branch %s and worktree kept, seat left paused)",
			who, st.Bead, elapsed.Round(time.Second), branch)
		return
	}
	// The push and the hand-back are the slow steps, and the seat can be taken
	// back during them: an operator resumes it and a new sling lands on the
	// name. Step 6 writes the seat's cleanup status and intent record, which
	// would then be that sling's, so look again first. The bead is already
	// handed back; only the release is left to its new holder.
	if s.stopLapsed != nil {
		why, err := s.stopLapsed(seat, true)
		if err != nil {
			d.logger.Printf("overrun_guard: stop %s on %s: cannot re-check the seat before releasing it: %v", who, st.Bead, err)
			return
		}
		if why != "" {
			st.StoppedAt = now
			save()
			d.logger.Printf("overrun_guard: %s on %s: %s; bead handed back, seat not released", who, st.Bead, why)
			return
		}
	}

	// 6. Release the seat. The bead no longer names it, so nothing restarts it
	// on this sling; leaving the pause would make parkedReuseBlocker refuse the
	// name until an operator ran gt agent resume, with no notice that it was
	// parked. A failed step leaves the stop pending, so the next tick repeats
	// the hand-back (HandBack finishes a bead it already released) and the
	// release. Every step runs while the pause still keeps a new sling off the
	// name, since a seat retired out from under a new sling would lose that
	// sling's record.
	// A confirmed push leaves nothing in the worktree that origin lacks, so the
	// seat goes idle before its cleanup status is probed. PushedAt is set only
	// by a push this stop made; a give-up returned above. The reset rechecks the
	// push itself, so a branch origin lacks leaves the worktree alone. A failure
	// is logged, not retried, since the branch is already on origin.
	if s.resetWorktree != nil && !st.PushedAt.IsZero() {
		reset := seat
		reset.Bead, reset.Branch = st.Bead, st.Branch
		if err := s.resetWorktree(reset); err != nil {
			d.logger.Printf("overrun_guard: WARNING: %s: worktree not reset after the push of %s: %v", who, branch, err)
		}
	}
	// The cleanup status is recorded next, while the pause still keeps a new
	// sling off the name: without it a later `gt polecat nuke` refuses the seat
	// it was told to release, for a cleanup_status=<missing> the release itself
	// created. A probe that cannot read the worktree records unknown,
	// and a failed write is logged rather than retried: it holds no work back.
	if s.recordCleanup != nil {
		if err := s.recordCleanup(seat); err != nil {
			d.logger.Printf("overrun_guard: WARNING: %s: cleanup status not recorded for the released seat %s: %v", who, st.Bead, err)
		}
	}
	// Retire: it ends the hold and stops the seat's record in one write,
	// so no reader sees a running seat whose session is gone. A
	// failure leaves the hold standing, so the next tick retries the release,
	// and the seat stays parked (and named by nobody) until it works.
	if s.retire != nil {
		if err := s.retire(seat); err != nil {
			d.logger.Printf("overrun_guard: WARNING: %s: seat not retired after the hand-back of %s: %v", who, st.Bead, err)
			return
		}
	}
	// The retire above ended the hold ClearClaim refuses, so give the claim
	// back now. A record that no longer holds this bead is left alone; a failed
	// clear is reported and fails the release step.
	clear := seat
	clear.Bead = st.Bead
	if err := d.overrunClearClaim(clear); err != nil {
		d.logger.Printf("overrun_guard: WARNING: %s: claim on %s not given back after the hand-back: %v", who, st.Bead, err)
		return
	}
	st.StoppedAt = now
	if !save() {
		d.logger.Printf("overrun_guard: WARNING: %s: %s handed back but state not saved — the hand-back will be repeated", who, st.Bead)
		return
	}
	d.logger.Printf("overrun_guard: stopped %s on %s after %s; bead handed back (branch %s kept)",
		who, st.Bead, elapsed.Round(time.Second), branch)
}

// resumeOverrunStops finishes the stops that began on an earlier tick and did
// not complete. It returns the beads it touched, so the same tick does not
// start them again from the seat list.
func (d *Daemon) resumeOverrunStops(s overrunSeams) map[string]bool {
	touched := map[string]bool{}
	for _, st := range pendingOverrunStops(d.config.TownRoot) {
		if st.Rig == "" || st.Polecat == "" {
			continue
		}
		touched[st.Bead] = true
		if st.LegacyScheduled {
			d.retireLegacyScheduledStop(s, st)
			continue
		}
		seat := overrunSeat{Rig: st.Rig, Polecat: st.Polecat, Bead: st.Bead, Branch: st.Branch,
			SlingAt: st.SlingAt}
		d.overrunStop(s, seat, st, st.Elapsed)
	}
	return touched
}

// retireLegacyScheduledStop ends a pending stop an earlier build saved as a
// scheduled stop. It only sets StoppedAt and calls no seam: the seat stays as
// it is, and a seat still paused needs gt agent resume.
func (d *Daemon) retireLegacyScheduledStop(s overrunSeams, st overrunState) {
	who := st.Rig + "/" + st.Polecat
	now := time.Now()
	if s.now != nil {
		now = s.now()
	}
	st.StoppedAt = now
	if err := writeOverrunState(d.config.TownRoot, st); err != nil {
		d.logger.Printf("overrun_guard: WARNING: %s: cannot save the retired scheduled stop of %s: %v", who, st.Bead, err)
		return
	}
	d.logger.Printf("overrun_guard: retired pending scheduled stop of %s on %s: scheduled stops are gone; a seat still paused needs gt agent resume",
		who, st.Bead)
}

// overrunStopSeams fills the stop's side effects with the production ones.
func (d *Daemon) overrunStopSeams(s overrunSeams) overrunSeams {
	s.pause = func(seat overrunSeat) error {
		return agentpause.Pause(d.config.TownRoot, seat.Rig, constants.RolePolecat, seat.Polecat,
			overrunPauseReason, overrunActor, "")
	}
	s.clearPause = func(seat overrunSeat) error {
		return agentpause.Resume(d.config.TownRoot, seat.Rig, constants.RolePolecat, seat.Polecat)
	}
	s.stopSession = d.overrunStopSession
	s.saveWork = d.overrunSaveWork
	// The linked hooks are passed in rather than left nil: the sandbox step runs
	// the push itself so it can read what the push answered, and a
	// step with no pusher refuses, so nil would leave every sandbox seat's stop
	// held.
	s.removeSandbox = func(seat overrunSeat) error {
		return d.overrunRemoveSandbox(seat, session.SandboxPusher, session.SandboxDeleter)
	}
	// The stopped run is recorded from its sandbox's transcript copy, with
	// Complete false: it never finished. No lister is wired, since a stopped
	// run is never read from the host's project directories.
	s.writeUsage = func(seat overrunSeat) error {
		h := &patrolScanHost{d: d, seatUsage: seatUsageHook{store: d.usageRecords()}}
		start, startErr := h.seatStartedAt(seat.Rig, seat.Polecat, seat.StopBeganAt)
		_, _, err := h.writeSeatUsage(seat.Rig, seat.Polecat,
			sandboxSeatLanding{BeadID: seat.Bead}, start, startErr, true)
		return err
	}
	s.unsavedWork = d.overrunUnsavedWorkLocation
	s.submittedNow = d.overrunSubmittedNow
	s.checkpoint = func(seat overrunSeat) error {
		polecatsDir := filepath.Join(d.config.TownRoot, seat.Rig, "polecats")
		workDir := resolvePolecatWorktree(polecatsDir, seat.Polecat, seat.Rig)
		if workDir == "" {
			// Nothing to checkpoint; the branch is whatever it already holds.
			d.logger.Printf("overrun_guard: %s/%s: no worktree to checkpoint", seat.Rig, seat.Polecat)
			return nil
		}
		// A refused checkpoint fails the step: the hand-back comment names the
		// branch as holding the work, which dirty files alone do not.
		if d.checkpointWorktreeOutcome(workDir, seat.Rig, seat.Polecat) == checkpointRefused {
			return errors.New("checkpoint refused; uncommitted work may remain in the worktree")
		}
		return nil
	}
	s.stopLapsed = d.overrunStopLapsed
	s.push = d.overrunPushBranch
	s.finishedOnOrigin = d.overrunFinishedOnOrigin
	s.unchangedOnOrigin = d.overrunUnchangedOnOrigin
	s.resetAgentBead = d.overrunResetAgentBead
	s.recordCleanup = d.overrunRecordCleanupStatus
	s.resetWorktree = d.overrunResetWorktree
	s.retire = func(seat overrunSeat) error {
		return agentpause.Retire(d.config.TownRoot, seat.Rig, constants.RolePolecat, seat.Polecat, overrunActor)
	}
	s.spanEnd = func(seat overrunSeat, at time.Time) error {
		// A seat with no open attempt (its sling never reached the store, or
		// gt done ended it) has nothing to close.
		_, err := spans.New(spans.DefaultDir(d.config.TownRoot), nil).
			EndOpen(seat.Bead, seat.Rig+"/"+seat.Polecat, spans.ReasonOverrun, at)
		return err
	}
	s.stillOurs = func(seat overrunSeat) (bool, error) {
		// The same read the hand-back makes before it writes, so the run's end
		// and the hand-back agree on whose bead it is: a closed bead, or one
		// another polecat holds now, is that holder's.
		status, assignee, err := d.overrunBeadState(seat)
		if err != nil {
			return false, fmt.Errorf("read bead %s: %w", seat.Bead, err)
		}
		// An empty assignee is the half-released bead this stop already began
		// handing back, and it is finished like one the seat still holds.
		return overrunSeatOwnsBead(seat, status, assignee), nil
	}
	s.beadStillHeld = d.seatUnreachableBeadStillHeld
	s.endRun = func(seat overrunSeat, at time.Time) error {
		// The town's event log is the clock both the guard and the dashboard
		// read (events.DispatchStart), so the run's end is recorded there and
		// nowhere else. "at" is the run's end as the stop saved it,
		// so a record written by a retry dates the boundary the same way.
		return events.LogFeedTo(d.config.TownRoot, events.TypeOverrunStop, overrunActor,
			map[string]interface{}{"bead": seat.Bead, "at": at.UTC().Format(time.RFC3339)})
	}
	s.handBack = func(seat overrunSeat, elapsed time.Duration, note string) error {
		ctx, cancel := context.WithTimeout(context.Background(), overrunHandBackTimeout)
		defer cancel()
		store := beads.NewPlain(d.config.TownRoot, bdMutationRoutingEnv(d.config.TownRoot),
			beads.WithBin(d.bdPathOrDefault())).WithTimeout(overrunHandBackTimeout)
		err := handBackEndingMolecule(ctx, store, d.logger.Printf, seat, elapsed, note)
		if errors.Is(err, polecat.ErrHandBackSkipped) {
			// The bead is no longer this seat's: nothing to release, nothing to repeat.
			d.logger.Printf("overrun_guard: %s/%s: %v", seat.Rig, seat.Polecat, err)
			return nil
		}
		return err
	}
	return s
}

// overrunSeatAssignee is the assignee bd stores for a bead the seat holds.
func overrunSeatAssignee(seat overrunSeat) string {
	return seat.Rig + "/polecats/" + seat.Polecat
}

// overrunBeadState reads a bead's status and assignee, through the store the
// stop's own ownership re-check reads. The stop reads it just before it ends the
// run; the seat-unreachable release reads it just before its hand-back.
func (d *Daemon) overrunBeadState(seat overrunSeat) (status, assignee string, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), overrunHandBackTimeout)
	defer cancel()
	var store overrunHandBackStore = beads.NewPlain(d.config.TownRoot, bdMutationRoutingEnv(d.config.TownRoot),
		beads.WithBin(d.bdPathOrDefault())).WithTimeout(overrunHandBackTimeout)
	if d.openOverrunBeads != nil {
		store = d.openOverrunBeads()
	}
	return polecat.NewBeadWriter(store, overrunActor).State(ctx, seat.Bead)
}

// overrunSeatOwnsBead reports whether a bead in this status and assignee is
// still the seat's to end: a closed or tombstoned bead is not, and an
// unassigned bead or one assigned to the seat is.
func overrunSeatOwnsBead(seat overrunSeat, status, assignee string) bool {
	if status == "closed" || status == "tombstone" {
		return false
	}
	return assignee == "" || assignee == overrunSeatAssignee(seat)
}

// overrunPushBranch pushes the seat's kept branch to origin at the commit the
// local branch holds (git push origin <sha>:refs/heads/<branch>), never forced.
// A seat with no worktree or no branch has nothing to push; a branch that
// cannot be read or pushed is an error, so the stop retries it, and so is a git
// handle the seam cannot pick for any reason other than a missing worktree.
// A push origin refuses as non-fast-forward succeeds when the tip adds nothing
// origin lacks: such a push had nothing left to send.
func (d *Daemon) overrunPushBranch(seat overrunSeat) error {
	g, err := d.overrunSeatGit(seat)
	if err != nil {
		if !errors.Is(err, errOverrunNoWorktree) {
			return fmt.Errorf("pick the seat's git handle: %w", err)
		}
		// A seat with no worktree has nothing to push, which is today's answer
		// for it; the save and the dirty check refuse the same seat because
		// they cannot see the work it may hold.
		d.logger.Printf("overrun_guard: %s/%s: no worktree to push", seat.Rig, seat.Polecat)
		return nil
	}
	branch := seat.Branch
	if branch == "" {
		current, err := g.CurrentBranch()
		if err != nil {
			return fmt.Errorf("read branch: %w", err)
		}
		branch = current
	}
	if branch == "" || branch == "HEAD" {
		d.logger.Printf("overrun_guard: %s/%s: no branch to push", seat.Rig, seat.Polecat)
		return nil
	}
	sha, err := g.Rev("refs/heads/" + branch)
	if err != nil {
		return fmt.Errorf("resolve branch %s: %w", branch, err)
	}
	if err := g.Push("origin", sha+":refs/heads/"+branch, false); err != nil {
		if isNonFastForwardPush(err) {
			originSHA := originBranchSHA(g, branch)
			// A tip that adds no patch origin lacks has nothing left to send, so
			// releasing the seat loses no work; a tip that does add one keeps the
			// seat paused.
			if overrunTipAddsNothing(g, sha, originSHA) {
				d.logger.Printf("overrun_guard: %s/%s: origin refused the push of %s at %s as non-fast-forward (origin has %s), but that tip adds nothing origin lacks; treating the push as done (in the %s)",
					seat.Rig, seat.Polecat, branch, sha, overrunOriginTipLabel(originSHA), overrunWorktreeLabel(g))
				return nil
			}
			return &overrunPushDivergedError{Branch: branch, OriginSHA: originSHA, Err: err}
		}
		return fmt.Errorf("push %s: %w", branch, err)
	}
	return nil
}

// overrunSave is what the save step (overrunSaveWork) left on origin: the
// branch head it pushed, whether that head is a WIP commit it made, and the
// rescue branch it pushed the head to instead of the kept branch when origin
// held a different history for it (empty otherwise).
type overrunSave struct {
	Head      string
	Committed bool
	Rescue    string
}

// overrunSaveMessage is the subject of the WIP commit the save step makes.
func overrunSaveMessage(bead string) string {
	return "WIP overrun stop: " + bead
}

// overrunSaveWork is the saveWork seam. A worktree's uncommitted work becomes
// one WIP commit, named for the bead, through the checkpoint's staging and
// guards, so the runtime files and throwaway paths the checkpoint leaves out
// stay out here too; the kept branch is then pushed, unforced, when origin
// does not hold its head, and a head origin refuses as diverged is pushed once
// to a rescue branch (overrunRescueBranch) instead. A worktree that is clean
// and already pushed changes nothing. A worktree that cannot be resolved is an
// error, never nothing to save. A WIP commit made on no branch, or on a HEAD
// that is not the kept branch, cannot reach that branch, so it is refused
// rather than left unpushed. A refused commit or push is an error, and the stop keeps the
// sandbox. A sandbox that reports it is gone is errSandboxGone, never a
// successful save. A sandbox seat read through a handle that is not its sandbox
// clone is refused at the read stage (overrunUnreadSandbox).
func (d *Daemon) overrunSaveWork(seat overrunSeat) (overrunSave, error) {
	g, err := d.overrunSeatGit(seat)
	if err != nil {
		return overrunSave{}, err
	}
	// A sandbox seat is saved only through a handle on its sandbox clone. With
	// no sandbox record the handle is the host stub, clean at main, and the save
	// would report work saved that never left the sandbox.
	if err := d.overrunUnreadSandbox(g, seat); err != nil {
		return overrunSave{}, &overrunSaveStageError{Stage: "read", Err: err}
	}
	// The checkpoint reads a failed status as a refusal, not an error, so a
	// sandbox that has gone would come back as "uncommitted work could not be
	// committed". The sandbox handle is asked first, so a sandbox that reports
	// it is gone is errSandboxGone. Only that answer short-circuits: another
	// failed status leaves the checkpoint's own refusal as it was.
	if overrunWorktreeLabel(g) == overrunSandboxCloneLabel {
		if _, err := g.Status(); err != nil && errors.Is(err, session.ErrNothingToPush) {
			return overrunSave{}, overrunSandboxGone(err)
		}
	}
	committed := false
	switch d.checkpointWith(g, seat.Rig, seat.Polecat, overrunSaveMessage(seat.Bead)) {
	case checkpointCreated:
		committed = true
	case checkpointRefused:
		return overrunSave{}, &overrunSaveStageError{Stage: "commit", Err: errors.New("uncommitted work could not be committed; it may remain in the worktree")}
	}
	branch := seat.Branch
	if branch == "" {
		current, err := g.CurrentBranch()
		if err != nil {
			return overrunSave{}, fmt.Errorf("read branch: %w", err)
		}
		branch = current
	}
	if branch == "" || branch == "HEAD" {
		if committed {
			return overrunSave{}, &overrunSaveStageError{Stage: "push", Err: errors.New("the worktree is on no branch, so its WIP commit cannot be pushed")}
		}
		return overrunSave{}, nil
	}
	sha, err := g.Rev("refs/heads/" + branch)
	if err != nil {
		return overrunSave{}, fmt.Errorf("resolve branch %s: %w", branch, err)
	}
	head, headErr := g.Rev("HEAD")
	if committed {
		// The WIP commit landed on HEAD: it reaches the branch only if HEAD is it.
		if headErr != nil || head != sha {
			return overrunSave{}, &overrunSaveStageError{Stage: "push", Err: fmt.Errorf("HEAD is not on branch %s, so the WIP commit cannot be pushed to it", branch)}
		}
	} else if headErr != nil {
		return overrunSave{}, fmt.Errorf("read HEAD: %w", headErr)
	} else if head != sha {
		// A clean worktree whose HEAD is off the kept branch (a detached HEAD, or
		// another branch) is saved only if the branch already holds HEAD's
		// commits. Comparing the branch ref alone would call it saved while
		// commits reachable only from HEAD are lost with the sandbox.
		if held, err := g.IsAncestor(head, sha); err != nil || !held {
			return overrunSave{}, fmt.Errorf("HEAD holds commits branch %s does not, so they would be lost with the sandbox", branch)
		}
	}
	if !committed && originBranchSHA(g, branch) == sha {
		d.logger.Printf("overrun_guard: %s/%s: save read the %s, branch %s at %s", seat.Rig, seat.Polecat, overrunWorktreeLabel(g), branch, sha)
		return overrunSave{}, nil
	}
	pushSeat := seat
	pushSeat.Branch = branch
	if err := d.overrunPushBranch(pushSeat); err != nil {
		var diverged *overrunPushDivergedError
		if !errors.As(err, &diverged) {
			return overrunSave{}, &overrunSaveStageError{Stage: "push", Err: err}
		}
		// Origin holds a different history for the kept branch, and the push is
		// never forced: no retry of it can land. The saved head goes instead to
		// a new sha-suffixed ref, which a second rescue of the seat with a new
		// tip can never be ahead of, so the work reaches origin and the stop
		// counts the save as done. A rescue ref that already holds
		// other history refuses the push like any other refusal, and the stop
		// retries it.
		rescue := overrunRescueBranch(branch, sha)
		if rescueErr := g.Push("origin", sha+":refs/heads/"+rescue, false); rescueErr != nil {
			return overrunSave{}, &overrunSaveStageError{Stage: "push", Err: fmt.Errorf("rescue push of the saved head %s to %s, after origin refused %s: %w", sha, rescue, branch, rescueErr)}
		}
		d.logger.Printf("overrun_guard: %s/%s: origin refused the push of %s as diverged; pushed the saved head %s to the rescue branch %s, kept branch left as it was",
			seat.Rig, seat.Polecat, branch, sha, rescue)
		d.logger.Printf("overrun_guard: %s/%s: save read the %s, branch %s at %s", seat.Rig, seat.Polecat, overrunWorktreeLabel(g), branch, sha)
		return overrunSave{Head: sha, Committed: committed, Rescue: rescue}, nil
	}
	d.logger.Printf("overrun_guard: %s/%s: save read the %s, branch %s at %s", seat.Rig, seat.Polecat, overrunWorktreeLabel(g), branch, sha)
	return overrunSave{Head: sha, Committed: committed}, nil
}

// overrunSaveStageError is a save failure that names the step that failed,
// "read" for a sandbox seat read through a handle that is not its clone,
// "commit" or "push". Unwrap keeps the wrapped error matchable, so
// pushFailureReason still finds an *overrunPushDivergedError through it.
type overrunSaveStageError struct {
	Stage string
	Err   error
}

func (e *overrunSaveStageError) Error() string { return e.Err.Error() }
func (e *overrunSaveStageError) Unwrap() error { return e.Err }

// overrunFailedStage is the step a failed save named, or "" for a failure that is
// neither the commit nor the push (a read, a refusal of HEAD, a gone sandbox).
func overrunFailedStage(err error) string {
	var se *overrunSaveStageError
	if errors.As(err, &se) {
		return se.Stage
	}
	return ""
}

// overrunRescueBranch is the branch a diverged saved head is pushed to: the
// kept branch's name with the head's first seven characters, the name nuke's
// preserve uses. A sha-suffixed name is a new ref for every new tip, so a
// second rescue of the same seat is never a non-fast-forward.
func overrunRescueBranch(branch, sha string) string {
	suffix := sha
	if len(suffix) > 7 {
		suffix = suffix[:7]
	}
	return branch + "-" + suffix
}

// errOverrunNoWorktree is the answer a seat with no resolvable worktree gets
// from overrunSeatGit. The save and the dirty check refuse it, because they
// cannot see work it may hold; the push and the reset have nothing to do for
// it. Any other error from the seam is a failure neither may read as "nothing
// to do".
var errOverrunNoWorktree = errors.New("worktree cannot be resolved")

// errSandboxGone is what the save and the dirty check return when the seat's
// sandbox handle reports the sandbox gone (session.ErrNothingToPush). A
// vanished sandbox is never read as a clean tree or as nothing to save: the
// work may have gone with it.
var errSandboxGone = errors.New("sandbox is gone")

// errOriginReadUnknown is the answer overrunGoneSandboxOrigin gives when it
// cannot ask origin what it holds for the seat's branch: the read failed, the
// sandbox record named no branch, or the seat's worktree did not resolve. The
// stop counts it in overrunState.OriginReadFailures and holds the bead, because
// the sandbox is gone and only origin can say whether its work got out; at
// overrunOriginReadMaxAttempts it gives up, keeps the sandbox's record and
// hands the bead back with the reason and a high-severity item.
var errOriginReadUnknown = errors.New("origin could not be read")

// overrunSandboxGone maps the sandbox runner's "already gone" answer to
// errSandboxGone, keeping the runner's own error matchable. Any other error
// comes back unchanged, so a git failure stays what it is.
func overrunSandboxGone(err error) error {
	if err != nil && errors.Is(err, session.ErrNothingToPush) {
		return fmt.Errorf("%w: %w", errSandboxGone, err)
	}
	return err
}

// overrunSeatWorktree is the seat's worktree. One that cannot be resolved is
// errOverrunNoWorktree, never an empty answer: the save and the dirty check
// cannot see a worktree they cannot resolve, and that worktree may hold the
// seat's work.
func (d *Daemon) overrunSeatWorktree(seat overrunSeat) (string, error) {
	polecatsDir := filepath.Join(d.config.TownRoot, seat.Rig, "polecats")
	workDir := resolvePolecatWorktree(polecatsDir, seat.Polecat, seat.Rig)
	if workDir == "" {
		return "", fmt.Errorf("%w: %s/%s, so its work cannot be saved", errOverrunNoWorktree, seat.Rig, seat.Polecat)
	}
	return workDir, nil
}

// The labels a log line uses for the worktree a seat's git handle runs on, so a
// line that reports what the handle saw says which worktree it examined.
const (
	// overrunHostWorktreeLabel names the host worktree a host seat's handle runs
	// on.
	overrunHostWorktreeLabel = "host worktree"
	// overrunSandboxCloneLabel names the sandbox clone a sandbox seat's handle
	// runs on.
	overrunSandboxCloneLabel = "sandbox clone"
	// overrunUnlabeledWorktreeLabel names a handle that carries no label. It is
	// not the host worktree: a handle nobody labeled may be any worktree, so the
	// line says so instead of naming one.
	overrunUnlabeledWorktreeLabel = "unlabeled worktree"
)

// labeledDaemonGit is a seat's git handle carrying the label of the worktree
// it runs on. labelOverrunHostGit and labelOverrunSandboxGit wrap the handle in
// one at the moment overrunSeatGit and overrunSandboxGit build it, so the label
// comes from the same decision that picked the handle and cannot disagree with
// it.
type labeledDaemonGit struct {
	daemonGit
	label string
}

// worktreeLabel is the kind of worktree the handle runs on.
func (g labeledDaemonGit) worktreeLabel() string { return g.label }

// GitDir is the git directory of the worktree the handle runs on, so a labeled
// handle answers the question its unlabeled handle would. A handle that cannot
// answer it is an error, never an empty directory.
func (g labeledDaemonGit) GitDir() (string, error) {
	reader, ok := g.daemonGit.(interface{ GitDir() (string, error) })
	if !ok {
		return "", fmt.Errorf("the %s handle cannot read its git directory", g.label)
	}
	return reader.GitDir()
}

// AddedLinesSince counts the lines the handle's worktree adds over base through
// the handle it wraps, so a labeled handle answers the question its unlabeled
// handle would. A handle that cannot count added lines is an error,
// never a zero count: a zero reads as a seat that added nothing.
func (g labeledDaemonGit) AddedLinesSince(base string) (int, error) {
	counter, ok := g.daemonGit.(addedLinesCounter)
	if !ok {
		return 0, fmt.Errorf("the %s handle cannot count added lines", g.label)
	}
	return counter.AddedLinesSince(base)
}

// labelOverrunHostGit labels a host seat's handle as the host worktree.
func labelOverrunHostGit(g daemonGit) daemonGit {
	return labeledDaemonGit{daemonGit: g, label: overrunHostWorktreeLabel}
}

// labelOverrunSandboxGit labels a sandbox seat's in-sandbox handle as the
// sandbox clone.
func labelOverrunSandboxGit(g daemonGit) daemonGit {
	return labeledDaemonGit{daemonGit: g, label: overrunSandboxCloneLabel}
}

// overrunWorktreeLabel names the worktree the seat's git handle g runs on, as
// the label overrunSeatGit's handle carries: the sandbox clone for a sandbox
// seat, the host worktree for a host seat. A handle with no label is
// overrunUnlabeledWorktreeLabel, never the host worktree.
func overrunWorktreeLabel(g daemonGit) string {
	if labeled, ok := g.(interface{ worktreeLabel() string }); ok {
		return labeled.worktreeLabel()
	}
	return overrunUnlabeledWorktreeLabel
}

// overrunSeatGit is the one seam that picks the git handle the overrun stop's
// save, dirty check, push and reset run over. A seat with a sandbox record gets
// the in-sandbox handle on its clone directory, so the same save, push and
// reset code runs inside the sandbox; every other seat gets its host worktree's
// handle. The handle carries the label of the worktree it runs on (see
// overrunWorktreeLabel), so a log line can name the one it examined. A host
// worktree that cannot be resolved is errOverrunNoWorktree, never a nil handle:
// the caller cannot save work it cannot see. A sandbox seat whose sandbox cannot
// be seen is an error too, never its host handle (see overrunSandboxGit for the
// refusals).
func (d *Daemon) overrunSeatGit(seat overrunSeat) (daemonGit, error) {
	if d.overrunSeatGitFn != nil {
		return d.overrunSeatGitFn(seat)
	}
	if g, sandboxed, err := d.overrunSandboxGit(seat); err != nil || sandboxed {
		return g, err
	}
	workDir, err := d.overrunSeatWorktree(seat)
	if err != nil {
		return nil, err
	}
	return labelOverrunHostGit(d.gitAt(workDir)), nil
}

// overrunSandboxGit is the git handle of a seat that runs in a sandbox: a Git
// over the in-sandbox runner, in the clone directory its record names, so the
// save, the dirty check, the push and the reset see the sandbox's work and not
// the host stub, which stays at main. The handle comes back labeled
// overrunSandboxCloneLabel, so a log line naming the worktree says which one
// this is.
//
// A seat with no sandbox record is a host seat: false and no error, and it keeps
// its host worktree. The bool is true only with a handle; every error comes back
// with false, so the caller checks the error first. A record that cannot be
// read, a record that names no clone directory and a runner that is not linked
// are errors, never the host stub: the stub reads a clean tree and the seat's
// work would be called saved while it dies with the sandbox.
func (d *Daemon) overrunSandboxGit(seat overrunSeat) (daemonGit, bool, error) {
	sb, err := d.overrunSandboxSession(seat)
	if err != nil || sb.Session == "" {
		return nil, false, err
	}
	// The in-sandbox runner cannot tell a branch from another argument, so a
	// branch name it would be handed is refused here, before any git call runs
	// in the sandbox. An empty branch is not refused: the save reads it from
	// the clone itself, which answers a name git made.
	if seat.Branch != "" && !session.ValidCloneBranch(seat.Branch) {
		return nil, false, fmt.Errorf("sandbox %s: branch %q is not a branch name, so the seat's work cannot be pushed", sb.Session, seat.Branch)
	}
	rec := sb.Record
	if !sb.Read {
		read, sandboxed, err := d.readSandboxRecordFor(d.config.TownRoot, sb.Session)
		if err != nil {
			return nil, false, overrunRecordReadError(sb.Session, err)
		}
		if !sandboxed {
			return nil, false, nil
		}
		rec = read
	}
	if !validSandboxCloneDir(rec.WorkDir) {
		return nil, false, fmt.Errorf("sandbox %s: its record names no usable clone directory (%q), so its work cannot be saved", sb.Session, rec.WorkDir)
	}
	runner, err := d.sandboxGitRunnerFor(rec)
	if err != nil {
		return nil, false, fmt.Errorf("sandbox %s: no in-sandbox git runner, so its work cannot be saved: %w", sb.Session, err)
	}
	return labelOverrunSandboxGit(git.NewGitWithRemoteExec(rec.WorkDir, sandboxGitExec(runner), session.SandboxTownRootPath())), true, nil
}

// validSandboxCloneDir reports whether dir can be handed to the in-sandbox
// runner as a clone directory: absolute, with no control character (below 0x20
// or 0x7f), no ".." element, and no element starting with "-", which an argument
// parser reads as an option. So a record cannot steer a git call out of the
// sandbox's own tree or pass it an option. Spaces, quotes and other printable
// characters are valid: the rescue command quotes them.
func validSandboxCloneDir(dir string) bool {
	if dir == "" || !path.IsAbs(dir) {
		return false
	}
	// Every byte of a multi-byte UTF-8 character is 0x80 or above, so a byte
	// check finds every control character.
	for i := 0; i < len(dir); i++ {
		if c := dir[i]; c < 0x20 || c == 0x7f {
			return false
		}
	}
	for _, elem := range strings.Split(dir, "/") {
		if elem == ".." || strings.HasPrefix(elem, "-") {
			return false
		}
	}
	return true
}

// sandboxGitRunnerFor is the in-sandbox git runner for rec: sandboxGitRunnerFn's
// when a test set one, else session.SandboxGitRunner's.
func (d *Daemon) sandboxGitRunnerFor(rec session.SandboxRecord) (func(dir string, args ...string) ([]byte, error), error) {
	if d.sandboxGitRunnerFn != nil {
		return d.sandboxGitRunnerFn(d.config.TownRoot, rec)
	}
	return session.SandboxGitRunner(d.config.TownRoot, rec)
}

// overrunWorktreeDirty reports whether the seat's worktree holds uncommitted
// work now. A status that cannot be read is an error, never clean, and a
// sandbox that reports it is gone is errSandboxGone.
func (d *Daemon) overrunWorktreeDirty(seat overrunSeat) (bool, error) {
	g, err := d.overrunSeatGit(seat)
	if err != nil {
		return false, err
	}
	status, err := g.Status()
	if err != nil {
		return false, overrunSandboxGone(fmt.Errorf("read status of %s/%s: %w", seat.Rig, seat.Polecat, err))
	}
	return !status.Clean, nil
}

// overrunRecordState is what the stop knows of a seat's sandbox record. The
// zero value is overrunRecordUnknown, so a lookup or read that did not answer
// keeps the late check.
type overrunRecordState int

const (
	overrunRecordUnknown overrunRecordState = iota
	// overrunRecordGone: the seat is a sandbox seat with no record, so an earlier
	// pass removed its sandbox.
	overrunRecordGone
	overrunRecordPresent
)

// overrunSandboxRecordState reports whether the seat's sandbox record is gone.
// Only overrunRecordGone lets step 2a skip the late check: a failed lookup or
// read, a seat that is not openshell and an unnamed session are unknown, and a
// seat no record names or whose record reads absent is gone.
func (d *Daemon) overrunSandboxRecordState(seat overrunSeat) overrunRecordState {
	if _, sandboxed, err := (&patrolScanHost{d: d}).openshellSeat(seat.Rig, seat.Polecat); err != nil || !sandboxed {
		return overrunRecordUnknown
	}
	sb, err := d.overrunSandboxSession(seat)
	switch {
	case err != nil, sb.Unnamed:
		return overrunRecordUnknown
	case sb.NoRecord:
		return overrunRecordGone
	case sb.Read:
		return overrunRecordPresent
	}
	_, present, err := d.readSandboxRecordFor(d.config.TownRoot, sb.Session)
	switch {
	case err != nil:
		return overrunRecordUnknown
	case !present:
		return overrunRecordGone
	}
	return overrunRecordPresent
}

// overrunTipAddsNothing reports whether tip adds no patch origin lacks: its
// commits are already in the commit origin holds now for the branch, or in the
// commit origin holds now for its default branch. Both come from ls-remote, so
// a stale remote-tracking ref cannot pass for origin's content. Only a positive
// answer counts — an origin that cannot be asked, or a history git cannot
// compare, answers false, and the seat stays paused rather than released over
// work that may exist only in the worktree.
func overrunTipAddsNothing(g daemonGit, tip, originSHA string) bool {
	var upstreams []string
	if originSHA != "" {
		upstreams = append(upstreams, originSHA)
	}
	if defaultBranch := g.RemoteDefaultBranch(); defaultBranch != "" {
		if sha := originBranchSHA(g, defaultBranch); sha != "" {
			upstreams = append(upstreams, sha)
		}
	}
	for _, upstream := range upstreams {
		if overrunTipInHistory(g, tip, upstream) {
			return true
		}
	}
	return false
}

// overrunTipInHistory reports whether every commit tip carries is already in
// upstream, by ancestry first and then by patch identity (git cherry's "-"
// lines mark a patch upstream already has). A comparison git cannot make is
// not a match.
func overrunTipInHistory(g daemonGit, tip, upstream string) bool {
	if tip == upstream {
		return true
	}
	if ancestor, err := g.IsAncestor(tip, upstream); err == nil && ancestor {
		return true
	}
	out, err := g.Cherry(upstream, tip)
	if err != nil {
		return false
	}
	return git.CountCherryUnmergedCommits(out) == 0
}

// overrunTipContained reports whether every commit tip carries is in
// upstream's history: the tip is upstream, or an ancestor of it. Patch
// identity is not enough: it finds the tip's changes upstream without the
// commits themselves, which a forced branch delete drops.
func overrunTipContained(g daemonGit, tip, upstream string) bool {
	if tip == upstream {
		return true
	}
	ancestor, err := g.IsAncestor(tip, upstream)
	return err == nil && ancestor
}

// overrunOriginCommitHeld reports whether the worktree's repository holds
// origin's commit for branch, fetching the branch when it does not: the
// ancestry and patch tests need the object, so a worktree that lagged origin
// would otherwise find nothing to compare and leave a released seat behind.
// The fetch names no destination ref, so no branch or remote-tracking ref
// moves: callers pass a branch origin has just listed as refs/heads/<branch>,
// and git's ref rules admit no ':' in a branch name. A read or fetch that
// fails is false, because a comparison that cannot be made is not a
// confirmation.
func overrunOriginCommitHeld(g daemonGit, branch, origin string) bool {
	held, err := g.HasObject(origin)
	if err != nil {
		return false
	}
	if held {
		return true
	}
	if err := g.FetchRefspecWithTimeout("origin", "refs/heads/"+branch, git.RemoteQueryTimeout); err != nil {
		return false
	}
	return true
}

// overrunResetWorktree is the resetWorktree seam: it puts a released seat's
// worktree back to its idle state, detached at origin's default branch, once
// the push is confirmed. Confirmed means origin, asked now with ls-remote,
// holds the commit the worktree's HEAD is on, or a history carrying every
// patch of it (the ancestry-then-patch test the push step uses), and the
// worktree holds nothing uncommitted and no stash. Anything else — no
// worktree or branch, a branch already gone, origin unreachable or holding a
// history without the tip, HEAD off the branch, work at risk — leaves the
// worktree untouched and returns nil: the push step already stands for the
// branch, and the seat reads as it did before this reset existed.
//
// The branch is force-deleted only when origin's history holds the tip's
// commits, so the delete loses none of them; a tip origin holds by patch
// identity alone is detached from but kept, because its commits are not in
// origin and the branch is what keeps them reachable.
//
// A git handle the seam cannot pick for any other reason is an error, so a
// failure to reach the worktree is not read as nothing to reset.
func (d *Daemon) overrunResetWorktree(seat overrunSeat) error {
	who := seat.Rig + "/" + seat.Polecat
	g, err := d.overrunSeatGit(seat)
	if err != nil {
		if !errors.Is(err, errOverrunNoWorktree) {
			return fmt.Errorf("pick the seat's git handle: %w", err)
		}
		// A seat with no worktree has nothing to reset, the answer this step
		// has always given it.
		return nil
	}
	branch := seat.Branch
	if branch == "" || branch == "(unknown)" {
		current, err := g.CurrentBranch()
		if err != nil {
			return nil
		}
		branch = current
	}
	if branch == "" || branch == "HEAD" {
		return nil
	}
	tip, err := g.Rev("refs/heads/" + branch)
	if err != nil || tip == "" {
		return nil
	}
	if head, err := g.Rev("HEAD"); err != nil || head != tip {
		d.logger.Printf("overrun_guard: %s: HEAD is not on branch %s; worktree left as it is (in the %s)", who, branch, overrunWorktreeLabel(g))
		return nil
	}
	// An origin that cannot be asked, like one holding no such branch, answers
	// "": no history git can compare is not a confirmation either, so both
	// refuse here rather than handing the helper an empty ref and relying on
	// git to reject it. A worktree that lags origin's head is fetched first: a
	// comparison needs origin's commit locally, and a fetch that fails is no
	// confirmation.
	origin := originBranchSHA(g, branch)
	if origin == "" || (origin != tip && !overrunOriginCommitHeld(g, branch, origin)) || !overrunTipInHistory(g, tip, origin) {
		d.logger.Printf("overrun_guard: %s: origin does not hold %s at %s (origin has %s); worktree left as it is (in the %s)", who, branch, tip, overrunOriginTipLabel(origin), overrunWorktreeLabel(g))
		return nil
	}
	contained := overrunTipContained(g, tip, origin)
	if status := overrunCleanupStatus(g); status != string(polecat.CleanupClean) {
		d.logger.Printf("overrun_guard: %s: worktree is %s; left as it is (in the %s)", who, status, overrunWorktreeLabel(g))
		return nil
	}
	base := g.CleanDefaultBranchBaseRef("origin", g.RemoteDefaultBranch())
	if strings.HasPrefix(base, "upstream/") {
		// A fork clone may never have fetched upstream/<default>: detach at
		// origin's copy of the default branch instead, and log that it did.
		if rev, err := g.Rev(base); err != nil || rev == "" {
			fallback := "origin/" + strings.TrimPrefix(base, "upstream/")
			if err == nil {
				err = fmt.Errorf("empty answer")
			}
			d.logger.Printf("overrun_guard: %s: %s does not resolve (%v); worktree reset to %s instead (in the %s)", who, base, err, fallback, overrunWorktreeLabel(g))
			base = fallback
		}
	}
	if err := g.CheckoutDetach(base); err != nil {
		return fmt.Errorf("detach at %s: %w", base, err)
	}
	if !contained {
		d.logger.Printf("overrun_guard: %s: worktree reset to %s, branch %s kept: origin's history carries its patches under other commits, not the commit %s itself (in the %s)", who, base, branch, tip, overrunWorktreeLabel(g))
		return nil
	}
	if err := g.DeleteBranch(branch, true); err != nil {
		return fmt.Errorf("delete branch %s: %w", branch, err)
	}
	extra := ""
	if overrunWorktreeLabel(g) != overrunSandboxCloneLabel {
		if _, ok, err := (&patrolScanHost{d: d}).openshellSeat(seat.Rig, seat.Polecat); err == nil && ok {
			extra = "; host stub of a sandbox seat, not the seat's work"
		}
	}
	d.logger.Printf("overrun_guard: %s: worktree reset to %s, branch %s dropped: the local branch of the %s, its tip %s, the commit origin still holds for that branch %s%s (in the %s)",
		who, base, branch, overrunWorktreeLabel(g), tip, origin, extra, overrunWorktreeLabel(g))
	return nil
}

// overrunFinishedOnOrigin is the finishedOnOrigin seam: the commit origin holds
// for the seat's kept branch when that commit was made after the bead's
// dispatch clock began, "" otherwise. originHeadSince decides it.
//
// A seat with no worktree or branch answers "": there is no branch to judge.
func (d *Daemon) overrunFinishedOnOrigin(seat overrunSeat) string {
	g, branch, target, ok := d.overrunKeptBranch(seat)
	if !ok {
		return ""
	}
	return originHeadSince(g, branch, target, seat.SlingAt)
}

// overrunUnchangedOnOrigin is the unchangedOnOrigin seam: the commit origin
// holds for the seat's kept branch when the seat resumed that head at its
// sling, "" otherwise. originHeadResumed decides it.
func (d *Daemon) overrunUnchangedOnOrigin(seat overrunSeat) string {
	g, branch, target, ok := d.overrunKeptBranch(seat)
	if !ok {
		return ""
	}
	return originHeadResumed(g, branch, target, seat.SlingAt)
}

// overrunKeptBranch is the worktree reader, branch and target the origin reads
// judge a seat's kept branch by. ok is false when the seat has no worktree or
// branch to judge, or the rig names no target: each of those answers "".
func (d *Daemon) overrunKeptBranch(seat overrunSeat) (daemonGit, string, string, bool) {
	polecatsDir := filepath.Join(d.config.TownRoot, seat.Rig, "polecats")
	workDir := resolvePolecatWorktree(polecatsDir, seat.Polecat, seat.Rig)
	if workDir == "" {
		return nil, "", "", false
	}
	g := d.gitAt(workDir)
	branch := seat.Branch
	if branch == "" {
		current, err := g.CurrentBranch()
		if err != nil {
			return nil, "", "", false
		}
		branch = current
	}
	if branch == "" || branch == "HEAD" {
		return nil, "", "", false
	}
	// The target the landing worker watches for the rig: the rig's configured
	// default branch, else main. A rig whose config.json does not decode names
	// no target, so the stop cannot tell finished work from a branch that
	// target already holds and answers "": needs-split is the safe path.
	target, err := rigDefaultBranch(filepath.Join(d.config.TownRoot, seat.Rig))
	if err != nil {
		return nil, "", "", false
	}
	return g, branch, target, true
}

// originHeadSince is the finishedOnOrigin read: the commit origin holds for
// branch when it was committed after slingAt and the worktree's branch tip is
// that commit or an ancestor of it, "" otherwise.
//
// The tip need not be origin's head. A sandbox seat pushes from its own clone
// while this reads the host worktree, which can lag it, so origin holds commits
// above the tip: that is the seat's finished work. A tip that is not an
// ancestor of origin's head is not in origin's history, so the branch is no
// finished branch.
//
// A head the target already contains is no work: a branch cut from the target
// at the spawn holds the target's commit and nothing of its own, so resuming it
// would run a session on an empty branch. The target is the branch
// the landing worker lands onto for the rig; its commit is read from origin and
// made local with the same destinationless fetch the head uses, then tested as
// an ancestor of the head's origin commit. A head origin holds above the target
// still answers as finished work.
//
// The head's object may be absent from the worktree, so the branch is fetched
// into no destination ref — no branch or remote-tracking ref moves and the
// working tree is untouched — before the ancestry test, which needs the object.
// The refspec is built from a name origin has already listed as
// refs/heads/<branch>, and git's ref rules admit no ':' there, so it cannot
// carry a destination of its own.
//
// The committer time is read, not the author time: the author date can be set
// freely while the committer date belongs to the operation that wrote the
// commit. A seat that rebases or cherry-picks stamps a head produced by the
// run, and a head merely resumed keeps the time it was pushed with.
//
// A branch origin lacks, an origin that cannot be asked, a fetch that fails, a
// head whose committer time cannot be read, an unknown sling time and a target
// ref the stop cannot read all answer "": the stop then takes the needs-split
// path, whose attention item asks for the operator look.
func originHeadSince(g daemonGit, branch, target string, slingAt time.Time) string {
	tip, err := g.Rev("refs/heads/" + branch)
	if err != nil || tip == "" {
		return ""
	}
	origin := originBranchSHA(g, branch)
	if origin == "" {
		return ""
	}
	// A head committed before the sling is the branch the seat resumed, not
	// work this run produced. An unknown sling time cannot tell the two apart,
	// so it answers "" like an old head: needs-split is the safe hand-back.
	if slingAt.IsZero() {
		return ""
	}
	if origin != tip {
		held, err := g.HasObject(origin)
		if err != nil {
			return ""
		}
		if !held {
			if err := g.FetchRefspecWithTimeout("origin", "refs/heads/"+branch, git.RemoteQueryTimeout); err != nil {
				return ""
			}
		}
		if ancestor, err := g.IsAncestor(tip, origin); err != nil || !ancestor {
			return ""
		}
	}
	// A head the target already contains is not work this seat produced, and
	// resuming it would start the next polecat on an empty branch. An
	// unreadable target is no answer either way, so it takes the same safe
	// path as a contained head.
	targetSHA := originBranchSHA(g, target)
	if targetSHA == "" {
		return ""
	}
	held, err := g.HasObject(targetSHA)
	if err != nil {
		return ""
	}
	if !held {
		if err := g.FetchRefspecWithTimeout("origin", "refs/heads/"+target, git.RemoteQueryTimeout); err != nil {
			return ""
		}
	}
	// Equal is an ancestor here: git's merge-base test is true for a commit
	// against itself, so a head sitting on the target's tip answers "".
	if contained, err := g.IsAncestor(origin, targetSHA); err != nil || contained {
		return ""
	}
	at, err := g.CommitTime(origin)
	if err != nil || !at.After(slingAt) {
		return ""
	}
	return origin
}

// originHeadResumed is the resumedHead read: origin's head for branch when the
// seat only resumed it at slingAt. A head the seat produced answers "" here
// and a head it only resumed answers its sha; an unknown sling time answers
// "". originHeadSince's checks apply, with the committer time required not
// after slingAt.
func originHeadResumed(g daemonGit, branch, target string, slingAt time.Time) string {
	if slingAt.IsZero() {
		return ""
	}
	sha := originHeadSince(g, branch, target, time.Unix(1, 0))
	if sha == "" {
		return ""
	}
	if at, err := g.CommitTime(sha); err != nil || at.After(slingAt) {
		return ""
	}
	return sha
}

// overrunPushDivergedError is a push origin rejected because it holds history
// for the branch that the local branch does not contain. No retry changes
// that, and the push is never forced, so the stop gives up on it at once.
type overrunPushDivergedError struct {
	Branch    string
	OriginSHA string // empty when origin could not be asked
	Err       error
}

func (e *overrunPushDivergedError) Error() string {
	return fmt.Sprintf("push %s: %s: %v", e.Branch, e.reason(), e.Err)
}

func (e *overrunPushDivergedError) Unwrap() error { return e.Err }

// reason is the hand-back note's account of the rejection.
func (e *overrunPushDivergedError) reason() string {
	if e.OriginSHA == "" {
		return "origin holds a different history for this branch (origin sha unknown)"
	}
	return "origin holds a different history for this branch (origin sha " + e.OriginSHA + ")"
}

// isNonFastForwardPush reports whether err is git's non-fast-forward
// rejection, worded "non-fast-forward" when git knows the remote ref's history
// and "fetch first" when it knows only that the ref moved.
//
// It differs from the same-named predicate in internal/git/git.go, which reads
// only a *git.GitError from the local runner. A sandbox seat's push is run
// through session exec and comes back as text with no GitError
// (backend_openshell_ops.go), so this predicate also reads the message, one
// segment at a time: refusalLine (internal/session/branchrelation.go) joins
// git's output lines with " | ", so a [rejected] segment is only a segment
// after splitting on that separator too.
func isNonFastForwardPush(err error) bool {
	if err == nil {
		return false
	}
	var ge *git.GitError
	if errors.As(err, &ge) && (strings.Contains(ge.Stderr, "non-fast-forward") || strings.Contains(ge.Stderr, "fetch first")) {
		return true
	}
	// Only a plain [rejected] segment carrying git's wording is a moved ref.
	// A [remote rejected] segment is a different refusal: the
	// hook or the server declined it, and no rescue is due, so it wins over
	// any [rejected] segment beside it.
	sawRejected := false
	for _, segment := range strings.Split(strings.ReplaceAll(err.Error(), " | ", "\n"), "\n") {
		if strings.Contains(segment, "[remote rejected]") {
			return false
		}
		if strings.Contains(segment, "[rejected]") &&
			(strings.Contains(segment, "non-fast-forward") || strings.Contains(segment, "fetch first")) {
			sawRejected = true
		}
	}
	return sawRejected
}

// originBranchSHA is the commit origin holds for branch, or "" when origin
// cannot be asked or does not have it.
func originBranchSHA(g daemonGit, branch string) string {
	sha, _, err := originBranchRead(g, branch)
	if err != nil {
		return ""
	}
	return sha
}

// overrunOriginTipLabel is origin's tip as a log line prints it: "none" when
// origin holds no commit for the branch, so the line never reads "(origin has )".
func overrunOriginTipLabel(origin string) string {
	if origin == "" {
		return "none"
	}
	return origin
}

// errOriginNoCommit is originBranchRead's error for a listing that names the ref
// with no hash: origin's answer, not a failed read.
var errOriginNoCommit = errors.New("the listing names the branch with no commit hash")

// originBranchRead is origin's answer for branch. held reports whether origin
// listed the branch, and is decided by the listing naming the ref, never by its
// hash's text: a listing that names the ref with no hash is an answer too
// malformed to read as held or absent, so it is the error, which wraps
// errOriginNoCommit. Origin may answer that it has no such branch
// (held false, no error), and a read that fails is the error. The stop reads the
// error where an unknown answer must not pass for an absent branch.
func originBranchRead(g daemonGit, branch string) (sha string, held bool, err error) {
	ref := "refs/heads/" + branch
	refs, err := g.ListRemoteRefsWithHashes("origin", ref)
	if err != nil {
		return "", false, fmt.Errorf("read origin's %s: %w", ref, err)
	}
	for _, r := range refs {
		if r.Name != ref {
			continue
		}
		if r.Hash == "" {
			return "", false, fmt.Errorf("read origin's %s: %w", ref, errOriginNoCommit)
		}
		return r.Hash, true, nil
	}
	return "", false, nil
}

// overrunHookDeclined is the text git prints when a server's pre-receive hook
// refuses a push; a retry gets the same refusal.
const overrunHookDeclined = "pre-receive hook declined"

// overrunHookRefused reports whether a save's error is such a refusal, which a
// save gives up on at once rather than retrying toward overrunSaveMaxAttempts.
func overrunHookRefused(err error) bool {
	return strings.Contains(err.Error(), overrunHookDeclined)
}

// pushFailureReason is why a push failed, on one line and bounded, for the
// hand-back note and the saved state.
func pushFailureReason(err error) string {
	var diverged *overrunPushDivergedError
	if errors.As(err, &diverged) {
		return diverged.reason()
	}
	return oneLineReason(err)
}

// oneLineReason is an error's text as one bounded line, for a log line, an
// escalation or a saved note. A git error carries the command's captured
// output, which can run to many lines, so the text is collapsed to one line and
// cut at a length a reader can take in. A git error can also quote a remote
// URL or a credential, so the text is scrubbed before the cut: a token that
// straddles the cut is then redacted whole, not left as a prefix.
func oneLineReason(err error) string {
	const maxLen = 300
	msg := land.ScrubText(tierSweepRedactURLs(err.Error()))
	if len(msg) > maxLen {
		msg = msg[:maxLen] + "..."
	}
	return msg
}

// overrunWorktreePath is where the seat's kept branch lives: its resolved
// worktree, else the seat's polecat directory.
func (d *Daemon) overrunWorktreePath(seat overrunSeat) string {
	polecatsDir := filepath.Join(d.config.TownRoot, seat.Rig, "polecats")
	if dir := resolvePolecatWorktree(polecatsDir, seat.Polecat, seat.Rig); dir != "" {
		return dir
	}
	return filepath.Join(polecatsDir, seat.Polecat)
}

// overrunResetAgentBead resets the stopped seat's agent bead the way gt polecat
// nuke does (hook_bead cleared, agent_state nuked), so the pool roster stops
// counting the seat as dead-hooked. A bead that is missing or no longer names
// seat.Bead is left alone: it was reset already, or the seat took new work.
func (d *Daemon) overrunResetAgentBead(seat overrunSeat) error {
	id := beads.PolecatBeadIDWithPrefix(beads.GetPrefixForRig(d.config.TownRoot, seat.Rig), seat.Rig, seat.Polecat)
	return resetOverrunAgentBead(beads.New(d.config.TownRoot), id, seat.Bead)
}

// resetOverrunAgentBead is overrunResetAgentBead over c: it resets agent bead
// id only while its hook_bead is still bead.
func resetOverrunAgentBead(c beads.Client, id, bead string) error {
	_, err := beads.ResetAgentBeadWhileHooked(c, id, bead, "overrun stop")
	return err
}

// overrunClearClaim gives back the claim the released seat's intent record
// still holds for the handed-back bead, so a later reader does not see it.
// It runs after the retire ends the hold, since ClearClaim refuses a held
// record; a record that no longer holds the claim is left alone.
func (d *Daemon) overrunClearClaim(seat overrunSeat) error {
	iseat := intent.Seat{Rig: seat.Rig, Role: constants.RolePolecat, Name: seat.Polecat}
	_, err := intent.ClearClaim(d.config.TownRoot, iseat, seat.Bead, overrunActor, d.clk().Now())
	return err
}

// overrunRecordCleanupStatus records what a live probe of the released seat's
// worktree finds on the seat's intent record, so a later `gt polecat nuke` does
// not refuse the seat it was told to release for a cleanup_status=<missing> the
// release itself created. The push runs before the hand-back, so a
// seat with a branch has it on origin by then; a seat on a detached HEAD has no
// branch to push, and the probe's unpushed count is what records its commits as
// at risk. A seat with no worktree has nothing to record.
func (d *Daemon) overrunRecordCleanupStatus(seat overrunSeat) error {
	polecatsDir := filepath.Join(d.config.TownRoot, seat.Rig, "polecats")
	workDir := resolvePolecatWorktree(polecatsDir, seat.Polecat, seat.Rig)
	if workDir == "" {
		d.logger.Printf("overrun_guard: %s/%s: no worktree to read a cleanup status from", seat.Rig, seat.Polecat)
		return nil
	}
	iseat := supervisor.IntentSeat(supervisor.SeatIn(d.prefixRegistry(), seat.Rig, constants.RolePolecat, seat.Polecat))
	return recordOverrunCleanupStatus(d.config.TownRoot, iseat,
		overrunCleanupStatus(d.gitAt(workDir)), d.clk().Now(), d.logger)
}

// overrunCleanupStatus is the status a live probe of g's worktree supports:
// what the nuke preflight reads to decide whether removing the seat would lose
// work. A probe that cannot answer is unknown — the value a nuke reads the same
// way it reads a missing one — never clean.
func overrunCleanupStatus(g daemonGit) string {
	work, err := g.CheckUncommittedWork()
	if err != nil {
		return string(polecat.CleanupUnknown)
	}
	switch {
	case work.HasUncommittedChanges && !work.CleanExcludingRuntime():
		return string(polecat.CleanupUncommitted)
	case work.StashCount > 0:
		return string(polecat.CleanupStash)
	case work.UnpushedCommits > 0:
		// The push step names a branch, so a detached HEAD (or any push that
		// gave up) leaves its commits on this worktree alone: failing closed
		// here is what keeps a nuke from removing them.
		return string(polecat.CleanupUnpushed)
	}
	return string(polecat.CleanupClean)
}

// recordOverrunCleanupStatus is overrunRecordCleanupStatus over the town tree:
// it writes status onto iseat's intent record, where the agent bead's readers
// move, and returns a failed write for the caller to log.
func recordOverrunCleanupStatus(townRoot string, iseat intent.Seat, status string, now time.Time, logger *log.Logger) error {
	// The stop parks the seat before this write, so a seat with no record here
	// is one something else removed — a nuke — and SetCleanupStatus would build
	// one from the zero-value record and put the seat back as running.
	if _, err := os.Lstat(iseat.Path(townRoot)); errors.Is(err, os.ErrNotExist) {
		logger.Printf("overrun_guard: %s: no intent record to carry the cleanup status %q", iseat, status)
		return nil
	}
	return intent.SetCleanupStatus(townRoot, iseat, status, overrunActor, now)
}

// overrunStopLapsed reports why a stop that began on an earlier tick no longer
// owns its seat: the pause marker is gone (an operator resumed the seat) or a
// session is running on it. Either way the bead may belong to that session,
// and handing it back would release work in progress.
//
// Before the session is stopped (sessionStopped false) a running session is the
// one being stopped, so only the pause marker is read.
func (d *Daemon) overrunStopLapsed(seat overrunSeat, sessionStopped bool) (string, error) {
	paused, _, err := agentpause.IsPaused(d.config.TownRoot, seat.Rig, constants.RolePolecat, seat.Polecat)
	if err != nil {
		return "", fmt.Errorf("read pause marker: %w", err)
	}
	if !paused {
		return "the pause marker is gone", nil
	}
	if !sessionStopped {
		return "", nil
	}
	sessionName := session.PolecatSessionName(d.prefixRegistry().PrefixForRig(seat.Rig), seat.Polecat)
	alive, err := d.tmux.HasSession(sessionName)
	if err != nil {
		return "", fmt.Errorf("check session %s: %w", sessionName, err)
	}
	if alive {
		return "a session is running on the seat", nil
	}
	return "", nil
}

// overrunSubmittedNow reads the seat's submitted state fresh: a live exiting
// heartbeat, or a work bead that is gt:ready-to-land. A bead read that fails
// answers no, as workBeadStillSubmitted does: the hand-back's own bd write
// fails when bd is down.
func (d *Daemon) overrunSubmittedNow(seat overrunSeat) bool {
	sessionName := session.PolecatSessionName(d.prefixRegistry().PrefixForRig(seat.Rig), seat.Polecat)
	if d.gtDoneInFlight(sessionName) {
		return true
	}
	still, known := d.workBeadStillSubmitted(seat.Rig, seat.Bead)
	return known && still
}

// overrunStopSession stops the seat's session through the supervisor, the
// town's one kill path: a town or rig e-stop refuses the stop,
// as it refuses every other automatic kill, with the supervisor's refusal
// text, and the seat's record gets the action line every stop writes. The
// park this stop wrote itself (step 1) does not refuse it — that park is
// what keeps scanners off the seat while the stop runs. A session that is
// already gone is a stop that has happened: killing a missing session
// succeeds.
func (d *Daemon) overrunStopSession(seat overrunSeat) error {
	supSeat := supervisor.SeatIn(d.prefixRegistry(), seat.Rig, constants.RolePolecat, seat.Polecat)
	return d.sup().KillOwnPark(supSeat, overrunStopReason(seat), overrunActor)
}

// overrunSandboxDivergedNote is the hand-back sentence for a sandbox whose push
// origin refused as diverged: it names the sandbox and both heads, and says
// what is kept and who releases the seat.
func overrunSandboxDivergedNote(diverged *session.BranchDivergedError, who string) string {
	sandbox := diverged.Sandbox
	if sandbox == "" {
		sandbox = "(unnamed)"
	}
	return fmt.Sprintf("The seat's sandbox %s holds branch %s diverged from origin: the sandbox's head is %s and origin's is %s, "+
		"and nothing is forced. The sandbox and the worktree are kept as they were, and %s stays paused until an operator "+
		"reconciles the two heads and runs gt agent resume.",
		sandbox, diverged.Branch, diverged.Local, diverged.Remote, who)
}

// errSandboxRecordCorrupt is a sandbox record that does not parse. The stop
// keeps the sandbox and hands the bead back with a note (overrunStop, step 2b);
// an unreadable file (an I/O error) is not this, and holds the stop as a refused
// push does, since a retry may read it.
var errSandboxRecordCorrupt = errors.New("sandbox record is corrupt")

// overrunRemoveSandbox removes the sandbox a stopped seat ran in, pushing its
// commits first (polecat.RemoveStoppedSandbox). The pusher is the caller's: the
// production seam passes the linked openshell hook, because this step runs the
// push itself to read its answer (below). A nil pusher is refused with the
// sandbox kept, since the answer would be unknown. A nil deleter is the linked
// hook, as the removal resolves it. No record found means nothing to remove and
// the stop proceeds: a host seat has no record. A record that cannot be read
// holds the stop, as a refused push does, and so does a lookup that cannot tell
// which record is the seat's. A refused step names the sandbox in its error,
// which the stop logs.
//
// The seat's record is read once and passed down, so the push and the delete
// act on the record the stop classified rather than one read again after it.
// The lookup of an unlisted rig reads the record to find it (overrunSandbox);
// a listed rig's record is read here.
//
// The push runs here rather than inside the removal, which then replays its
// answer, so the stop sees a sandbox that has gone itself: the removal alone
// treats that answer as nothing to lose, and the stop must ask origin first
// (overrunGoneSandboxOrigin).
func (d *Daemon) overrunRemoveSandbox(seat overrunSeat, pusher, deleter func(townRoot string, rec session.SandboxRecord) error) error {
	sb, err := d.overrunSandboxSession(seat)
	if err != nil || sb.Session == "" {
		return err
	}
	if !sb.Read {
		rec, sandboxed, err := d.readSandboxRecordFor(d.config.TownRoot, sb.Session)
		if err != nil {
			return overrunRecordReadError(sb.Session, err)
		}
		if !sandboxed {
			return nil
		}
		sb.Record = rec
	}
	// A step with no pusher cannot read what the push answered, and the removal
	// would resolve the nil into a push nothing here sees, so it refuses instead.
	if pusher == nil {
		return fmt.Errorf("sandbox %s: no sandbox pusher was given, so whether its commits reached origin is unknown; keeping its sandbox", sb.Session)
	}
	pushErr := pusher(d.config.TownRoot, sb.Record)
	replay := func(string, session.SandboxRecord) error { return pushErr }
	if errors.Is(pushErr, session.ErrNothingToPush) {
		if err := d.overrunGoneSandboxOrigin(seat, sb.Session, sb.Record); err != nil {
			return fmt.Errorf("sandbox %s: %w", sb.Session, err)
		}
	}
	if err := polecat.RemoveStoppedSandboxWithRecord(d.config.TownRoot, sb.Session, sb.Record, replay, deleter); err != nil {
		return fmt.Errorf("sandbox %s: %w", sb.Session, err)
	}
	return nil
}

// overrunGoneSandboxOrigin asks origin whether it holds the seat's branch, for a
// sandbox the push found already gone. The sandbox clone that held the seat's
// work is gone with it, so the town's copy of the seat's worktree asks: origin
// is the one place that can still show whether the work got out.
//
// Origin holding the branch is the work having got out, and the stop proceeds
// as it did before this rule. Origin answering that it holds no such branch is
// the one case the stop can neither see nor undo: the sandbox is gone and the
// branch is not on origin, so the work may be nowhere. The stop then logs the
// WARNING naming the seat, the branch and what origin holds, raises the
// escalation the attention queue already raises for the overseer (no new item
// kind), and proceeds, so the bead is handed back once.
//
// A read that fails is different: the answer is unknown, the seat's commits may
// be nowhere, and a hand-back would lose them without a trace. So the stop logs
// the WARNING with a bounded one-line reason, raises the same kind of
// escalation, and returns errOriginReadUnknown, which keeps the sandbox's record
// and holds the stop for the next tick, counting the failure in the
// stop's persisted state. A record naming no branch, a worktree
// that cannot be resolved and a listing that names the branch with no commit
// hash are the same unknown answer.
func (d *Daemon) overrunGoneSandboxOrigin(seat overrunSeat, sessionName string, rec session.SandboxRecord) error {
	who := seat.Rig + "/" + seat.Polecat
	branch := seat.Branch
	if branch == "" || branch == "(unknown)" {
		branch = rec.Branch
	}
	var readErr error
	var held bool
	switch {
	case branch == "" || branch == "(unknown)":
		readErr = fmt.Errorf("the sandbox %s record names no branch to ask origin about", sessionName)
	default:
		workDir, err := d.overrunSeatWorktree(seat)
		if err != nil {
			readErr = err
		} else if _, held, err = originBranchRead(d.gitAt(workDir), branch); err != nil {
			readErr = err
		}
	}
	if readErr != nil {
		// The error's text is a git error's, which carries the command's
		// output: the log line, the escalation and the error the stop logs
		// again each get one bounded line of it, never the whole capture.
		reason := oneLineReason(readErr)
		d.logger.Printf("overrun_guard: WARNING: %s: sandbox %s is gone and origin could not be read for branch %s, so its work may be nowhere: %s; the bead stays with the seat and the stop retries",
			who, sessionName, branch, reason)
		message := fmt.Sprintf("the overrun stop of %s on %s found its sandbox %s gone and could not read origin for branch %s: %s. The seat's commits may have gone with the sandbox; the bead is not handed back, and the stop retries.",
			who, seat.Bead, sessionName, branch, reason)
		if err := d.escalateAlertSeverity("MEDIUM", "overrun-sandbox-gone:"+who+":"+seat.Bead, overrunActor, message); err != nil {
			d.logger.Printf("overrun_guard: WARNING: %s: the sandbox-gone item for %s was not raised: %s", who, seat.Bead, oneLineReason(err))
		}
		return fmt.Errorf("sandbox %s is gone and %w for branch %s: %s", sessionName, errOriginReadUnknown, branch, reason)
	}
	if held {
		return nil
	}
	// Origin answered and holds no such branch: the sandbox is gone and origin
	// has no copy, so the stop raises the item before handing the bead back.
	d.logger.Printf("overrun_guard: WARNING: %s: sandbox %s is gone and origin holds no branch %s, so the seat's commits may be nowhere; the stop hands the bead back once and raises the overseer item for it",
		who, sessionName, branch)
	message := fmt.Sprintf("the overrun stop of %s on %s found its sandbox %s gone and origin holds no branch %s: the seat's commits may have gone with the sandbox, and no copy is on origin.",
		who, seat.Bead, sessionName, branch)
	if err := d.escalateAlertSeverity("MEDIUM", "overrun-sandbox-gone-absent:"+who+":"+seat.Bead, overrunActor, message); err != nil {
		d.logger.Printf("overrun_guard: WARNING: %s: the sandbox-gone item for %s was not raised: %s", who, seat.Bead, oneLineReason(err))
	}
	return nil
}

// overrunSandbox is the sandbox of a seat as the stop's lookup finds it.
type overrunSandbox struct {
	// Session names the sandbox record; "" means the seat has no sandbox to
	// remove.
	Session string
	// Record is the record the lookup read. It is set only when Read is: the
	// scan of a rig the registry does not list reads records to find the
	// seat's own, so it returns that record. A listed rig's record is read by
	// the caller.
	Record session.SandboxRecord
	// Read reports that Record holds the record the lookup read.
	Read bool
	// NoRecord: the scan of an unlisted rig found no record naming the seat.
	NoRecord bool
	// Unnamed: a listed rig's session name is not a sandbox record name.
	Unnamed bool
}

// readSandboxRecordFor is the sandbox record read of the stop: every record the
// sandbox step reads, the seat's or another seat's, goes through it. It is
// readSandboxRecord's when a test gave it one, else session.ReadSandboxRecord.
func (d *Daemon) readSandboxRecordFor(townRoot, sessionName string) (session.SandboxRecord, bool, error) {
	if d.readSandboxRecord != nil {
		return d.readSandboxRecord(townRoot, sessionName)
	}
	return session.ReadSandboxRecord(townRoot, sessionName)
}

// overrunSandboxSession finds the sandbox of the seat, or a Session of "" when
// the seat has none to remove. A rig the prefix registry lists has its session
// name built from the prefix, and the record left for the caller to read. A rig
// it does not list has no prefix to build one from, so its record is found by
// the rig and polecat it names.
func (d *Daemon) overrunSandboxSession(seat overrunSeat) (overrunSandbox, error) {
	reg := d.prefixRegistry()
	var known map[string]string
	if reg != nil {
		known = reg.AllRigs()
	}
	if _, ok := known[seat.Rig]; !ok {
		return d.overrunScanSandboxSession(seat)
	}
	name := session.PolecatSessionName(reg.PrefixForRig(seat.Rig), seat.Polecat)
	if !session.ValidSandboxSessionName(name) {
		d.logger.Printf("overrun_guard: WARNING: sandbox of %s: session name %q is not a sandbox record name, so the sandbox step is skipped", seat.Polecat, name)
		return overrunSandbox{Unnamed: true}, nil
	}
	return overrunSandbox{Session: name}, nil
}

// overrunScanSandboxSession finds the sandbox record of a seat on a rig the
// registry does not list. One record naming the seat's rig and polecat is its
// sandbox, and the record the scan read is returned; none is a host seat, logged
// as a warning. Several records name it, or a record that may be the seat's own
// (its name ends in the polecat's) cannot be read, so the lookup cannot tell and
// holds: the seat's commits may be unpushed. A record that cannot be read and is
// named for another polecat is skipped with a warning.
func (d *Daemon) overrunScanSandboxSession(seat overrunSeat) (overrunSandbox, error) {
	entries, err := os.ReadDir(session.SandboxRegistryDir(d.config.TownRoot))
	if errors.Is(err, os.ErrNotExist) {
		entries = nil
	} else if err != nil {
		return overrunSandbox{}, fmt.Errorf("sandbox of %s/%s: cannot list the sandbox records: %w", seat.Rig, seat.Polecat, err)
	}
	var found []string
	var foundRec session.SandboxRecord
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		name := strings.TrimSuffix(e.Name(), ".json")
		rec, ok, err := d.readSandboxRecordFor(d.config.TownRoot, name)
		if err != nil {
			if !overrunMayBeSeatsRecord(name, seat) {
				// Another seat's record that does not read cannot hold this
				// seat's stop: its name is not this polecat's, so it is not
				// this seat's sandbox. Holding on it would block every seat of
				// an unlisted rig for as long as the file stays broken.
				d.logger.Printf("overrun_guard: WARNING: sandbox of %s/%s: record %s cannot be read (%v) and its name is not the seat's, so it is skipped", seat.Rig, seat.Polecat, name, err)
				continue
			}
			return overrunSandbox{}, overrunRecordReadError(name, err)
		}
		if ok && rec.Rig == seat.Rig && rec.Polecat == seat.Polecat {
			found = append(found, name)
			foundRec = rec
		}
	}
	switch len(found) {
	case 0:
		d.logger.Printf("overrun_guard: WARNING: sandbox of %s: rig %s has no beads prefix in the registry and no sandbox record names it; nothing removed (set the prefix in mayor/rigs.json if this seat ran in a sandbox)", seat.Polecat, seat.Rig)
		return overrunSandbox{NoRecord: true}, nil
	case 1:
		return overrunSandbox{Session: found[0], Record: foundRec, Read: true}, nil
	default:
		return overrunSandbox{}, fmt.Errorf("sandbox of %s/%s: %d records name it (%s), cannot tell which to remove", seat.Rig, seat.Polecat, len(found), strings.Join(found, ", "))
	}
}

// overrunMayBeSeatsRecord reports whether a sandbox record named name could be
// seat's: a session name is a rig prefix, a dash and the polecat's name. A
// record whose name ends otherwise is another seat's.
func overrunMayBeSeatsRecord(name string, seat overrunSeat) bool {
	return name == seat.Polecat || strings.HasSuffix(name, "-"+seat.Polecat)
}

// overrunRecordReadError is the error for a sandbox record that cannot be read:
// a record that does not parse is errSandboxRecordCorrupt, which the stop hands
// back with a note and keeps the seat paused; any other failure (an I/O error)
// is returned as it is, which holds the stop, since a retry may read it.
func overrunRecordReadError(name string, err error) error {
	var syntax *json.SyntaxError
	var typ *json.UnmarshalTypeError
	if errors.As(err, &syntax) || errors.As(err, &typ) {
		return fmt.Errorf("sandbox %s: %w: %w", name, errSandboxRecordCorrupt, err)
	}
	return fmt.Errorf("sandbox %s: %w", name, err)
}

// overrunStopReason is what the supervisor's action log records for the kill:
// the rule, and the bead it stops the seat over.
func overrunStopReason(seat overrunSeat) string {
	return fmt.Sprintf("%s on %s", overrunPauseReason, seat.Bead)
}

// overrunStopReasonText is a stop's own reason as one line with no closing full
// stop, so each caller decides how it ends: the hand-back note closes it as a
// sentence, the attention summary goes on to the split instruction.
func overrunStopReasonText(reason string) string {
	return strings.TrimSuffix(strings.Join(strings.Fields(reason), " "), ".")
}

// overrunStopReasonSentence is a stop's own reason as one sentence of the
// hand-back note. An empty reason is no sentence, so a stop the 20 minute rule
// began writes the note it always did.
func overrunStopReasonSentence(reason string) string {
	text := overrunStopReasonText(reason)
	if text == "" {
		return ""
	}
	return text + "."
}

// collectOverrunStopped raises one low item per open bead the guard handed back
// and an operator has not split or released: needs-split beads, and needs-overseer
// beads whose guard state has a StoppedAt (held for the overseer). Each item names
// the elapsed time, and a needs-split item names a recorded stop reason; both
// labels raise only needs-split, and removing either label clears its item.
func (s *attentionSources) collectOverrunStopped(ctx context.Context) ([]attention.Item, error) {
	var out []attention.Item
	for _, rigName := range s.d.getKnownRigs() {
		issues, err := s.d.rigWorkBeads(rigName).List(beads.ListOptions{
			Status: "open", Label: polecat.NeedsSplitLabel, Priority: -1, Limit: 0,
		})
		if err != nil {
			return nil, fmt.Errorf("%s: %w", rigName, err)
		}
		for _, is := range issues {
			if is == nil {
				continue
			}
			summary := is.ID + " needs a split"
			if st, err := readOverrunState(s.d.config.TownRoot, is.ID); err == nil && !st.StoppedAt.IsZero() {
				summary = fmt.Sprintf("%s stopped after %s (20 minute rule); needs a split", is.ID, st.Elapsed.Round(time.Second))
				// A stop the guard began for its own reason names it in place of
				// the rule, which did not stop this seat.
				if reason := overrunStopReasonText(st.StopReason); reason != "" {
					summary = fmt.Sprintf("%s stopped after %s; %s; needs a split", is.ID, st.Elapsed.Round(time.Second), reason)
				}
			}
			out = append(out, attention.Item{
				Key:      "overrun:" + is.ID,
				Kind:     attention.KindOverrunStopped,
				Severity: attention.SeverityLow,
				Rig:      rigName,
				Bead:     is.ID,
				Summary:  summary,
			})
		}
		held, err := s.d.rigWorkBeads(rigName).List(beads.ListOptions{Status: "open", Label: polecat.NeedsOverseerLabel, Priority: -1, Limit: 0})
		if err != nil {
			return nil, fmt.Errorf("%s: %w", rigName, err)
		}
		for _, is := range held {
			if is == nil || beads.HasLabel(is, polecat.NeedsSplitLabel) {
				continue
			}
			st, err := readOverrunState(s.d.config.TownRoot, is.ID)
			if err != nil || st.StoppedAt.IsZero() {
				continue
			}
			out = append(out, attention.Item{
				Key: "overrun:" + is.ID, Kind: attention.KindOverrunStopped, Severity: attention.SeverityLow, Rig: rigName, Bead: is.ID,
				Summary: fmt.Sprintf("%s stopped after %s; held for the overseer", is.ID, st.Elapsed.Round(time.Second)),
			})
		}
	}
	return out, nil
}

// overrunParkedSeatAfter is how long a seat the guard left paused may sit
// before the queue asks an operator to look. A stop that finishes releases the
// seat in its own last step, so a pause that outlives an hour is a stop that
// has not reached it — it gave up on the checkpoint or push, met a sandbox
// record that does not parse, or is still retrying one of those — and the seat
// holds its pool seat and worktree with nothing but a once-a-tick log line
// saying so.
const overrunParkedSeatAfter = time.Hour

// collectOverrunParkedSeats raises one low item per polecat seat whose intent
// record is still the overrun guard's park after overrunParkedSeatAfter: a
// stop that never released its seat. The item names the seat, the bead the
// seat holds, how long it has been parked and the two commands an operator
// runs — check-recovery first, then nuke once git shows the work is safe. It
// clears when the pause ends (the guard's own release, or gt agent resume) or
// the seat is nuked, because the walk then finds no such park.
//
// The record is the only input: paused by overrunActor and not frozen is the
// park the guard writes, and a seat an operator parked or the supervisor froze
// is not this item's. An unreadable record fails the collection rather than
// passing as clean, so the previous tick's items are kept (collectAttention).
// The key is the seat, so a seat raises one item however many ticks it stays
// parked.
func (s *attentionSources) collectOverrunParkedSeats(_ context.Context) ([]attention.Item, error) {
	dir := filepath.Join(constants.TownRuntimePath(s.d.config.TownRoot), "agents")
	var out []attention.Item
	err := filepath.WalkDir(dir, func(path string, e os.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrNotExist) && path == dir {
				return filepath.SkipDir
			}
			return err
		}
		if e.IsDir() || filepath.Ext(path) != ".json" {
			return nil
		}
		// A path WalkDir handed back from under dir is always relative to it
		// (both are absolute and on one volume), so Rel has no error to take.
		rel, _ := filepath.Rel(dir, path)
		rig := filepath.Dir(rel)
		if rig == "." {
			return nil // a town-level seat, never a polecat's
		}
		stem := strings.TrimSuffix(filepath.Base(rel), ".json")
		role, name, named := strings.Cut(stem, ".")
		if !named || role != constants.RolePolecat || name == "" {
			return nil
		}
		rec, rerr := intent.ReadPath(path)
		if rerr != nil {
			return fmt.Errorf("%s: %w", rel, rerr)
		}
		if !overrunGuardParked(rec) {
			return nil
		}
		parked := s.now.Sub(rec.PausedAt)
		if parked <= overrunParkedSeatAfter {
			return nil
		}
		seat := rig + "/" + name
		bead := rec.WorkBead
		if bead == "" {
			bead = "no recorded bead"
		}
		summary := fmt.Sprintf("%s paused by the overrun guard %s ago on %s; recover with gt polecat check-recovery %s, then gt polecat nuke %s after a live git check",
			seat, parkedAge(parked), bead, seat, seat)
		// A seat with no bead has no stop state to read.
		if rec.WorkBead != "" {
			summary += s.d.overrunParkedUnsavedText(rig, name, rec.WorkBead)
		}
		out = append(out, attention.Item{
			Key:      "overrun-parked:" + seat,
			Kind:     attention.KindOverrunStopped,
			Severity: attention.SeverityLow,
			Rig:      rig,
			Bead:     rec.WorkBead,
			Summary:  summary,
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// errHostSeat is overrunUnsavedWorkLocation's error for a seat with no sandbox
// record: it is a host seat, so its work is in its worktree. The hand-back note
// prints it as it always did; the parked-seat item names the worktree instead.
var errHostSeat = errors.New("the seat has no sandbox record, so it is a host seat")

// overrunParkedUnsavedText is what the parked-seat item adds when the seat's
// save gave up: the same UNSAVED WORK sentence as the hand-back note. A stop
// state or a sandbox location that cannot be read says so, never today's text
// alone, which says nothing of unsaved work. A host seat has no sandbox record,
// but its work is known to be in its worktree, so it says where that work is
// rather than that its status is unknown. Empty for a save that did not give up.
func (d *Daemon) overrunParkedUnsavedText(rig, polecat, bead string) string {
	st, err := readOverrunState(d.config.TownRoot, bead)
	if err != nil {
		return ". UNSAVED WORK status unknown: " + err.Error()
	}
	if !st.SaveGaveUp {
		return ""
	}
	sessionName, workDir, err := d.overrunUnsavedWorkLocation(overrunSeat{Rig: rig, Polecat: polecat})
	if err != nil {
		if errors.Is(err, errHostSeat) {
			return ". UNSAVED WORK: the seat's work may exist only in its worktree: do not remove it"
		}
		return ". UNSAVED WORK status unknown: " + err.Error()
	}
	return ". " + overrunUnsavedWorkText(st, sessionName, workDir, st.Branch, polecat, bead)
}

// overrunGuardParked reports whether rec is the park the overrun guard writes,
// read with the shape of the supervisor's own-park check: its actor,
// desired=park, and no supervisor freeze. An unset paused_at is not a park
// this collector can age.
func overrunGuardParked(rec intent.Record) bool {
	return !rec.Frozen && rec.Desired == intent.DesiredPark && rec.PausedBy == overrunActor && !rec.PausedAt.IsZero()
}

// overrunUnsavedWorkLocation is the sandbox session and clone of seat's work, from its record; an error says why it is unknown, or is errHostSeat for a seat with no sandbox record whose work is in its worktree.
func (d *Daemon) overrunUnsavedWorkLocation(seat overrunSeat) (session, workDir string, err error) {
	sb, err := d.overrunSandboxSession(seat)
	if err != nil {
		return "", "", err
	}
	if sb.Session == "" {
		return "", "", errHostSeat
	}
	rec, sandboxed := sb.Record, true
	if !sb.Read {
		if rec, sandboxed, err = d.readSandboxRecordFor(d.config.TownRoot, sb.Session); err != nil {
			return "", "", err
		}
	}
	if !sandboxed || !validSandboxCloneDir(rec.WorkDir) {
		return "", "", fmt.Errorf("sandbox %s has no usable clone directory in its record", sb.Session)
	}
	return sb.Session, rec.WorkDir, nil
}

// overrunShellQuote is v as one POSIX shell word: wrapped in single quotes,
// with each embedded single quote closed, escaped with a backslash, and
// reopened, so a value with spaces or shell metacharacters pastes as one argument.
func overrunShellQuote(v string) string {
	return "'" + strings.ReplaceAll(v, "'", `'\''`) + "'"
}

// overrunUnsavedWorkText is the note of a save that gave up on a sandbox seat:
// the sandbox is not to be removed, where the clone is, and the commands that
// rescue it. The step comes from SaveStage and is unknown when it is empty; a
// failed commit is rescued by staging and committing the work before the push.
// The values in the rescue commands are shell-quoted; the note text is not.
func overrunUnsavedWorkText(st overrunState, session, workDir, branch, seat, bead string) string {
	step := "The save did not complete and the step is unknown"
	exec := func(git string) string {
		return fmt.Sprintf("openshell sandbox exec -n %s --no-tty --no-login-shell -- %s", overrunShellQuote(session), git)
	}
	rescue := exec(fmt.Sprintf("git -C %s push origin HEAD:refs/heads/polecat/%s/%s+rescue",
		overrunShellQuote(workDir), overrunShellQuote(seat), overrunShellQuote(bead)))
	switch st.SaveStage {
	case "commit":
		step = "The commit failed"
		rescue = exec(fmt.Sprintf("git -C %s add -A", overrunShellQuote(workDir))) + "; " +
			exec(fmt.Sprintf("git -C %s commit -m \"overrun save: the stopped seat's work\"", overrunShellQuote(workDir))) + "; " + rescue
	case "push":
		step = "The push failed"
	}
	return fmt.Sprintf("UNSAVED WORK: sandbox %s may hold work origin lacks: do not remove it. %s (%s). The clone is %s, branch %s. "+
		"To rescue it: %s", session, step, st.SaveFailure, workDir, branch, rescue)
}

// unsavedWorkNote is that text for the seat's sandbox, or one line saying the
// clone could not be found.
func (s overrunSeams) unsavedWorkNote(st overrunState, seat overrunSeat, branch string) string {
	lookup := s.unsavedWork
	if lookup == nil {
		lookup = func(overrunSeat) (string, string, error) { return "", "", errors.New("no lookup is wired") }
	}
	session, workDir, err := lookup(seat)
	if err != nil {
		return fmt.Sprintf("UNSAVED WORK: the seat's work may exist only in its worktree or sandbox: do not remove either. The location of the clone could not be read (%v).", err)
	}
	return overrunUnsavedWorkText(st, session, workDir, branch, seat.Polecat, st.Bead)
}
