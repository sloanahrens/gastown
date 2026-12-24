package cmd

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/rig"
	"github.com/steveyegge/gastown/internal/style"
)

// polecatTarget represents a polecat to operate on.
type polecatTarget struct {
	rigName     string
	polecatName string
	mgr         *polecat.Manager
	r           *rig.Rig
}

// resolvePolecatTargets builds a list of polecats from command args.
// If useAll is true, the first arg is treated as a rig name and all polecats in it are returned.
// Otherwise, args are parsed as rig/polecat addresses.
func resolvePolecatTargets(args []string, useAll bool) ([]polecatTarget, error) {
	var targets []polecatTarget

	if useAll {
		// --all flag: first arg is just the rig name
		rigName := args[0]
		// Check if it looks like rig/polecat format
		if _, _, err := parseAddress(rigName); err == nil {
			return nil, fmt.Errorf("with --all, provide just the rig name (e.g., 'gt polecat <cmd> %s --all')", strings.Split(rigName, "/")[0])
		}

		mgr, r, err := getPolecatManager(rigName)
		if err != nil {
			return nil, err
		}

		polecats, err := mgr.List()
		if err != nil {
			return nil, fmt.Errorf("listing polecats: %w", err)
		}

		for _, p := range polecats {
			targets = append(targets, polecatTarget{
				rigName:     rigName,
				polecatName: p.Name,
				mgr:         mgr,
				r:           r,
			})
		}
	} else {
		// Multiple rig/polecat arguments - require explicit rig/polecat format
		for _, arg := range args {
			// Validate format: must contain "/" to avoid misinterpreting rig names as polecat names
			if !strings.Contains(arg, "/") {
				return nil, fmt.Errorf("invalid address '%s': must be in 'rig/polecat' format (e.g., 'gastown/Toast')", arg)
			}

			rigName, polecatName, err := parseAddress(arg)
			if err != nil {
				return nil, fmt.Errorf("invalid address '%s': %w", arg, err)
			}

			mgr, r, err := getPolecatManager(rigName)
			if err != nil {
				return nil, err
			}

			targets = append(targets, polecatTarget{
				rigName:     rigName,
				polecatName: polecatName,
				mgr:         mgr,
				r:           r,
			})
		}
	}

	return targets, nil
}

// SafetyCheckResult holds the result of safety checks for a polecat.
type SafetyCheckResult struct {
	Polecat       string
	Blocked       bool
	Reasons       []string
	CleanupStatus polecat.CleanupStatus
	HookBead      string
	// HookStale is true when the hook reference names no work at risk — the
	// same Safe answer ClassifyHookBead gives check-recovery and the reuse
	// gate: the bead is terminal, submitted for landing, or a stale reference
	// (deferred/blocked/pinned). It is not "the bead is closed" (gt-eqiid).
	HookStale bool
	ActiveMR  string
	OpenMR    string
	// Reusable: a missing cleanup_status is the only blocker and the bead is not
	// terminal (gt-19ihi4). Blocked and Reasons keep their refusal values.
	Reusable bool
	// Note says a submitted hook's missing cleanup_status is the landing's to record
	// (gt-6fo5hr); it is set only beside that reason in Reasons.
	Note     string
	GitState *GitState
}

// checkPolecatSafety performs safety checks before destructive operations.
// Returns nil if the polecat is safe to operate on, or a SafetyCheckResult with reasons if blocked.
func checkPolecatSafety(target polecatTarget) *SafetyCheckResult {
	return checkPolecatSafetyWith(target.rigName, target.polecatName, target.r, target.mgr.Get, beads.New(target.r.Path),
		sandboxSeatEnv{probe: sandboxSeatProbeFor(filepath.Dir(target.r.Path), nil)})
}

// checkPolecatSafetyWith is checkPolecatSafety with its reads passed in: the
// polecat lookup, the rig's beads and the sandbox probe, so a test drives the
// whole check with no manager, database or gateway.
func checkPolecatSafetyWith(rigName, polecatName string, r *rig.Rig, getPolecat func(string) (*polecat.Polecat, error), bd recoveryBeads, sandboxEnv sandboxSeatEnv) *SafetyCheckResult {
	result := &SafetyCheckResult{
		Polecat: fmt.Sprintf("%s/%s", rigName, polecatName),
	}
	// Facts for reusableSeatBlockedOnlyByCleanup; false when there is no intent record.
	var hookSafe, gitSafe, beadTerminal, hookSubmitted bool

	// Get polecat info for branch name
	polecatInfo, infoErr := getPolecat(polecatName)

	// Check 1: Unpushed commits via cleanup_status or git state. The intent
	// record alone decides the seat's agent fields: a silent record falls through
	// to git, and an unreadable record refuses the check instead (gt-u955yi).
	// The agent bead is retired, so it is not read here.
	fields, seatErr := sandboxEnv.readSeatFields(filepath.Dir(r.Path), rigName, polecatName, nil)

	if seatErr != nil {
		result.Reasons = append(result.Reasons, fmt.Sprintf("seat_record lookup_error: %v", seatErr))
	} else if fields == nil {
		// With no seat record and no polecat directory the check has nothing
		// to read, so it refuses instead of reading that as clear (gt-3gdprg).
		if infoErr != nil || polecatInfo == nil {
			result.Reasons = append(result.Reasons, "no such seat: no seat record and no polecat directory, so no check read anything")
		} else {
			// No intent record - fall back to git check
			readGitState := sandboxEnv.gitState
			if readGitState == nil {
				readGitState = getGitState
			}
			gitState, gitErr := readGitState(polecatInfo.ClonePath)
			result.GitState = gitState
			if gitErr != nil {
				result.Reasons = append(result.Reasons, "cannot check git state")
			} else if !gitState.Clean {
				unpushedCleared := gitState.UnpushedCommits == 0
				if !unpushedCleared {
					// Landed evidence clears the unpushed reason only (gt-9va816).
					facts := polecat.WorkstateFacts{UnpushedCommits: gitState.UnpushedCommits}
					repo := openWorkLandedGit(polecatInfo.ClonePath)
					if sandboxEnv.gits.Open != nil {
						repo = sandboxEnv.gits.Open(polecatInfo.ClonePath)
					}
					polecat.ApplyWorkLanded(&facts, repo, bd, r.Path, "", polecatInfo.Branch)
					unpushedCleared = facts.WorkLanded
				}
				if !unpushedCleared {
					result.Reasons = append(result.Reasons, fmt.Sprintf("has %d unpushed commit(s)", gitState.UnpushedCommits))
				} else if len(gitState.UncommittedFiles) > 0 {
					result.Reasons = append(result.Reasons, fmt.Sprintf("has %d uncommitted file(s)", len(gitState.UncommittedFiles)))
				} else if gitState.StashCount > 0 {
					result.Reasons = append(result.Reasons, fmt.Sprintf("has %d stash(es)", gitState.StashCount))
				}
			}
		}
	} else {
		currentIssue := ""
		if infoErr == nil && polecatInfo != nil {
			currentIssue = polecatInfo.Issue
		}
		sourceHint := agentSourceIssueHint(currentIssue, fields)
		hookBead := agentHookBead(nil, fields)
		seatAddress := fmt.Sprintf("%s/polecats/%s", rigName, polecatName)
		// A sandbox seat's host worktree is a stale leftover: its git state is the
		// gateway's answer, and the host clone is never measured (gt-qq6rg.2).
		sandboxLive, sandboxed := sandboxEnv.probe(strings.TrimSpace(fields.Agent), polecatSessionNameIn(rigName, polecatName))
		var gitState *GitState
		gitStateLoaded := false
		loadGitState := func() {
			if gitStateLoaded || infoErr != nil || polecatInfo == nil {
				return
			}
			if sandboxed {
				gitState, _ = sandboxSeatGitState(sandboxLive)
			} else {
				gitState, _ = getGitState(polecatInfo.ClonePath)
			}
			result.GitState = gitState
			gitStateLoaded = true
		}
		beadTerminal = isAssignedBeadTerminal(bd, sourceHint)

		// A sandbox the gateway says is gone reads clean, which is not the same as
		// finished: unfinished work with no branch on origin and no resume_branch
		// is lost, and nuking the seat would bury it (gt-qq6rg.3).
		if sandboxed && sandboxLive.Source == polecat.GitStateSourceLive {
			// A gone seat's record may name no branch; the host judgement already
			// resolved the branch the sandbox pushed, so the lost-work check asks
			// origin about that branch (gt-r7bhxl). With no polecat record there is
			// no host worktree to judge, and the blank answer fails closed.
			hostWorktree := ""
			if polecatInfo != nil {
				hostWorktree = polecatInfo.ClonePath
			}
			judged := sandboxEnv.judgeGoneSeat(sandboxLive, hostWorktree, r.Path, strings.TrimSpace(fields.Branch))
			lost, lostErr := sandboxLostWork(sandboxEnv, bd, r.Path, polecat.SandboxSeatFieldsWithBranch(fields, judged), hookBead, sourceHint, polecatName, hookBeadSafeForCleanup(bd, hookBead), beadTerminal)
			switch {
			case lostErr != nil:
				result.Reasons = append(result.Reasons, "cannot check whether the sandbox's work survived: "+lostErr.Error())
			case lost != "":
				result.Reasons = append(result.Reasons, fmt.Sprintf("work lost: sandbox gone with %s unfinished and no pushed or resume branch", lost))
			}
		}

		// Check cleanup_status from agent bead
		result.CleanupStatus = polecat.CleanupStatus(fields.CleanupStatus)
		switch result.CleanupStatus {
		case polecat.CleanupClean:
			// OK
		default:
			if result.CleanupStatus == polecat.CleanupUnpushed {
				loadGitState()
			}
			gitSafe = false
			if sandboxed {
				gitSafe = sandboxSeatGitSafe(sandboxLive)
			} else if polecatInfo != nil {
				gitSafe = activeMRGitSafeForWorktree(polecatInfo.ClonePath)
			}
			facts := polecat.WorkstateFacts{
				CleanupStatus:        result.CleanupStatus,
				AssignedBeadTerminal: beadTerminal,
			}
			applyHookDispositionToWorkstateFacts(&facts, hookBead, nukeHookDisposition(bd, hookBead, fields.AgentState, seatAddress))
			if facts.CanIgnoreStaleCleanupStatusForNuke(gitSafe) {
				// OK: stale self-report after terminal source and direct clean git.
			} else {
				result.Reasons = append(result.Reasons, cleanupStatusBlocker(result.CleanupStatus))
			}
		}

		// Check 3: Work on hook
		hookSafe = true
		if hookBead != "" {
			result.HookBead = hookBead
			// The same classifier the recovery report uses, so "stale" means
			// the same thing in both: a reference whose bead is terminal,
			// submitted for landing, or no longer an active assignment is not
			// work this nuke would destroy. Anything else, including a
			// reference that cannot be read, still blocks (gt-eqiid). A stopped
			// seat's handed-back hook is safe here as well: the overrun guard
			// pauses the seat and leaves the bead open and unclaimed, so the
			// nuke destroys no assignment (gt-8aksz7).
			disposition := nukeHookDisposition(bd, hookBead, fields.AgentState, seatAddress)
			hookSafe = disposition.Safe
			hookSubmitted = disposition.Submitted
			if disposition.Safe {
				result.HookStale = true
			} else {
				result.Reasons = append(result.Reasons, disposition.Blocker)
			}
		}
	}

	// Check 4: a sling's claim, which the stale-hook check above passes (gt-gfxvut).
	if claim := slingClaimReason(sandboxEnv, filepath.Dir(r.Path), rigName, polecatName); claim != "" {
		result.Reasons = append(result.Reasons, claim)
	}

	// Check 2: Open MR beads for this branch
	if infoErr == nil && polecatInfo != nil && polecatInfo.Branch != "" {
		mr, mrErr := beads.FindMRForBranch(bd, polecatInfo.Branch)
		if mrErr != nil {
			result.Reasons = append(result.Reasons, fmt.Sprintf("open_mr_lookup_error: %v", mrErr))
		} else if mr != nil {
			result.OpenMR = mr.ID
			result.Reasons = append(result.Reasons, fmt.Sprintf("has open MR (%s)", mr.ID))
		}
	}

	result.Reusable = reusableSeatBlockedOnlyByCleanup(result.CleanupStatus, result.Reasons, hookSafe, gitSafe, beadTerminal)
	result.Note = submittedLandingNote(result.CleanupStatus, result.Reasons, hookSubmitted, result.HookBead)
	result.Blocked = len(result.Reasons) > 0
	return result
}

// slingClaimWindow is how long a sling's claim on a seat counts as live: the
// sling claims the seat before it hooks the bead (gt-gfxvut).
const slingClaimWindow = 5 * time.Minute

// slingClaimReason names a live sling claim on the seat, or "" when there is
// none. An unreadable record adds no reason: the seat read already refuses it.
func slingClaimReason(env sandboxSeatEnv, townRoot, rigName, polecatName string) string {
	read := env.intentRead
	if read == nil {
		read = intent.Read
	}
	now := env.now
	if now == nil {
		now = time.Now
	}
	rec, err := read(townRoot, polecatIntentSeat(rigName, polecatName))
	if err != nil || rec.SlungBead == "" || rec.TurnState != "" || !rec.TurnEndedAt.IsZero() {
		return ""
	}
	if now().Sub(rec.SlungAt) >= slingClaimWindow {
		return ""
	}
	return fmt.Sprintf("claimed by a sling for %s at %s", rec.SlungBead, rec.SlungAt.UTC().Format(time.RFC3339))
}

// reusableSeatBlockedOnlyByCleanup reports whether a missing cleanup_status is
// the seat's only blocker and every other fact is safe on a non-terminal bead:
// the next sling continues the branch, so the seat is reusable (gt-19ihi4).
func reusableSeatBlockedOnlyByCleanup(status polecat.CleanupStatus, reasons []string, hookSafe, gitSafe, beadTerminal bool) bool {
	if status != "" || beadTerminal || !hookSafe || !gitSafe {
		return false
	}
	return len(reasons) == 1 && reasons[0] == cleanupStatusBlocker(status)
}

// submittedLandingNote is the Note for a submitted hook with a missing cleanup_status:
// the landing records the status, so the seat is left alone (gt-6fo5hr).
func submittedLandingNote(status polecat.CleanupStatus, reasons []string, hookSubmitted bool, hookBead string) string {
	if status != "" || !hookSubmitted || !slices.Contains(reasons, cleanupStatusBlocker(status)) {
		return ""
	}
	return fmt.Sprintf("%s is submitted for landing; the daemon records the cleanup status at the landing, so leave the seat", hookBead)
}

func rigPrefix(r *rig.Rig) string {
	townRoot := filepath.Dir(r.Path)
	return beads.GetPrefixForRig(townRoot, r.Name)
}

func polecatBeadIDForRig(r *rig.Rig, rigName, polecatName string) string {
	return beads.PolecatBeadIDWithPrefix(rigPrefix(r), rigName, polecatName)
}

// displaySafetyCheckBlockedTo prints blocked polecats and guidance. The nuke
// gate calls it with os.Stderr; the writer is a parameter so the refusal text
// can be asserted without capturing the process's stderr.
func displaySafetyCheckBlockedTo(w io.Writer, blocked []*SafetyCheckResult) {
	fmt.Fprintf(w, "%s Cannot nuke the following polecats:\n\n", style.Error.Render("Error:"))
	var polecatList []string
	for _, b := range blocked {
		fmt.Fprintf(w, "  %s:\n", style.Bold.Render(b.Polecat))
		for _, r := range b.Reasons {
			fmt.Fprintf(w, "    - %s\n", r)
		}
		if b.Note != "" {
			fmt.Fprintf(w, "    - Note: %s\n", b.Note)
		}
		polecatList = append(polecatList, b.Polecat)
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Safety checks failed. Resolve issues before nuking, or use --force.")
	fmt.Fprintln(w, "Options:")
	fmt.Fprintln(w, "  1. Complete work: gt done (from polecat session)")
	fmt.Fprintln(w, "  2. Push changes: git push (from polecat worktree)")
	fmt.Fprintln(w, "  3. Escalate: gt escalate \"RECOVERY_NEEDED\" -s high -r \"<what is at risk>\"")
	fmt.Fprintf(w, "  4. Force nuke (LOSES WORK): gt polecat nuke --force %s\n", strings.Join(polecatList, " "))
	fmt.Fprintln(w)
}

func formatSafetyCheckBlockers(blocked []*SafetyCheckResult) string {
	parts := make([]string, 0, len(blocked))
	for _, b := range blocked {
		parts = append(parts, fmt.Sprintf("%s: %s", b.Polecat, strings.Join(b.Reasons, "; ")))
	}
	return strings.Join(parts, " | ")
}

// dryRunSafetyReads are the collaborators the dry-run safety listing prints
// from. A nil field means the production one; a test fills them so it can
// assert the printed lines against a town under t.TempDir().
type dryRunSafetyReads struct {
	get func(string) (*polecat.Polecat, error)
	bd  beads.Client
	// seatFields answers a seat's fields from the town's records as the check
	// does; nil means townSeatAgentFields.
	seatFields func(townRoot, rigName, polecatName string, beadFields *beads.AgentFields) (*beads.AgentFields, error)
}

// displayDryRunSafetyCheck shows safety check status for dry-run mode, ending
// in the verdict a normal nuke would reach.
//
// result is the safety check the caller already ran for this target: the detail
// lines below are live reads for the human (agent bead, MR, git state) except
// the Hook line, which is written from this result, so the preview header, this
// listing and the "Would refuse N of M" count cannot disagree (gt-y6mhx).
func displayDryRunSafetyCheck(target polecatTarget, result *SafetyCheckResult) {
	displayDryRunSafetyCheckTo(os.Stdout, target, result, dryRunSafetyReads{})
}

// displayDryRunSafetyCheckTo is displayDryRunSafetyCheck writing to w, with its
// reads passed in so a test asserts the lines the command prints.
func displayDryRunSafetyCheckTo(w io.Writer, target polecatTarget, result *SafetyCheckResult, reads dryRunSafetyReads) {
	getPolecat := reads.get
	if getPolecat == nil {
		getPolecat = target.mgr.Get
	}
	bd := reads.bd
	if bd == nil {
		bd = beads.New(target.r.Path)
	}
	fmt.Fprintf(w, "\n  Safety checks:\n")
	polecatInfo, infoErr := getPolecat(target.polecatName)
	seatFields := reads.seatFields
	if seatFields == nil {
		seatFields = townSeatAgentFields
	}
	// The listing reads the same seat source as the check: the intent record
	// alone, since the agent bead is retired (gt-opzonu).
	fields, seatErr := seatFields(filepath.Dir(target.r.Path), target.rigName, target.polecatName, nil)

	// Check 1: cleanup status or fallback git state
	if seatErr != nil {
		// An unreadable record refuses the check; the listing says so rather
		// than falling back to the bead the record may supersede.
		fmt.Fprintf(w, "    - Seat record: %s (%v)\n", style.Error.Render("cannot read"), seatErr)
	} else if fields == nil {
		if infoErr == nil && polecatInfo != nil {
			gitState, gitErr := getGitState(polecatInfo.ClonePath)
			if gitErr != nil {
				fmt.Fprintf(w, "    - Git state: %s\n", style.Warning.Render("cannot check"))
			} else if gitState.Clean {
				fmt.Fprintf(w, "    - Git state: %s\n", style.Success.Render("clean"))
			} else {
				fmt.Fprintf(w, "    - Git state: %s\n", style.Error.Render("dirty"))
			}
		} else {
			fmt.Fprintf(w, "    - Git state: %s\n", style.Dim.Render("unknown (no polecat info)"))
		}
		fmt.Fprintf(w, "    - Hook: %s\n", style.Dim.Render("unknown (no agent bead)"))
	} else {
		cleanupStatus := polecat.CleanupStatus(fields.CleanupStatus)
		if cleanupStatus.IsSafe() {
			fmt.Fprintf(w, "    - Cleanup status: %s\n", style.Success.Render(string(cleanupStatus)))
		} else if cleanupStatus.RequiresRecovery() {
			fmt.Fprintf(w, "    - Cleanup status: %s\n", style.Error.Render(string(cleanupStatus)))
		} else {
			statusText := string(cleanupStatus)
			if statusText == "" {
				statusText = "<missing>"
			}
			fmt.Fprintf(w, "    - Cleanup status: %s\n", style.Warning.Render(statusText))
		}

		writeDryRunHookLine(w, result)
	}

	// Check 2: Open MR
	if infoErr == nil && polecatInfo != nil && polecatInfo.Branch != "" {
		mr, mrErr := beads.FindMRForBranch(bd, polecatInfo.Branch)
		if mrErr == nil && mr != nil {
			fmt.Fprintf(w, "    - Open MR: %s (%s)\n", style.Error.Render("yes"), mr.ID)
		} else {
			fmt.Fprintf(w, "    - Open MR: %s\n", style.Success.Render("none"))
		}
	} else {
		fmt.Fprintf(w, "    - Open MR: %s\n", style.Dim.Render("unknown (no branch info)"))
	}

	// The verdict is the result the caller already evaluated, not a second
	// reading of the same polecat (gt-y6mhx). A reusable seat is still refused
	// (its count and exit status are unchanged), so the verdict names what the
	// refusal preserves instead of the bare "blocked" (gt-9sklei).
	switch {
	case result.Reusable:
		fmt.Fprintf(w, "    - Verdict: %s\n", style.Warning.Render("reusable, not nuked: the bead is open"))
	case result.Blocked:
		fmt.Fprintf(w, "    - Verdict: %s\n", style.Error.Render("blocked"))
	default:
		fmt.Fprintf(w, "    - Verdict: %s\n", style.Success.Render("clear"))
	}
	writeDryRunVerdictReasons(w, result)
	if result.Note != "" {
		fmt.Fprintf(w, "    - Note: %s\n", result.Note)
	}
}

// writeDryRunVerdictReasons prints why the dry-run verdict refuses, one line per
// safety check reason, so the reader does not have to guess which check blocked
// (gt-h6mszi). The verdict, not the reasons slice, decides: a clear verdict
// prints nothing.
func writeDryRunVerdictReasons(w io.Writer, result *SafetyCheckResult) {
	if !result.Blocked {
		return
	}
	for _, reason := range result.Reasons {
		fmt.Fprintf(w, "      - %s\n", reason)
	}
}
