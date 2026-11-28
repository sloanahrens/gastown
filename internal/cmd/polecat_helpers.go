package cmd

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/steveyegge/gastown/internal/beads"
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
	// Facts for reusableSeatBlockedOnlyByCleanup; false when there is no agent bead.
	var hookSafe, activeMRSafe, gitSafe, beadTerminal bool

	// Get polecat info for branch name
	polecatInfo, infoErr := getPolecat(polecatName)

	// Check 1: Unpushed commits via cleanup_status or git state
	agentBeadID := polecatBeadIDForRig(r, rigName, polecatName)
	agentIssue, fields, err := beads.GetAgentBead(bd, agentBeadID)

	if err != nil || fields == nil {
		// No agent bead - fall back to git check
		if infoErr == nil && polecatInfo != nil {
			gitState, gitErr := getGitState(polecatInfo.ClonePath)
			result.GitState = gitState
			if gitErr != nil {
				result.Reasons = append(result.Reasons, "cannot check git state")
			} else if !gitState.Clean {
				if gitState.UnpushedCommits > 0 {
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
		hookBead := agentHookBead(agentIssue, fields)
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
		activeMRAssessment := polecat.ActiveMRAssessment{}
		if fields.ActiveMR != "" {
			loadGitState()
			gitSafe := false
			if sandboxed {
				gitSafe = sandboxSeatGitSafe(sandboxLive)
			} else if polecatInfo != nil {
				gitSafe = activeMRGitSafeForWorktree(polecatInfo.ClonePath)
			}
			activeMRAssessment = polecat.AssessActiveMR(bd, polecat.ActiveMRInput{ActiveMR: fields.ActiveMR, SourceIssueHint: sourceHint, RequireGitSafe: true, GitSafe: gitSafe})
		}
		beadTerminal = isAssignedBeadTerminal(bd, sourceHint)
		if activeMRAssessment.SourceTerminal {
			beadTerminal = true
		}
		activeMRSafe = !activeMRAssessment.Pending

		// A sandbox the gateway says is gone reads clean, which is not the same as
		// finished: unfinished work with no branch on origin and no resume_branch
		// is lost, and nuking the seat would bury it (gt-qq6rg.3).
		if sandboxed && sandboxLive.Source == polecat.GitStateSourceLive {
			lost, lostErr := sandboxLostWork(sandboxEnv, bd, r.Path, fields, hookBead, sourceHint, polecatName, hookBeadSafeForCleanup(bd, hookBead), beadTerminal)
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
				CleanupStatus:          result.CleanupStatus,
				AssignedBeadTerminal:   beadTerminal,
				ActiveMRSourceTerminal: activeMRAssessment.SourceTerminal,
			}
			applyHookDispositionToWorkstateFacts(&facts, hookBead, hookBeadSafeForCleanup(bd, hookBead))
			if activeMRAssessment.Pending {
				facts.ActiveMRBlocker = activeMRAssessment.Reason
				if facts.ActiveMRBlocker == "" {
					facts.ActiveMRBlocker = fmt.Sprintf("active_mr=%s pending", activeMRAssessment.ActiveMR)
				}
			}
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
			disposition := nukeHookDisposition(bd, hookBead, fields.AgentState)
			hookSafe = disposition.Safe
			if disposition.Safe {
				result.HookStale = true
			} else {
				result.Reasons = append(result.Reasons, disposition.Blocker)
			}
		}

		if fields.ActiveMR != "" {
			result.ActiveMR = fields.ActiveMR
			if blocker := activeMRAssessment.Reason; activeMRAssessment.Pending && blocker != "" {
				result.Reasons = append(result.Reasons, blocker)
			}
		}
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

	result.Reusable = reusableSeatBlockedOnlyByCleanup(result.CleanupStatus, result.Reasons, hookSafe, activeMRSafe, gitSafe, beadTerminal)
	result.Blocked = len(result.Reasons) > 0
	return result
}

// reusableSeatBlockedOnlyByCleanup reports whether a missing cleanup_status is
// the seat's only blocker and every other fact is safe on a non-terminal bead:
// the next sling continues the branch, so the seat is reusable (gt-19ihi4).
func reusableSeatBlockedOnlyByCleanup(status polecat.CleanupStatus, reasons []string, hookSafe, activeMRSafe, gitSafe, beadTerminal bool) bool {
	if status != "" || beadTerminal || !hookSafe || !activeMRSafe || !gitSafe {
		return false
	}
	return len(reasons) == 1 && reasons[0] == cleanupStatusBlocker(status)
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
// assert the printed lines without a town.
type dryRunSafetyReads struct {
	get func(string) (*polecat.Polecat, error)
	bd  beads.Client
}

// displayDryRunSafetyCheck shows safety check status for dry-run mode, ending
// in the verdict a normal nuke would reach.
//
// result is the safety check the caller already ran for this target: the detail
// lines below are live reads for the human (agent bead, MR, git state), and the
// verdict is that one result, handed over rather than recomputed, so the
// preview header, this listing and the "Would refuse N of M" count cannot
// disagree (gt-y6mhx).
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
	agentBeadID := polecatBeadIDForRig(target.r, target.rigName, target.polecatName)
	agentIssue, fields, err := beads.GetAgentBead(bd, agentBeadID)

	// Check 1: cleanup status or fallback git state
	if err != nil || fields == nil {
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

		hookBead := agentIssue.HookBead
		if hookBead == "" {
			hookBead = fields.HookBead
		}
		if hookBead != "" {
			hookedIssue, err := bd.Show(hookBead)
			if err == nil && hookedIssue != nil && hookedIssue.Status == "closed" {
				fmt.Fprintf(w, "    - Hook: %s (%s, closed - stale)\n", style.Warning.Render("stale"), hookBead)
			} else {
				fmt.Fprintf(w, "    - Hook: %s (%s)\n", style.Error.Render("has work"), hookBead)
			}
		} else {
			fmt.Fprintf(w, "    - Hook: %s\n", style.Success.Render("empty"))
		}

		if fields.ActiveMR != "" {
			sourceHint := agentSourceIssueHint("", fields)
			gitSafe := false
			if infoErr == nil && polecatInfo != nil {
				gitSafe = activeMRGitSafeForWorktree(polecatInfo.ClonePath)
			}
			if blocker := activeMRBlocker(bd, fields.ActiveMR, sourceHint, true, gitSafe); blocker != "" {
				fmt.Fprintf(w, "    - Active MR: %s (%s)\n", style.Error.Render("blocked"), blocker)
			} else {
				fmt.Fprintf(w, "    - Active MR: %s (%s)\n", style.Success.Render("terminal"), fields.ActiveMR)
			}
		}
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
}
