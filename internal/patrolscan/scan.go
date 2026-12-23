// Package patrolscan is the deterministic half of the witness patrol, run by
// the daemon as the patrol_scan tick (ADR 0005, gt-4k3fj.6). One tick scans one
// rig and does five things:
//
//   - restart: a polecat whose session is confirmed dead while it holds
//     unfinished, unheld work is restarted through the supervisor, which
//     enforces the park/freeze, e-stop, submitted and 3-per-hour budget
//     guards in one place. A submitted seat is restarted once its work bead
//     stops reading as submitted, which is how a landing pulled for rework
//     comes back to a session it no longer has (gt-xs1ni). A seat whose
//     agent bead reads stuck after a DEFERRED exit is restarted the same
//     way, on its preserved branch: that bead is a finished turn left behind
//     by gt done, not a polecat holding the seat (gt-ks62m). A DEFERRED or
//     ESCALATED seat is released instead when a blocking dependency of its
//     bead is unresolved: the bead's assignment is cleared and the bead
//     deferred with the blocker named, because a restart only spawns a
//     session that defers again (gt-otb5m3). A live seat whose branch is on
//     origin with a head from this run, and whose progress evidence has stood
//     still, finished its work and lost its turn: it is restarted onto that
//     branch, at most once per bead per 30 minutes (gt-k6t2b3). A live seat
//     that stopped on an escalation of its own for its open bead, and went
//     quiet after that escalation was closed, is restarted the same way
//     whether or not it pushed, once the close is two minutes old (gt-r3c58b);
//   - orphaned molecules: a polecat that is gone (no session and no
//     directory) leaves its work bead's bonded mol-polecat-work wisp and step
//     wisps open; they are closed so the base bead is not blocked by them;
//   - dead-holder recovery: a hooked or in_progress bead whose polecat is gone
//     (no session, no directory) is released to the ready queue — open and
//     unassigned — with the branch its work survives on recorded as a
//     `resume_branch:` notes line, so the dispatcher resumes that branch
//     instead of starting fresh from main (gt-gzhin.2). A bead carrying
//     gt:ready-to-land, or held by a parked seat, is left alone;
//   - idle seats: a polecat whose session is confirmed gone and which holds
//     no work has its record retired to stop, so nothing keeps reporting the
//     seat dead (gt-613vw). Dispatching work to it sets the record back to run.
//     A seat whose last turn exited ESCALATED is first cleared to idle once
//     its blocker is provably resolved, so a spent escalation stops reading
//     as recovery-needed work (gt-fn9e6.33); a seat whose last turn exited
//     DEFERRED with its work bead closed (a report-only job) is cleared the
//     same way (gt-oa6du); see finishedExitEvidence.
//     A seat still holding the bead it escalated on is restarted on its
//     preserved branch once the escalation that turn raised for the bead is
//     closed, and stays skipped while it is open or cannot be read
//     (gt-4hduq); see SeatEscalationVerdict. A LIVE seat stalled on work that
//     is already closed, or on none, is stopped and retired like an idle one:
//     it has nothing left to progress on and only holds its seat (gt-9p99w);
//   - leaked wisps: a wisp a gone polecat still holds, whether it is pinned,
//     open or in_progress, is closed once it is a day old and its root is
//     gone or closed too; see leakedWisps. An open molecule root a day old
//     whose work bead is closed is closed with its steps unless a polecat
//     still alive holds it (closedWorkRoots).
//
// Every read that fails makes the answer Unknown, and Unknown is never acted
// on: a failed bd read is not "no work", "not held" or "bead gone". The tick
// never reads or drains mail.
//
// Nothing here touches tmux, bd or the filesystem directly. The host (the
// daemon) implements Env; the tests implement it with fakes.
package patrolscan

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/deadseats"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/liveness"
	"github.com/steveyegge/gastown/internal/polecat/spans"
)

// ReadyToLandLabel marks work gt done submitted to the landing worker. It is
// land.LabelReadyToLand, repeated here so this package stays out of the land
// package's dependency tree; a daemon test pins the two together.
const ReadyToLandLabel = "gt:ready-to-land"

// ExitDeferred is the gt done exit type that hands a finished turn on. A
// polecat that exits DEFERRED signaled neither completion nor an escalation:
// its worktree keeps the commits it made and a successor is expected to carry
// the bead on. It is done.ExitDeferred, repeated here so this package stays
// out of the done package's dependency tree; a daemon test pins the two
// together.
const ExitDeferred = "DEFERRED"

// ExitEscalated is the gt done exit type of a polecat that stopped to raise a
// blocker for a human instead of finishing. It is done.ExitEscalated, repeated
// here so this package stays out of the done package's dependency tree; a
// daemon test pins the two together.
const ExitEscalated = "ESCALATED"

// SpawningAgentState is the agent_state gt sling writes before the session and
// the worktree exist, and the only state that reads as mid-dispatch. It is
// beads.AgentStateSpawning, repeated here so this package stays out of the
// beads dependency tree; a daemon test pins the two together.
const SpawningAgentState = "spawning"

// SpawnGrace reports whether a seat whose session is not up is still coming
// up rather than crashed: its agent record says spawning, and the hook that
// dispatched it was written inside the window.
//
// It is polecat.SpawnGrace's rule (gt-yteq), repeated here to keep this
// package out of the polecat dependency tree;
// TestPatrolScanSpawnGraceMatchesPolecat pins the two to one answer.
//
// Only an explicit spawning state earns the window: a running polecat keeps
// writing its own work bead, so that write cannot stand in for a dispatch
// (gt-6hby3). A missing fact (no window, no timestamp, no clock) returns
// false, so a bead nobody can date never earns the grace.
func SpawnGrace(agentState string, updatedAt, now time.Time, grace time.Duration) bool {
	if strings.TrimSpace(agentState) != SpawningAgentState {
		return false
	}
	if grace <= 0 || updatedAt.IsZero() || now.IsZero() {
		return false
	}
	return now.Sub(updatedAt) < grace
}

// Defaults.
const (
	// DefaultDeadSamples is how many consecutive dead samples a seat needs
	// before it is restarted. The count lives in the intent record, so a
	// daemon restart does not reset it. deadseats holds the one value, since
	// the roster and the health line confirm a death at the same count
	// (gt-4rxdi).
	DefaultDeadSamples = deadseats.DefaultSamples
	// DefaultSpawnGrace is the window a dispatched seat is read as starting
	// up rather than crashed in (SpawnGrace).
	DefaultSpawnGrace = 5 * time.Minute
	// DefaultReportWindow is how often one stranded bead may be commented on.
	DefaultReportWindow = 24 * time.Hour
	// DefaultHeartbeatFresh is how recent an "exiting" heartbeat must be for
	// a dead-looking session to be taken as a polecat inside gt done.
	DefaultHeartbeatFresh = 3 * time.Minute
	// reviveQuiet is how long a live seat's progress evidence must stand
	// still before a pushed branch is read as finished work whose turn never
	// ended (revivePushed).
	reviveQuiet = 5 * time.Minute
	// reviveCooldown is how long one bead is left alone after its seat was
	// revived, so a seat that genuinely cannot finish does not restart on
	// every tick.
	reviveCooldown = 30 * time.Minute
	// escalationGrace is how old an answer must be before a live seat is
	// restarted on it: the escalation close nudge reaches a host seat first
	// (reviveAnswered, gt-r3c58b).
	escalationGrace = 2 * time.Minute
)

// Actor is the supervisor actor and comment author of every tick action.
const Actor = "daemon/patrol-scan"

// ResumeBranchKey prefixes the notes line recording the branch a gone
// polecat's unlanded work survives on. The spec dispatcher reads the line
// back (gt-gzhin.3), so the key is part of a bead's contract, not a log
// format: `resume_branch: <branch>`, one per line.
const ResumeBranchKey = "resume_branch:"

// ResumeBranchNote renders one ResumeBranchKey line.
func ResumeBranchNote(branch string) string { return ResumeBranchKey + " " + branch }

// ResumeBranchFromNotes returns the branch the last ResumeBranchKey line in
// notes names, or "" when notes carry none: a bead recovered more than once
// resumes its newest branch.
func ResumeBranchFromNotes(notes string) string {
	branch := ""
	for _, line := range strings.Split(notes, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, ResumeBranchKey) {
			continue
		}
		if b := strings.TrimSpace(strings.TrimPrefix(line, ResumeBranchKey)); b != "" {
			branch = b
		}
	}
	return branch
}

// hasResumeBranch reports whether notes already carry the line for branch, so
// a retry after a failed release does not append it a second time.
func hasResumeBranch(notes, branch string) bool {
	for _, line := range strings.Split(notes, "\n") {
		if strings.TrimSpace(line) == ResumeBranchNote(branch) {
			return true
		}
	}
	return false
}

// AgentRecord is the slice of a polecat's agent bead the tick reads to tell a
// seat the polecat still holds from the record of a finished turn: gt done
// writes the state, the exit type and the cleanup status together when the
// turn ends.
type AgentRecord struct {
	// State is agent_state (stuck, awaiting-gate, paused, done, nuked, ...).
	State string
	// ExitType is the gt done exit type the bead recorded (DEFERRED,
	// ESCALATED, COMPLETED), "" when the bead carries none.
	ExitType string
	// CleanupStatus is the polecat's self-reported git state (clean,
	// has_uncommitted, has_stash, has_unpushed), "" when the bead carries none.
	CleanupStatus string
	// HookBead is hook_bead: the work bead the record says the seat still
	// holds, "" when it holds none.
	HookBead string
	// LastSourceIssue is last_source_issue: the work bead the last turn ran
	// on, which outlives the hook_bead clear gt done writes.
	LastSourceIssue string
	// UpdatedAt is the record's last write, zero when it carries none. Nothing
	// writes the agent bead between the spawn and gt done, so while the state
	// still says spawning this is the spawn time (gt-i3ky2).
	UpdatedAt time.Time
}

// StoppedOnEscalated reports whether the record is the one gt done's ESCALATED
// exit wrote: agent_state stuck beside exit_type ESCALATED. It is the state a
// polecat stopped in on purpose, holding a bead it raised a blocker for, and
// the one both the tick and the daemon's crash detector read before deciding
// whether anything may restart the seat (gt-4hduq).
func (r AgentRecord) StoppedOnEscalated() bool {
	return strings.EqualFold(strings.TrimSpace(r.State), "stuck") &&
		strings.EqualFold(strings.TrimSpace(r.ExitType), ExitEscalated)
}

// Escalation is the slice of an escalation bead the tick matches a stopped
// seat's turn against: who raised it, which bead it names, and whether it is
// still open.
type Escalation struct {
	// ID is the escalation bead's ID, named in the tick's report.
	ID string
	// EscalatedBy is the agent address that raised it, as gt escalate wrote it
	// ("beads/polecats/guzzle").
	EscalatedBy string
	// Title is the escalation's title. The raiser's convention, and the tie
	// that names the bead, is to prefix it with the work bead the turn ran on
	// ("be-01x: <the decision being raised>").
	Title string
	// RelatedBead is the escalation's related_bead field, "" when the raiser
	// set none.
	RelatedBead string
	// Open is true while the escalation has not been closed.
	Open bool
	// CloseReason is the reason the escalation was closed with, "" while it is
	// open or when the closer gave none. The escalation close nudge carries it
	// to the seat (gt-jx0s09).
	CloseReason string
	// CreatedAt and ClosedAt are when the escalation was raised and closed,
	// zero when the record carries no such time. SeatAnsweredAt reads them.
	CreatedAt, ClosedAt time.Time
}

// EscalationVerdict is what the escalations a seat raised for one work bead
// say about restarting the seat that stopped on them.
type EscalationVerdict string

const (
	// EscalationPending: the seat's escalation for the bead is still open, so
	// the decision it stopped for is still pending and the seat is left
	// skipped, exactly as before this rule existed (gt-fn9e6.33).
	EscalationPending EscalationVerdict = "pending"
	// EscalationResolved: the seat's escalation for the bead is closed and none
	// of its escalations for that bead is open, so the turn it stopped can be
	// resumed on its preserved branch (gt-4hduq).
	EscalationResolved EscalationVerdict = "resolved"
	// EscalationUnnamed: no escalation the seat raised names the bead. Nothing
	// proves the blocker spent, so the seat is left skipped.
	EscalationUnnamed EscalationVerdict = "unnamed"
	// EscalationNotStopped: the seat's record is not the ESCALATED stop, so it
	// is waiting on no escalation whatever it has raised (SeatEscalationHold).
	// SeatEscalationVerdict never answers it.
	EscalationNotStopped EscalationVerdict = "not-stopped"
)

// SeatEscalation is the verdict on the escalations one seat raised for one
// work bead.
type SeatEscalation struct {
	Verdict EscalationVerdict
	// ID is the escalation the verdict turns on, "" when none names the bead.
	ID string
	// Detail is why the seat is held, "" when the verdict is resolved.
	Detail string
}

// SeatEscalationVerdict applies the tie between a stopped seat, its work bead
// and the escalations the seat raised, and says whether the seat may be
// restarted. The tie is measured, never assumed (gt-4hduq): the raiser is the
// escalation's escalated_by, which gt escalate writes as the seat's own
// address (rig/polecats/name), and the bead the turn ran on is the one the
// title prefixes ("be-01x: ...") or related_bead names. An escalation someone
// else raised about the same bead is not the seat's and proves nothing about
// its turn; an escalation of the seat's that names no bead proves nothing
// about this one, and either way the seat is held.
//
// One open escalation of the seat's for the bead holds the seat whatever else
// exists — a decision is still pending. Only when none is open does a closed
// one release it.
func SeatEscalationVerdict(rig, name, bead string, raised []Escalation) SeatEscalation {
	matches := seatEscalationMatches(rig, name, bead, raised)
	for _, e := range matches {
		if e.Open {
			return SeatEscalation{Verdict: EscalationPending, ID: e.ID,
				Detail: "agent_state stuck: exit ESCALATED and " + e.ID + " is still open for " + bead}
		}
	}
	if len(matches) > 0 {
		return SeatEscalation{Verdict: EscalationResolved, ID: matches[0].ID}
	}
	return SeatEscalation{Verdict: EscalationUnnamed,
		Detail: "agent_state stuck: exit ESCALATED and no escalation of the seat's names " + bead}
}

// seatEscalationMatches returns the escalations the seat raised that name bead,
// sorted by ID: the raiser is the seat's own address and the bead is named by
// escalationNamesBead. The listing order is bd's, so the answer is taken over
// a sorted copy: the same set of escalations must answer the same way on every
// tick.
func seatEscalationMatches(rig, name, bead string, raised []Escalation) []Escalation {
	seat := rig + "/polecats/" + name
	matches := make([]Escalation, 0, len(raised))
	for _, e := range raised {
		if !strings.EqualFold(strings.TrimSpace(e.EscalatedBy), seat) {
			continue
		}
		if !escalationNamesBead(e, bead) {
			continue
		}
		matches = append(matches, e)
	}
	sort.Slice(matches, func(i, j int) bool { return matches[i].ID < matches[j].ID })
	return matches
}

// SeatAnsweredAt returns when the decision a seat stopped on at exitedAt was
// answered: the latest close of an escalation the seat raised for bead before
// that exit and closed after it. It is zero when that cannot be shown: no such
// escalation, or any of the seat's escalations for bead still open (the seat is
// pending, SeatEscalationVerdict). An escalation whose raise time is unknown or
// after the exit, or whose close time is unknown or not after it, is not
// counted, so an escalation raised later by a seat that kept working is not
// read as the stop's answer.
//
// The overrun guard restarts a stopped seat's clock from this time, so a zero
// answer leaves the clock where the stop left it.
func SeatAnsweredAt(rig, name, bead string, exitedAt time.Time, raised []Escalation) time.Time {
	var answered time.Time
	for _, e := range seatEscalationMatches(rig, name, bead, raised) {
		if e.Open {
			return time.Time{}
		}
		if e.CreatedAt.IsZero() || e.CreatedAt.After(exitedAt) {
			continue
		}
		if e.ClosedAt.After(exitedAt) && e.ClosedAt.After(answered) {
			answered = e.ClosedAt
		}
	}
	return answered
}

// SeatEscalationHold is the one answer to "is this seat waiting on an
// escalation": the seat's record says it stopped on one (StoppedOnEscalated),
// and the verdict over the escalations it raised for bead says what became of
// it. The tick, the daemon's crash detector and the overrun guard all read it,
// so the three cannot disagree. A live seat that raised an escalation and kept
// working is not held, and its escalations are not read: an open escalation
// alone does not make a seat a waiter.
//
// A record that is not the ESCALATED stop answers EscalationNotStopped. The
// escalations are read only for a stopped seat, so an error means a stopped
// seat whose escalations could not be read, and each caller picks its own
// fail-closed direction.
func SeatEscalationHold(rec AgentRecord, rig, name, bead string, readRaised func() ([]Escalation, error)) (SeatEscalation, error) {
	if !rec.StoppedOnEscalated() {
		return SeatEscalation{Verdict: EscalationNotStopped}, nil
	}
	raised, err := readRaised()
	if err != nil {
		return SeatEscalation{}, err
	}
	return SeatEscalationVerdict(rig, name, bead, raised), nil
}

// escalationNamesBead reports whether one escalation names bead: its
// related_bead field, or the work bead the raiser prefixed onto the title. A
// title that merely mentions the bead ("escalating about be-01x") does not
// name it, and the seat stays held.
func escalationNamesBead(e Escalation, bead string) bool {
	if strings.TrimSpace(bead) == "" {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(e.RelatedBead), bead) {
		return true
	}
	title := strings.TrimSpace(e.Title)
	if len(title) <= len(bead) || !strings.EqualFold(title[:len(bead)], bead) {
		return false
	}
	return strings.HasPrefix(title[len(bead):], ":")
}

// GitState is one polecat worktree's live git evidence. The tick measures it
// now rather than reading back the cleanup_status gt done recorded, because
// that record describes the turn that ended: only the worktree as it is today
// can prove nothing is at risk in it (gt-fn9e6.33).
type GitState struct {
	// Branch is the worktree's branch, "" when the probe did not resolve one.
	Branch string
	// Dirty is true when the worktree holds uncommitted work.
	Dirty bool
	// StashCount is the number of stash entries.
	StashCount int
	// UnpushedCommits is the number of commits the probe found preserved
	// nowhere on the rig's origin remote.
	UnpushedCommits int
}

// Work is the slice of a work bead the tick decides on.
type Work struct {
	ID       string
	Status   string
	Assignee string
	Labels   []string
	Design   string
	Notes    string
	// UpdatedAt is when the bead last changed; zero when unknown.
	UpdatedAt time.Time
	// AttachedMolecule is the bonded mol-polecat-work root, "" for none.
	AttachedMolecule string
}

// IsSubmitted reports whether the bead is submitted for landing: it carries
// gt:ready-to-land and is not finished. It is the rule the daemon's crash
// detector and the polecat state readers each apply, named once here so the
// tick cannot answer it differently — gt-xs1ni was the daemon and gt polecat
// list disagreeing about the same seat.
// TestPatrolScanIsSubmittedMatchesPolecat pins this copy to the original.
func (w Work) IsSubmitted() bool {
	if w.IsTerminal() {
		return false
	}
	return w.HasLabel(ReadyToLandLabel)
}

// IsTerminal reports whether the work is over for good: closed or tombstone.
// It repeats beads.IssueStatus.IsTerminal to keep this package out of the
// beads dependency tree; TestPatrolScanIsSubmittedMatchesPolecat pins the two
// to one answer on every status a work bead can be in.
func (w Work) IsTerminal() bool {
	switch strings.TrimSpace(w.Status) {
	case "closed", "tombstone":
		return true
	}
	return false
}

// HasLabel reports whether the bead carries label (case-insensitive).
func (w Work) HasLabel(label string) bool {
	for _, l := range w.Labels {
		if strings.EqualFold(strings.TrimSpace(l), label) {
			return true
		}
	}
	return false
}

// SeatCap is the polecat_pool cap a crash restart answers to and the live
// census behind it (gt-02tcp).
//
// The census counts live polecats, not the seats the pool calls occupied, and
// it leaves out the session of the seat being restarted: a polecat whose agent
// died with its tmux session kept is restarted in that session, one for one,
// so the restart adds no live polecat and must not wait on itself (gt-zwiww).
//
// The zero value is no cap holding the restart: a pool with none, or a cap
// with room. A seat the operator closed with a cap of 0 is not that zero
// value: Closed holds its restart.
type SeatCap struct {
	// Live is how many polecats are live now.
	Live int
	// Limit is the cap they are counted against: the seat's cap for the
	// agent's own seat, or polecat_pool.max_total across every seat. Zero
	// is no cap, which is the answer when the pool has none.
	Limit int
	// Closed is set for a seat the operator closed with a cap of 0 (gt pool
	// set <agent>=0) or one inside its closed window (gt-her01): no restart
	// goes onto it however few polecats are live. Limit stays 0 there, since
	// zero is also how a pool states no cap.
	Closed bool
	// ClosedDetail, when Closed is set, says what shuts the seat, in place of
	// the default "<Key> is 0": a seat inside its closed window names the
	// window and the hour it opens.
	ClosedDetail string
	// Key names the polecat_pool key Limit came from — the key the operator
	// raises — so the wait names what holds it: "polecat_pool.seats.<agent>.cap"
	// or "polecat_pool.max_total". Empty when there is no cap.
	Key string
}

// Full reports whether the cap has no room for one more live polecat. A Limit
// of zero is no cap, so it is never full, unless Closed says the zero is a seat
// the operator closed.
func (c SeatCap) Full() bool { return c.Closed || (c.Limit > 0 && c.Live >= c.Limit) }

// Wisp is the slice of a non-closed wisp the leaked-wisp pass decides on.
type Wisp struct {
	ID       string
	Status   string
	Assignee string
	// Parent is the root or step this wisp hangs under, "" for none.
	Parent string
	// CreatedAt is when the wisp was created; zero when the host could not
	// read it, which the pass reads as an unknown age.
	CreatedAt time.Time
}

// IsClosed reports whether the wisp is over for good: closed or tombstone.
func (w Wisp) IsClosed() bool { return Work{Status: w.Status}.IsTerminal() }

// WorkRef is the work bead a molecule root's blocks edge points at, with the
// status the edge reports for it ("" when that could not be read).
type WorkRef struct {
	ID     string
	Status string
}

// RestartStep is what the tick does with a dead seat that still holds its work
// bead after a DEFERRED or ESCALATED exit.
type RestartStep string

const (
	// RestartWait leaves the seat for a later tick: the death is not confirmed
	// across the configured samples yet.
	RestartWait RestartStep = "wait"
	// RestartResume restarts the seat on its preserved branch.
	RestartResume RestartStep = "resume"
	// RestartRelease frees the seat and defers the bead, because a blocking
	// dependency of the bead is unresolved and a fresh session could only end
	// the way the last one did.
	RestartRelease RestartStep = "release"
)

// RestartPlan is DecideRestart's answer.
type RestartPlan struct {
	Step RestartStep
	// Blocker is the dependency that holds the bead, set with RestartRelease
	// and the first in ID order when several do.
	Blocker WorkRef
}

// DecideRestart decides the restart of a dead seat whose last turn exited
// DEFERRED or ESCALATED and still holds bead: it waits until the death is
// confirmed, releases the seat and defers the bead while one of the bead's
// blocking dependencies is unresolved, and otherwise restarts the seat on its
// preserved branch (gt-otb5m3).
//
// blockers is BlockingDeps' answer, read by the caller; samples is the seat's
// streak of dead samples and confirmedAt the count the patrol acts on.
func DecideRestart(blockers []WorkRef, samples, confirmedAt int) RestartPlan {
	if !deadseats.Confirmed(samples, confirmedAt) {
		return RestartPlan{Step: RestartWait}
	}
	if blocker, held := firstBlocker(blockers); held {
		return RestartPlan{Step: RestartRelease, Blocker: blocker}
	}
	return RestartPlan{Step: RestartResume}
}

// firstBlocker returns the blocker the decision names: the first in ID order,
// so the same set of dependencies answers the same way on every tick.
func firstBlocker(blockers []WorkRef) (WorkRef, bool) {
	if len(blockers) == 0 {
		return WorkRef{}, false
	}
	sorted := append([]WorkRef(nil), blockers...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })
	return sorted[0], true
}

// DeferredBlockerNote is the notes line the tick leaves on a bead it deferred
// because a blocking dependency holds it: what holds it, the exit the seat's
// last turn ended on, and what lets the bead resume. It carries no time, so a
// retried release writes the same line and the tick can tell it is there.
//
// Deferral is the bead's resting place, not a wait the patrol retries: nothing
// reopens the bead when the blocker lands, because the patrol cannot know what
// the blocker's landing means for the work. The line names the blocker so a
// human can undefer it then (gt-otb5m3).
func DeferredBlockerNote(blocker WorkRef, exit string) string {
	return fmt.Sprintf("patrol_scan: deferred: blocked by unresolved dependency %s (%s); the seat's last turn exited %s and was released instead of restarted. Undefer this bead once %s lands.",
		blocker.ID, blockerStatus(blocker), exit, blocker.ID)
}

// blockerStatus names the status a read reported for a blocker, and says it
// was unread rather than leaving a gap.
func blockerStatus(blocker WorkRef) string {
	if status := strings.TrimSpace(blocker.Status); status != "" {
		return status
	}
	return "status unread"
}

// hasDeferredBlockerNote reports whether notes already carry the line, so a
// retry after a failed deferral does not append it a second time.
func hasDeferredBlockerNote(notes, note string) bool {
	return note != "" && strings.Contains(notes, note)
}

// Heartbeat is a polecat's self-reported session heartbeat (heartbeat v2).
type Heartbeat struct {
	State string // working, idle, exiting, stuck
	At    time.Time
}

// Env is everything a tick reads and does. Every read returns an error when
// it could not answer; the tick turns that into Unknown.
type Env interface {
	// Polecats lists the polecat directories of the rig.
	Polecats(rig string) ([]string, error)
	// Intent reads the seat's intent record (fail-closed: an unreadable
	// record comes back held, with an error).
	Intent(rig, polecat string) (intent.Record, error)
	// Assess runs the liveness function for the polecat's session and
	// persists the sample.
	Assess(rig, polecat string) liveness.Result
	// AssignedWork returns the polecat's hooked, in_progress or open work
	// bead, or nil when it has none.
	AssignedWork(rig, polecat string) (*Work, error)
	// WorkBead returns the work bead with the given ID, or nil when the bead
	// is gone. It reads one bead a submitted seat's record names, to tell a
	// real landing wait from a record its landing outlived (gt-xs1ni).
	WorkBead(rig, id string) (*Work, error)
	// BlockingDeps returns the bead's unresolved blocking dependencies — the
	// edges the dispatcher's own admission refuses the bead for — each with
	// the status the read reported. An error, including a bead the read cannot
	// find, means the read could not answer, and the tick acts on nothing.
	BlockingDeps(rig, beadID string) ([]WorkRef, error)
	// OutboxResultPending reports whether the seat's sandbox holds an unapplied
	// outbox result (gt-huj8vd). An error means the probe could not answer.
	OutboxResultPending(rig, name string) (bool, error)
	// DeferBlocked defers a bead whose seat cannot proceed on it: it sets the
	// bead deferred and clears its assignment, but only while it is still
	// assigned to assignee, then appends note to the bead's notes (when note is
	// not empty). It reports whether the bead changed; false with no error
	// means another actor took the bead since the read. An error with true
	// means the bead is deferred but its note was not recorded.
	DeferBlocked(rig, beadID, assignee, note string) (bool, error)
	// ClearSubmission ends a submitted seat's wait whose work bead is no
	// longer submitted for landing, so the ordinary path can decide what the
	// seat needs. It reports whether the record changed.
	ClearSubmission(rig, polecat, workBead string) (bool, error)
	// AgentRecord returns the agent_state, gt done exit type and cleanup
	// status the polecat's agent bead records. It is read only to refuse a
	// restart, never to cause one.
	AgentRecord(rig, polecat string) (AgentRecord, error)
	// PolecatEscalations returns the escalation records raised by the rig's
	// polecat seats, open and closed: the ones a seat that stopped on an
	// escalation is matched against (SeatEscalationVerdict). An error means
	// the read could not answer, and the tick holds the seat on it.
	PolecatEscalations(rig string) ([]Escalation, error)
	// GitState measures the polecat's worktree live. A probe that could not
	// answer returns an error, never a zero state: the tick reads a failed
	// measurement as Unknown and clears nothing on it.
	GitState(rig, polecat string) (GitState, error)
	// PushedSinceSling returns origin's head for the seat's work branch when
	// that head was committed after the bead's sling clock began, "" when the
	// branch is not on origin or its head predates the sling, and an error when
	// the question cannot be answered — an unreadable branch, work bead, sling
	// time or origin. A caller reads the error as Unknown and acts on nothing
	// (gt-hgb91h).
	PushedSinceSling(rig, polecat string) (sha string, err error)
	// ReviveCooldown returns when the patrol last revived the seat for bead,
	// the zero time when it never has, and an error when the record cannot be
	// read: the revival rule then acts on nothing.
	ReviveCooldown(rig, polecat, bead string) (time.Time, error)
	// MarkRevived records that the seat was revived for bead at at. The rule
	// writes it before Restart, so a restart is never taken without its
	// cooldown stamp; a failed write means the restart is not taken.
	MarkRevived(rig, polecat, bead string, at time.Time) error
	// Heartbeat returns the session heartbeat, nil when there is none.
	Heartbeat(rig, polecat string) *Heartbeat
	// Restart restarts the seat through the supervisor.
	Restart(rig, polecat, reason string) error
	// EscalatedRestartFailed records one failed restart of a seat resumed on
	// its closed escalation, and returns how many in a row have failed for bead.
	EscalatedRestartFailed(rig, polecat, bead, cause string) (failures int)
	// Kill stops the seat's live session through the supervisor, which
	// refuses it for a held or e-stopped seat exactly as it refuses Restart.
	// It is the automatic-path kill, so a stall can never outrun an operator's
	// park or e-stop (gt-9p99w).
	Kill(rig, polecat, reason string) error
	// StalledReleaseOwed reports whether a stalled seat's release, whose kill
	// stopped the session, still owes its sandbox removal. An unreadable seat
	// record is an error: the debt is never assumed absent.
	StalledReleaseOwed(rig, polecat string) (bool, error)
	// FinishStalledRelease completes such a release: it retries the removal and
	// retires the seat to stop. Called only for a seat StalledReleaseOwed reports.
	FinishStalledRelease(rig, polecat string) error
	// MarkIdle retires the seat's intent record to stop: its session is gone
	// and it holds no work, so nothing needs it running. It reports whether
	// the record changed.
	MarkIdle(rig, polecat string) (bool, error)
	// ClearStuckExit clears a seat whose last turn is finished and left
	// behind by gt done: the intent record's turn state and exit type are
	// zeroed. The record alone decides: exit is the exit type the tick
	// decided on (ESCALATED or DEFERRED), and a record that no longer reads
	// stuck with that exit is left alone. It leaves the seat's branch and
	// directory alone, and reports whether the clear happened.
	ClearStuckExit(rig, polecat, exit string) (bool, error)
	// MarkSubmitted records the seat's work bead as submitted for landing, so
	// a seat the tick found mid-landing is read from its record on later
	// ticks rather than from liveness.
	MarkSubmitted(rig, polecat, workBead string) error

	// ActiveWork lists hooked, in_progress and open beads assigned to polecats
	// of the rig (assignee "<rig>/polecats/<name>"). All three are assigned
	// statuses; a host that drops one hides that work from the orphan and
	// held-wisp passes (gt-gnqmu).
	ActiveWork(rig string) ([]Work, error)
	// PolecatDirExists reports whether the polecat's directory exists.
	PolecatDirExists(rig, polecat string) (bool, error)
	// SessionExists reports whether the polecat's tmux session exists.
	SessionExists(rig, polecat string) (bool, error)
	// MoleculeStatus returns a molecule root's status; "" with no error
	// means the root is gone (reaped).
	MoleculeStatus(id string) (string, error)
	// CloseMolecule closes a molecule root and its step wisps, returning how
	// many closed. It closes a pinned wisp too.
	CloseMolecule(id, reason string) (int, error)
	// LeakedWisps lists the rig's wisps that are not closed: open,
	// in_progress, pinned and hooked. A status that cannot be listed fails
	// the whole read, since it may be the one holding the leak.
	LeakedWisps(rig string) ([]Wisp, error)
	// WispStatus returns the status of the wisp or bead id names; "" with no
	// error means it is gone (reaped). It reads the parent a listed wisp
	// names.
	WispStatus(id string) (string, error)
	// RootWork returns the work beads a molecule root's blocks edges point
	// at, each with its status as the edge reads it. Empty with no error
	// means the root has no such edge (a patrol root); a root that cannot be
	// read, or an edge whose bead has no readable status, is an error or an
	// empty Status, and the pass treats either as Unknown.
	RootWork(root string) ([]WorkRef, error)
	// SurvivingBranch returns the polecat branch for beadID that is present
	// on the rig's origin remote, "" when none is; an error means unknown.
	SurvivingBranch(rig, beadID string) (string, error)
	// RecordResumeBranch appends the resume_branch notes line naming branch.
	RecordResumeBranch(rig, beadID, branch string) error
	// Reopen releases a gone polecat's work bead to the ready queue, open and
	// unassigned, but only while it is still assigned to assignee: the guard
	// is what makes the release happen once however many ticks see the bead.
	// It reports whether the bead changed.
	Reopen(rig, beadID, assignee string) (bool, error)
	// Comment appends a comment to a bead.
	Comment(beadID, text string) error
}

// StreamCutter is the optional Env extension that answers whether a seat's
// newest transcript ends in a cut model stream: true when it does. An error
// means the read could not answer, and the rule acts on nothing. A host that
// does not implement it has no such rule.
type StreamCutter interface {
	// StreamCut reports whether the seat's newest transcript ends in a cut
	// model stream: its last complete user-or-assistant record has
	// isApiErrorMessage true and a streamCutCause (liveness.StreamCutTail).
	StreamCut(rig, polecat string) (bool, error)
}

// StreamCutDater is the optional StreamCutter extension that also answers when
// the cut was written: the timestamp of the cut record. A caller can age a cut
// from its first sight instead of waiting for a second sample. A host that
// implements StreamCutter without this has no such answer.
type StreamCutDater interface {
	// StreamCutAt reports whether the seat's newest transcript ends in a cut
	// model stream, as StreamCut does, and the timestamp of that cut record.
	// An error means the read could not answer, and the time is not to be used.
	StreamCutAt(rig, name string) (bool, time.Time, error)
}

// ReleasedClaimEnv is the optional Env extension that clears a live seat's claim
// on a work bead the town handed back; a host without it has no such rule.
type ReleasedClaimEnv interface {
	ClearReleasedClaim(rig, polecat string) (bool, error)
}

// UnnamedEscalationFiler is the optional Env extension that tells the overseer about a seat
// that stopped on ESCALATED without filing an escalation that names its bead: it files one on the
// seat's behalf, idempotently by its own key. A host without it files nothing.
type UnnamedEscalationFiler interface {
	FileUnnamedEscalation(rig, polecat, bead string) error
}

// unnamedEscalationGrace is how long after the agent record's last write a seat stopped on
// ESCALATED may have no escalation naming its bead before the tick files one for it: time for the
// seat's own escalation to land.
const unnamedEscalationGrace = 10 * time.Minute

// SpanEnv is the optional Env extension that closes the attempt a confirmed
// dead seat left open. gt sling opens an attempt and gt done ends one, so a
// seat that dies without either leaves its bead looking unfinished; a host
// that does not implement this records nothing.
type SpanEnv interface {
	// CloseDeadSpan ends seat's open attempt on bead at at, with reason saying
	// how the turn ended (dead for a seat that never reported one). A seat
	// with no open attempt writes nothing, and a failed write is the host's
	// to report.
	CloseDeadSpan(bead, seat string, reason spans.Reason, at time.Time) error
}

// OutboxAsideEnv is the optional Env extension that moves a seat's leftover
// sandbox outbox files aside, never deleting them. The scan calls it before
// it resumes a seat stopped on an escalation (gt-lwkrtr).
type OutboxAsideEnv interface {
	// MoveOutboxAside moves rig/name's leftover sandbox outbox files aside under tag.
	MoveOutboxAside(rig, name, tag string) error
}

// Ledger remembers when a bead was last reported, so a report is written
// once per window across ticks and daemon restarts.
type Ledger interface {
	LastReported(key string) (time.Time, bool)
	MarkReported(key string, at time.Time) error
}

// Options tunes a Scanner.
type Options struct {
	// DeadSamples overrides DefaultDeadSamples: the consecutive dead samples
	// that confirm a death. Zero or less means the default, which New fills in.
	DeadSamples int
	// SpawnGrace overrides DefaultSpawnGrace.
	SpawnGrace     time.Duration
	ReportWindow   time.Duration
	HeartbeatFresh time.Duration
	// HoldReason returns why a work bead is held from dispatch ("" when it
	// is not): the dispatchers' hold rule. Nil means no hold rule.
	HoldReason func(Work) string
	// MemoryLedger stands in for the ledger file when it cannot be read, for the rules that must
	// not read an unreadable ledger as "already done" (the unnamed-escalation filing). It must
	// outlive a tick to do its job, so a caller that rebuilds the Scanner each tick passes one it
	// keeps (the daemon does); New gives a nil one a private ledger, which lasts one Scanner.
	MemoryLedger *MemoryLedger
	// IsRefusal reports whether a Restart or Kill error is the supervisor
	// refusing (parked, frozen, e-stop, budget) rather than failing.
	IsRefusal func(error) bool
	// SeatCap reads the polecat_pool cap a crash restart of rig/name answers
	// to, counting every live polecat session but name's own: that session,
	// if it still exists, is the one the restart replaces. Nil leaves the
	// tick uncapped, the behavior before gt-02tcp. An error means the cap
	// could not be read, which is Unknown: a restart taken on an unread cap
	// is a session raised past a limit nobody measured.
	SeatCap func(rig, name string) (SeatCap, error)
	// DoneAge reads how long before now the seat's own most recent event was
	// a gt done for workBead, and false when it was not (no such event, a
	// newer event of the seat's, or a log that cannot be read). With
	// DoneCloseGrace it keeps the DEFERRED recovery from restarting a seat
	// whose bead has had no time to close behind its done (gt-iwgbd). Nil
	// leaves the recovery restarting at once, as before.
	DoneAge func(rig, name, workBead string, now time.Time) (time.Duration, bool)
	// DoneCloseGrace is how long after its done a seat holding an unclosed
	// bead is read as a finished turn. Zero or less turns the wait off. The
	// daemon sets it to the window its crash detector uses (gt-0p9pv).
	DoneCloseGrace time.Duration
	// Reap enables the worktree reap pass. Nil leaves it off, and it does
	// nothing unless the Env also implements ReapEnv.
	Reap *ReapOptions
	Now  func() time.Time
}

// Scanner runs ticks.
type Scanner struct {
	env     Env
	ledger  Ledger
	o       Options
	reapEnv ReapEnv
	spanEnv SpanEnv
	// asideEnv is nil when the Env does not implement OutboxAsideEnv.
	asideEnv OutboxAsideEnv
	// escalations is the one escalation read made for a rig (polecatEscalations).
	escalations escalationsRead
}

// escalationsRead is what the escalation read answered, and for which rig.
type escalationsRead struct {
	read   bool
	rig    string
	raised []Escalation
	err    error
}

// New returns a Scanner with defaults filled in.
func New(env Env, ledger Ledger, o Options) *Scanner {
	if o.MemoryLedger == nil {
		o.MemoryLedger = NewMemoryLedger()
	}
	if o.DeadSamples <= 0 {
		o.DeadSamples = DefaultDeadSamples
	}
	if o.SpawnGrace <= 0 {
		o.SpawnGrace = DefaultSpawnGrace
	}
	if o.ReportWindow <= 0 {
		o.ReportWindow = DefaultReportWindow
	}
	if o.HeartbeatFresh <= 0 {
		o.HeartbeatFresh = DefaultHeartbeatFresh
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.IsRefusal == nil {
		o.IsRefusal = func(error) bool { return false }
	}
	s := &Scanner{env: env, ledger: ledger, o: o}
	s.spanEnv, _ = env.(SpanEnv)
	s.asideEnv, _ = env.(OutboxAsideEnv)
	if o.Reap != nil {
		r := *o.Reap
		if r.Grace <= 0 {
			r.Grace = DefaultReapGrace
		}
		if r.ParkedGrace <= 0 {
			r.ParkedGrace = DefaultReapParkedGrace
		}
		if r.MaxPerTick <= 0 {
			r.MaxPerTick = DefaultReapMaxPerTick
		}
		s.o.Reap = &r
		s.reapEnv, _ = env.(ReapEnv)
	}
	return s
}

// Outcome names what the tick did about one seat or bead.
type Outcome string

const (
	OutcomeRestarted Outcome = "restarted"
	OutcomeRevived   Outcome = "revived"    // a live seat restarted onto its pushed branch
	OutcomeRefused   Outcome = "refused"    // the supervisor said no
	OutcomeFailed    Outcome = "failed"     // an action ran and failed
	OutcomeSkipped   Outcome = "skipped"    // a guard said leave it
	OutcomeUnknown   Outcome = "unknown"    // a read failed; nothing done
	OutcomeWaiting   Outcome = "waiting"    // dead, but not confirmed yet
	OutcomeStalled   Outcome = "stalled"    // reported only
	OutcomeReleased  Outcome = "released"   // a seat freed: a stalled one on finished work, or a recovery whose blocked bead was deferred
	OutcomeClosed    Outcome = "closed"     // orphaned molecule closed
	OutcomeReopened  Outcome = "reopened"   // dead holder's bead returned to the queue
	OutcomeIdled     Outcome = "idled"      // idle seat's record retired to stop
	OutcomeCleared   Outcome = "cleared"    // finished exit's record reset to idle
	OutcomeReaped    Outcome = "reaped"     // finished seat's worktree removed
	OutcomeWouldReap Outcome = "would-reap" // dry-run: a seat a real run would remove
	OutcomeBlocked   Outcome = "blocked"    // not safe to remove, or nuke refused
)

// Finding is one line of a tick's report.
type Finding struct {
	Kind    string // "seat", "molecule", "stranded"
	Subject string // polecat name or bead ID
	Outcome Outcome
	Detail  string
}

func (f Finding) String() string {
	if f.Detail == "" {
		return fmt.Sprintf("%s %s: %s", f.Kind, f.Subject, f.Outcome)
	}
	return fmt.Sprintf("%s %s: %s (%s)", f.Kind, f.Subject, f.Outcome, f.Detail)
}

// Report is one tick of one rig.
type Report struct {
	Rig      string
	Checked  int
	Findings []Finding
	// Errors are reads that failed for the whole rig (listing polecats or
	// active work); the affected pass did nothing.
	Errors []string
}

// Count returns how many findings have outcome o.
func (r Report) Count(o Outcome) int {
	n := 0
	for _, f := range r.Findings {
		if f.Outcome == o {
			n++
		}
	}
	return n
}

// Lines renders the report for the daemon log: one summary line, then one
// line per finding that is not a quiet skip.
func (r Report) Lines() []string {
	lines := []string{fmt.Sprintf("%s: checked %d polecat(s): %d restarted, %d revived, %d refused, %d unknown, %d released, %d molecule(s) closed, %d reopened, %d error(s), %d reaped, %d would-reap, %d blocked",
		r.Rig, r.Checked, r.Count(OutcomeRestarted), r.Count(OutcomeRevived), r.Count(OutcomeRefused), r.Count(OutcomeUnknown), r.Count(OutcomeReleased),
		r.Count(OutcomeClosed), r.Count(OutcomeReopened), len(r.Errors),
		r.Count(OutcomeReaped), r.Count(OutcomeWouldReap), r.Count(OutcomeBlocked))}
	for _, f := range r.Findings {
		lines = append(lines, r.Rig+": "+f.String())
	}
	for _, e := range r.Errors {
		lines = append(lines, r.Rig+": error: "+e)
	}
	return lines
}

// Tick scans one rig once.
func (s *Scanner) Tick(rig string) Report {
	// The escalation read is shared by the seats of one pass, not held across
	// passes: a read that failed would otherwise be answered from the cache
	// forever, and the next tick would never ask again (gt-4sm0bu).
	s.escalations = escalationsRead{}
	r := Report{Rig: rig}
	polecats, err := s.env.Polecats(rig)
	if err != nil {
		r.Errors = append(r.Errors, "listing polecats: "+err.Error())
	} else {
		sort.Strings(polecats)
		for _, name := range polecats {
			r.Checked++
			if f, ok := s.seat(rig, name); ok {
				r.Findings = append(r.Findings, f)
			}
		}
		// The reap pass runs after seat() and before orphans(): removing a
		// directory makes a dead holder's bead recoverable, and the reap
		// vetoes keep any seat with a live bead out of the reaper, so recovery
		// never sees a reaped seat's work.
		left := 0
		if s.reapEnv != nil {
			left = s.o.Reap.MaxPerTick
		}
		// A rig at its directory cap trims before the ordinary pass, in the
		// order the trim ranks its seats: those seats are what the removal
		// budget is for, and the one idle longest goes first. The trim reports
		// a seat once, so the ordinary pass skips it and walks the rest.
		trimmed := map[string]bool{}
		trim, trimErr := s.trimAtDirCap(rig, polecats)
		if trimErr != nil {
			r.Errors = append(r.Errors, "trimming at the directory cap: "+trimErr.Error())
		}
		for i := range trim {
			trimmed[trim[i].name] = true
			if f, ok := s.reap(rig, trim[i].name, &left, &trim[i]); ok {
				r.Findings = append(r.Findings, f)
			}
		}
		for _, name := range polecats {
			if _, isTrim := trimmed[name]; isTrim {
				continue
			}
			if f, ok := s.reap(rig, name, &left, nil); ok {
				r.Findings = append(r.Findings, f)
			}
		}
	}
	s.orphans(rig, &r)
	s.leakedWisps(rig, &r)
	return r
}

// TickSeat scans one seat of one rig through seat(), the rules Tick applies to
// every seat, and reports that seat alone: Checked is 1 and the findings hold
// the seat's own finding, if it has one. It runs none of Tick's rig-wide passes,
// so a caller that names one seat gets that seat's answer and nothing about the
// rest of the rig.
func (s *Scanner) TickSeat(rig, name string) Report {
	// The escalation read belongs to this pass alone, as in Tick: a failed
	// read is asked again by the next pass (gt-4sm0bu).
	s.escalations = escalationsRead{}
	r := Report{Rig: rig, Checked: 1}
	if f, ok := s.seat(rig, name); ok {
		r.Findings = append(r.Findings, f)
	}
	return r
}

// seat decides one polecat. It reports a finding only when there is something
// to say beyond "alive" or "nothing to do".
func (s *Scanner) seat(rig, name string) (Finding, bool) {
	f := Finding{Kind: "seat", Subject: name}
	// spanNote is appended to whatever this seat reports once its dead
	// attempt's span cannot be closed, so a measurement that failed is not
	// silent while the recovery it accompanies goes on.
	spanNote := ""
	skip := func(why string) (Finding, bool) {
		f.Outcome, f.Detail = OutcomeSkipped, why+spanNote
		return f, true
	}
	unknown := func(why string, err error) (Finding, bool) {
		f.Outcome, f.Detail = OutcomeUnknown, why+": "+err.Error()+spanNote
		return f, true
	}

	// The intent record first: it never depends on Dolt, and a held seat
	// needs no liveness sample to be left alone.
	rec, err := s.env.Intent(rig, name)
	if err != nil {
		return unknown("intent record unreadable", err)
	}
	if rec.Held() {
		return Finding{}, false // parked or frozen: the operator's, silently
	}
	if rec.Submitted() {
		// The record is a wait for the landing worker, and the wait is real
		// only while the bead it names is still submitted. gt done writes the
		// label before the record, so a bead that no longer reads as
		// submitted was pulled after the submission — for rework, or by a
		// human — and only the record outlived it. End the wait and fall
		// through to the ordinary dead-session path below: nothing else ever
		// restarts the seat (gt-xs1ni). An unreadable bead is Unknown, never
		// a fall-through — restarting on a failed read is the double-spawn
		// gt-obbx2 closed.
		waiting, err := s.submittedWait(rig, rec)
		if err != nil {
			return unknown("submitted work unreadable", err)
		}
		if waiting {
			return Finding{}, false // gt done handed it to the landing worker
		}
		if _, err := s.env.ClearSubmission(rig, name, rec.WorkBead); err != nil {
			return unknown("ending the stale submission", err)
		}
	}

	res := s.env.Assess(rig, name)
	switch res.Verdict {
	case liveness.Unknown:
		if res.Err == nil {
			res.Err = errors.New(res.Reason)
		}
		return unknown("liveness", res.Err)
	case liveness.Alive:
		memo := &workMemo{}
		// A live seat that pushed its branch and then went quiet has
		// finished its work and lost its turn (revivePushed).
		if f, ok := s.revivePushed(rig, name, res, memo); ok {
			return f, true
		}
		// A live seat whose model stream was cut before it pushed idles at its
		// prompt, with no pushed branch for revivePushed to resume (gt-hd29ip).
		// An unreadable model stream must not skip an answered escalation, so the
		// two rules run through one helper (gt-qmf0d3).
		if f, ok := s.reviveCutThenAnswered(rig, name, res, memo); ok {
			return f, true
		}
		// A live seat that idled after its bead was handed back keeps its claim (gt-28n9jb).
		if f, ok := s.clearReleasedClaim(rig, name, res, memo); ok {
			return f, true
		}
		return Finding{}, false
	case liveness.Stalled:
		if f, ok := s.releaseStalled(rig, name, res); ok {
			return f, true
		}
		// A stall on a pushed branch, on a cut model stream, or after an answered
		// escalation is the same finished or waiting work, only quieter, so the
		// revival is tried before the stall is reported (gt-1ytjck). An unreadable
		// model stream is held for reviveAnswered, as in the Alive branch (gt-x6wnaz).
		memo := &workMemo{}
		if f, ok := s.revivePushed(rig, name, res, memo); ok {
			return f, true
		}
		if f, ok := s.reviveCutThenAnswered(rig, name, res, memo); ok {
			return f, true
		}
		// Reported only: a stall on work that is not over is a long turn,
		// the usual explanation, and the stall threshold is tuned after a
		// measured week (ADR 0005).
		f.Outcome, f.Detail = OutcomeStalled, res.Reason
		return f, true
	}

	// Dead. Confirm it across ticks before acting.
	samples := 0
	if res.Sample != nil {
		samples = res.Sample.DeadSamples
	}

	// A stalled seat whose kill stopped the session but whose sandbox removal
	// failed still holds its record, and nothing else reaches that sandbox. The
	// release is finished here, as the stall path would have finished it.
	owed, err := s.env.StalledReleaseOwed(rig, name)
	if err != nil {
		return unknown("stalled release unreadable", err)
	}
	if owed {
		if err := s.env.FinishStalledRelease(rig, name); err != nil {
			f.Outcome, f.Detail = OutcomeFailed, err.Error()
			return f, true
		}
		f.Outcome, f.Detail = OutcomeReleased, "sandbox removal finished after a stalled kill; session stopped and seat retired to stop"
		return f, true
	}

	work, err := s.env.AssignedWork(rig, name)
	if err != nil {
		return unknown("assigned work unreadable", err)
	}
	if work == nil {
		// Idle or finished: a dead session is not a crash. The record still
		// saying run would keep townhealth reporting the seat dead forever
		// (gt-613vw), so the seat is retired to stop once the death is
		// confirmed across ticks, exactly as a restart is. New fills a zero
		// DeadSamples, so this confirms at the default count and never on the
		// first sample (gt-76dmy).
		if !deadseats.Confirmed(samples, s.o.DeadSamples) {
			return Finding{}, false
		}
		// A seat the last turn left stuck after an ESCALATED or DEFERRED exit
		// is cleared here, before it is retired: a resolved escalation or a
		// closed report-only bead has no work left, so the agent bead is the
		// last record still asking for recovery (gt-fn9e6.33, gt-oa6du).
		// Reading it only once the death is confirmed keeps an
		// alive or spawning seat free of the Dolt read.
		agent, err := s.env.AgentRecord(rig, name)
		if err != nil {
			return unknown("agent state unreadable", err)
		}
		if f, ok := s.clearFinishedExit(rig, name, agent); ok {
			return f, true
		}
		changed, err := s.env.MarkIdle(rig, name)
		if err != nil {
			f.Outcome, f.Detail = OutcomeFailed, "retiring idle seat: "+err.Error()
			return f, true
		}
		if !changed {
			return Finding{}, false // already stopped on an earlier tick
		}
		f.Outcome, f.Detail = OutcomeIdled, "no session and no work; record retired to stop"
		return f, true
	}
	if strings.EqualFold(work.Status, "closed") {
		return Finding{}, false
	}
	if work.IsSubmitted() {
		// gt done writes this label before the record, and that record write is
		// best-effort: a seat whose write was lost still holds the label while
		// the record says run. The label is the authoritative half, so the
		// record is brought up to it. MarkSubmitted also drops the dead sample
		// Assess has just taken, which is what townhealth reads to report a
		// mid-landing seat dead (gt-2z8k1), and later ticks take the record
		// check above before Dolt is read at all.
		if err := s.env.MarkSubmitted(rig, name, work.ID); err != nil {
			f.Outcome, f.Detail = OutcomeFailed, "recording "+work.ID+" as submitted: "+err.Error()
			return f, true
		}
		return skip(work.ID + " is submitted for landing (" + ReadyToLandLabel + "); the landing worker owns it")
	}
	if s.o.HoldReason != nil {
		if why := s.o.HoldReason(*work); why != "" {
			return skip(work.ID + " is held: " + why)
		}
	}
	now := s.o.Now()

	// Hazard 1 (gt-x45us): a polecat that parked itself is not a crash,
	// whatever else the record says. The agent record is read here, only to
	// refuse, and an unreadable one is Unknown. A silent record is an empty
	// State, neither parked nor spawning (gt-a58nn4).
	agent, err := s.env.AgentRecord(rig, name)
	if err != nil {
		return unknown("agent state unreadable", err)
	}
	// Spawn grace (gt-6hby3): gt sling hooks the work bead before the tmux
	// session exists, so work hooked moments ago may be a polecat starting up
	// rather than a crash (issue #1752). Only the agent record can say that —
	// a running polecat keeps writing its work bead, so a recent write there
	// is no evidence of a dispatch — so the check sits after the record read.
	// The record's own write dates the spawn: a seat that says spawning but was
	// last written longer ago than the window never left that state, and the
	// dispatch it names is over (gt-i3ky2).
	if SpawnGrace(agent.State, work.UpdatedAt, now, s.o.SpawnGrace) &&
		SpawnGrace(agent.State, agent.UpdatedAt, now, s.o.SpawnGrace) {
		return skip(fmt.Sprintf("%s hooked %s ago and agent_state=%s; polecat may be spawning",
			work.ID, now.Sub(work.UpdatedAt).Round(time.Second), SpawningAgentState))
	}

	// recovery names the finished turn the restart below resumes — a polecat
	// that ended its turn without completing (gt done's DEFERRED exit), or one
	// that stopped on an escalation whose decision has since been made — and
	// "" is an ordinary crash. released names the escalation that released
	// such a seat, "" when none did.
	recovery, released := "", ""
	switch state := strings.ToLower(strings.TrimSpace(agent.State)); state {
	case "stuck":
		// agent_state=stuck is not a self-park. The only writer is gt done's
		// own exit path, which sets it for every non-COMPLETED exit
		// (internal/cmd/done_agent_state.go); a live polecat that is stuck
		// holds the seat through its heartbeat instead, which is checked
		// below. A stale stuck bead left by a DEFERRED exit is a finished
		// turn whose worktree still holds unpushed commits and whose bead is
		// still hooked, so it falls through to the ordinary dead-session path
		// and the supervisor restarts the seat on its preserved branch rather
		// than leaving the work dead until an operator notices (gt-ks62m).
		switch exit := strings.TrimSpace(agent.ExitType); {
		case strings.EqualFold(exit, ExitDeferred):
			recovery = ExitDeferred
		case strings.EqualFold(exit, ExitEscalated):
			// An ESCALATED exit is the operator's while its blocker stands:
			// the polecat stopped on purpose to raise a blocker, and a restart
			// would fight it. The blocker is the escalation that turn raised
			// for this bead, so the live question is what became of it: still
			// open, the seat is skipped as it always was; closed, the decision
			// was made and the seat has work waiting on it that nothing else
			// will pick up (gt-4hduq). A seat whose bead closed never arrives
			// here — the tick reaches it with no work and clears it there
			// (finishedExitEvidence).
			v, err := SeatEscalationHold(agent, rig, name, work.ID, func() ([]Escalation, error) {
				return s.polecatEscalations(rig)
			})
			if err != nil {
				return unknown("escalations unreadable", err)
			}
			if v.Verdict == EscalationUnnamed {
				if why, filed := s.fileUnnamed(rig, name, work.ID, agent, now); filed {
					return skip(why)
				}
			}
			if v.Verdict != EscalationResolved {
				// Detail is "" for not-stopped. This branch already read the
				// record as the ESCALATED stop, so that answer should not come
				// back, but a held seat must still say why it was skipped.
				if v.Detail == "" {
					return skip("agent_state stuck: exit ESCALATED, escalation verdict " + string(v.Verdict))
				}
				return skip(v.Detail)
			}
			recovery, released = ExitEscalated, v.ID
		default:
			detail := "agent_state stuck: stopped on purpose"
			if exit != "" {
				detail += " (exit " + exit + ")"
			}
			return skip(detail)
		}
	case "awaiting-gate", "paused":
		return skip("agent_state " + state + ": held by the polecat")
	case "done":
		// A done record over live, unsubmitted work is a turn that ended without
		// finishing (gt-tvxjjv), so resume it the way a DEFERRED exit is resumed
		// rather than leaving the bead dead until an operator notices (gt-xj115u).
		recovery = ExitDeferred
	case "nuked":
		return skip("agent_state " + state + ": stopped on purpose")
	}
	if hb := s.env.Heartbeat(rig, name); hb != nil {
		switch strings.ToLower(hb.State) {
		case "stuck":
			return skip("heartbeat says stuck: held by the polecat")
		case "exiting":
			if now.Sub(hb.At) < s.o.HeartbeatFresh {
				return skip("heartbeat says exiting: inside gt done")
			}
		}
	}

	// plan is the decision for a recovery — a DEFERRED or ESCALATED turn that
	// still holds its bead. It reads the bead's unresolved blocking
	// dependencies, because a fresh session cannot resume work something else
	// holds back: it would read the bead and end the same way the last turn did
	// (gt-otb5m3). The read is gated on the confirmed death, so a seat that may
	// still come back costs no bd call. A crash relaunch (recovery "") reads
	// nothing and restarts as it always did.
	plan := RestartPlan{Step: RestartResume}
	switch {
	case recovery != "":
		blockers := []WorkRef(nil)
		if deadseats.Confirmed(samples, s.o.DeadSamples) {
			blockers, err = s.env.BlockingDeps(rig, work.ID)
			if err != nil {
				return unknown("blocking dependencies unreadable", err)
			}
		}
		plan = DecideRestart(blockers, samples, s.o.DeadSamples)
	case !deadseats.Confirmed(samples, s.o.DeadSamples):
		plan.Step = RestartWait
	}
	if plan.Step == RestartWait {
		f.Outcome = OutcomeWaiting
		f.Detail = fmt.Sprintf("%s with %s hooked; dead sample %d of %d", res.Reason, work.ID, samples, s.o.DeadSamples)
		return f, true
	}

	// An unapplied outbox result is finished work the ended-sandbox apply has
	// not written back yet, so a restart would run the bead again over it. A
	// failed probe restarts nothing here, where crash detection reads it as no
	// result because it only logs: a restart is the destructive step.
	// An ESCALATED turn never finished: its leftover is moved aside (gt-lwkrtr).
	pending, err := s.env.OutboxResultPending(rig, name)
	if err != nil {
		return unknown("outbox result unreadable", err)
	}
	if pending && recovery == ExitEscalated && s.asideEnv != nil {
		if err := s.asideEnv.MoveOutboxAside(rig, name, released); err != nil {
			return unknown(fmt.Sprintf("outbox could not be set aside for %s on %s", name, work.ID), err)
		}
	} else if pending {
		return skip(fmt.Sprintf("%s stays hooked: its seat's sandbox holds an unapplied outbox result; not restarted, the ended-sandbox outbox apply owns it", work.ID))
	}

	// A DEFERRED seat whose own last event is a done for this bead ended its
	// turn itself, so an attempt it left open (a gt done whose span write
	// failed) is closed as done, not as a death it did not have. Every other
	// confirmed death closes as dead. The event log is read once here, for a
	// dead session over open work already confirmed across ticks, never for
	// every seat.
	spanReason, spanAt := spans.ReasonDead, lastSeenAt(rec)
	doneAge, doneTurn := time.Duration(0), false
	if recovery == ExitDeferred && s.o.DoneAge != nil {
		if doneAge, doneTurn = s.o.DoneAge(rig, name, work.ID, now); doneTurn {
			// The seat's own done dates the end of its turn, so the attempt
			// closes there rather than at the older liveness sample.
			spanReason, spanAt = spans.ReasonDone, now.Add(-doneAge)
		}
	}

	// The death is confirmed, so the attempt is over: the seat cannot end it
	// itself. It is closed at the last time the seat was seen, not now — the
	// ticks since then are not work — which is why a dead close is a lower
	// bound. A seat the patrol resumes later starts a fresh attempt through
	// the sling path, so the two never overlap (gt-dz78b).
	if err := s.closeDeadSpan(rig, name, work.ID, spanAt, spanReason); err != nil {
		spanNote = "; dead span not closed: " + err.Error()
	}

	if plan.Step == RestartRelease {
		return s.releaseBlocked(rig, name, work, recovery, plan.Blocker, spanNote)
	}

	// A DEFERRED seat's done may trail the bead's close: a report-only run
	// that skipped the close leaves the bead hooked over a dead session, and a
	// restart here starts its agent again for nothing (gt-iwgbd). The wait is
	// bounded: a done whose bead never closes, and a DEFERRED exit with
	// unpushed commits that the town needs resumed (gt-ks62m), end in the same
	// restart once the grace passes. The dead samples are kept, so that restart
	// goes ahead on the first tick after it.
	if doneTurn && s.o.DoneCloseGrace > 0 && doneAge < s.o.DoneCloseGrace {
		return skip(fmt.Sprintf("%s: the seat ran gt done for it %s ago and the bead has not closed yet",
			work.ID, doneAge.Round(time.Second)))
	}

	// The restart below raises a live session, so it spends a seat as a sling
	// does and waits for a free one rather than pushing the town over its cap.
	// Only the crash relaunch answers to the cap: the switch below is the
	// DEFERRED and ESCALATED turns, recoveries of work the town already holds,
	// which keep the handling their own beads gave them. The dead samples
	// accrued are untouched, so the restart goes ahead on the first later tick
	// that finds a free seat (gt-02tcp).
	if recovery == "" && s.o.SeatCap != nil {
		cap, err := s.o.SeatCap(rig, name)
		if err != nil {
			return unknown("seat cap unreadable", err)
		}
		if cap.Full() {
			if cap.Closed {
				if cap.ClosedDetail != "" {
					return skip(fmt.Sprintf("%s stays hooked: %s", work.ID, cap.ClosedDetail))
				}
				return skip(fmt.Sprintf("%s stays hooked: %s is 0, the seat is closed", work.ID, cap.Key))
			}
			return skip(fmt.Sprintf("%s stays hooked: %s full (%d/%d polecats live), waiting for a free seat",
				work.ID, cap.Key, cap.Live, cap.Limit))
		}
	}

	// A recovery restart is not held by the pool (above), but the pool is
	// named beside it: an answered seat resumed on a pool the operator closed
	// must not read as an ordinary restart. The read is informational only —
	// a failure is named, never allowed to stop or change the restart
	// (gt-14qk4q).
	closedNote := ""
	if recovery != "" && s.o.SeatCap != nil {
		cap, capErr := s.o.SeatCap(rig, name)
		if note := closedPoolResumeNote(&cap, capErr); note != "" {
			closedNote = "; " + note
		}
	}

	reason := fmt.Sprintf("patrol scan: %s with %s hooked (%d dead samples)", res.Reason, work.ID, samples)
	switch recovery {
	case ExitDeferred:
		// A restart here is a recovery, not a crash relaunch: name the turn
		// that ended and what the worktree holds, so the reason line reads as
		// the recovery it is (gt-ks62m).
		cleanup := strings.TrimSpace(agent.CleanupStatus)
		if cleanup == "" {
			cleanup = "unknown"
		}
		reason = fmt.Sprintf("patrol scan: %s with %s hooked after a DEFERRED exit (cleanup_status %s, %d dead samples)",
			res.Reason, work.ID, cleanup, samples)
	case ExitEscalated:
		// The release, in one line: the escalation that stopped the turn is
		// closed, so the seat is resumed on its preserved branch (gt-4hduq).
		reason = fmt.Sprintf("patrol scan: %s with %s hooked after an ESCALATED exit (escalation %s closed, %d dead samples)",
			res.Reason, work.ID, released, samples)
	}
	if err := s.env.Restart(rig, name, reason); err != nil {
		if s.o.IsRefusal(err) {
			f.Outcome, f.Detail = OutcomeRefused, err.Error()+spanNote
			return f, true
		}
		f.Outcome, f.Detail = OutcomeFailed, err.Error()+spanNote
		if recovery == ExitEscalated {
			if s.env.EscalatedRestartFailed(rig, name, work.ID, err.Error()) >= 3 {
				return s.reopenAfterFailures(rig, name, work, f)
			}
		}
		return f, true
	}
	f.Outcome, f.Detail = OutcomeRestarted, reason+spanNote+closedNote
	return f, true
}

// reopenAfterFailures reopens an ESCALATED seat's bead after its third failed
// restart, but only while a fresh read finds the seat dead (gt-946wwq).
func (s *Scanner) reopenAfterFailures(rig, name string, work *Work, failed Finding) (Finding, bool) {
	if s.env.Assess(rig, name).Verdict != liveness.Dead {
		return failed, true
	}
	if f, ok := s.recover(rig, *work, name); ok {
		return f, true
	}
	return failed, true
}

// closedPoolResumeNote is what a recovery restart says about the pool it
// resumed on: an answered seat stays on the pool the operator closed and the
// restart names it rather than staying silent (overseer decision 2026-11-24).
// The caller joins a non-empty note after its reason with "; ". A failed read
// is named as the failure it is, so an unread cap never reads as an open pool.
func closedPoolResumeNote(c *SeatCap, err error) string {
	if err != nil {
		return "cap read failed: " + err.Error()
	}
	if c == nil || !c.Closed {
		return ""
	}
	return fmt.Sprintf("resumed on closed pool %s (cap 0)", c.Key)
}

// releaseBlocked frees the seat and defers the bead when the bead cannot
// proceed: an unresolved blocking dependency of the bead the seat holds means a
// restart only spawns a session that would end the turn the way the last one
// did (gt-otb5m3). The seat is released through the path a finished seat uses,
// so the pool can allocate it again, and the bead is deferred to nobody with a
// note naming the blocker, so a human reading it knows why it sits.
//
// Every write fails closed. A guarded deferral that no longer holds means
// another actor took the bead, and the seat is left to that actor. The note is
// appended only once the deferral landed, so it never sits on a bead we did not
// defer; a note write that fails after it is reported as the failed step it is,
// and the seat is left for the next tick, which sees the bead is nobody's.
func (s *Scanner) releaseBlocked(rig, name string, work *Work, exit string, blocker WorkRef, spanNote string) (Finding, bool) {
	f := Finding{Kind: "seat", Subject: name}
	note := DeferredBlockerNote(blocker, exit)
	if hasDeferredBlockerNote(work.Notes, note) {
		note = ""
	}
	moved, err := s.env.DeferBlocked(rig, work.ID, work.Assignee, note)
	if err != nil {
		f.Outcome = OutcomeFailed
		if moved {
			f.Detail = work.ID + " is deferred, but " + err.Error() + spanNote
		} else {
			f.Detail = "deferring " + work.ID + ": " + err.Error() + spanNote
		}
		return f, true
	}
	if !moved {
		f.Outcome, f.Detail = OutcomeSkipped,
			work.ID+" moved to another holder since it was read; the seat is left to it"+spanNote
		return f, true
	}
	if _, err := s.env.MarkIdle(rig, name); err != nil {
		f.Outcome, f.Detail = OutcomeFailed, work.ID+" is deferred, but releasing the seat: "+err.Error()+spanNote
		return f, true
	}
	f.Outcome, f.Detail = OutcomeReleased, fmt.Sprintf(
		"%s is blocked by unresolved dependency %s (%s); exit %s, so the bead was deferred and the seat released",
		work.ID, blocker.ID, blockerStatus(blocker), exit)+spanNote
	return f, true
}

// closeDeadSpan ends the attempt a confirmed-dead seat cannot end itself, at
// the time the seat was last seen to be working, with reason saying how its
// turn ended. An undated seat writes nothing: an end with no time would land
// before the attempt's start and be read as an unpaired line. Best effort: the
// error is reported beside the recovery and never stops it.
func (s *Scanner) closeDeadSpan(rig, name, bead string, at time.Time, reason spans.Reason) error {
	if s.spanEnv == nil || at.IsZero() {
		return nil
	}
	return s.spanEnv.CloseDeadSpan(bead, rig+"/"+name, reason, at)
}

// lastSeenAt is the newest moment the seat's persisted liveness evidence
// dates: the last sample taken, or the last sample at which its evidence
// changed, whichever is later, falling back to the record's own last write. It
// is read before this tick's assessment, so it never answers now. Zero means
// the seat was never dated.
func lastSeenAt(rec intent.Record) time.Time {
	var at time.Time
	if p := rec.Progress; p != nil {
		if p.SampledAt.After(at) {
			at = p.SampledAt
		}
		if p.ChangedAt.After(at) {
			at = p.ChangedAt
		}
	}
	if at.IsZero() {
		at = rec.UpdatedAt
	}
	return at
}

// releaseStalled frees a LIVE but stalled seat that has no work left to make
// progress on: it holds nothing, or a work bead that is closed or tombstoned.
// A live session sitting on a bead that already landed is a zombie — it never
// stops, and it keeps counting toward its seat cap — so the supervisor stops
// the session, and the seat is then retired to stop the way the dead-session
// path retires an idle one (gt-9p99w).
//
// It reports ok=false, leaving the seat exactly as it was, while the seat
// holds work that is not over — open, in_progress, submitted or held — because
// a long turn on live work is the usual explanation for a stall. The stall
// threshold needs no check here: liveness.Assess answers Stalled only once the
// quiet reaches the configured threshold, so a second reading of it could only
// disagree. A read that fails is Unknown: a release is never taken on an
// unanswered read.
func (s *Scanner) releaseStalled(rig, name string, res liveness.Result) (Finding, bool) {
	f := Finding{Kind: "seat", Subject: name}
	work, err := s.env.AssignedWork(rig, name)
	if err != nil {
		f.Outcome, f.Detail = OutcomeUnknown, "stalled seat's work unreadable: "+err.Error()
		return f, true
	}
	if work != nil && !work.IsTerminal() {
		return Finding{}, false
	}
	quiet := res.QuietFor.Round(time.Second)
	what := "no work"
	if work != nil {
		what = work.ID + " is " + strings.TrimSpace(work.Status)
	}
	// The session is stopped first: the supervisor refuses a held, parked or
	// e-stopped seat, and a refused stop is not a release — the record must
	// keep asking for the session the seat still has. Only a stop that went
	// through retires the record, and if that write then fails the next tick
	// retires the dead session the ordinary way.
	reason := fmt.Sprintf("patrol scan: stalled seat holding %s, quiet for %s", what, quiet)
	if err := s.env.Kill(rig, name, reason); err != nil {
		if s.o.IsRefusal(err) {
			f.Outcome, f.Detail = OutcomeRefused, err.Error()
			return f, true
		}
		f.Outcome, f.Detail = OutcomeFailed, err.Error()
		return f, true
	}
	if _, err := s.env.MarkIdle(rig, name); err != nil {
		f.Outcome, f.Detail = OutcomeFailed, "session stopped, retiring the stalled seat: "+err.Error()
		return f, true
	}
	f.Outcome, f.Detail = OutcomeReleased, what+"; session stopped after "+quiet.String()+" quiet"
	return f, true
}

// revivalReason is the restart reason a revival writes: it names the bead, the
// pushed head and the quiet time, so the log and the seat's record say what was
// finished.
func revivalReason(bead, head string, quiet time.Duration) string {
	return fmt.Sprintf("patrol scan: revived %s after %s quiet with its branch pushed at %s; the preserved worktree resumes that branch",
		bead, quiet.Round(time.Second), head)
}

// revivePushed restarts a LIVE seat that finished its work and lost its turn:
// its work bead is open, hooked or in_progress and not submitted, its progress
// evidence has stood still for reviveQuiet, and its branch is on origin with a
// head from this run (Env.PushedSinceSling). That is a polecat that pushed and
// then went quiet before gt done: after a dropped API connection the pane sits
// at an empty prompt, and a nudge cannot reach a sandbox seat, so nothing else
// wakes it. The restart starts a session in the preserved worktree, which
// resumes the pushed branch with the work bead still hooked to the seat.
//
// The rule acts at most once per bead per reviveCooldown, from the stamp
// Env.MarkRevived writes before the restart: a seat revived and quiet again
// inside the cooldown is reported and never restarted again, so one that
// genuinely cannot finish does not loop. The stamp is written even when the
// restart is refused or fails, so neither is retried every tick.
//
// It reports ok=false when the rule does not apply. The dead path's heartbeat
// guard applies first: a seat whose heartbeat says stuck is held by its own
// polecat, and one inside gt done is skipped. A submitted bead, a bead held
// from dispatch, and a bead whose status is not an assigned one are left alone;
// a read that fails is Unknown and nothing is acted on; the supervisor's
// refusal is OutcomeRefused, as for every other restart. The seat's work is
// read through memo, the tick's one read for that seat (gt-1ee3wu).
func (s *Scanner) revivePushed(rig, name string, res liveness.Result, memo *workMemo) (Finding, bool) {
	f := Finding{Kind: "seat", Subject: name}
	if res.QuietFor < reviveQuiet {
		return Finding{}, false
	}
	now := s.o.Now()
	if why, held := s.reviveHeldByHeartbeat(rig, name, now); held {
		f.Outcome, f.Detail = OutcomeSkipped, why
		return f, true
	}
	work, err := s.reviveWork(rig, name, memo)
	if err != nil {
		f.Outcome, f.Detail = OutcomeUnknown, "quiet seat's work unreadable: "+err.Error()
		return f, true
	}
	if work == nil {
		return Finding{}, false
	}
	head, err := s.env.PushedSinceSling(rig, name)
	if err != nil {
		f.Outcome, f.Detail = OutcomeUnknown, "pushed branch unreadable: "+err.Error()
		return f, true
	}
	if head == "" {
		return Finding{}, false
	}
	quiet := res.QuietFor.Round(time.Second)
	return s.reviveRestart(rig, name, work, now, quiet, revivalReason(work.ID, head, quiet)), true
}

// reviveCutMemo restarts a LIVE seat whose model stream was cut before it pushed:
// its transcript's last complete user-or-assistant record is a cut stream, so
// it matches neither revivePushed (no pushed branch) nor reviveAnswered (no
// escalation), and the pane idles at its prompt until the overrun guard stops it at 20 minutes. It
// asks the optional StreamCutter extension; a host without it has no such rule.
// The seat's work is read through memo, the tick's one read for that seat (gt-ph0tc2).
//
// A host that implements StreamCutDater also dates the cut, and the seat's
// quiet time is the larger of res.QuietFor and the cut record's age, so a cut
// seen on its first sample is revived then (gt-0lajvh). A host without it has
// no age: its quiet precondition is checked before any read, as it was.
//
// It shares the revival rule's guards and cooldown: a quiet under reviveQuiet,
// a heartbeat that says stuck or is inside gt done, work that is submitted,
// held or not assigned, and a cut of false leave the seat alone. A StreamCut
// read that fails is Unknown and nothing is acted on, dated or not and whatever
// the seat's quiet time. The guards run before the read, so a guarded seat costs
// no backend read; a seat quiet under reviveQuiet that a guard holds is left
// silent, as when the quiet gate ran first.
// The third return, streamUnknown, is true only when the Unknown is the failed
// model-stream read, so a caller can hold that one case while returning every
// other finding at once.
func (s *Scanner) reviveCutMemo(rig, name string, res liveness.Result, memo *workMemo) (Finding, bool, bool) {
	cutter, ok := s.env.(StreamCutter)
	if !ok {
		return Finding{}, false, false
	}
	dater, dated := s.env.(StreamCutDater)
	if !dated && res.QuietFor < reviveQuiet {
		return Finding{}, false, false
	}
	f := Finding{Kind: "seat", Subject: name}
	now := s.o.Now()
	// quietEnough is true when the seat was already quiet under the sample's own
	// clock. A seat that is not stays silent for every guard below, as it did
	// when the quiet gate ran first: only a dated cut can make it quiet enough.
	quietEnough := res.QuietFor >= reviveQuiet
	if why, held := s.reviveHeldByHeartbeat(rig, name, now); held {
		if !quietEnough {
			return Finding{}, false, false
		}
		f.Outcome, f.Detail = OutcomeSkipped, why
		return f, true, false
	}
	work, err := s.reviveWork(rig, name, memo)
	if err != nil {
		if !quietEnough {
			return Finding{}, false, false
		}
		f.Outcome, f.Detail = OutcomeUnknown, "quiet seat's work unreadable: "+err.Error()
		return f, true, false
	}
	if work == nil {
		return Finding{}, false, false
	}
	// The cut is read after the guards, so a guarded seat costs no backend read.
	// A failed read is Unknown whatever the seat's quiet time: a cut whose time
	// cannot be read is neither "not cut" nor "not old enough".
	quiet := res.QuietFor
	var cut bool
	var cutErr error
	if dated {
		var at time.Time
		cut, at, cutErr = dater.StreamCutAt(rig, name)
		if cutErr == nil && cut {
			quiet = max(quiet, cutAge(now, at))
		}
	} else {
		cut, cutErr = cutter.StreamCut(rig, name)
	}
	if cutErr != nil {
		f.Outcome, f.Detail = OutcomeUnknown, "model stream unreadable: "+cutErr.Error()
		return f, true, true
	}
	if !cut || quiet < reviveQuiet {
		return Finding{}, false, false
	}
	quietFor := quiet.Round(time.Second)
	reason := fmt.Sprintf("patrol scan: revived %s after %s quiet: its model stream was cut and the seat never resumed; the preserved worktree resumes the bead", work.ID, quietFor)
	return s.reviveRestart(rig, name, work, now, quietFor, reason), true, false
}

// reviveCutThenAnswered runs reviveCut before reviveAnswered in the Alive
// branch. A failed model-stream read is the one Unknown it holds: an answered
// escalation means a decision was made and the seat resumes, so reviveAnswered
// runs with its own guards and its finding wins when it has one; otherwise the
// held Unknown is returned. Every other reviveCut finding — a skip, a restart,
// or the Unknown from an unreadable seat work record — is returned at once and
// reviveAnswered does not run, so an unreadable work record is reported exactly
// as it was before (gt-qmf0d3).
func (s *Scanner) reviveCutThenAnswered(rig, name string, res liveness.Result, memo *workMemo) (Finding, bool) {
	f, ok, streamUnknown := s.reviveCutMemo(rig, name, res, memo)
	if ok && !streamUnknown {
		return f, true
	}
	if a, ok := s.reviveAnswered(rig, name, res, memo); ok {
		return a, true
	}
	return f, ok
}

// reviveCut is reviveCutMemo with a memo of its own, for a caller whose tick
// reads no other rule's work: TickCut checks one seat between passes.
func (s *Scanner) reviveCut(rig, name string, res liveness.Result) (Finding, bool) {
	f, ok, _ := s.reviveCutMemo(rig, name, res, &workMemo{})
	return f, ok
}

// cutAge is how long before now the cut record at was written. A zero time,
// the host's answer for a record whose time does not parse, counts as 0.
func cutAge(now, at time.Time) time.Duration {
	if at.IsZero() {
		return 0
	}
	return now.Sub(at)
}

// fileUnnamed files the missing escalation of a seat stopped on ESCALATED whose escalations name
// no bead of its own, once the agent record is older than unnamedEscalationGrace. It reports
// filed=true with the seat's skip detail when it called the filer, success or failure, and false
// when the host has no filer, the record has no write time or the grace has not passed: the seat
// is then skipped as before.
func (s *Scanner) fileUnnamed(rig, name, bead string, agent AgentRecord, now time.Time) (why string, filed bool) {
	filer, ok := s.env.(UnnamedEscalationFiler)
	if !ok || agent.UpdatedAt.IsZero() || now.Sub(agent.UpdatedAt) < unnamedEscalationGrace {
		return "", false
	}
	why = "agent_state stuck: exit ESCALATED and no escalation names " + bead
	// An unreadable ledger file answers every key as just reported, which would skip the filer
	// and say it was filed when nothing was: the rule marks in memory instead, once per exit per
	// daemon run, and says so on every tick.
	ledger := s.ledger
	if le, ok := s.ledger.(LoadErrorer); ok {
		if err := le.LoadError(); err != nil {
			ledger = s.o.MemoryLedger
			why += "; the ledger is unreadable (" + err.Error() + "): marked in memory only, a daemon restart files again"
		}
	}
	// The escalation the host files is raised by the daemon, not the seat, so the verdict stays
	// unnamed after it: the ledger holds the moment it was filed, and a later ESCALATED exit has
	// a record written after that moment and files again. Marked at the time of the filing, so no
	// seat's write time can prune another's key, and a seat still stuck past the ledger's keep
	// is reminded once.
	key := "unnamed-escalation:" + rig + "/" + name + "/" + bead
	if at, done := ledger.LastReported(key); done && !at.Before(agent.UpdatedAt) {
		return why + "; the escalation for the overseer was filed already", true
	}
	if err := filer.FileUnnamedEscalation(rig, name, bead); err != nil {
		return why + "; filing one failed: " + err.Error(), true
	}
	if err := ledger.MarkReported(key, now); err != nil {
		return why + "; filed one for the overseer but remembering it failed: " + err.Error(), true
	}
	return why + "; filed one for the overseer", true
}

// reviveAnswered restarts a LIVE seat that stopped on an escalation of its own
// for its open work bead and went quiet after the escalation was closed
// (gt-r3c58b). A sandbox seat cannot be nudged, and the escalation close nudge
// reaches only a seat that saw the escalation open, so an answer closed while
// the seat waited on it is never read and nothing else wakes the seat.
//
// The close is read as the answer when it came after the seat's last output
// (now minus its quiet time) and at least escalationGrace ago, which leaves the
// close nudge time to reach a host seat first. The rule acts only on a bead the
// seat holds open and has not submitted, and only when the seat's escalations
// for that bead are all closed (SeatEscalationVerdict, the tie the stuck-seat
// tick reads): an open one holds it, and so does a closed one with no close
// time. It needs no pushed branch, so it applies whether or not the seat
// pushed. The restart reason names the escalation and its close reason.
//
// It shares the revival rule's heartbeat guard, work checks and cooldown, so a
// seat is revived for a bead at most once per reviveCooldown, whichever rule
// revived it. The agent record is read before the escalations: only one that
// says the seat stopped on an escalated exit can be waiting on an answer
// (StoppedOnEscalated, the record SeatEscalationHold gates on), so the
// town-wide list is not read for a seat whose record says otherwise. A failed
// read is Unknown and nothing is acted on. It reports ok=false when the rule
// does not apply. The seat's work is read through memo, the tick's one read for
// that seat (gt-1ee3wu).
func (s *Scanner) reviveAnswered(rig, name string, res liveness.Result, memo *workMemo) (Finding, bool) {
	f := Finding{Kind: "seat", Subject: name}
	// A close at or before now-escalationGrace that is after now-QuietFor needs
	// a quiet longer than the grace, so a shorter quiet cannot fire.
	if res.QuietFor <= escalationGrace {
		return Finding{}, false
	}
	now := s.o.Now()
	// This guard stays even though revivePushed, tried first at both call
	// sites, applies the same one: revivePushed returns before its check for a
	// seat quiet under reviveQuiet, so a seat quiet between escalationGrace and
	// reviveQuiet reaches this rule with no earlier heartbeat check (gt-1ee3wu).
	if why, held := s.reviveHeldByHeartbeat(rig, name, now); held {
		f.Outcome, f.Detail = OutcomeSkipped, why
		return f, true
	}
	work, err := s.reviveWork(rig, name, memo)
	if err != nil {
		f.Outcome, f.Detail = OutcomeUnknown, "quiet seat's work unreadable: "+err.Error()
		return f, true
	}
	if work == nil {
		return Finding{}, false
	}
	// The escalation list is one town-wide read, and a seat whose record is not
	// the escalated stop is not waiting on an answer: a seat that raised an
	// escalation and kept working is not held (SeatEscalationHold), so no close
	// is owed to it. Read the list only for a seat that stopped on one, and a
	// list outage is Unknown only for those (gt-ywpshe).
	agent, err := s.env.AgentRecord(rig, name)
	if err != nil {
		f.Outcome, f.Detail = OutcomeUnknown, "agent state unreadable: "+err.Error()
		return f, true
	}
	if !agent.StoppedOnEscalated() {
		return Finding{}, false
	}
	raised, err := s.polecatEscalations(rig)
	if err != nil {
		f.Outcome, f.Detail = OutcomeUnknown, "escalations unreadable: "+err.Error()
		return f, true
	}
	if SeatEscalationVerdict(rig, name, work.ID, raised).Verdict != EscalationResolved {
		return Finding{}, false
	}
	var answer Escalation
	for _, e := range seatEscalationMatches(rig, name, work.ID, raised) {
		if e.ClosedAt.IsZero() {
			f.Outcome, f.Detail = OutcomeSkipped, e.ID+" for "+work.ID+" has no close time; nothing is acted on"
			return f, true
		}
		if e.ClosedAt.After(answer.ClosedAt) {
			answer = e
		}
	}
	if lastOutput := now.Add(-res.QuietFor); !answer.ClosedAt.After(lastOutput) {
		// Closed before the seat last wrote anything: it answered itself, or
		// kept working after the answer. Nothing is waiting on it.
		return Finding{}, false
	}
	if age := now.Sub(answer.ClosedAt); age < escalationGrace {
		f.Outcome, f.Detail = OutcomeSkipped, fmt.Sprintf("%s was closed %s ago; waiting %s for the close nudge to reach the seat",
			answer.ID, age.Round(time.Second), escalationGrace)
		return f, true
	}
	quiet := res.QuietFor.Round(time.Second)
	return s.reviveRestart(rig, name, work, now, quiet, answeredReason(work.ID, answer, quiet)), true
}

// polecatEscalations returns rig's escalation list and its read error. The first
// call for a rig asks env.PolecatEscalations and later calls for that rig answer
// with that read, so the seats one pass judges share it. A call for another rig
// reads again: the list belongs to one rig (gt-ryj7ud).
func (s *Scanner) polecatEscalations(rig string) ([]Escalation, error) {
	if !s.escalations.read || s.escalations.rig != rig {
		s.escalations = escalationsRead{read: true, rig: rig}
		s.escalations.raised, s.escalations.err = s.env.PolecatEscalations(rig)
	}
	return s.escalations.raised, s.escalations.err
}

// reviveHeldByHeartbeat is the heartbeat guard both revival rules apply first:
// a heartbeat that says stuck is held by its own polecat, and an exiting one
// that is still fresh is inside gt done. It returns the reason the seat is held.
func (s *Scanner) reviveHeldByHeartbeat(rig, name string, now time.Time) (string, bool) {
	hb := s.env.Heartbeat(rig, name)
	if hb == nil {
		return "", false
	}
	switch strings.ToLower(strings.TrimSpace(hb.State)) {
	case "stuck":
		return "heartbeat says stuck: held by the polecat", true
	case "exiting":
		if now.Sub(hb.At) < s.o.HeartbeatFresh {
			return "heartbeat says exiting: inside gt done", true
		}
	}
	return "", false
}

// workMemo holds one seat's work read for a tick and the error of that read.
// The tick opens one per seat, and the revive rules sharing it ask AssignedWork
// once between them rather than once each (gt-1ee3wu).
type workMemo struct {
	read bool
	work *Work
	err  error
}

// memoWork returns the seat's work and the error of reading it, asking
// env.AssignedWork on the memo's first call and answering every later call with
// that first read's work and error. A failed first read is the memo's answer
// too: the tick turns it into Unknown and acts on nothing, and a second read
// inside the same tick could not answer where the first did not.
func (s *Scanner) memoWork(memo *workMemo, rig, name string) (*Work, error) {
	if !memo.read {
		memo.read = true
		memo.work, memo.err = s.env.AssignedWork(rig, name)
	}
	return memo.work, memo.err
}

// clearReleasedClaim frees the claim of a live seat that idled after its bead
// was handed back without gt done, so its record still holds the slung bead with
// no turn state. It applies only to a seat quiet for reviveQuiet with no work
// assigned to it. An unreadable record or work bead is Unknown; a failed clear
// is Failed.
func (s *Scanner) clearReleasedClaim(rig, name string, res liveness.Result, memo *workMemo) (Finding, bool) {
	clearer, ok := s.env.(ReleasedClaimEnv)
	if !ok || res.QuietFor < reviveQuiet {
		return Finding{}, false
	}
	f := Finding{Kind: "seat", Subject: name}
	rec, err := s.env.Intent(rig, name)
	if err != nil {
		f.Outcome, f.Detail = OutcomeUnknown, "intent record unreadable: "+err.Error()
		return f, true
	}
	if rec.TurnState != "" || rec.SlungBead == "" {
		return Finding{}, false
	}
	work, err := s.reviveWork(rig, name, memo)
	if err != nil {
		f.Outcome, f.Detail = OutcomeUnknown, "quiet seat's work unreadable: "+err.Error()
		return f, true
	}
	if work != nil {
		return Finding{}, false
	}
	released, err := clearer.ClearReleasedClaim(rig, name)
	if err != nil {
		f.Outcome, f.Detail = OutcomeFailed, err.Error()
		return f, true
	}
	if !released {
		return Finding{}, false
	}
	f.Outcome, f.Detail = OutcomeCleared, "claim on "+rec.SlungBead+" released: its bead was handed back"
	return f, true
}

// reviveWork returns the work bead a quiet live seat may be revived for: an
// assigned bead that is not submitted, in an assigned status, and not held from
// dispatch. It returns nil when the rule does not apply, and an error when the
// bead cannot be read. The read is taken through memo, so rules sharing a memo
// for one seat read the bead once between them.
func (s *Scanner) reviveWork(rig, name string, memo *workMemo) (*Work, error) {
	work, err := s.memoWork(memo, rig, name)
	if err != nil {
		return nil, err
	}
	if work == nil || work.IsSubmitted() {
		return nil, nil
	}
	switch strings.ToLower(strings.TrimSpace(work.Status)) {
	case "hooked", "in_progress", "open":
	default:
		return nil, nil
	}
	if s.o.HoldReason != nil {
		if why := s.o.HoldReason(*work); why != "" {
			return nil, nil
		}
	}
	return work, nil
}

// reviveRestart is the end both revival rules share: a bead revived inside
// reviveCooldown is skipped, the cooldown stamp is written before the restart so
// a failed restart is not retried every tick, and the supervisor's refusal or
// failure is the outcome. reason is the restart reason; quiet is the seat's
// quiet time, named when the cooldown holds it.
func (s *Scanner) reviveRestart(rig, name string, work *Work, now time.Time, quiet time.Duration, reason string) Finding {
	f := Finding{Kind: "seat", Subject: name}
	at, err := s.env.ReviveCooldown(rig, name, work.ID)
	if err != nil {
		f.Outcome, f.Detail = OutcomeUnknown, "revival cooldown unreadable: "+err.Error()
		return f
	}
	if !at.IsZero() && now.Sub(at) < reviveCooldown {
		f.Outcome = OutcomeSkipped
		f.Detail = fmt.Sprintf("%s was revived %s ago and is quiet again for %s; the %s cooldown holds it until %s",
			work.ID, now.Sub(at).Round(time.Second), quiet, reviveCooldown, at.Add(reviveCooldown).Format(time.RFC3339))
		return f
	}
	if err := s.env.MarkRevived(rig, name, work.ID, now); err != nil {
		f.Outcome, f.Detail = OutcomeUnknown, "recording the revival: "+err.Error()
		return f
	}
	if err := s.env.Restart(rig, name, reason); err != nil {
		if s.o.IsRefusal(err) {
			f.Outcome, f.Detail = OutcomeRefused, err.Error()
			return f
		}
		f.Outcome, f.Detail = OutcomeFailed, err.Error()
		return f
	}
	f.Outcome, f.Detail = OutcomeRevived, reason
	return f
}

// answeredReason is the restart reason an answered-escalation revival writes: it
// names the bead, the escalation the seat stopped on and its close reason, so the
// log and the seat's record say what was answered.
func answeredReason(bead string, e Escalation, quiet time.Duration) string {
	answer := fmt.Sprintf("closed with the reason %q", e.CloseReason)
	if e.CloseReason == "" {
		answer = "closed with no close reason"
	}
	return fmt.Sprintf("patrol scan: revived %s after %s quiet: escalation %s was %s, after the seat's last output",
		bead, quiet, e.ID, answer)
}

// finishedExitEvidence returns the evidence that the seat the last turn left
// stuck after an ESCALATED or DEFERRED exit has nothing left to recover, or ""
// when it may not be cleared. Every condition is measured now, so a seat that
// fails any one of them is left exactly as the tick leaves it today — the
// operator's escalation, a turn a successor is expected to resume, or an
// unmeasured one. An error is a condition the tick could not measure, and
// nothing is cleared on an unknown.
//
// For ESCALATED a resolved escalation means the seat has no work: its work
// bead is closed. For DEFERRED the same holds of a report-only job, which
// closes its bead and then exits DEFERRED as mol-deep-review tells it
// (gt-oa6du). Either way the tick reaches this from the no-work path. A seat
// whose bead is still open is skipped or restarted further up, which is the
// "still the operator's" and "work to resume" case (gt-fn9e6.33).
func (s *Scanner) finishedExitEvidence(rig, name string, agent AgentRecord) (string, error) {
	if !strings.EqualFold(strings.TrimSpace(agent.State), "stuck") {
		return "", nil
	}
	if exit := strings.TrimSpace(agent.ExitType); !strings.EqualFold(exit, ExitEscalated) && !strings.EqualFold(exit, ExitDeferred) {
		return "", nil
	}
	// A record still pointing at a hooked bead has not finished the turn that
	// escalated, whatever its state says.
	if strings.TrimSpace(agent.HookBead) != "" {
		return "", nil
	}
	live, err := s.env.SessionExists(rig, name)
	if err != nil {
		return "", fmt.Errorf("session query: %w", err)
	}
	if live {
		return "", nil
	}
	// The bead the turn ran on is the escalation's subject: while it is open
	// the blocker stands, and a record naming none proves nothing.
	source := strings.TrimSpace(agent.LastSourceIssue)
	if source == "" {
		return "", nil
	}
	work, err := s.env.WorkBead(rig, source)
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", source, err)
	}
	if work == nil || !work.IsTerminal() {
		return "", nil
	}
	git, err := s.env.GitState(rig, name)
	if err != nil {
		return "", fmt.Errorf("measuring the worktree: %w", err)
	}
	if git.Dirty || git.StashCount > 0 || git.UnpushedCommits > 0 {
		return "", nil
	}
	if git.Branch != "" {
		return fmt.Sprintf("%s is closed; no session, no hook, worktree clean on %s", source, git.Branch), nil
	}
	return source + " is closed; no session, no hook, worktree clean", nil
}

// clearFinishedExit clears one seat's finished ESCALATED or DEFERRED record
// and reports the finding to log. ok is false when the seat is left exactly as
// the tick would have left it without this pass: nothing proven finished, or a
// record an earlier tick already cleared.
func (s *Scanner) clearFinishedExit(rig, name string, agent AgentRecord) (Finding, bool) {
	f := Finding{Kind: "seat", Subject: name}
	evidence, err := s.finishedExitEvidence(rig, name, agent)
	if err != nil {
		f.Outcome, f.Detail = OutcomeUnknown, "checking a finished exit: "+err.Error()
		return f, true
	}
	if evidence == "" {
		return Finding{}, false
	}
	exit := strings.ToUpper(strings.TrimSpace(agent.ExitType))
	changed, err := s.env.ClearStuckExit(rig, name, exit)
	if err != nil {
		f.Outcome, f.Detail = OutcomeFailed, "clearing a finished exit: "+err.Error()
		return f, true
	}
	if !changed {
		return Finding{}, false
	}
	why := "blocker resolved"
	if exit == ExitDeferred {
		why = "turn finished"
	}
	f.Outcome, f.Detail = OutcomeCleared, "exit "+exit+", "+why+" ("+evidence+"); record reset to idle"
	return f, true
}

// submittedWait reports whether a submitted seat's record still describes a
// landing that is waiting: the bead the record names carries
// gt:ready-to-land and has not closed. A record with no work_bead keeps the
// wait — it was written before the field existed and names nothing to check.
func (s *Scanner) submittedWait(rig string, rec intent.Record) (bool, error) {
	if rec.WorkBead == "" {
		return true, nil
	}
	work, err := s.env.WorkBead(rig, rec.WorkBead)
	if err != nil {
		return false, err
	}
	if work == nil {
		return false, nil // the bead is gone: nothing is waiting to land
	}
	return work.IsSubmitted(), nil
}

// orphans scans from the beads side: work held by a polecat that no longer
// exists. That polecat is invisible to the seat pass, which walks directories.
func (s *Scanner) orphans(rig string, r *Report) {
	work, err := s.env.ActiveWork(rig)
	if err != nil {
		r.Errors = append(r.Errors, "listing active work: "+err.Error())
		return
	}
	prefix := rig + "/polecats/"
	sort.Slice(work, func(i, j int) bool { return work[i].ID < work[j].ID })
	for _, w := range work {
		if !strings.HasPrefix(w.Assignee, prefix) {
			continue
		}
		name := strings.TrimPrefix(w.Assignee, prefix)
		if name == "" || strings.Contains(name, "/") {
			continue
		}
		gone, why := s.holderGone(rig, name)
		if why != "" {
			r.Findings = append(r.Findings, Finding{Kind: "stranded", Subject: w.ID, Outcome: OutcomeUnknown, Detail: why})
			continue
		}
		if !gone {
			continue
		}
		if w.IsSubmitted() {
			continue // the landing worker owns it; a dead holder is expected
		}
		if f, ok := s.molecule(w, name); ok {
			r.Findings = append(r.Findings, f)
		}
		if f, ok := s.recover(rig, w, name); ok {
			r.Findings = append(r.Findings, f)
		}
	}
}

// holderGone reports whether the polecat has neither a directory nor a
// session. A non-empty why means a read failed and the answer is unknown.
func (s *Scanner) holderGone(rig, name string) (gone bool, why string) {
	exists, err := s.env.PolecatDirExists(rig, name)
	if err != nil {
		return false, "polecat directory unreadable: " + err.Error()
	}
	if exists {
		return false, "" // the seat pass owns a polecat that still has a directory
	}
	alive, err := s.env.SessionExists(rig, name)
	if err != nil {
		return false, "session query failed: " + err.Error()
	}
	return !alive, ""
}

// molecule closes the orphaned work molecule bonded to w, if one is open.
func (s *Scanner) molecule(w Work, holder string) (Finding, bool) {
	if w.AttachedMolecule == "" {
		return Finding{}, false
	}
	f := Finding{Kind: "molecule", Subject: w.AttachedMolecule}
	status, err := s.env.MoleculeStatus(w.AttachedMolecule)
	if err != nil {
		f.Outcome, f.Detail = OutcomeUnknown, "molecule status unreadable: "+err.Error()
		return f, true
	}
	if status == "" || strings.EqualFold(status, "closed") {
		return Finding{}, false
	}
	reason := fmt.Sprintf("Orphaned mol-polecat-work: owning polecat %s no longer exists (patrol scan)", holder)
	n, err := s.env.CloseMolecule(w.AttachedMolecule, reason)
	if err != nil {
		f.Outcome, f.Detail = OutcomeFailed, fmt.Sprintf("closed %d, then: %v", n, err)
		return f, true
	}
	f.Outcome, f.Detail = OutcomeClosed, fmt.Sprintf("%d wisp(s) closed; base bead %s", n, w.ID)
	return f, true
}

// recover returns a gone polecat's work bead to the ready queue — open,
// unassigned — with the branch its work survives on recorded as a notes line,
// so the spec dispatcher resumes that branch rather than starting fresh from
// main (gt-gzhin.2). It reports a finding only when there is something to say.
//
// Every read and write fails closed. An unreadable seat record, a branch
// state that cannot be determined, or a notes write that failed leaves the
// bead hooked where it is; a parked seat is the operator's. The guarded
// release makes the bead change once, so a later tick that still sees it
// (the release itself failed) retries instead of racing.
func (s *Scanner) recover(rig string, w Work, holder string) (Finding, bool) {
	f := Finding{Kind: "stranded", Subject: w.ID}
	rec, err := s.env.Intent(rig, holder)
	if err != nil {
		f.Outcome, f.Detail = OutcomeUnknown, "holder record unreadable: "+err.Error()
		return f, true
	}
	if rec.Held() {
		return Finding{}, false // parked or frozen: the operator's, silently
	}

	branch, err := s.env.SurvivingBranch(rig, w.ID)
	if err != nil {
		f.Outcome, f.Detail = OutcomeUnknown, "surviving-work check failed: "+err.Error()
		return f, true
	}
	// The notes line is written first: a release whose branch record was lost
	// sends the dispatcher to main on work that exists on a branch, which is
	// the discard this recovery exists to prevent. A retry finds the line
	// already there and writes only the release.
	if branch != "" && !hasResumeBranch(w.Notes, branch) {
		if err := s.env.RecordResumeBranch(rig, w.ID, branch); err != nil {
			f.Outcome, f.Detail = OutcomeFailed, "recording "+ResumeBranchNote(branch)+": "+err.Error()
			return f, true
		}
	}
	reopened, err := s.env.Reopen(rig, w.ID, w.Assignee)
	if err != nil {
		f.Outcome, f.Detail = OutcomeFailed, "reopening "+w.ID+": "+err.Error()
		return f, true
	}
	if !reopened {
		return Finding{}, false // released or reassigned since the list read
	}

	f.Outcome = OutcomeReopened
	f.Detail = "no surviving branch"
	if branch != "" {
		f.Detail = ResumeBranchNote(branch)
	}
	s.reopenComment(rig, w, holder, branch, &f)
	return f, true
}

// reopenComment leaves the durable human-readable record of a recovery, once
// per report window: the status change is a bead event nothing reads back,
// and the notes line is machine contract, not narrative.
func (s *Scanner) reopenComment(rig string, w Work, holder, branch string, f *Finding) {
	now := s.o.Now()
	key := rig + "/" + w.ID
	if last, ok := s.ledger.LastReported(key); ok && now.Sub(last) < s.o.ReportWindow {
		return
	}
	if err := s.env.Comment(w.ID, ReopenedComment(w, rig, holder, branch)); err != nil {
		// The bead is reopened; only its record is missing. Say so rather than
		// claim a clean recovery.
		f.Detail += "; comment failed: " + err.Error()
		return
	}
	if err := s.ledger.MarkReported(key, now); err != nil {
		f.Detail += "; ledger not updated: " + err.Error()
	}
}

// ReopenedComment is the text of the record left on a bead the tick returned
// to the ready queue.
func ReopenedComment(w Work, rig, holder, branch string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "REOPENED (patrol scan): %s was %s and assigned to %s/polecats/%s, which no longer exists (no session, no directory).", w.ID, w.Status, rig, holder)
	b.WriteString(" Returned to the ready queue, unassigned.")
	if branch != "" {
		fmt.Fprintf(&b, " Unlanded work survives on branch %s (%s); resume it rather than starting from main.", branch, ResumeBranchNote(branch))
	} else {
		b.WriteString(" No polecat branch carries unlanded work for it.")
	}
	return b.String()
}

const (
	// leakedWispMinAge is how old a wisp must be before the leaked-wisp pass
	// closes it: a seat that was just torn down may still be finishing.
	leakedWispMinAge = 24 * time.Hour
	// leakedWispMaxPerTick caps the closes one tick makes; the rest wait for
	// the next tick.
	leakedWispMaxPerTick = 20
)

// leakedWisps closes wisps held by a polecat seat that no longer exists.
// orphans reaches only the wisps bonded to a hooked or in_progress work bead,
// so a pinned wisp, or a step whose root is gone, stays open for good.
//
// A wisp is closed only when all of these hold:
//   - its assignee is <rig>/polecats/<name>, holderGone says the seat has no
//     directory and no session, and its intent record is not held;
//   - no hooked or in_progress work bead is assigned to that seat, because
//     molecule and recover own that work;
//   - it is older than leakedWispMinAge;
//   - its parent is absent, closed, a listed wisp of the same seat that this
//     rule closes too, or an open molecule root with no holder whose listed
//     wisps all pass the rule; the root is closed with them.
//
// A wisp is also left open while any listed wisp under it fails the rule,
// because CloseMolecule closes the whole tree under the wisp it is given.
// Every read that fails yields Unknown and no write.
//
// Unless a failed read or the cap on closes ends the tick first, the pass then
// closes the open molecule roots whose work bead is over (closedWorkRoots).
func (s *Scanner) leakedWisps(rig string, r *Report) {
	unknown := func(subject, why string) {
		r.Findings = append(r.Findings, Finding{Kind: "wisp", Subject: subject, Outcome: OutcomeUnknown, Detail: why})
	}
	prefix := rig + "/polecats/"
	wisps, err := s.env.LeakedWisps(rig)
	if err != nil {
		unknown(rig, "listing wisps: "+err.Error())
		return
	}
	closed := map[string]bool{}
	calls := 0 // failed closes count: a bd that errors is not retried 20 times a tick
	for _, w := range wisps {
		// The usual tick: no polecat holds a wisp, so the holder rules read
		// nothing.
		if strings.HasPrefix(w.Assignee, prefix) {
			if !s.heldWisps(rig, r, wisps, closed, &calls) {
				return
			}
			break
		}
	}
	s.closedWorkRoots(r, wisps, closed, &calls)
}

// heldWisps is the holder half of the leaked-wisp pass, run only when some
// polecat of the rig holds a wisp. It adds the molecules it closes to closed
// and counts its close calls in calls. It reports false when the pass is over
// for the tick: a failed read, or the cap on closes.
func (s *Scanner) heldWisps(rig string, r *Report, wisps []Wisp, closed map[string]bool, calls *int) bool {
	unknown := func(subject, why string) {
		r.Findings = append(r.Findings, Finding{Kind: "wisp", Subject: subject, Outcome: OutcomeUnknown, Detail: why})
	}
	prefix := rig + "/polecats/"
	active, err := s.env.ActiveWork(rig)
	if err != nil {
		unknown(rig, "listing active work: "+err.Error())
		return false
	}
	p := &wispPass{
		s: s, rig: rig, prefix: prefix, now: s.o.Now(), unknown: unknown,
		byID: map[string]Wisp{}, children: map[string][]string{},
		busy: map[string]bool{}, seats: map[string]bool{},
		eligible: map[string]bool{}, visiting: map[string]bool{},
		tree: map[string]bool{}, parents: map[string]bool{},
	}
	for _, a := range active {
		if strings.HasPrefix(a.Assignee, prefix) {
			p.busy[strings.TrimPrefix(a.Assignee, prefix)] = true
		}
	}
	for _, w := range wisps {
		if w.ID == "" || w.IsClosed() {
			continue
		}
		p.byID[w.ID] = w
		if w.Parent != "" {
			p.children[w.Parent] = append(p.children[w.Parent], w.ID)
		}
	}

	// Roots before the steps under them: closing a root closes its steps, so
	// a step whose ancestor was just closed is not closed a second time.
	ids := make([]string, 0, len(p.byID))
	for id := range p.byID {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		if di, dj := p.depth(ids[i]), p.depth(ids[j]); di != dj {
			return di < dj
		}
		return ids[i] < ids[j]
	})
	for _, id := range ids {
		w := p.byID[id]
		if !p.closable(id) || p.coveredBy(w, closed) {
			continue
		}
		// A wisp under an unassigned root goes with the root or not at all:
		// the root is what a leaked tree is closed from, and a root left
		// open (a live or a young wisp under it) leaves its steps alone.
		if p.unassignedAncestor(id) != "" {
			continue
		}
		if *calls >= leakedWispMaxPerTick {
			r.Findings = append(r.Findings, capFinding(id))
			return false
		}
		name := strings.TrimPrefix(w.Assignee, prefix)
		reason := fmt.Sprintf("Leaked wisp: holder %s no longer exists (patrol scan)", name)
		if w.Assignee == "" {
			reason = "Leaked wisp tree: molecule root has no holder (patrol scan)"
		}
		*calls++
		n, err := s.env.CloseMolecule(id, reason)
		f := Finding{Kind: "wisp", Subject: id}
		if err != nil {
			f.Outcome, f.Detail = OutcomeFailed, fmt.Sprintf("closed %d, then: %v", n, err)
			r.Findings = append(r.Findings, f)
			continue
		}
		closed[id] = true
		detail := fmt.Sprintf("%d wisp(s) closed; %s, held by %s", n, w.Status, name)
		if w.Assignee == "" {
			detail = fmt.Sprintf("%d wisp(s) closed; %s molecule root, no holder", n, w.Status)
		}
		f.Outcome, f.Detail = OutcomeClosed, detail
		r.Findings = append(r.Findings, f)
	}
	return true
}

// capFinding is the report line for a wisp left to the next tick because the
// tick has made leakedWispMaxPerTick close calls.
func capFinding(id string) Finding {
	return Finding{Kind: "wisp", Subject: id, Outcome: OutcomeSkipped,
		Detail: fmt.Sprintf("closed %d this tick; the rest wait for the next", leakedWispMaxPerTick)}
}

// closedWorkRoots closes open molecule roots whose work bead is over, held by
// a gone polecat or by nobody. The holder rules reach only wisps a gone
// polecat holds, so a root that leaked by some other path (a work bead closed
// by hand, a landing that outlived its seat) stays open for good; the blocks
// edge from the root to its work bead is the one record that does not depend
// on the path.
//
// A root is closed only when all of these hold:
//   - it is a listed, open wisp with no parent, older than leakedWispMinAge,
//     that the holder rules did not already close this tick;
//   - no polecat that is still alive holds it: that polecat may be finishing
//     its steps;
//   - it has at least one blocks edge to a work bead, and every such bead
//     reads closed or tombstone. An edge to another wisp is not a work bead.
//
// A root with no blocks edge (a patrol root), a young root, a root a live
// polecat holds, and a root whose work bead is anything but over are left
// alone. A root, an edge, a holder or a work bead that cannot be read yields
// Unknown and no write. The reads are one RootWork per candidate root and a
// holder check for a candidate a polecat holds, so a tick with no candidate
// makes none.
func (s *Scanner) closedWorkRoots(r *Report, wisps []Wisp, closed map[string]bool, calls *int) {
	now := s.o.Now()
	for _, w := range wisps {
		if w.ID == "" || w.Parent != "" || closed[w.ID] || !strings.EqualFold(strings.TrimSpace(w.Status), "open") {
			continue
		}
		unknown := func(why string) {
			r.Findings = append(r.Findings, Finding{Kind: "wisp", Subject: w.ID, Outcome: OutcomeUnknown, Detail: why})
		}
		if w.CreatedAt.IsZero() {
			unknown("created_at unreadable")
			continue
		}
		if now.Sub(w.CreatedAt) <= leakedWispMinAge {
			continue
		}
		if rig, name, held := strings.Cut(w.Assignee, "/polecats/"); held {
			gone, why := s.holderGone(rig, name)
			if why != "" {
				unknown("holder " + name + ": " + why)
				continue
			}
			if !gone {
				continue
			}
		}
		refs, err := s.env.RootWork(w.ID)
		if err != nil {
			unknown("work bead edge unreadable: " + err.Error())
			continue
		}
		var work []WorkRef
		for _, ref := range refs {
			if !strings.Contains(ref.ID, "-wisp-") {
				work = append(work, ref)
			}
		}
		if len(work) == 0 {
			continue
		}
		over := true
		for _, ref := range work {
			if strings.TrimSpace(ref.Status) == "" {
				unknown("status of work bead " + ref.ID + " unreadable")
				over = false
				break
			}
			if !(Work{Status: ref.Status}).IsTerminal() {
				over = false
				break
			}
		}
		if !over {
			continue
		}
		if *calls >= leakedWispMaxPerTick {
			r.Findings = append(r.Findings, capFinding(w.ID))
			return
		}
		*calls++
		n, err := s.env.CloseMolecule(w.ID, "Leaked wisp tree: work bead "+work[0].ID+" is "+strings.TrimSpace(work[0].Status)+" (patrol scan)")
		f := Finding{Kind: "wisp", Subject: w.ID}
		if err != nil {
			f.Outcome, f.Detail = OutcomeFailed, fmt.Sprintf("closed %d, then: %v", n, err)
		} else {
			closed[w.ID] = true
			f.Outcome, f.Detail = OutcomeClosed, fmt.Sprintf("%d wisp(s) closed; molecule root whose work bead %s is %s", n, work[0].ID, strings.TrimSpace(work[0].Status))
		}
		r.Findings = append(r.Findings, f)
	}
}

// wispPass is the state of one leakedWisps run: the listing, and the answers
// each rule has already given, so a seat or a parent is read once.
type wispPass struct {
	s       *Scanner
	rig     string
	prefix  string
	now     time.Time
	unknown func(subject, why string)

	byID     map[string]Wisp
	children map[string][]string // listed wisps under each parent ID
	busy     map[string]bool     // seats with a hooked or in_progress work bead
	seats    map[string]bool     // seat -> its wisps may be closed
	eligible map[string]bool     // wisp -> the rule holds for it alone
	visiting map[string]bool     // wisps on the parent chain being walked
	tree     map[string]bool     // wisp -> eligible, as is every listed wisp under it
	parents  map[string]bool     // unlisted parent -> absent or closed
}

// seatGone reports whether the seat's wisps may be closed: it holds no work
// bead, has neither directory nor session, and is not parked or frozen. A
// read that fails is reported once per seat.
func (p *wispPass) seatGone(name string) bool {
	if ok, seen := p.seats[name]; seen {
		return ok
	}
	ok := p.readSeat(name)
	p.seats[name] = ok
	return ok
}

func (p *wispPass) readSeat(name string) bool {
	if name == "" || strings.Contains(name, "/") || p.busy[name] {
		return false
	}
	gone, why := p.s.holderGone(p.rig, name)
	if why != "" {
		p.unknown(name, "wisps held by "+name+": "+why)
		return false
	}
	if !gone {
		return false
	}
	rec, err := p.s.env.Intent(p.rig, name)
	if err != nil {
		p.unknown(name, "wisps held by "+name+": holder record unreadable: "+err.Error())
		return false
	}
	return !rec.Held() // parked or frozen: the operator's, silently
}

// ok reports whether the rule holds for the wisp alone.
func (p *wispPass) ok(id string) bool {
	if v, seen := p.eligible[id]; seen {
		return v
	}
	if p.visiting[id] {
		return false // a parent cycle has no root to close from
	}
	p.visiting[id] = true
	defer delete(p.visiting, id)
	v := p.check(p.byID[id])
	p.eligible[id] = v
	return v
}

func (p *wispPass) check(w Wisp) bool {
	if w.Assignee == "" {
		return p.orphanRoot(w)
	}
	if !strings.HasPrefix(w.Assignee, p.prefix) || !p.seatGone(strings.TrimPrefix(w.Assignee, p.prefix)) {
		return false
	}
	if w.CreatedAt.IsZero() {
		p.unknown(w.ID, "created_at unreadable")
		return false
	}
	if p.now.Sub(w.CreatedAt) <= leakedWispMinAge {
		return false
	}
	return p.parentOK(w)
}

// orphanRoot reports whether w is an open molecule root and nothing holds it.
// The steps of a molecule whose root was never assigned hang there, so the
// root is the wisp that carries the leak; closable adds the condition that
// every listed wisp under it passes the rule, because closing the root
// closes that whole tree.
func (p *wispPass) orphanRoot(w Wisp) bool {
	if w.Parent != "" || !strings.EqualFold(strings.TrimSpace(w.Status), "open") {
		return false
	}
	if w.CreatedAt.IsZero() {
		p.unknown(w.ID, "created_at unreadable")
		return false
	}
	return p.now.Sub(w.CreatedAt) > leakedWispMinAge
}

// parentOK reports whether the wisp's parent is absent, closed, a listed
// wisp of the same seat that the rule closes too, or a listed wisp with no
// assignee that the rule closes too (an unassigned root: the loop never
// closes a step under one on its own).
func (p *wispPass) parentOK(w Wisp) bool {
	if w.Parent == "" {
		return true
	}
	if parent, listed := p.byID[w.Parent]; listed {
		return (parent.Assignee == w.Assignee || parent.Assignee == "") && p.ok(parent.ID)
	}
	if v, seen := p.parents[w.Parent]; seen {
		return v
	}
	status, err := p.s.env.WispStatus(w.Parent)
	if err != nil {
		p.unknown(w.ID, "parent "+w.Parent+" unreadable: "+err.Error())
		return false // not cached: the next wisp under it asks again
	}
	v := status == "" || strings.EqualFold(strings.TrimSpace(status), "closed")
	p.parents[w.Parent] = v
	return v
}

// closable reports whether the wisp passes the rule and so does every listed
// wisp under it.
func (p *wispPass) closable(id string) bool {
	if v, seen := p.tree[id]; seen {
		return v
	}
	v := p.ok(id)
	for _, c := range p.children[id] {
		if !v {
			break
		}
		v = p.closable(c)
	}
	p.tree[id] = v
	return v
}

// depth counts the listed wisps above id, stopping at a cycle.
func (p *wispPass) depth(id string) int {
	seen := map[string]bool{id: true}
	n := 0
	for {
		parent, listed := p.byID[p.byID[id].Parent]
		if !listed || seen[parent.ID] {
			return n
		}
		seen[parent.ID] = true
		id = parent.ID
		n++
	}
}

// unassignedAncestor returns the nearest listed ancestor of id that has no
// assignee, "" when the chain above id has none. A wisp under one is closed
// with that ancestor, which the loop reaches first: closing a step on its
// own would clear the very wisp the next tick reads the tree from.
func (p *wispPass) unassignedAncestor(id string) string {
	seen := map[string]bool{id: true}
	for {
		parent, listed := p.byID[p.byID[id].Parent]
		if !listed || seen[parent.ID] {
			return ""
		}
		if parent.Assignee == "" {
			return parent.ID
		}
		seen[parent.ID] = true
		id = parent.ID
	}
}

// coveredBy reports whether a listed ancestor of w was closed this tick.
func (p *wispPass) coveredBy(w Wisp, closed map[string]bool) bool {
	seen := map[string]bool{w.ID: true}
	for {
		parent, listed := p.byID[w.Parent]
		if !listed || seen[parent.ID] {
			return false
		}
		if closed[parent.ID] {
			return true
		}
		seen[parent.ID] = true
		w = parent
	}
}
