package polecat

import (
	"strings"

	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/seatfacts"
)

const (
	WorkstateVerdictWorking       = "WORKING"
	WorkstateVerdictSafeToNuke    = "SAFE_TO_NUKE"
	WorkstateVerdictPendingMR     = "PENDING_MR"
	WorkstateVerdictNeedsRecovery = "NEEDS_RECOVERY"
	WorkstateVerdictNeedsMQSubmit = "NEEDS_MQ_SUBMIT"
	// WorkstateVerdictSubmitted means the polecat's work is submitted for
	// landing and the landing worker owns it until it lands. Like PENDING_MR it
	// is a hands-off verdict: nothing to recover, nothing to restart, and the
	// seat is not reusable until the landing releases the assignment. It is
	// separate from PENDING_MR because there need not be a merge request at all
	// (a direct-to-main landing carries none), and reporting an MR that does
	// not exist sends a reader looking for one (gt-eqiid).
	WorkstateVerdictSubmitted = "SUBMITTED"
)

// CleanupStatusSourceRecorded is the provenance tag for a cleanup_status
// value. Every cleanup_status in the system is a self-report written by
// `gt done` onto the polecat's agent bead (internal/done selfReportCleanupStatus)
// — a recorded hint about a moment in the past, never a live measurement.
// claude-41j.1 D9 retires the "ZFC: trust polecat self-report" carve-out that
// treated it as authoritative; consumers must show which side of that line a
// field came from, and the tag exists so the demotion is visible at the API
// boundary instead of only in a doc comment.
const CleanupStatusSourceRecorded = "recorded"

// GitStateSource labels where a WorkstateInput's git facts came from. The
// reuse verdict re-derives from live git on every evaluation, so a consumer
// must be able to tell a measured answer from a recalled one.
const (
	// GitStateSourceLive means a live probe ran and answered: GitDirty,
	// StashCount and UnpushedCommits are that probe's measurement, and they
	// supersede the recorded cleanup_status for git-derived verdicts.
	GitStateSourceLive = "live"

	// GitStateSourceUnknown means a live probe was attempted and failed.
	// Git facts are unknown and the verdict fails closed.
	GitStateSourceUnknown = "unknown"

	// GitStateSourceRecorded means no live probe was attempted at all, so the
	// recorded cleanup_status stays authoritative for git-derived verdicts.
	// This is the zero value's meaning: a caller that has no worktree to
	// probe (a counts-only capacity projection, a bead-only pool check) keeps
	// failing closed rather than silently acquiring a cleaner verdict it
	// never measured.
	GitStateSourceRecorded = "recorded"
)

// WorkstateInput contains the lifecycle, git, and merge-queue facts needed to
// classify a polecat consistently across list, recovery, witness, and capacity.
type WorkstateInput struct {
	State    State
	HookBead string
	// HookBeadSubmitted reports that the hook reference names work submitted
	// for landing (HookBeadDisposition.Submitted). The hook is still set — by
	// design, the landing worker needs it — so without this the classifier
	// reads a submitted seat as a seat still holding work.
	HookBeadSubmitted bool
	// HookHandedBack reports that the caller knows the still-set hook bead was
	// handed back, so the hook-still-set predicate does not fire (gt-4145ui).
	HookHandedBack bool
	// LandingRecorded reports that the seat's submitted work is recorded as
	// landed (SubmissionLanded). Such a seat no longer counts toward capacity:
	// its work is on the target and it waits only for its sandbox to end
	// (gt-jhz3t0). A failed or rejected landing leaves it false.
	LandingRecorded                bool
	CleanupStatus                  CleanupStatus
	IgnoreCleanupStatus            bool
	PartialSpawnWithoutDurableHook bool
	PushFailed                     bool
	MRFailed                       bool
	Branch                         string
	GitDirty                       bool
	GitDirtyReason                 string
	StashCount                     int
	UnpushedCommits                int
	GitCheckFailed                 bool
	GitCheckFailedReason           string
	GitStateSource                 string
	ActiveWorkBlocker              string
	ActiveWorkCountsTowardCapacity bool
	ActiveMR                       string
	ActiveMRBlocker                string
	MQCheckRequired                bool
	HasSubmittableWork             bool
	MQNotRequired                  bool
	AssignedBeadTerminal           bool
	MRSubmitted                    bool
	MQLookupFailed                 bool
	// SandboxWorkLost: a sandbox seat whose sandbox the gateway affirmed gone
	// left unfinished work (SandboxWorkBead) and no pushed or resume branch to
	// continue it from, so the work is lost and the bead needs rework
	// (gt-qq6rg.3). Computed once, in NewWorkstateInput.
	SandboxWorkLost bool
	// SandboxWorkBead is the bead whose work is lost; set with SandboxWorkLost.
	SandboxWorkBead string
	// WorkLanded reports that the commits this worktree holds are already
	// landed on the target, so the measured unpushed-commits refusal does not
	// describe work in flight (gt-jol0i).
	WorkLanded bool
	// WorkLandedReason is the land.WorkLandedVerdict token behind WorkLanded
	// and WorkLandedDetail its human text. A landing that is not this
	// worktree's (land.WorkLandedDiffers) replaces the git-unpushed reason,
	// which cannot say what to compare; a probe that failed adds its cause to
	// the blocker.
	WorkLandedReason string
	WorkLandedDetail string
}

// WorkstateDisposition is the canonical polecat lifecycle decision. It is pure
// policy: callers gather facts, this classifier decides how every subsystem
// should present and count the polecat. Every refusing verdict names its
// predicate in Blockers, so no consumer has to report an unnamed guard
// (gt-3r1h).
type WorkstateDisposition struct {
	Verdict              string `json:"verdict"`
	Reason               string `json:"reason,omitempty"`
	Reusable             bool   `json:"reusable"`
	SafeToNuke           bool   `json:"safe_to_nuke"`
	NeedsRecovery        bool   `json:"needs_recovery"`
	NeedsMQSubmit        bool   `json:"needs_mq_submit"`
	MQStatus             string `json:"mq_status,omitempty"`
	CountsTowardCapacity bool   `json:"counts_toward_capacity"`
	// CommitsPreservedOnBranch reports that the seat's only capacity-counting
	// blocker is commits that exist on its branch alone, which nuke preserves
	// on origin, so the seat needs recovery without holding a dispatch seat
	// (gt-b9ud0). CountsTowardCapacity is false whenever it is set; a consumer
	// that must tell this exemption from a seat that never counted reads this
	// field rather than matching blocker text.
	CommitsPreservedOnBranch bool     `json:"commits_preserved_on_branch,omitempty"`
	ReuseStatus              string   `json:"reuse_status,omitempty"`
	Blockers                 []string `json:"blockers,omitempty"`
	// CleanupStatusSource is the provenance of the recorded cleanup_status
	// hint this disposition was decided against — always "recorded", because
	// there is no live cleanup_status (see CleanupStatusSourceRecorded).
	CleanupStatusSource string `json:"cleanup_status_source,omitempty"`
	// GitStateSource says whether the verdict's git facts were measured
	// ("live"), failed to be measured ("unknown"), or never measured at all
	// ("recorded" — the recorded hint stood in).
	GitStateSource string `json:"git_state_source,omitempty"`
	// GitStateReason explains an "unknown" GitStateSource.
	GitStateReason string `json:"git_state_reason,omitempty"`
}

// DecideWorkstate returns the canonical disposition for a polecat.
func DecideWorkstate(in WorkstateInput) WorkstateDisposition {
	return labelFactSources(in, decideWorkstate(in))
}

// labelFactSources stamps each decided disposition with the provenance of the
// facts behind it, so every return path out of decideWorkstate reports where
// its verdict came from without repeating the labeling eight times.
func labelFactSources(in WorkstateInput, d WorkstateDisposition) WorkstateDisposition {
	d.CleanupStatusSource = CleanupStatusSourceRecorded
	switch in.GitStateSource {
	case GitStateSourceLive:
		d.GitStateSource = GitStateSourceLive
	case GitStateSourceUnknown:
		d.GitStateSource = GitStateSourceUnknown
		d.GitStateReason = in.GitCheckFailedReason
		if d.GitStateReason == "" {
			d.GitStateReason = "git_state=unknown"
		}
	default:
		d.GitStateSource = GitStateSourceRecorded
	}
	return d
}

// RecordedCleanupBlocks reports whether a recorded cleanup_status still
// contributes a blocker, given where the input's git facts came from.
//
// claude-41j.1 D9: reuse eligibility re-derives from live git on every
// evaluation, and the recorded self-report is demoted to a hint.
// has_uncommitted/has_stash/has_unpushed are recorded observations of exactly
// the three facts a live probe measures (GitDirty, StashCount, UnpushedCommits),
// so when such a probe answered (GitStateSourceLive) its answer supersedes the
// record: a stale has_stash cannot block a worktree that is demonstrably clean.
// On 2026-09-10 01:14 the recorded value reported has_stash / NEEDS_RECOVERY ten
// minutes after the stash had been dropped, with a verified 0 stashes and a
// clean tree — the self-report was simply wrong, and it was the only thing
// consulted.
//
// gt-14a fixed a fail-open regression here: missing/unknown must NOT clear
// just because a live probe ran, because a probe only measures
// GitDirty/StashCount/UnpushedCommits — it says nothing about hook_bead,
// push_failed, mr_failed or active_mr, which is exactly the information a
// missing or unreadable agent bead leaves unverified (see
// the agent-bead read returning not-found as (nil, nil, nil) in
// workstateInputForPolecat and checkRecoveryForPolecat's no-agent-bead
// branch, both of which default CleanupStatus to CleanupUnknown on purpose
// for this reason). Demoting missing/unknown here on gitStateSource alone
// would clear those seats too, undoing gt-14a/gt-7kr.
//
// gt-ui2x gives missing/unknown a *narrower* way out instead:
// ResolveIgnoreCleanupStatus's agentBeadRead/liveGitProbeRan branch, gated
// on the agent bead having actually been read (so hook_bead/push_failed/
// mr_failed/active_mr are verified, not defaulted) in addition to the same
// hookSafe/activeMRSafe/gitSafe facts this function's git-derived case
// already trusts. That path only reaches this function's caller
// (decideWorkstate) via IgnoreCleanupStatus, so it is decided once, in one
// place, instead of here.
func RecordedCleanupBlocks(status CleanupStatus, gitStateSource string) bool {
	if status.IsSafe() {
		return false
	}
	if status.RequiresRecovery() && gitStateSource == GitStateSourceLive {
		return false
	}
	return true
}

func decideWorkstate(in WorkstateInput) WorkstateDisposition {
	if in.ActiveMRBlocker != "" && !in.PushFailed && !in.MRFailed && in.State == StateDone {
		return WorkstateDisposition{
			Verdict:     WorkstateVerdictPendingMR,
			Reason:      "active-mr-open",
			ReuseStatus: "idle-pr-open",
			Blockers:    []string{in.ActiveMRBlocker},
		}
	}

	// Submitted work is the landing worker's, not a recovery case (gt-eqiid).
	// The hook stays on the ready-to-land bead until the landing takes it —
	// which is why the hook-still-set predicate below would otherwise fire on
	// every correctly finished polecat — and StateSubmitted is not a stall.
	//
	// A live WORKING session outranks it: a polecat still typing on a
	// ready-to-land bead is working, and SUBMITTED would advertise it as
	// hands-off.
	//
	// A failed push or merge request outranks it too, so the arm is skipped and
	// the predicate checks below name the failure. push_failed and mr_failed
	// mean gt done never got the branch to the landing worker: the seat is
	// waiting on nothing, and reporting it hands-off would bury the very
	// failure the check exists to surface. The PENDING_MR arm above tests the
	// same two facts for the same reason.
	if in.State != StateWorking && !in.PushFailed && !in.MRFailed &&
		(in.HookBeadSubmitted || in.State == StateSubmitted) {
		d := WorkstateDisposition{
			Verdict:              WorkstateVerdictSubmitted,
			Reason:               "submitted-for-landing",
			ReuseStatus:          "idle-submitted",
			CountsTowardCapacity: true,
		}
		// A landing the record shows as landed releases the seat: the work is
		// on the target, and only the sandbox's end is left (gt-jhz3t0). The
		// seat is still held until that record exists (gt-2z8k1).
		if in.LandingRecorded {
			d.Reason = "landing-recorded"
			d.CountsTowardCapacity = false
		}
		// Report-only: landing reads the pushed branch, so a worktree the probe
		// found dirty does not change the verdict, but a reader should not have
		// to re-probe to see it (gt-d9z9z).
		d.Blockers = append(d.Blockers, liveGitRiskBlockers(in)...)
		return d
	}

	// StateDone (agent_state=done, seen before a polecat's own idle transition
	// lands) falls through to the real predicate checks below instead of
	// bailing out here — otherwise a merged/clean polecat gets NEEDS_RECOVERY
	// with no blockers, disagreeing with git-state for no reason (gt-check-recovery-bug).
	if !in.State.IsReuseEligible() {
		verdict := WorkstateVerdictNeedsRecovery
		needsRecovery := true
		reason := "not-idle"
		if in.State == StateWorking {
			verdict = WorkstateVerdictWorking
			needsRecovery = false
		} else if in.State == StateSpawning {
			// A dispatched seat inside its spawn grace is starting, not stuck:
			// its session is simply not up yet, so it needs nobody (gt-ejaxkp).
			verdict = WorkstateVerdictWorking
			needsRecovery = false
			reason = "spawning"
		}
		d := WorkstateDisposition{
			Verdict:              verdict,
			Reason:               reason,
			NeedsRecovery:        needsRecovery,
			CountsTowardCapacity: true,
			// Name the state (gt-3r1h). Refusing on in.State while leaving
			// Blockers empty is what let check-recovery render a refusal whose
			// own text admitted it could not say what refused.
			Blockers: []string{"lifecycle_state=" + string(in.State)},
		}
		if in.ActiveWorkBlocker != "" {
			d.Blockers = append(d.Blockers, in.ActiveWorkBlocker)
		}
		// The lifecycle state short-circuits the predicate checks below, but
		// the live probe already measured what is at risk. Report it beside
		// the state blocker so a reviewer can tell whether the work is
		// preserved without re-probing by hand (gt-d9z9z). Report-only:
		// verdict, reason and capacity stay decided by the lifecycle state.
		//
		// push_failed/mr_failed are named here too: this branch refuses on the
		// state, and "lifecycle_state=submitted" alone does not tell a reader
		// that gt done's push never reached the remote. The SUBMITTED arm above
		// declines exactly those two facts, so a seat carrying them lands here
		// and has to say why (gt-eqiid).
		//
		// A WORKING or spawning seat is skipped entirely — a live session's
		// dirty tree is expected, and a failure flag can only be stale before
		// gt done runs.
		if verdict != WorkstateVerdictWorking {
			if in.PushFailed {
				d.Blockers = append(d.Blockers, "push_failed=true")
			}
			if in.MRFailed {
				d.Blockers = append(d.Blockers, "mr_failed=true")
			}
			d.Blockers = append(d.Blockers, liveGitRiskBlockers(in)...)
		}
		return d
	}

	d := WorkstateDisposition{Verdict: WorkstateVerdictSafeToNuke}
	capacityBlocked := false
	capacityBlockers := 0
	block := func(reason, blocker string, countsTowardCapacity bool) {
		if d.Reason == "" {
			d.Reason = reason
		}
		if blocker != "" {
			d.Blockers = append(d.Blockers, blocker)
		}
		capacityBlocked = capacityBlocked || countsTowardCapacity
		if countsTowardCapacity {
			capacityBlockers++
		}
	}

	// Lost work is not a hook or git problem: the sandbox is gone and nothing
	// survives to resume from, so the only remedy is sending the bead back for
	// rework. It is blocked on before the others so Reason names it (gt-qq6rg.3).
	if in.SandboxWorkLost {
		block("sandbox-work-lost", "sandbox gone with "+in.SandboxWorkBead+" unfinished and no pushed or resume branch: the work is lost and the bead needs rework", true)
	}
	// A submitted hook is set by design — the landing worker needs it — so it
	// is never hook-still-set, even on the paths that reach this predicate with
	// the flag set (a submitted seat whose push or MR failed, above); a hook
	// the caller reports as handed back is the same case (gt-4145ui).
	if in.HookBead != "" && !in.PartialSpawnWithoutDurableHook && !in.HookBeadSubmitted && !in.HookHandedBack {
		block("hook-still-set", "has work on hook ("+in.HookBead+")", true)
	}
	if in.PushFailed {
		block("push-failed", "push_failed=true", true)
	}
	if in.MRFailed {
		block("mr-failed", "mr_failed=true", true)
	}
	if in.ActiveWorkBlocker != "" {
		block("active-work", in.ActiveWorkBlocker, in.ActiveWorkCountsTowardCapacity)
	}
	if !in.IgnoreCleanupStatus && RecordedCleanupBlocks(in.CleanupStatus, in.GitStateSource) {
		reason := "cleanup-" + string(in.CleanupStatus)
		blocker := "cleanup_status=" + string(in.CleanupStatus)
		if in.CleanupStatus == "" {
			reason = "cleanup-unknown"
			blocker = "cleanup_status=<missing>"
		} else if in.CleanupStatus == CleanupUnknown {
			reason = "cleanup-unknown"
		}
		block(reason, blocker, true)
	}
	if in.GitCheckFailed {
		blocker := in.GitCheckFailedReason
		if blocker == "" {
			blocker = "git_state=unknown"
		}
		block("git-check-failed", blocker, true)
	}
	if in.GitDirty {
		block("git-dirty", gitDirtyBlocker(in), true)
	}
	if in.StashCount > 0 {
		block("git-stash", gitStashBlocker(in), true)
	}
	// Landed work is not work in flight: the commits are the ones the landing
	// already took, which the branch's disappearance from origin is what made
	// them look unpushed (gt-jol0i). A worktree that disagrees with the
	// landing keeps the refusal and names the files instead.
	if in.UnpushedCommits > 0 && !in.WorkLanded {
		block(gitUnpushedReason(in), gitUnpushedBlocker(in), true)
	}
	activeMRBlocks := in.ActiveMRBlocker != ""
	if activeMRBlocks {
		block("active-mr-open", in.ActiveMRBlocker, false)
	}

	if len(d.Blockers) > 0 {
		if activeMRBlocks && len(d.Blockers) == 1 {
			d.Verdict = WorkstateVerdictPendingMR
			d.ReuseStatus = "idle-pr-open"
			return d
		}
		d.Verdict = WorkstateVerdictNeedsRecovery
		d.NeedsRecovery = true
		d.CountsTowardCapacity = capacityBlocked
		d.ReuseStatus = "idle-recovery-needed"
		// A finished seat whose assigned bead is already terminal has no work
		// in flight. Its leftover commits are the one shape of at-risk work a
		// nuke already preserves — the branch goes to origin — so they stay
		// recoverable from it, and the seat stops holding a dispatch seat
		// without anything being deleted or reaped (gt-b9ud0). Only the
		// measured unpushed-commits refusal is accounted this way, and only as
		// the sole capacity-counting blocker: a dirty tree or stash,
		// push_failed, mr_failed, a hook still set, a failed or unread bead, or
		// a recorded status no probe confirmed are work a terminal bead says
		// nothing about, and they keep counting. Verdict, NeedsRecovery,
		// Reusable and SafeToNuke are untouched, so the seat stays visible and
		// recoverable.
		if in.AssignedBeadTerminal && in.UnpushedCommits > 0 && capacityBlockers == 1 {
			d.CountsTowardCapacity = false
			d.CommitsPreservedOnBranch = true
			d.Blockers = append(d.Blockers, preservedCommitsBlocker(in))
		}
		return d
	}

	if in.MQCheckRequired {
		if in.MQLookupFailed {
			d.Verdict = WorkstateVerdictNeedsRecovery
			d.Reason = "mq-lookup-failed"
			d.NeedsRecovery = true
			d.MQStatus = "unknown"
			d.CountsTowardCapacity = true
			d.ReuseStatus = "idle-recovery-needed"
			d.Blockers = append(d.Blockers, "mq_status=unknown")
			return d
		} else if !in.HasSubmittableWork || in.MQNotRequired {
			d.MQStatus = "not_required"
		} else if in.MRSubmitted || in.AssignedBeadTerminal || in.WorkLanded {
			// A terminal assigned bead is submission evidence, exactly like a
			// found MR bead: the work is finished or intentionally superseded,
			// so there is nothing left to enqueue. This preserves the
			// applyMQCheck semantics (beadTerminal -> "submitted") that the
			// aa-55d8 zombie-restart fix established, on the unified
			// classifier path — a superseded branch is always "ahead", so
			// commits-ahead can never discriminate; source-issue terminality
			// is the signal (gt-nkyy).
			//
			// Landed work is the same evidence one step stronger: it is on the
			// target already, so the commits that look unsubmitted are the
			// landing's own (gt-jol0i).
			d.MQStatus = "submitted"
		} else {
			d.Verdict = WorkstateVerdictNeedsMQSubmit
			d.Reason = "mq-not-submitted"
			d.NeedsRecovery = true
			d.NeedsMQSubmit = true
			d.MQStatus = "not_submitted"
			d.CountsTowardCapacity = true
			d.ReuseStatus = "idle-recovery-needed"
			d.Blockers = append(d.Blockers, "mq_status=not_submitted")
			return d
		}
	}

	d.Reusable = true
	d.SafeToNuke = true
	d.Reason = "reusable"
	if in.WorkLanded {
		// Say which evidence cleared the seat: "reusable" beside a worktree
		// holding commits reads as if nothing had been measured.
		d.Reason = "landed"
	}
	if strings.HasPrefix(in.Branch, "polecat/") {
		d.ReuseStatus = "idle-preserved"
	} else {
		d.ReuseStatus = "idle-clean"
	}
	return d
}

// WorkstateReasonParked and WorkstateReuseStatusParked name the disposition of
// a slot that would otherwise be reusable but carries an agentpause marker.
const (
	WorkstateReasonParked      = "parked"
	WorkstateReuseStatusParked = "idle-parked"
)

// WithParked overlays a park refusal on a disposition. Parking is a reuse
// gate, not a lifecycle fact: a parked slot is still safe to nuke and needs no
// recovery, but it is never handed new work (gt-0r29l), so it must not be
// reported as reusable either (gt-q6nrm). A disposition that is already not
// reusable keeps its own reason: the blockers it names are the more actionable
// answer, and resuming the park would not free the slot.
func (d WorkstateDisposition) WithParked(reason string) WorkstateDisposition {
	if !d.Reusable {
		return d
	}
	d.Reusable = false
	d.Reason = WorkstateReasonParked
	d.ReuseStatus = WorkstateReuseStatusParked
	d.Blockers = append(append([]string(nil), d.Blockers...), reason)
	return d
}

func gitDirtyBlocker(in WorkstateInput) string {
	if in.GitDirtyReason != "" {
		return in.GitDirtyReason
	}
	return "git_state=has_uncommitted"
}

func gitStashBlocker(in WorkstateInput) string {
	return "git_state=has_stash stash_count=" + itoa(in.StashCount)
}

func gitUnpushedBlocker(in WorkstateInput) string {
	blocker := "git_state=has_unpushed unpushed_commits=" + itoa(in.UnpushedCommits)
	if in.WorkLandedDetail != "" {
		blocker += "; " + in.WorkLandedDetail
	}
	return blocker
}

// gitUnpushedReason is the reason code of the unpushed-commits refusal. A bead
// that landed from another head gets its own code so the reader knows to
// compare files; every other case, including a landed probe that failed, keeps
// the plain git-unpushed code.
func gitUnpushedReason(in WorkstateInput) string {
	if in.WorkLandedReason == land.WorkLandedDiffers {
		return land.WorkLandedDiffers
	}
	return "git-unpushed"
}

// preservedCommitsBlocker is the line a terminal-bead seat carries beside the
// unpushed-commits refusal that no longer counts toward capacity (gt-b9ud0).
// It names where the work actually is, so a reader does not have to know that
// nuke preserves the branch on origin to see why dropping the refusal is safe.
func preservedCommitsBlocker(in WorkstateInput) string {
	if in.Branch == "" {
		return "unpushed commits preserved on the branch only"
	}
	return "unpushed commits preserved on branch " + in.Branch + " only"
}

// liveGitRiskBlockers names the at-risk git facts a live probe measured, in
// the same wording the predicate checks use. It returns nothing unless the
// facts were actually measured (GitStateSourceLive): an unknown or never-run
// probe carries zero values that mean "not measured", not "clean".
func liveGitRiskBlockers(in WorkstateInput) []string {
	if in.GitStateSource != GitStateSourceLive {
		return nil
	}
	var blockers []string
	if in.GitDirty {
		blockers = append(blockers, gitDirtyBlocker(in))
	}
	if in.StashCount > 0 {
		blockers = append(blockers, gitStashBlocker(in))
	}
	if in.UnpushedCommits > 0 {
		blockers = append(blockers, gitUnpushedBlocker(in))
	}
	return blockers
}

// CanIgnoreStaleCleanupStatus returns true when a dirty or missing persisted
// cleanup_status is older than the direct predicates proving no work is at risk.
// The status remains unsafe globally; callers must opt into this reconciliation
// path only after gathering live git, hook, work, and active-MR facts.
//
// A missing status means the seat never recorded one because it never ran
// gt done (gt-pojsio). An unknown status is not waived: it says the state could
// not be determined, not that the seat never recorded one.
//
// claude-41j.1 D9: for the reuse verdict this is no longer the reconciliation
// path — RecordedCleanupBlocks supersedes a git-derived recorded status on
// live-git evidence alone, without requiring a terminal work ref. What remains
// here is the *stricter* destructive-op gate (internal/cmd/polecat_helpers.go
// checkPolecatSafety, which sits in front of nuke, via
// WorkstateFacts.CanIgnoreStaleCleanupStatusForNuke), where demanding terminal
// work and a safe hook/active-MR before proceeding is exactly right.
func CanIgnoreStaleCleanupStatus(status CleanupStatus, workTerminal, hookSafe, activeMRSafe, gitSafe bool) bool {
	if !workTerminal || !hookSafe || !activeMRSafe || !gitSafe {
		return false
	}
	switch status {
	case CleanupUncommitted, CleanupStash, CleanupUnpushed, "":
		return true
	default:
		return false
	}
}

// ResolveIgnoreCleanupStatus is the single fail-closed gate for whether a
// non-safe CleanupStatus may be ignored when assembling a WorkstateInput.
//
// Since claude-41j.1 D9 the gate's live work is the missing/unknown case:
// git-derived statuses (uncommitted/stash/unpushed) are superseded outright by
// a live git probe through RecordedCleanupBlocks, so the CanIgnoreStaleCleanupStatus
// fallback below is retained for direct callers and for statuses the demotion
// does not reach, not because the classifier still needs it.
//
// It wraps CanIgnoreStaleCleanupStatus with three narrow extensions, each
// gated by the SAME hook/active-MR safety facts required for every other
// case — never granted unconditionally:
//
//  1. allowMissingForPartialSpawn: a polecat that never durably picked up
//     work (its hook_bead points at a bead it no longer owns, or never
//     owned) may ignore a missing/unknown CleanupStatus. Also requires
//     gitSafe, since the worktree is present and a live check is possible.
//  2. allowMissingForGoneWorktree (gt-2h6): a polecat whose worktree
//     directory has been structurally verified gone (see
//     IsStructuralWorktreeError/VerifyWorktreeExists) can never produce a
//     fresh CleanupStatus by self-report — there is no worktree left to
//     check. A missing/unknown status here means "never observable", not
//     "unknown risk", so it does not require gitSafe: gitSafe is derived
//     from a live git check that is impossible against a nonexistent
//     directory, and requiring it would permanently veto reclaiming the
//     slot. The structural proof of absence stands in for it instead.
//  3. agentBeadRead && liveGitProbeRan (gt-ui2x): a missing/unknown status
//     on a seat record that answered — as opposed to a record that is silent
//     or could not be read at all, which RecordedCleanupBlocks keeps blocking
//     unconditionally — plus a live probe that verified
//     gitSafe/hookSafe/activeMRSafe. Requiring agentBeadRead is what makes
//     this narrower than gt-14a's regression: hook_bead, push_failed,
//     mr_failed and active_mr all came from that same successful read, so
//     they are verified facts here, not the unread defaults gt-14a's fix
//     protects against. Requiring liveGitProbeRan on top of gitSafe closes
//     the gap where a caller that never probed leaves GitDirty/StashCount/
//     UnpushedCommits at their zero value and gitSafe reads true by
//     omission rather than by measurement.
//
// gt-hsg: a prior version of this check (in cmd/polecat.go's check-recovery
// handler) set IgnoreCleanupStatus=true for the partial-spawn case without
// checking hookSafe/activeMRSafe/gitSafe at all — an ungated promotion of
// exactly the shape gt-7kr removed from workstateInputForPolecat, just
// reintroduced via a different precondition in a second, undiscovered copy
// of this policy. Route every caller through this one function instead.
func ResolveIgnoreCleanupStatus(status CleanupStatus, allowMissingForPartialSpawn, allowMissingForGoneWorktree, agentBeadRead, liveGitProbeRan, workTerminal, hookSafe, activeMRSafe, gitSafe bool) bool {
	if status == "" || status == CleanupUnknown {
		if allowMissingForPartialSpawn && hookSafe && activeMRSafe && gitSafe {
			return true
		}
		if allowMissingForGoneWorktree && hookSafe && activeMRSafe {
			return true
		}
		if agentBeadRead && liveGitProbeRan && hookSafe && activeMRSafe && gitSafe {
			return true
		}
		// CanIgnoreStaleCleanupStatus now waives a missing status for the nuke
		// gate (gt-pojsio). Keep the check-recovery path refusing it here,
		// unless one of the hatches above proved the same evidence.
		if status == "" {
			return false
		}
	}
	return CanIgnoreStaleCleanupStatus(status, workTerminal, hookSafe, activeMRSafe, gitSafe)
}

// WorkstateFacts carries the already-gathered lifecycle, git, and
// merge-queue signals a caller needs in order to build a WorkstateInput.
// Fact-gathering (beads reads, git checks) stays caller-specific — the
// Manager and the CLI check-recovery handler use different beads/git
// plumbing — but every production caller MUST assemble its final
// WorkstateInput through NewWorkstateInput. A WorkstateInput{} literal
// anywhere else in production code reintroduces the duplicated,
// independently-drifting input-building layer responsible for gt-7kr,
// gt-14a, and gt-hsg (see TestNoWorkstateInputLiteralsOutsideConstructor).
//
// GitStateSource must be set by any caller that ran a live git probe
// (GitStateSourceLive, or GitStateSourceUnknown if the probe failed). Leaving
// it unset is a claim of its own — "no live probe was attempted" — and keeps
// the recorded cleanup_status authoritative for git-derived verdicts.
type WorkstateFacts struct {
	State            State
	HookBead         string
	HookBeadSafe     bool
	HookBeadTerminal bool
	// HookBeadSubmitted comes from ClassifyHookBead on the same lookup that
	// produced HookBeadTerminal — see WorkstateInput.HookBeadSubmitted.
	HookBeadSubmitted bool
	// HookHandedBack reports that the seat's hook bead was handed back; see
	// WorkstateInput.HookHandedBack (gt-4145ui).
	HookHandedBack bool
	// LandingRecorded is SubmissionLanded for the seat, set by the caller that
	// read the seat's intent record and landing log (gt-jhz3t0); see
	// WorkstateInput.LandingRecorded.
	LandingRecorded                bool
	PartialSpawnWithoutDurableHook bool
	WorktreeStructurallyMissing    bool
	// AgentBeadRead marks that the caller successfully read the polecat's
	// seat fields — its intent record answered (the name is legacy; the agent
	// bead is retired as a source). A silent or unreadable record leaves
	// CleanupStatus at its CleanupUnknown default. Only a caller that actually
	// read the record can set this true — hook_bead, push_failed, mr_failed
	// and active_mr came from that same read, so they are verified facts, not
	// unread defaults. See ResolveIgnoreCleanupStatus's
	// agentBeadRead/liveGitProbeRan branch.
	AgentBeadRead                  bool
	CleanupStatus                  CleanupStatus
	PushFailed                     bool
	MRFailed                       bool
	Branch                         string
	GitDirty                       bool
	GitDirtyReason                 string
	StashCount                     int
	UnpushedCommits                int
	GitCheckFailed                 bool
	GitCheckFailedReason           string
	GitStateSource                 string
	ActiveWorkBlocker              string
	ActiveWorkCountsTowardCapacity bool
	ActiveMR                       string
	ActiveMRBlocker                string
	ActiveMRSourceTerminal         bool
	// AssignedBeadTerminal is the assigned bead's terminality alone. The MQ
	// verdict reads it as submission evidence of its own (aa-55d8), so it must
	// not be populated with a wider "some work ref is terminal" value — see
	// WorkTerminal for that (gt-pldt).
	AssignedBeadTerminal bool
	MQCheckRequired      bool
	HasSubmittableWork   bool
	MQNotRequired        bool
	MRSubmitted          bool
	MQLookupFailed       bool
	// SandboxGone is set for a sandbox seat whose sandbox the gateway
	// AFFIRMATIVELY reports gone (sandbox.Exists false with no error): what the
	// seat did survives only if it was pushed. A gateway that could not be asked
	// leaves it false and the git state unknown instead (gt-qq6rg.3).
	SandboxGone bool
	// SandboxWorkBead is the bead the seat was working: its hook, else its source
	// issue. "" when the seat names none, which is nothing to lose.
	SandboxWorkBead string
	// SandboxBranchPreserved reports that the seat's branch is on the remote or
	// that a bead names it as the resume branch, so the work can continue from
	// it. Read from origin, never from the stale host worktree.
	SandboxBranchPreserved bool
	// WorkLanded reports that the commits this worktree holds are already
	// landed on the target, so the measured unpushed-commits refusal does not
	// describe work in flight (gt-jol0i).
	WorkLanded bool
	// WorkLandedReason is the land.WorkLandedVerdict token behind WorkLanded
	// and WorkLandedDetail its human text. A landing that is not this
	// worktree's (land.WorkLandedDiffers) replaces the git-unpushed reason,
	// which cannot say what to compare; a probe that failed adds its cause to
	// the blocker.
	WorkLandedReason string
	WorkLandedDetail string
}

// WorkTerminal reports whether any work ref the polecat can hold — its assigned
// bead, its hook bead, or the source issue of its active MR — is terminal: the
// cleanup-status ignore gate's precondition, deliberately wider than the MQ
// verdict's AssignedBeadTerminal (gt-pldt).
func (f WorkstateFacts) WorkTerminal() bool {
	return f.AssignedBeadTerminal || f.ActiveMRSourceTerminal || f.HookBeadTerminal
}

// GitSafe reports whether the git probe succeeded and found nothing at risk,
// counting unpushed commits the landing already took as safe (gt-jol0i).
func (f WorkstateFacts) GitSafe() bool {
	return !f.GitCheckFailed && !f.GitDirty && f.StashCount == 0 && (f.UnpushedCommits == 0 || f.WorkLanded)
}

// ActiveMRSafe reports whether no active MR is pending.
func (f WorkstateFacts) ActiveMRSafe() bool {
	return f.ActiveMRBlocker == ""
}

// CanIgnoreStaleCleanupStatusForNuke reports whether the nuke preflight may
// waive a dirty or missing recorded cleanup_status, deriving the work-terminal,
// hook, and active-MR predicates from the same facts NewWorkstateInput reads
// (gt-ef9).
//
// gitSafe is passed in because the nuke gate also requires the branch pushed to
// origin, which GitSafe does not measure. It skips ResolveIgnoreCleanupStatus
// on purpose: that gate's missing-status hatches would loosen a destructive op.
func (f WorkstateFacts) CanIgnoreStaleCleanupStatusForNuke(gitSafe bool) bool {
	return CanIgnoreStaleCleanupStatus(f.CleanupStatus, f.WorkTerminal(), f.HookBeadSafe, f.ActiveMRSafe(), gitSafe)
}

// NewWorkstateInput is the single production constructor for WorkstateInput.
// It derives gitSafe/activeMRSafe/workTerminal from the supplied facts and
// resolves IgnoreCleanupStatus through ResolveIgnoreCleanupStatus, so the
// fail-closed policy lives in exactly one place regardless of which caller
// (Manager, CLI check-recovery, list/inventory) is building the input.
func NewWorkstateInput(f WorkstateFacts) WorkstateInput {
	gitSafe := f.GitSafe()
	activeMRSafe := f.ActiveMRSafe()
	workTerminal := f.WorkTerminal()

	input := WorkstateInput{
		State:                          f.State,
		HookBeadSubmitted:              f.HookBeadSubmitted,
		HookHandedBack:                 f.HookHandedBack,
		LandingRecorded:                f.LandingRecorded,
		CleanupStatus:                  f.CleanupStatus,
		PartialSpawnWithoutDurableHook: f.PartialSpawnWithoutDurableHook,
		PushFailed:                     f.PushFailed,
		MRFailed:                       f.MRFailed,
		Branch:                         f.Branch,
		GitDirty:                       f.GitDirty,
		GitDirtyReason:                 f.GitDirtyReason,
		StashCount:                     f.StashCount,
		UnpushedCommits:                f.UnpushedCommits,
		WorkLanded:                     f.WorkLanded,
		WorkLandedReason:               f.WorkLandedReason,
		WorkLandedDetail:               f.WorkLandedDetail,
		GitCheckFailed:                 f.GitCheckFailed,
		GitCheckFailedReason:           f.GitCheckFailedReason,
		GitStateSource:                 f.GitStateSource,
		ActiveWorkBlocker:              f.ActiveWorkBlocker,
		ActiveWorkCountsTowardCapacity: f.ActiveWorkCountsTowardCapacity,
		ActiveMR:                       f.ActiveMR,
		ActiveMRBlocker:                f.ActiveMRBlocker,
		AssignedBeadTerminal:           f.AssignedBeadTerminal,
		MQCheckRequired:                f.MQCheckRequired,
		HasSubmittableWork:             f.HasSubmittableWork,
		MQNotRequired:                  f.MQNotRequired,
		MRSubmitted:                    f.MRSubmitted,
		MQLookupFailed:                 f.MQLookupFailed,
	}
	// Lost work: the sandbox is gone, the seat's bead is unfinished (workTerminal
	// is f.WorkTerminal(): the assigned bead, the active MR's source or the hook
	// bead is closed or superseded) and not submitted for landing, and neither
	// origin nor a resume_branch holds the branch (gt-qq6rg.3).
	if f.SandboxGone && f.SandboxWorkBead != "" && !workTerminal && !f.HookBeadSubmitted && !f.SandboxBranchPreserved {
		input.SandboxWorkLost = true
		input.SandboxWorkBead = f.SandboxWorkBead
	}
	if !f.HookBeadSafe {
		input.HookBead = f.HookBead
	}
	if !input.CleanupStatus.IsSafe() {
		liveGitProbeRan := f.GitStateSource == GitStateSourceLive
		input.IgnoreCleanupStatus = ResolveIgnoreCleanupStatus(f.CleanupStatus, f.PartialSpawnWithoutDurableHook, f.WorktreeStructurallyMissing, f.AgentBeadRead, liveGitProbeRan, workTerminal, f.HookBeadSafe, activeMRSafe, gitSafe)
	}
	return input
}

// workstateFactsFromSeat folds a seat's intent-record facts into the work-state
// facts the decision reads, so the decision asks the record for the seat's work
// bead and its state instead of the agent bead. seatfacts.State names both: a
// working seat is on its open sling's bead, a turn that ended done is done, and
// a work bead with no turn state is a done seat on that bead. A
// non-empty work bead replaces the caller's HookBead; the state done sets
// StateDone; any other state (working, stuck, awaiting-gate) leaves the
// caller's state alone, because telling idle and a crashed seat apart still
// needs the live session and the work bead's status, which the record does not
// carry, so this fold changes no other decision (gt-2q6eqx).
//
// An empty work bead keeps the caller's hook: a seat can finish a turn without
// naming the bead, and clearing the hook there would read an agent bead that
// still holds work as free. A silent record (no turn state, no open sling and
// no work bead) changes no hook or state. Its recorded cleanup_status still
// carries over, because ClearClaim leaves it behind after a rejected seat's
// claim is released (gt-e60dy6, gt-gw4l9o), and MarkSlung clears it, so it
// belongs to the seat's last run. A record that could not be read is an error
// with no facts: the decision fails closed instead of reading a bead the
// record's failure left unverified.
//
// The caller classifies the hook bead the returned facts name. The fold may
// move HookBead to the work bead the record names, so a classification made
// before the fold answers for the agent bead's hook and does not carry over.
func workstateFactsFromSeat(f WorkstateFacts, facts seatfacts.Facts, readErr error) (WorkstateFacts, error) {
	if readErr != nil {
		return WorkstateFacts{}, readErr
	}
	state, workBead, answered := seatfacts.State(facts)
	if !answered {
		if facts.CleanupStatus != "" {
			f.CleanupStatus = CleanupStatus(facts.CleanupStatus)
		}
		return f, nil
	}
	if workBead != "" {
		f.HookBead = workBead
	}
	if strings.EqualFold(strings.TrimSpace(state), string(StateDone)) {
		f.State = StateDone
	}
	return f, nil
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
