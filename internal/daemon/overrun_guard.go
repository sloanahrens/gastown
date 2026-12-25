package daemon

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/events"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/supervisor"
)

// The overrun_guard patrol watches how long each polecat seat's bead has been
// in progress, counted from the bead's dispatch rather than from the sling
// that reached the seat holding it, so a bead handed between seats keeps one
// clock. At the nudge threshold it marks the seat once — recording the time and
// calling the progress hook, writing no message — and past the stop threshold
// it stops the session and hands the bead back. This file is the patrol's
// config, ticker entry, dry-run and mark; the stop is overrunStop
// (overrun_guard_stop.go). The pure decision is decideOverrun and the per-bead
// memory is overrunState (overrun_guard_decide.go).

const (
	defaultOverrunGuardInterval   = time.Minute
	defaultOverrunGuardNudgeAfter = 12 * time.Minute
	defaultOverrunGuardStopAfter  = 20 * time.Minute
	// defaultOverrunGuardScheduledStopAfter is the one limit on a scheduled
	// sling. A deliberate deep-review runs long, but not without end.
	defaultOverrunGuardScheduledStopAfter = 60 * time.Minute

	// overrunKeptReadMaxAge is how old the last good read of a seat's bead may
	// be and still stand in when this tick's read fails. Past it the seat is
	// left unjudged, as it was when every failed read dropped it (gt-80rmki).
	overrunKeptReadMaxAge = 15 * time.Minute
	// overrunKeptReadRetention is how long the guard keeps a good read at all.
	// A read no failing tick has needed for this long is dropped, so the memory
	// holds only the beads read in the window (gt-80rmki).
	overrunKeptReadRetention = 30 * time.Minute
)

// overrunMaxGateCharge is how much gate time one tick may charge a seat: twice
// the guard's interval. A cycle takes the interval plus its own bd reads, so
// the slack leaves a slow tick charged in full; a wider gap is a tick the guard
// skipped, where the seat may have left and re-entered its gate unwatched, and
// the rest of that gap counts as the seat's own time (gt-vfwuc).
func overrunMaxGateCharge(interval time.Duration) time.Duration { return 2 * interval }

// overrunMaxGateTotal is the default ceiling on the gate time one sling may
// bank, used when gate_allowance is unset or unusable (overrunGateAllowance):
// twice the stop threshold. A gate that never returns is a stuck seat, and the
// exemption must not hold its clock for good. At the default stop the ceiling
// bounds any sling, gated or not, at an hour of wall time — the same hour the
// scheduled-sling limit gives a deep review — and leaves a real gate the margin
// over the slowest one seen (the devops suite, 10 to 25 minutes on a loaded
// host) that keeps a long gate from counting as the seat's own time (gt-vfwuc).
func overrunMaxGateTotal(stopAfter time.Duration) time.Duration { return 2 * stopAfter }

// overrunGateAllowance is the configured ceiling on the gate time one sling may
// bank (gate_allowance), or overrunMaxGateTotal when it is unset or empty. "0"
// is a real setting: the sling banks no gate time, and a seat inside its own
// gate counts as working. A negative or unparseable value falls back to
// overrunMaxGateTotal as well, but not in silence: the config loader warns
// about it (warnBadGateAllowance) and a save of it is refused (gt-nbwd87).
func overrunGateAllowance(c *DaemonPatrolConfig, stopAfter time.Duration) time.Duration {
	cfg := overrunGuardConfig(c)
	if cfg == nil || cfg.GateAllowance == "" {
		return overrunMaxGateTotal(stopAfter)
	}
	d, err := time.ParseDuration(cfg.GateAllowance)
	if err != nil || d < 0 {
		return overrunMaxGateTotal(stopAfter)
	}
	return d
}

// overrunMaxEscalationTotal is the ceiling on the escalation time one sling may
// bank, the gate's shape: twice the stop threshold. An escalation nobody answers
// is a seat held for a person, and past this ceiling the clock runs again even
// while the escalation stays open (gt-i1qwy).
func overrunMaxEscalationTotal(stopAfter time.Duration) time.Duration { return 2 * stopAfter }

// overrunSeat is one polecat seat the guard judges.
type overrunSeat struct {
	Rig, Polecat, Bead, Branch string
	Submitted, Parked          bool
	// SubmittedAt is the time on the bead's READY TO LAND block, zero when it
	// carries none. The submission ended the run it was made in, so a rework
	// re-slung after a landing rejection is dated from that re-sling, not from
	// the first dispatch (gt-chd44). It comes from the bead read the seat
	// already costs, so the guard reads no bead twice for one clock.
	SubmittedAt time.Time
	// EscalatedEnd is the time on the bead's last ESCALATED RUN END block, zero
	// when it carries none. A seat that exits ESCALATED ends its run without
	// submitting anything, so this block is the end a sandbox seat's lost done
	// event would otherwise take with it; the next dispatch of the bead is
	// dated from it (gt-ntvac). It comes from the same bead read as SubmittedAt.
	EscalatedEnd time.Time
	// RestartedAt is the latest supervised restart of the seat's session, from
	// the intent record's restart stamps; zero when it never was restarted. A
	// restarted seat gets a fresh clock (overrunState.withRestart), because the
	// time it spent dead was not time a session was alive on the bead
	// (gt-y9lkx).
	RestartedAt time.Time
	// SessionStart is when the seat's current session was created, zero when it
	// cannot be read. The guard never measures a run from before it
	// (slungFloor, gt-i6recg).
	SessionStart time.Time
	// Stale is set when this tick could not read the seat's bead and the guard
	// judged it on the last good read it kept, which StaleFor dates. A stale
	// seat may be marked but never stopped (overrunStaleStopRefusal, gt-80rmki).
	Stale bool
	// StaleFor is how old the kept read a Stale seat is judged on is.
	StaleFor time.Duration
	// Scheduled is set when the bead carries a scheduled: label, the mark of a
	// run the daemon's scheduled_slings patrol created. Those run long by
	// design (the deep-review is report-only), so the guard never marks them
	// and gives them the longer scheduled_stop_after limit in place of the 12
	// and 20 minute rule. Past it the session is stopped and the bead is not
	// handed back (overrunScheduledStop).
	Scheduled bool
	// SlingAt dates the bead's dispatch clock, when known: the earliest sling
	// of the bead this run, not necessarily one to this seat. The stop carries
	// it so it can tell a head the seat produced during the run from one it
	// merely resumed: a rework bead is slung onto a branch already on origin,
	// and an idle seat there would otherwise read as finished work
	// (overrunFinishedOnOrigin).
	SlingAt time.Time
	// StopReason, when set, is why the guard stops this seat instead of the 20
	// minute rule: the mid-run tripwire's account of the change it found. The
	// stop carries it into the bead's hand-back note and the needs-split
	// attention item, which then name the reason rather than the rule
	// (overrunStop).
	StopReason string
	// StopBeganAt is when a stop carries this seat, zero on the seat list; the
	// stop removes the sandbox record before writing usage (gt-tz23db).
	StopBeganAt time.Time
	// ReworkSHA is set only on the seat handed to handBack, when the stopped
	// seat's finished work was already on origin: the commit both hold for the
	// kept branch. It turns the hand-back into rework (overrunStop, step 5).
	ReworkSHA string
	// UnchangedSHA is set only on the seat handed to handBack, when the kept
	// head was resumed and the seat added no commit. It turns the hand-back
	// into needs-overseer (overrunStop, step 5).
	UnchangedSHA string
	// NoWork is set only on the seat handed to handBack, when the kept branch
	// carried no commit of its own: after the stop's push, the commit origin
	// holds for it is one the rig's target already contains. A checkpoint that
	// committed uncommitted work pushed the head beyond the target, so that
	// seat did work, and a read that fails closes to "", so neither is no-work.
	// It marks a seat that did no work, so the hand-back is not a size finding
	// (overrunStop, step 5).
	NoWork bool
	// EmptyBranchTarget is the rig's target name, set only on a seat handed back
	// with nothing beyond it: the branch is empty, so the hand-back drops the
	// needs-split label and says the bead starts clean (overrunStop, step 5).
	EmptyBranchTarget string
}

// overrunKeptRead is one bead's last good read and when the guard made it.
type overrunKeptRead struct {
	state  workBeadState
	readAt time.Time
}

// overrunKeptReadStore holds the last good read of each bead the guard judges,
// so a tick where bd cannot be read still marks its seat on a read minutes old
// instead of dropping it unwatched (gt-80rmki). It lives in memory only and is
// bounded by overrunKeptReadRetention: keep prunes every entry past it, and a
// closed bead's read is dropped rather than kept.
type overrunKeptReadStore struct {
	mu      sync.Mutex
	entries map[string]overrunKeptRead
	// blind is the number of seats the guard's last tick dropped because their
	// bead could not be read and no usable kept read stood in (gt-tqv1dk). Only
	// the guard tick stores it (setBlind); a caller that lists the seats for
	// another purpose leaves it alone.
	blind int
	// blindErr is the first of those beads' read errors in the tick's walk
	// order, so the alarm can say why the guard was blind rather than only how
	// often (gt-32qsly). It is empty exactly when blind is zero.
	blindErr string
	// blindStreak is the number of guard ticks in a row that dropped a seat for
	// an unreadable bead, counting the last tick; a tick that drops none resets
	// it to zero (gt-35d8ae).
	blindStreak int
}

// setBlind stores the count and first error the guard tick just made, and
// extends or resets the blind streak; both are zero and empty when it dropped
// none, and the streak is then zero.
func (s *overrunKeptReadStore) setBlind(n int, firstErr string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.blind = n
	s.blindErr = firstErr
	if n > 0 {
		s.blindStreak++
	} else {
		s.blindStreak = 0
	}
}

// blindStreakCount is the streak the last guard tick left.
func (s *overrunKeptReadStore) blindStreakCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.blindStreak
}

// blindSeats is the count the last guard tick stored.
func (s *overrunKeptReadStore) blindSeats() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.blind
}

// blindError is the first read error the last guard tick stored.
func (s *overrunKeptReadStore) blindError() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.blindErr
}

// keep records st, read at at, as bead's last good read.
func (s *overrunKeptReadStore) keep(bead string, st workBeadState, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, e := range s.entries {
		if at.Sub(e.readAt) > overrunKeptReadRetention {
			delete(s.entries, id)
		}
	}
	delete(s.entries, bead)
	if st.closed {
		return
	}
	if s.entries == nil {
		s.entries = make(map[string]overrunKeptRead)
	}
	s.entries[bead] = overrunKeptRead{state: st, readAt: at}
}

// judgeable returns bead's kept read and its age at now, false when the guard
// has none young enough to judge on. A read past overrunKeptReadMaxAge, or one
// of a closed bead, is dropped: neither can be judged this tick or a later one.
func (s *overrunKeptReadStore) judgeable(bead string, now time.Time) (workBeadState, time.Duration, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.entries[bead]
	if !ok {
		return workBeadState{}, 0, false
	}
	age := now.Sub(e.readAt)
	if age < 0 {
		// A clock that stepped back dates the read ahead of now. A stale seat
		// is never stopped, so nothing acts on the age it loses.
		age = 0
	}
	if e.state.closed || age > overrunKeptReadMaxAge {
		delete(s.entries, bead)
		return workBeadState{}, 0, false
	}
	return e.state, age, true
}

// overrunSeams are the guard's reads and side effects. A test sets all of
// them with a fake clock; production fills them in (overrunProdSeams).
type overrunSeams struct {
	// now is the clock; nil means time.Now.
	now func() time.Time
	// workingSeats lists the seats that are alive and hold a bead.
	workingSeats func() ([]overrunSeat, error)
	// slungAt dates the seat's bead dispatch, false when it is unknown. It takes
	// the seat because the bead's last submission is read with it (the seat's
	// bead read), so the clock and the run end it started after are one read.
	slungAt func(seat overrunSeat) (time.Time, bool)
	// dispatchAt is the time of the sling event the seat's run began with, before
	// the first-spawn and floor rewrites slungAt and slungFloor make, false when
	// the log holds none; nil reads as slungAt. It names the sling: a restart of
	// the seat, a later session start or an answered escalation moves the clock the
	// guard measures from, but none of them is a new sling (gt-uojbm7).
	dispatchAt func(seat overrunSeat) (time.Time, bool)
	// addedLines counts the lines the seat's handle adds over origin/main, so
	// the guard can weigh how much work a seat has done. It opens the same
	// handle overrunSeatGit picks for the stop's save, dirty check, push and
	// reset, so the count reads the worktree those act on. An error comes with
	// no count: a zero reads as a seat that added nothing. nil means the
	// reading is off.
	addedLines func(seat overrunSeat) (int, error)
	// countFailed is told when addedLines fails, so a count that could not be
	// read is not left to the daemon log alone: production raises an alert for
	// the seat. It changes no decision — the mark stands and the seat runs on to
	// the stop threshold. Its error is the alert's delivery outcome, which the
	// guard logs rather than swallows. The dry run never calls it, as it writes
	// nothing. nil means no alert (gt-eb7bzu).
	countFailed func(seat overrunSeat, err error) error
	// nudged is told each seat the guard marks at the nudge threshold, and when,
	// so the progress battery can ask about the seat (jev_progress.go). nil
	// means nothing is asked.
	nudged func(seat overrunSeat, at time.Time)
	// passDone is told what the pass measured when it ends: its seat count,
	// wall time, slowest seat and failed reads. It is called once per pass,
	// also for a dry run and for a pass with no seats; its log line is
	// gt-0r6j2r. nil means nothing is told.
	passDone func(stats passStats)

	// submittedNow re-reads, at the moment of acting, whether the seat has
	// submitted its work: gt done is running (a fresh exiting heartbeat) or the
	// bead is gt:ready-to-land. The seat list can be minutes old by then, and
	// gt done sets the label only after its rebase and gate. nil means no
	// re-check.
	submittedNow func(seat overrunSeat) bool

	// gateRunning reports whether the seat is inside its own gate now: it holds
	// a slot of the town's container-gate pool, or a gate suite is running
	// under its tmux pane (overrun_guard_gate.go). The time it spends there is
	// subtracted from the sling's elapsed time, so waiting on a gate is not an
	// overrun. An error means the seat's gate state could not be read: the guard
	// carries the seat's last gate answer for two failures in a row, then counts
	// all of its time — the direction that stops. nil means the same: an unset
	// seam is no exemption.
	gateRunning func(seat overrunSeat) (bool, error)

	// escalationWaiting reports whether the seat is waiting on an open
	// escalation it raised for its bead (overrun_guard_escalation.go). The time
	// it spends there is subtracted from the sling's elapsed time, with its own
	// ceiling. An error means the escalation state could not be read, and the
	// guard then counts all of the seat's time. nil means no exemption.
	escalationWaiting func(seat overrunSeat) (bool, error)

	// escalationAnsweredAt is when the escalation a seat's ESCALATED stop was
	// for was answered, zero when it was not (overrunEscalationReader.answeredAt).
	// The clock restarts there (overrunAnsweredFloor). An error means the
	// escalation state could not be read, and the guard then keeps the clock
	// where the stop left it. nil means no answer is read.
	escalationAnsweredAt func(seat overrunSeat) (time.Time, error)

	// The stop's side effects, called in this order by overrunStop:
	// pause writes the seat's pause marker, stopSession ends its session,
	// removeSandbox pushes and removes the sandbox a sandboxed seat ran in
	// (nil means none; a refusal holds the stop), checkpoint commits its
	// worktree, endRun records the run the stop ended,
	// handBack returns its bead to the pool after elapsed, with note added to
	// its comment (empty unless the stop gave up on the checkpoint). clearPause
	// removes the marker again when the session would not stop.
	pause       func(seat overrunSeat) error
	clearPause  func(seat overrunSeat) error
	stopSession func(seat overrunSeat) error
	// saveWork runs before stopSession, while the seat is still paused: it
	// commits the worktree's uncommitted work as one WIP commit and pushes the
	// kept branch (overrunSaveWork). A refusal is an error; the stop notes it
	// and keeps the sandbox (overrunStop, step 1b). nil means nothing is saved.
	saveWork      func(seat overrunSeat) (overrunSave, error)
	removeSandbox func(seat overrunSeat) error
	// writeUsage writes the run's usage record after the sandbox step, so a
	// stopped run records the tokens, turns and time it spent. nil means none.
	writeUsage func(seat overrunSeat) error
	checkpoint func(seat overrunSeat) error
	// unsavedWork finds the sandbox session and clone of a seat whose save gave up
	// (nil or an error: unknown), for the hand-back note.
	unsavedWork func(seat overrunSeat) (session, workDir string, err error)
	// stillOurs reports whether the bead is still hooked to the stopped seat:
	// the stop reads again just before it ends the run, because a bead closed,
	// or re-slung to another polecat, since the seat list was read is that
	// holder's, and recording an end for it would end the new holder's run
	// (gt-tzbtf). An error fails the step, so nothing is written on an
	// unreadable bead. nil means the stop cannot tell and records the end; the
	// hand-back's own check still refuses a bead that is not the seat's.
	stillOurs func(seat overrunSeat) (bool, error)
	// beadStillHeld reports whether the bead is still hooked to the seat. The
	// seat-unreachable release reads it just before its hand-back, so a bead
	// already back in the pool, or slung to another seat, is not handed back
	// again (gt-wgim24). Unlike stillOurs, an open bead is not the seat's: the
	// release is past the half-handed-back point stillOurs finishes. An error
	// fails the release, so nothing is written on an unreadable bead. nil means
	// the release cannot tell whose bead it is and refuses it.
	beadStillHeld func(seat overrunSeat) (bool, error)
	// endRun records on the bead that the stop ended its run
	// (events.TypeOverrunStop), at the time the run ended, so the dispatch
	// after the hand-back is a new run the guard polices afresh. Without it a
	// handed-back bead keeps its old clock and the one-stop-per-run rule leaves
	// it unpoliced until a done event that a hand-back never writes. The time
	// is the one saved with the stop, not the tick's, so a record repeated by a
	// retried stop carries the same end and cannot move the boundary past the
	// dispatch it ends. An error fails the step: the bead is handed back only
	// after the run's end is recorded. nil means nothing is recorded.
	endRun   func(seat overrunSeat, at time.Time) error
	handBack func(seat overrunSeat, elapsed time.Duration, note string) error

	// push puts the seat's kept branch on origin, after the checkpoint and
	// before handBack, so the comment never names a branch that exists only
	// in the worktree. resetAgentBead clears the seat's agent bead of the
	// handed-back bead in the release step before retire, for the scheduled
	// and seat-unreachable stops; the overrun stop writes no agent bead. nil
	// means no push / no reset.
	push           func(seat overrunSeat) error
	resetAgentBead func(seat overrunSeat) error

	// finishedOnOrigin is read just before push, after the checkpoint: it
	// returns the commit when the kept branch's head in the worktree is already
	// origin's head for that branch and the seat produced that head after it was
	// slung, "" otherwise (no worktree, no branch, not on origin, a different
	// commit, origin not reachable, a head whose committer time predates the
	// sling, a sling time the stop does not know). "Produced" is judged by the
	// head's committer time, which a rebase or cherry-pick during the run
	// rewrites: a head the seat merely resumed keeps the time it was pushed
	// with. A checkpoint that committed moved the head off origin's, so the
	// answer also says the checkpoint had nothing to commit. nil means ""
	// every time.
	finishedOnOrigin func(seat overrunSeat) string

	// unchangedOnOrigin is read in step 5 of the stop: the commit origin holds
	// for the kept branch when the seat resumed that head and added no commit,
	// "" otherwise (overrunUnchangedOnOrigin). nil means "" every time.
	unchangedOnOrigin func(seat overrunSeat) string

	// recordCleanup records the released seat's cleanup status on its intent
	// record, and retire ends the seat's hold and stops its record, both before
	// the stop is marked finished. A recordCleanup failure is logged and the
	// release goes on; a retire failure leaves the stop pending. nil means no
	// record / no retire (a hold left standing).
	recordCleanup func(seat overrunSeat) error
	retire        func(seat overrunSeat) error

	// resetWorktree runs in the release step, before recordCleanup, only for a
	// stop whose push step succeeded: it confirms the push by reading origin's
	// head for the branch back and, when that is the worktree's HEAD, detaches
	// the worktree at origin's default branch and deletes the local branch, so
	// the retired seat does not read as unpushed work once the branch lands. An
	// unconfirmed push is not an error: it leaves the worktree as it is. An
	// error is logged and the release goes on. nil means no reset.
	resetWorktree func(seat overrunSeat) error

	// comment adds one comment to the seat's bead: the scheduled stop's
	// record. nil means no comment.
	comment func(seat overrunSeat, text string) error

	// closeBead closes a stopped scheduled run's bead with reason, after
	// clearing its assignee (a close by an actor that is not the assignee is
	// refused). It is the scheduled stop's hand-back: the run is report-only and
	// the scheduled_slings patrol creates the next one. nil means the bead is
	// left hooked and the seat stays paused.
	closeBead func(seat overrunSeat, reason string) error

	// stopLapsed re-reads, before a resumed stop runs its checkpoint or
	// hand-back, whether the stop still owns the seat. It returns why not
	// (the pause marker is gone, a session is running) or "" when it does; an
	// error means the seat could not be read and the step is retried. nil means
	// no re-check. sessionStopped is false for the check before the session is
	// stopped, when the stop's own session may still be running and only a
	// missing pause marker means the seat was taken back.
	stopLapsed func(seat overrunSeat, sessionStopped bool) (string, error)

	// spanEnd closes the attempt the stop ended on the seat's bead at at: the
	// 20-minute stop is what ended the run, so the reason is overrun. It runs
	// once the bead is handed back, in the give-up branch as well, and its
	// failure is logged and never fails the stop. nil records nothing.
	spanEnd func(seat overrunSeat, at time.Time) error

	// readPoolSize is TEST-ONLY: how many per-seat reads run at once, 0 meaning
	// overrunReadPoolSize. Production never sets it. A test whose fake clock is shared by
	// the seats' reads sets 1 so their times are not mixed.
	readPoolSize int

	// after is the deadline timer of each per-seat read (overrunBoundedRead); nil means
	// time.After. A test fires it by hand, so no read waits on the wall clock.
	after func(d time.Duration) <-chan time.Time
}

// overrunSeatReads is one seat's per-seat reads for a pass (overrunReadSeat):
// each seam's answer, with the error the read failed with, so the seat loop can
// log a failure and decide it where the seat's state is known.
type overrunSeatReads struct {
	// The time each of the three reads took on the pass's clock (overrunReadSeat).
	answeredTook, gateTook, waitingTook time.Duration
	// answeredAt is when the escalation the seat's ESCALATED stop was for was
	// answered, zero when it was not.
	answeredAt  time.Time
	answeredErr error
	// inGate reports whether the seat is inside its own gate now. The error is
	// the failed gate read's; the loop then carries the record's last answer.
	inGate  bool
	gateErr error
	// waiting reports whether the seat is waiting on an open escalation it
	// raised. The read is skipped only when the gate read succeeded and found
	// the seat inside its gate; the loop uses waiting only outside one.
	waiting    bool
	waitingErr error
}

// failed is the number of the seat's reads that answered an error.
func (r overrunSeatReads) failed() int {
	n := 0
	for _, err := range [...]error{r.answeredErr, r.gateErr, r.waitingErr} {
		if err != nil {
			n++
		}
	}
	return n
}

// took is how long the seat's three reads took together.
func (r overrunSeatReads) took() time.Duration {
	return r.answeredTook + r.gateTook + r.waitingTook
}

// passStats is what one pass measured of itself, told to the passDone hook when
// the pass ends: its seat count, wall time, the seat whose reads took longest
// and the reads that failed.
type passStats struct {
	// seats is the number of seats the pass read. A seat skipped before its
	// reads — submitted, parked, no bead, undated, a bead with a stop still in
	// flight, or an overrun state that cannot be read — is not counted.
	seats int
	// wall is the pass's duration on its own clock.
	wall time.Duration
	// slowest is the seat whose three reads took longest together, with each
	// read's time; it is zero when no seat was read.
	slowest passSeatReads
	// failedReads counts the per-seat reads that answered an error.
	failedReads int
	// notReached counts the seats left unread because the pass budget had passed.
	notReached int
}

// passSeatReads names the seat whose reads took longest in a pass, and those
// reads.
type passSeatReads struct {
	rig, polecat, bead string
	reads              overrunSeatReads
}

// add records one seat the pass read; the first seat read is the slowest until
// another takes longer, so a tie keeps the earlier seat.
func (p *passStats) add(seat overrunSeat, r overrunSeatReads) {
	p.seats++
	p.failedReads += r.failed()
	if p.seats == 1 || r.took() > p.slowest.reads.took() {
		p.slowest = passSeatReads{rig: seat.Rig, polecat: seat.Polecat, bead: seat.Bead, reads: r}
	}
}

// overrunPassLine is the line the passDone hook logs when a pass ends. The
// slowest seat's time is all three of its reads, the escalation answer
// included, so only the two exempt reads, gate and escalation, are named; a
// pass that read no seat names no slowest seat (gt-0r6j2r).
func overrunPassLine(stats passStats) string {
	line := fmt.Sprintf("overrun_guard: pass: %s in %s",
		countNoun(stats.seats, "seat"), stats.wall.Round(time.Second))
	if stats.seats > 0 {
		s := stats.slowest
		line += fmt.Sprintf("; slowest %s/%s %s (gate %s, escalation %s)",
			s.rig, s.polecat, s.reads.took().Round(time.Second),
			s.reads.gateTook.Round(time.Second), s.reads.waitingTook.Round(time.Second))
	}
	if stats.failedReads > 0 {
		line += fmt.Sprintf("; %s failed", countNoun(stats.failedReads, "read"))
	}
	if stats.notReached > 0 {
		line += fmt.Sprintf("; %s not reached", countNoun(stats.notReached, "seat"))
	}
	return line
}

// countNoun is the count and its noun, plural unless the count is one.
func countNoun(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// overrunReadSeat makes the three per-seat reads a pass judges a seat by, one
// after another, timing each on the pass's clock: the escalation answer, the
// gate state, and — outside a gate, which is already exempt, so one stretch is
// never exempt twice — whether the seat waits on an escalation it raised. Each
// read's answer comes back with its error and its time. The escalation wait is
// still read when the gate read fails, because the carried gate answer is not
// known here; the loop uses it only if the seat turns out not to be in its
// gate.
func overrunReadSeat(s overrunSeams, seat overrunSeat) overrunSeatReads {
	var r overrunSeatReads
	// The pass sets s.now before the seat loop; a caller that did not gets the
	// wall clock, as the pass's own guard does.
	clock := s.now
	if clock == nil {
		clock = time.Now
	}
	start := clock()
	r.answeredAt, r.answeredErr = overrunBoundedRead(s, clock, func() (time.Time, error) { return s.escalationAnsweredAt(seat) })
	r.answeredTook = clock().Sub(start)
	start = clock()
	r.inGate, r.gateErr = overrunBoundedRead(s, clock, func() (bool, error) { return s.gateRunning(seat) })
	r.gateTook = clock().Sub(start)
	if r.gateErr == nil && r.inGate {
		return r
	}
	start = clock()
	r.waiting, r.waitingErr = overrunBoundedRead(s, clock, func() (bool, error) { return s.escalationWaiting(seat) })
	r.waitingTook = clock().Sub(start)
	return r
}

// overrunSeatReadDeadline bounds each per-seat read (overrunReadSeat). A read still
// running at it, or whose clock reading ran past it, fails for that seat only; the
// pool does not bound a read, so a hung one would hold the pass (gt-jhthh0).
const overrunSeatReadDeadline = 8 * time.Second

var errOverrunSeatReadDeadline = errors.New("seat read ran past its deadline")

// overrunBoundedRead returns read's answer, or errOverrunSeatReadDeadline when read
// has not returned by the deadline or its clock reading ran past it. A panic in read
// is raised again in the caller.
func overrunBoundedRead[T any](s overrunSeams, clock func() time.Time, read func() (T, error)) (T, error) {
	type answer struct {
		v     T
		err   error
		panic any
	}
	done := make(chan answer, 1)
	start := clock()
	go func() {
		var a answer
		defer func() { a.panic = recover(); done <- a }()
		a.v, a.err = read()
	}()
	after := s.after
	if after == nil {
		after = time.After
	}
	var zero T
	select {
	case a := <-done:
		if a.panic != nil {
			panic(a.panic)
		}
		if clock().Sub(start) > overrunSeatReadDeadline {
			return zero, errOverrunSeatReadDeadline
		}
		return a.v, a.err
	case <-after(overrunSeatReadDeadline):
		return zero, errOverrunSeatReadDeadline
	}
}

// overrunPassBudgetMargin is what a pass leaves of its interval: it starts no seat read
// once the interval less this margin has passed, so a pass ends within the interval plus
// one read deadline (gt-gn4roo).
const overrunPassBudgetMargin = 10 * time.Second

// overrunPassBudget is how long a pass may keep starting seat reads: the interval less
// the margin, and never less than the margin itself.
func overrunPassBudget(interval time.Duration) time.Duration {
	return max(interval-overrunPassBudgetMargin, overrunPassBudgetMargin)
}

// overrunGuardConfig returns the patrol's config, or nil when absent.
func overrunGuardConfig(c *DaemonPatrolConfig) *OverrunGuardConfig {
	if c == nil || c.Patrols == nil {
		return nil
	}
	return c.Patrols.OverrunGuard
}

// overrunDuration parses s as a positive duration, or returns def.
func overrunDuration(s string, def time.Duration) time.Duration {
	if s == "" {
		return def
	}
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return d
	}
	return def
}

// overrunGuardInterval returns the configured run interval, or the default
// (1m).
func overrunGuardInterval(c *DaemonPatrolConfig) time.Duration {
	if cfg := overrunGuardConfig(c); cfg != nil {
		return overrunDuration(cfg.IntervalStr, defaultOverrunGuardInterval)
	}
	return defaultOverrunGuardInterval
}

// overrunGuardThresholds returns the nudge and stop thresholds, defaulting to
// 12m and 20m.
func overrunGuardThresholds(c *DaemonPatrolConfig) (nudgeAfter, stopAfter time.Duration) {
	cfg := overrunGuardConfig(c)
	if cfg == nil {
		return defaultOverrunGuardNudgeAfter, defaultOverrunGuardStopAfter
	}
	return overrunDuration(cfg.NudgeAfter, defaultOverrunGuardNudgeAfter),
		overrunDuration(cfg.StopAfter, defaultOverrunGuardStopAfter)
}

// overrunScheduledStopAfter returns the limit on a scheduled sling: the
// configured scheduled_stop_after, 60m when unset or unusable, and zero when it
// is set to zero, which never stops one. The config loader keeps a negative or
// unparseable value as written, so it falls back to 60m here.
func overrunScheduledStopAfter(c *DaemonPatrolConfig) time.Duration {
	cfg := overrunGuardConfig(c)
	if cfg == nil || cfg.ScheduledStopAfter == "" {
		return defaultOverrunGuardScheduledStopAfter
	}
	d, err := time.ParseDuration(cfg.ScheduledStopAfter)
	if err != nil || d < 0 {
		return defaultOverrunGuardScheduledStopAfter
	}
	return d
}

// triggerOverrunGuard runs an overrun_guard cycle when the patrol is due, on
// its own goroutine. Due-ness comes from the persisted last-run time, as for
// checkpoint_dog (triggerCheckpointDog), so a daemon restart does not reset
// the cadence.
func (d *Daemon) triggerOverrunGuard() {
	if !d.isPatrolActive("overrun_guard") {
		return
	}

	dec := evaluatePatrolDue(d.config.TownRoot, "overrun_guard", d.overrunGuardRun.last(), time.Now(), overrunGuardInterval(d.patrol()))
	if !dec.due {
		return
	}

	if !d.overrunGuardRunning.CompareAndSwap(false, true) {
		d.logger.Printf("overrun_guard: previous cycle still running — skipping this check")
		return
	}

	if dec.warn != "" {
		d.logger.Printf("overrun_guard: WARNING: %s — %s", dec.warn, dec.note)
	}

	go d.runOverrunGuardPass(func() { d.runOverrunGuard(d.overrunProdSeams()) })
}

// runOverrunGuardPass runs one overrun_guard pass: it marks the pass started
// before the cycle, records the completion at its end, and releases the
// single-flight guard. The cycle is passed in so a test can hold the pass open
// and read the start marker between the two.
func (d *Daemon) runOverrunGuardPass(cycle func()) {
	defer d.overrunGuardRunning.Store(false)
	defer func() {
		d.recordPatrolRun(&d.overrunGuardRun, "overrun_guard", d.clk().Now())
	}()
	defer d.recoverPatrolPanic("overrun_guard")
	d.recordPatrolStart(&d.overrunGuardRun, "overrun_guard", d.clk().Now())
	cycle()
}

// runOverrunGuard judges every working seat once. A seat that is submitted,
// parked or undated is left alone. At the nudge threshold the seat is marked
// once per run of the bead — the time saved in the bead's state file and the
// progress hook called, no message sent; past the stop threshold the stop seam
// runs. A seat on a scheduled sling is never marked and is judged by
// scheduled_stop_after alone (zero leaves it alone). The clock it judges is the
// later of the bead's dispatch (slungAt) and a restart of the seat since then,
// less the time the seat spends inside its gate, or waiting on an escalation it
// raised. A failed gate read carries the seat's last gate answer for two
// consecutive failures, then counts all of its time; a state that cannot be
// read counts all of its time (overrun_guard_gate.go, overrun_guard_escalation.go,
// withRestart). In dry-run mode nothing is stopped or written and no mark is
// made; the log says what would have happened, while the pass's own stats are
// still reported. The pass tells passDone what it measured when it ends,
// including a dry run and a pass with no seats.
func (d *Daemon) runOverrunGuard(s overrunSeams) {
	pc := d.patrol()
	if !d.isPatrolActive("overrun_guard") {
		return
	}
	if s.now == nil {
		s.now = time.Now
	}
	// The pass's own report, made once on every path that runs a pass.
	stats := passStats{}
	passStart := s.now()
	defer func() {
		stats.wall = s.now().Sub(passStart)
		if s.passDone != nil {
			s.passDone(stats)
		}
	}()
	nudgeAfter, stopAfter := overrunGuardThresholds(pc)
	scheduledStopAfter := overrunScheduledStopAfter(pc)
	dry := false
	// split_added_lines, the runaway-bead tripwire: at the mark, a seat over
	// this many added lines is stopped early for a split (gt-1eg5u3). 0 is off.
	splitAddedLines := 0
	if cfg := overrunGuardConfig(pc); cfg != nil {
		dry = cfg.DryRun
		splitAddedLines = cfg.SplitAddedLinesOrOff()
	}
	// An unset gate seam is no exemption: every seat's time counts.
	if s.gateRunning == nil {
		s.gateRunning = func(overrunSeat) (bool, error) { return false, nil }
	}
	// An unset escalation seam is no exemption, as for the gate.
	if s.escalationWaiting == nil {
		s.escalationWaiting = func(overrunSeat) (bool, error) { return false, nil }
	}
	// An unset answer seam leaves the clock where the stop left it.
	if s.escalationAnsweredAt == nil {
		s.escalationAnsweredAt = func(overrunSeat) (time.Time, error) { return time.Time{}, nil }
	}
	maxGateCharge := overrunMaxGateCharge(overrunGuardInterval(pc))
	// The ceiling on the gate time one sling may bank is the configured
	// gate_allowance, or twice the stop threshold when none is set: a seat
	// inside its gate counts as working only up to that ceiling.
	maxGateTotal := overrunGateAllowance(pc, stopAfter)
	maxEscalationTotal := overrunMaxEscalationTotal(stopAfter)
	// The escalation read is logged once per tick, not once per seat: a failed
	// read is the same failure for every seat it reaches this cycle.
	escalationReadFailed := false

	now := s.now()

	// Stops that began on an earlier tick and did not finish go first. Their
	// seats are no longer working seats (the session is gone or the seat is
	// parked), so the seat list below cannot find them.
	var resumed map[string]bool
	if !dry {
		resumed = d.resumeOverrunStops(s)
	}
	// A seat whose session has answered nothing for seatUnreachableReleaseAfter
	// never reaches the seat list below: it is built from the seats whose
	// sessions answer, and this one's does not — and that list's read can fail
	// for a reason of its own. The stop path is taken for these seats here,
	// before the list is read, without a mark: there is no session that could
	// record one (gt-wgim24).
	d.releaseUnreachableSeats(d.stopSeamsForUnreachableSeats(s), now, dry)

	seats, err := s.workingSeats()
	if err != nil {
		d.logger.Printf("overrun_guard: cannot list working seats: %v", err)
		return
	}

	// Every working seat's state and per-seat reads are made before any seat is
	// judged: the reads cross the sandbox transport, so they run overrunReadPoolSize at
	// a time (overrunReadPool) and each answer waits in its seat's slot. A seat that is
	// skipped, or whose state cannot be read, leaves its slot empty and makes no read.
	type seatSlot struct {
		take  bool
		slung time.Time
		// dispatch names the sling the run belongs to (overrunSeams.dispatchAt);
		// named is false when a wired dispatchAt found no sling event, which
		// leaves the gate answer where it is.
		dispatch time.Time
		named    bool
		state    overrunState
		reads    overrunSeatReads
		read     bool
	}
	slots := make([]seatSlot, len(seats))
	for i, seat := range seats {
		if seat.Submitted || seat.Parked || (seat.Scheduled && scheduledStopAfter <= 0) || seat.Bead == "" || resumed[seat.Bead] {
			continue
		}
		who := seat.Rig + "/" + seat.Polecat
		slung, ok := s.slungAt(seat)
		if !ok {
			continue
		}
		dispatch, named := slung, true
		if s.dispatchAt != nil {
			dispatch, named = s.dispatchAt(seat)
		}
		slung = slungFloor(slung, seat.SessionStart, seat.RestartedAt)
		state, err := readOverrunState(d.config.TownRoot, seat.Bead)
		if err != nil {
			// An unreadable record could hide a mark already made; act on
			// nothing until it reads, so it makes no per-seat read either.
			d.logger.Printf("overrun_guard: %s: cannot read state for %s: %v", who, seat.Bead, err)
			continue
		}
		slots[i] = seatSlot{take: true, slung: slung, dispatch: dispatch, named: named, state: state}
	}
	poolSize := s.readPoolSize
	if poolSize == 0 {
		poolSize = overrunReadPoolSize
	}
	// A seat whose read would start after the pass budget is left unread and counted; it
	// is not judged this pass.
	budget := overrunPassBudget(overrunGuardInterval(pc))
	// The reads start at the seat the last pass's budget stopped before, wrapping around, so
	// no seat is starved; the judging below stays in seat order.
	first := 0
	if d.overrunCursorBead != "" {
		first = max(slices.IndexFunc(seats, func(seat overrunSeat) bool { return seat.Bead == d.overrunCursorBead }), 0)
	}
	overrunReadPool(len(seats), poolSize, func(k int) {
		i := (first + k) % len(seats)
		if slots[i].take && s.now().Sub(passStart) < budget {
			slots[i].reads = overrunReadSeat(s, seats[i])
			slots[i].read = true
		}
	})
	d.overrunCursorBead = ""
	for k := range seats {
		if i := (first + k) % len(seats); slots[i].take && !slots[i].read {
			if stats.notReached == 0 {
				d.overrunCursorBead = seats[i].Bead
			}
			stats.notReached++
		}
	}

	for i, seat := range seats {
		if !slots[i].take || !slots[i].read {
			continue
		}
		who := seat.Rig + "/" + seat.Polecat
		slung, state, dispatch, named := slots[i].slung, slots[i].state, slots[i].dispatch, slots[i].named
		// The three per-seat reads of the pass, made before the loop for a seat whose
		// state is known to be readable, and folded into the pass's own stats.
		reads := slots[i].reads
		stats.add(seat, reads)
		// A seat whose ESCALATED stop was answered could not resume before the
		// answer, so its clock starts there (gt-bdlg6o). An answer that cannot be
		// read leaves the clock where the stop left it: the direction that stops.
		answered := reads.answeredAt
		if reads.answeredErr != nil {
			if !escalationReadFailed {
				escalationReadFailed = true
				d.logger.Printf("overrun_guard: %s: cannot read the escalation answer for %s, not restarting its clock: %v", who, seat.Bead, reads.answeredErr)
			}
			answered = time.Time{}
		}
		slung = overrunAnsweredFloor(slung, answered)
		state.Bead = seat.Bead
		// Everything that outlives this tick is compared against before, written
		// below only when it moved.
		before := state

		// A restart of the seat starts the clock over (withRestart), so the mark
		// and stop limits below measure the later of the sling and the restart;
		// slung keeps dating the run for the stop's own state.
		state, clockStart := state.withRestart(slung, seat.RestartedAt)

		// A mark written before this clock belongs to an earlier run of the bead
		// (a run that ended, after which the bead was dispatched again). The
		// mark is the bead's, not the seat's: a bead handed to a second seat
		// keeps the clock, and the mark was already made for it.
		nudged := !state.NudgedAt.IsZero() && !state.NudgedAt.Before(clockStart)

		// Gate time does not count (overrun_guard_gate.go). A failed gate read
		// carries the seat's last gate answer for overrunGateReadCarryMax
		// consecutive failures, then counts all of its time: the failure is
		// recorded before the carry is judged, so the third one in a row is the
		// one that stops it (recordGateRead, carriedGate).
		if named {
			state = state.withGateSling(dispatch)
		}
		inGate := reads.inGate
		if reads.gateErr != nil {
			state.recordGateRead(false, false)
			var carried bool
			inGate, carried = state.carriedGate()
			if carried {
				d.logger.Printf("overrun_guard: %s: cannot read the gate state for %s (failure %d in a row), carrying its last gate answer: %v", who, seat.Bead, state.GateReadFailures, reads.gateErr)
			} else {
				d.logger.Printf("overrun_guard: %s: cannot read the gate state for %s (failure %d in a row), counting all of its time: %v", who, seat.Bead, state.GateReadFailures, reads.gateErr)
			}
		} else {
			state.recordGateRead(true, inGate)
		}
		state, gateSpent := state.withGate(clockStart, now, inGate, maxGateCharge, maxGateTotal)

		// A seat waiting on an escalation it raised is waiting on a person, not
		// overrunning (overrun_guard_escalation.go). The escalation is read only
		// outside a gate, which is already exempt, so no stretch is exempt twice.
		waiting := false
		if !inGate {
			waiting = reads.waiting
			if reads.waitingErr != nil {
				if !escalationReadFailed {
					escalationReadFailed = true
					d.logger.Printf("overrun_guard: %s: cannot read the escalation state for %s, counting all of its time: %v", who, seat.Bead, reads.waitingErr)
				}
				waiting = false
			}
		}
		state, escalationSpent := state.withEscalation(clockStart, now, waiting, maxGateCharge, maxEscalationTotal)

		if !dry && !state.sameWait(before) {
			// The gate and escalation accounting outlives the tick: it is saved
			// when it moves, so the next tick — and a stop that begins later —
			// measures the same clock.
			if err := writeOverrunState(d.config.TownRoot, state); err != nil {
				d.logger.Printf("overrun_guard: WARNING: %s: gate or escalation time on %s not saved (%v) — it is counted again next tick", who, seat.Bead, err)
			}
		}

		elapsed := now.Sub(clockStart) - gateSpent - escalationSpent
		if dry && inGate {
			// A dry run writes nothing, so it has no banked gate time to
			// subtract: it says what it sees and leaves the verdict to a real
			// run rather than logging a stop the guard would not make.
			d.logger.Printf("overrun_guard: dry run: %s is inside its gate on %s after %s wall — its clock does not run",
				who, seat.Bead, elapsed.Round(time.Second))
			continue
		}
		if dry && waiting && escalationSpent < maxEscalationTotal {
			// A dry run banks no escalation time either, so without this a seat
			// the live guard exempts as waiting on a person reads as past the
			// stop threshold on every dry tick (gt-4nqej). Past the ceiling the
			// live guard lets the clock run again, so the thresholds below
			// decide there.
			d.logger.Printf("overrun_guard: dry run: %s is waiting on an escalation it raised on %s after %s wall — its clock does not run",
				who, seat.Bead, elapsed.Round(time.Second))
			continue
		}

		in := overrunInput{
			Now: now, SlungAt: clockStart, Nudged: nudged,
			NudgeAt: nudgeAfter, StopAt: stopAfter, GateSpent: gateSpent, EscalationSpent: escalationSpent,
		}
		if seat.Scheduled {
			// Both thresholds at the one limit: the stop wins from there on
			// and no mark can fall due before it.
			in.NudgeAt, in.StopAt = scheduledStopAfter, scheduledStopAfter
		}
		action := decideOverrun(in)
		// A seat judged on a kept read may be marked but never stopped: the
		// submission that ends its run is what this tick's read could not see
		// (gt-80rmki). Both stop paths below refuse it and say why.
		staleRefusal := overrunStaleStopRefusal(seat)

		switch action {
		case overrunNudge:
			if dry {
				d.logger.Printf("overrun_guard: dry run: would mark %s on %s after %s", who, seat.Bead, elapsed.Round(time.Second))
				if staleRefusal == "" {
					if reason := d.overrunTripwireReason(s, seat, elapsed, splitAddedLines, true); reason != "" {
						d.logger.Printf("overrun_guard: dry run: would stop %s on %s for the tripwire: %s", who, seat.Bead, reason)
					}
				}
				continue
			}
			// The threshold marks the seat and nothing else: a message to the
			// session changed nothing measurable (gt-drwph, gt-t61ft), and only
			// the stop acts. The stamp keeps the mark once per run and keeps the
			// progress battery's trigger.
			if s.nudged != nil {
				s.nudged(seat, now)
			}
			state.NudgedAt = now
			if err := writeOverrunState(d.config.TownRoot, state); err != nil {
				d.logger.Printf("overrun_guard: WARNING: %s marked on %s but state not saved (%v) — it may be marked again", who, seat.Bead, err)
				continue
			}
			d.logger.Printf("overrun_guard: marked %s on %s after %s; no message sent", who, seat.Bead, elapsed.Round(time.Second))
			if splitAddedLines <= 0 {
				d.overrunMarkLines(s, seat)
			}
			// The mark is the tripwire's moment: a seat that has already added
			// the limit's worth of lines is stopped here and its bead handed
			// back for a split, rather than run on to the 20 minute stop.
			if reason := d.overrunTripwireReason(s, seat, elapsed, splitAddedLines, false); reason != "" {
				if staleRefusal != "" {
					d.logger.Printf("overrun_guard: not stopping %s on %s for the tripwire: %s", who, seat.Bead, staleRefusal)
					continue
				}
				seat.StopReason = reason
				// The stop's rework decision needs the sling it is stopping, as
				// in the stop case.
				seat.SlingAt = slung
				d.overrunStop(s, seat, state, elapsed)
			}
		case overrunStop:
			if staleRefusal != "" {
				d.logger.Printf("overrun_guard: not stopping %s on %s: %s", who, seat.Bead, staleRefusal)
				continue
			}
			// The stop ran for this run of the bead already and the bead is
			// back in the pool, labeled for a split or as rework. The stop
			// itself ends the run — it records events.TypeOverrunStop before
			// the hand-back — and the dispatch clock reads that same record, so
			// a dispatch after the recorded end is a fresh run the guard
			// polices, even one written before the stop finished
			// (overrunState.stoppedInsideRun, gt-lfszo).
			if state.stoppedInsideRun(slung) {
				continue
			}
			if dry {
				kind := ""
				if seat.Scheduled {
					kind = "scheduled "
				}
				d.logger.Printf("overrun_guard: dry run: would stop %s%s on %s after %s", kind, who, seat.Bead, elapsed.Round(time.Second))
				continue
			}
			if seat.Scheduled {
				d.overrunScheduledStop(s, seat, state, elapsed)
				continue
			}
			// The stop's rework decision needs the sling it is stopping: a head
			// from before it is the branch the seat resumed, not its work.
			seat.SlingAt = slung
			d.overrunStop(s, seat, state, elapsed)
		}
	}
}

// overrunTripwireReason returns the reason the guard stops a seat it has just
// marked whose worktree adds at least limit lines, and "" when the tripwire
// leaves the seat alone: the seat is handed back for a split instead of run on
// to the 20 minute stop (gt-uj5a1i). A zero limit or an unset seam is off, and
// so is a count under the limit. A count that fails is no reason either: the
// mark stands, and the seat runs on to the stop threshold. It is not left to
// the log alone, though: outside a dry run the countFailed seam alerts on it,
// because the tripwire cannot weigh the seat while its worktree cannot be read;
// an alert that could not be delivered is logged too, so the guard's blindness
// is never silent (gt-eb7bzu). dry says no mark was written, so the log makes
// no claim to one.
func (d *Daemon) overrunTripwireReason(s overrunSeams, seat overrunSeat, elapsed time.Duration, limit int, dry bool) string {
	if limit <= 0 || s.addedLines == nil {
		return ""
	}
	n, err := s.addedLines(seat)
	if err != nil {
		who := seat.Rig + "/" + seat.Polecat
		if dry {
			d.logger.Printf("overrun_guard: dry run: %s: cannot count the lines added on %s, so no tripwire stop: %v", who, seat.Bead, err)
			return ""
		}
		d.logger.Printf("overrun_guard: %s: cannot count the lines added on %s, so no tripwire stop; the mark stands and the seat runs on to the stop threshold: %v", who, seat.Bead, err)
		if s.countFailed != nil {
			if alertErr := s.countFailed(seat, err); alertErr != nil {
				d.logger.Printf("overrun_guard: %s: the count-failure alert on %s was not delivered: %v", who, seat.Bead, alertErr)
			}
		}
		return ""
	}
	if n < limit {
		return ""
	}
	return fmt.Sprintf("tripwire: %d added lines at %s, at or over split_added_lines %d; split the bead",
		n, elapsed.Round(time.Second), limit)
}

// overrunMarkLines logs a marked seat's added lines while the tripwire is off,
// so a day of them measures what seats add at the mark without a dry run (gt-y5mlyj).
func (d *Daemon) overrunMarkLines(s overrunSeams, seat overrunSeat) {
	if s.addedLines == nil {
		return
	}
	n, err := s.addedLines(seat)
	if err != nil {
		d.logger.Printf("overrun_guard: tripwire off: cannot count the lines added on %s: %v", seat.Bead, err)
		return
	}
	d.logger.Printf("overrun_guard: tripwire off: %s/%s on %s has %d added lines at the mark", seat.Rig, seat.Polecat, seat.Bead, n)
}

// overrunStaleStopRefusal returns why the guard will not stop a seat judged on
// the kept read of its bead, and "" for a seat judged on this tick's read. A
// stop ends the run and hands the bead back, so it must rest on a read that can
// see the submission ending that run; one taken before the read failed cannot
// (gt-80rmki).
func overrunStaleStopRefusal(seat overrunSeat) string {
	if !seat.Stale {
		return ""
	}
	return fmt.Sprintf("its bead could not be read this tick and the kept read is %d minutes old; a stop rests on a fresh read",
		int(seat.StaleFor.Minutes()))
}

// overrunProdSeams returns the production seams: the daemon's rigs, event
// log and notifier, the gate reader, the seat's added-lines reading, and the
// stop's pause, session, checkpoint and hand-back.
func (d *Daemon) overrunProdSeams() overrunSeams {
	sl := &overrunSlungReader{d: d}
	gate := newOverrunGateReader(d)
	escalation := newOverrunEscalationReader(d)
	// addedLines opens the seat's handle through the one seam that picks it for
	// the stop too, so the count reads the worktree the save, dirty check, push
	// and reset act on. A handle the seam refuses comes back as its error with
	// no count.
	addedLines := func(seat overrunSeat) (int, error) {
		g, err := d.overrunSeatGit(seat)
		if err != nil {
			return 0, err
		}
		return overrunSeatAddedLines(g, "origin/main")
	}
	return d.overrunStopSeams(overrunSeams{
		now:          time.Now,
		workingSeats: d.overrunTickSeats,
		slungAt:      sl.slungAt,
		dispatchAt:   sl.dispatchAt,
		addedLines:   addedLines,
		// A count that fails leaves the tripwire blind on this seat, so it is
		// raised rather than left in the log alone (gt-eb7bzu). The key names
		// the bead as well as the seat: `gt escalate` records a repeat on the
		// open bead, and a bead handed to a new seat is a new condition. The
		// delivery outcome is returned so the guard does not report a blind
		// tripwire as alerted when the alert never landed.
		countFailed: func(seat overrunSeat, err error) error {
			who := seat.Rig + "/" + seat.Polecat
			return d.escalateAlertErr("overrun-count-failed:"+who+":"+seat.Bead, overrunActor, fmt.Sprintf(
				"the overrun guard could not count the lines %s added on %s, so the split_added_lines tripwire cannot weigh the seat; the mark stands and the seat runs on to the stop threshold: %v",
				who, seat.Bead, err))
		},
		gateRunning:          gate.running,
		escalationWaiting:    escalation.waiting,
		escalationAnsweredAt: escalation.answeredAt,
		nudged:               d.enqueueJevProgress,
		passDone:             func(stats passStats) { d.logger.Printf("%s", overrunPassLine(stats)) },
	})
}

// overrunWorkingSeats lists every polecat with a live session that holds a
// bead, across the known rigs. A seat with no live session, or none holding
// work, is idle and absent. It has other callers than the guard (the overseer
// report), so it records nothing about the guard's tick.
func (d *Daemon) overrunWorkingSeats() []overrunSeat {
	seats, _, _ := d.overrunWalkSeats()
	return seats
}

// overrunTickSeats is the seat list the guard's tick judges: the same walk, and
// the count of seats it dropped for an unreadable bead with no usable kept read
// and the first such error, stored for overrunBlindSeats and overrunBlindError.
// Only the tick takes this path, so another caller of overrunWorkingSeats cannot
// wipe them.
func (d *Daemon) overrunTickSeats() ([]overrunSeat, error) {
	seats, blind, firstErr := d.overrunWalkSeats()
	d.overrunKeptReads.setBlind(blind, firstErr)
	return seats, nil
}

// overrunWalkSeats walks the known rigs' polecats and returns the working seats,
// how many it dropped because the seat's bead could not be read and no usable
// kept read stood in, and the first such error in walk order.
func (d *Daemon) overrunWalkSeats() (seats []overrunSeat, blind int, firstErr string) {
	for _, rigName := range d.getKnownRigs() {
		polecatsDir := filepath.Join(d.config.TownRoot, rigName, "polecats")
		names, err := listPolecatWorktrees(polecatsDir)
		if err != nil {
			continue // a rig without polecats
		}
		for _, name := range names {
			seat, ok, blindErr := d.overrunSeatRead(polecatsDir, rigName, name)
			if blindErr != "" {
				blind++
				if firstErr == "" {
					firstErr = blindErr
				}
			}
			if ok {
				seats = append(seats, seat)
			}
		}
	}
	return seats, blind, firstErr
}

// overrunSeatFor reads one polecat's seat state, false when it is idle or
// cannot be read. An unreadable record or bead drops the seat: the guard acts
// only on what it could confirm.
func (d *Daemon) overrunSeatFor(polecatsDir, rigName, name string) (overrunSeat, bool) {
	seat, ok, _ := d.overrunSeatRead(polecatsDir, rigName, name)
	return seat, ok
}

// blindText is the text the tick keeps for a blind seat. An error with no text
// still marks the seat blind, so the count and the text never disagree.
func blindText(err error) string {
	if msg := err.Error(); msg != "" {
		return msg
	}
	return "bead read failed with no error text"
}

// overrunSeatRead is overrunSeatFor and, when the seat was dropped because its
// bead could not be read and no usable kept read stood in, that read's error
// text; otherwise the text is empty (gt-tqv1dk).
func (d *Daemon) overrunSeatRead(polecatsDir, rigName, name string) (seat overrunSeat, ok bool, blindErr string) {
	seat = overrunSeat{Rig: rigName, Polecat: name}
	rec, err := intent.Read(d.config.TownRoot, supervisor.IntentSeat(
		supervisor.SeatIn(d.prefixRegistry(), rigName, constants.RolePolecat, name)))
	if err != nil {
		d.logger.Printf("overrun_guard: %s/%s: cannot read intent record: %v", rigName, name, err)
		return seat, false, ""
	}
	seat.Parked = rec.Held()
	seat.Submitted = rec.Submitted()
	seat.RestartedAt = latestRestart(rec.Restarts)
	if seat.Parked || seat.Submitted {
		return seat, false, "" // nothing to time, and no reason to spend a bd read
	}

	sessionName := session.PolecatSessionName(d.prefixRegistry().PrefixForRig(rigName), name)
	alive, err := d.tmux.HasSession(sessionName)
	if err != nil || !alive {
		return seat, false, ""
	}
	if created, err := d.tmux.GetSessionCreatedTime(sessionName); err == nil {
		seat.SessionStart = created
	}
	if d.gtDoneInFlight(sessionName) {
		seat.Submitted = true
		return seat, false, "" // gt done is running; its intent record and label come minutes later
	}

	bead := rec.WorkBead
	if bead == "" {
		bead, err = d.assignedActiveWorkBead(rigName, fmt.Sprintf("%s/polecats/%s", rigName, name))
		if err != nil {
			d.logger.Printf("overrun_guard: %s/%s: cannot read assigned work: %v", rigName, name, err)
			return seat, false, ""
		}
	}
	if bead == "" {
		return seat, false, ""
	}
	// One read answers the seat's whole bead: whether its work is over, its
	// labels, and the end of the run a submission made. A bead that cannot be
	// read is judged on the last good read the guard kept, when that is young
	// enough; with none it is not judged, because the submission it may hold is
	// the run end the clock has to start after (gt-chd44, gt-80rmki).
	st, err := d.workBeadState(bead)
	if err != nil {
		kept, age, ok := d.overrunKeptReads.judgeable(bead, d.clk().Now())
		if !ok {
			d.logger.Printf("overrun_guard: %s/%s: cannot read bead %s, not judging it this tick: %v", rigName, name, bead, err)
			return seat, false, blindText(err)
		}
		d.logger.Printf("overrun_guard: %s/%s: cannot read bead %s, judged on a read %d minutes old: %v", rigName, name, bead, int(age.Minutes()), err)
		st = kept
		seat.Stale = true
		seat.StaleFor = age
	} else {
		d.overrunKeptReads.keep(bead, st, d.clk().Now())
	}
	if st.closed {
		return seat, false, ""
	}
	seat.Bead = bead
	seat.Submitted = st.submitted
	seat.SubmittedAt = st.submittedAt
	seat.EscalatedEnd = st.escalatedAt
	seat.Scheduled = hasScheduledSlingLabel(st.labels)

	if workDir := resolvePolecatWorktree(polecatsDir, name, rigName); workDir != "" {
		if branch, err := d.gitAt(workDir).CurrentBranch(); err == nil {
			seat.Branch = branch
		}
	}
	return seat, true, ""
}

// overrunBlindSeats is the number of seats the guard's last tick dropped
// because their bead could not be read and no usable kept read stood in, and
// overrunBlindError is the first such read error in that tick. overrunBlindStreak
// is how many ticks in a row dropped one. Nothing reads them yet: the alarm that
// will, after three such ticks in a row, is the next bead of the split, gt-0vl1d4.
func (d *Daemon) overrunBlindSeats() int { return d.overrunKeptReads.blindSeats() }

func (d *Daemon) overrunBlindError() string { return d.overrunKeptReads.blindError() }

func (d *Daemon) overrunBlindStreak() int { return d.overrunKeptReads.blindStreakCount() }

// gtDoneInFlight reports whether the session's heartbeat says gt done is
// running. gt done writes state exiting first (internal/done/done.go) and renews
// it through its gate stages, before the intent record or gt:ready-to-land
// exist, so a fresh exiting heartbeat is the early submitted signal.
func (d *Daemon) gtDoneInFlight(sessionName string) bool {
	return heartbeatShowsGtDone(polecat.ReadSessionHeartbeat(d.config.TownRoot, sessionName), time.Now())
}

// heartbeatShowsGtDone reports whether hb is an exiting heartbeat fresher than
// the stale threshold. A stale one is a gt done that died or wedged: the seat
// stays subject to the guard.
func heartbeatShowsGtDone(hb *polecat.SessionHeartbeat, now time.Time) bool {
	return hb != nil && hb.EffectiveState() == polecat.HeartbeatExiting &&
		now.Sub(hb.Timestamp) < polecat.SessionHeartbeatStaleThreshold
}

// latestRestart returns the newest of the seat's restart stamps, zero when it
// was never restarted. The supervisor keeps only the stamps of its budget
// window, so a run longer than that reads the restart from the guard's own
// record once it has adopted it (withRestart).
func latestRestart(stamps []time.Time) time.Time {
	var out time.Time
	for _, t := range stamps {
		if t.After(out) {
			out = t
		}
	}
	return out
}

// hasScheduledSlingLabel reports whether labels include one with the
// scheduled: prefix that scheduledSlingLabel gives a scheduled sling's bead.
func hasScheduledSlingLabel(labels []string) bool {
	return slices.ContainsFunc(labels, func(l string) bool { return strings.HasPrefix(l, scheduledSlingLabelPrefix) })
}

// overrunSlungReader dates slings from the town event log, reading it once
// per cycle.
type overrunSlungReader struct {
	d      *Daemon
	loaded bool
	clock  *events.DispatchClock
	evs    []events.Event
	// readRecord reads the seat's intent record for the fallback start; a test
	// replaces the read.
	readRecord func(seat overrunSeat) (intent.Record, error)
}

// slungAt is the later of the seat's bead's dispatch and the seat's first spawn
// beyond overrunSessionGrace of it (gt-fv0ezj), false when it is unknown.
// The clock belongs to the bead, not to the seat holding it: it is the earliest
// sling event for the bead that its last run-end event does not end
// (events.DispatchStart), so a bead handed from one seat to another keeps the
// dispatch it first went out on, and a bead whose work was finished, closed or
// whose seat the guard stopped starts over. The bead's notes end a run too, for
// an end whose done event the log never got: SubmittedAt for a submission
// (gt-chd44) and EscalatedEnd for an escalation that submits nothing for the
// host to repair from (gt-ntvac). With no sling in the log at all it falls back
// to the intent record's sling time, then to the seat's agent bead update time,
// which can only read short, so the fallback errs toward not stopping anyone.
// A run the log dispatched to another seat and never to this one is not this
// seat's clock, so it answers no clock and the guard leaves the seat alone: a
// stop on the wrong seat is worse than a missed one (gt-ydc5c4).
func (r *overrunSlungReader) slungAt(seat overrunSeat) (time.Time, bool) {
	start, ok, named := r.dispatchStart(seat)
	if named {
		if !ok {
			return time.Time{}, false
		}
		// A seat that ended without a run-end event keeps the run, so its first
		// spawn beyond the startup grace is where the next run began. Only the
		// first counts: a later respawn must not move the clock again (gt-fv0ezj).
		if sp := events.FirstSpawnAfter(r.evs, seat.Rig, seat.Polecat, start.Add(overrunSessionGrace)); !sp.IsZero() {
			return sp, true
		}
		return start, true
	}

	// No dispatch event names this seat's start. The record's sling time is when
	// the sling reached the seat, so it comes before the agent bead's update
	// time, which moves on every write and can only read short.
	rec, err := r.record(seat)
	if err != nil {
		r.d.logger.Printf("overrun_guard: %s/%s: cannot read intent record for the fallback start: %v", seat.Rig, seat.Polecat, err)
		return time.Time{}, false
	}
	if !rec.SlungAt.IsZero() {
		return rec.SlungAt, true
	}

	id := beads.PolecatBeadIDWithPrefix(beads.GetPrefixForRig(r.d.config.TownRoot, seat.Rig), seat.Rig, seat.Polecat)
	issue, err := r.d.workBeads(r.d.workBeadsEnv(seat.Rig), workBeadReadTimeout).Show(id)
	if err != nil {
		return time.Time{}, false
	}
	if t := polecat.AgentBeadUpdatedAt(issue); !t.IsZero() {
		return t, true
	}
	return time.Time{}, false
}

// record reads the seat's intent record for the fallback start: the read a test
// replaces, or the town's when it sets none.
func (r *overrunSlungReader) record(seat overrunSeat) (intent.Record, error) {
	if r.readRecord != nil {
		return r.readRecord(seat)
	}
	return intent.Read(r.d.config.TownRoot, supervisor.IntentSeat(
		supervisor.SeatFor(seat.Rig, constants.RolePolecat, seat.Polecat)))
}

// dispatchAt is the time of the sling event slungAt starts from: the earliest
// sling of the bead the run's end does not close, before the first-spawn rewrite.
// It is false when the log holds no sling for the bead, or holds one that is
// another seat's, or the seat was slung another bead and not this one back
// (gt-0rkq7c). Only a new sling moves it (gt-uojbm7).
func (r *overrunSlungReader) dispatchAt(seat overrunSeat) (time.Time, bool) {
	start, ok, named := r.dispatchStart(seat)
	return start, named && ok
}

// dispatchStart reads the dispatch clock for seat: the sling event's time, ok
// false when that run is not this seat's, and named false when the log holds no
// sling for the bead at all. A seat slung another bead after the run's sling is
// interrupted: the run is dated from the sling that brought the bead back to the
// seat, not from the interrupted run's first spawn (gt-39mv11).
func (r *overrunSlungReader) dispatchStart(seat overrunSeat) (start time.Time, ok, named bool) {
	if !r.loaded {
		r.loaded = true
		r.clock = events.NewDispatchClock()
		evs, err := events.Read(r.d.config.TownRoot)
		if err != nil {
			r.d.logger.Printf("overrun_guard: reading events: %v", err)
		}
		r.clock.Add(evs)
		r.evs = evs
	}
	// The later end wins: a bead submitted after an escalation was dated from
	// the submission, and one escalated after a submission from the escalation.
	// StartSince never moves the boundary backwards, so passing the later of the
	// two is what makes both ends available to the clock.
	end := seat.SubmittedAt
	if seat.EscalatedEnd.After(end) {
		end = seat.EscalatedEnd
	}
	if start, found := r.clock.StartSince(seat.Bead, end); found {
		if !r.clockNamesSeat(seat, start) {
			return time.Time{}, false, true
		}
		// The seat was slung another bead between this bead's slings, so the run
		// is the one the later sling brought back; the sling before the
		// interruption dates a run the seat spent on that other bead.
		if resumed, interrupted := events.ResumedSince(r.evs, seat.Bead, seatAddress(seat), start); interrupted {
			return resumed, !resumed.IsZero(), true
		}
		return start, true, true
	}
	return time.Time{}, false, false
}

// clockNamesSeat reports whether the run that slungAt dated at start belongs to
// seat: its earliest sling named this seat, or named no seat at all, which
// cannot show the bead moved. A sling in the run that named this seat keeps the
// bead's clock, so a bead handed seat to seat is still dated from the dispatch
// it first went out on (gt-tzbtf). A run the log dispatched only to another seat
// is not this seat's to answer for (gt-ydc5c4).
func (r *overrunSlungReader) clockNamesSeat(seat overrunSeat, start time.Time) bool {
	_, target, ok := r.clock.Dispatched(seat.Bead)
	if !ok || target == "" || target == seatAddress(seat) {
		// !ok is a clock taken from a run end rather than a sling, which is the
		// seat's own submission or escalation and not another seat's dispatch.
		return true
	}
	return r.slingedTo(seat, start)
}

// slingedTo reports whether the log holds a sling of seat's bead to the seat at
// or after since, the start of the run slungAt dated. It reads the log lines
// itself because DispatchClock exposes only the run's earliest sling.
func (r *overrunSlungReader) slingedTo(seat overrunSeat, since time.Time) bool {
	want := seatAddress(seat)
	for _, ev := range r.evs {
		if ev.Type != events.TypeSling || ev.Payload["bead"] != seat.Bead || ev.Payload["target"] != want {
			continue
		}
		if ts, err := time.Parse(time.RFC3339, ev.Timestamp); err == nil && !ts.Before(since) {
			return true
		}
	}
	return false
}

// seatAddress is the identity a sling names seat by, as role.Actor builds it for
// a polecat: "<rig>/polecats/<name>".
func seatAddress(seat overrunSeat) string {
	return seat.Rig + "/polecats/" + seat.Polecat
}
