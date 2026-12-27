package sling

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/dispatch"
	"github.com/steveyegge/gastown/internal/events"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/style"
)

// Run dispatches one bead to one rig in process: it decides whether the
// dispatch is allowed, prepares the polecat, attaches the work and starts the
// session.
//
// Its callers are the single-sling cobra path for rig targets, and batch and
// queue dispatch. Two caller responsibilities are
// NOT handled here: the cross-rig guard (callers verify the bead's prefix
// matches the target rig before Run) and waking the rig's agents after the
// dispatch loop when NoBoot is false.
//
// ctx cancels the dispatch. Run checks it at every step boundary and returns
// its error there, rolling back a spawn that has already happened. The
// mechanisms Deps supplies do not take a context — the bd, git and tmux calls
// behind them are internal/cmd's — so a cancellation lands at the next
// boundary rather than inside a blocking call. That is what the daemon's
// shutdown relies on: it cancels the context the feeder dispatches under, and
// the dispatch stops at the next step instead of running to completion.
func Run(ctx context.Context, d *Deps, opts Options) (*Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	result := &Result{
		BeadID: opts.BeadID,
	}
	// A seat the pool claimed for this dispatch stops standing when the
	// dispatch returns: the tmux session exists by then and is what the pool
	// counts, or the dispatch failed and no session will exist. Every spawn
	// this function makes is started here, so this is the boundary that
	// guarantees the claim cannot outlive the dispatch — the batch and
	// scheduler callers keep the process alive afterwards, where a leaked
	// claim would hold its seat for the pool's claim TTL (gt-t8q5).
	defer func() { d.ReleaseSeat(result.SpawnInfo) }()
	// Every stage below ends with st.end(), and the deferred end names the stage
	// a dispatch stopped in, so a sink that times from its own last mark — the
	// spec dispatcher's sling trace — accounts for the whole dispatch and not
	// only the steps inside the sandbox (gt-7nctk).
	st := newStageTimer(opts.Steps)
	defer st.end()

	// A caller that started timing before it got here — the spec dispatcher
	// starts the trace on the sling job's first line — has that setup in this
	// first stage, which is why it names the setup as well as the guards.
	st.begin("setup and guards")
	townRoot := opts.TownRoot
	if townRoot == "" {
		var err error
		townRoot, err = d.FindTown()
		if err != nil {
			return nil, err
		}
	}
	// The operator identities the reservation reads (operator.names). Settings
	// that cannot be read refuse the dispatch rather than dispatch without
	// them: an unreadable setting leaves the operator's bead possibly
	// unreserved, and taking it is what the guard exists to prevent
	// (gt-ywuip).
	op, err := config.LoadOperatorConfig(townRoot)
	if err != nil {
		result.ErrMsg = "the town settings could not be read"
		return result, fmt.Errorf("reading the operator identities from the town settings: %w", err)
	}

	// Acquire per-bead flock to prevent concurrent dispatch races (TOCTOU).
	// The CLI path has its own flock; this closes the gap where batch dispatch
	// and queue dispatch could race against each other or against a concurrent
	// CLI invocation.
	releaseLock, err := d.LockBead(townRoot, opts.BeadID)
	if err != nil {
		return &Result{BeadID: opts.BeadID, ErrMsg: err.Error()}, err
	}
	defer releaseLock()

	beadsDir := opts.BeadsDir
	if beadsDir == "" {
		beadsDir = filepath.Join(townRoot, ".beads")
	}

	// The dispatch is cancellable from here on: nothing has been written yet,
	// so a cancellation costs nothing to honor.
	if err := canceled(ctx); err != nil {
		result.ErrMsg = err.Error()
		return result, err
	}

	// 0. Refuse an e-stopped, parked or docked rig before dispatching
	// (gt-4k3fj.4, gt-4owfd.1, gt-11y).
	if opts.RigName != "" {
		if label, err := Blocked(townRoot, opts.RigName, d.RingHold, d.EstopOn, d.RigParked); err != nil {
			result.ErrMsg = label
			return result, err
		}
	}

	// 1. Get bead info + status check
	info, err := d.BeadInfoInTown(townRoot, opts.BeadID)
	if err != nil {
		result.ErrMsg = err.Error()
		return result, fmt.Errorf("could not get bead info: %w", err)
	}

	// Guard against dispatching closed/tombstone beads (defense-in-depth).
	// Not bypassed by --force — if you need to re-dispatch, reopen the bead first.
	if info.Status == "closed" || info.Status == "tombstone" {
		result.ErrMsg = "already " + info.Status
		return result, fmt.Errorf("bead %s is %s (work already completed)", opts.BeadID, info.Status)
	}

	// Guard against slinging beads with flag-like titles (gt-e0kx5). These are
	// garbage beads created by flag-parsing bugs; slinging one causes dispatch
	// loops where polecats bounce the work back.
	if beads.IsFlagLikeTitle(info.Title) {
		result.ErrMsg = "flag-like title"
		return result, fmt.Errorf("refusing to sling bead %s: title %q looks like a CLI flag (garbage bead from flag-parsing bug)",
			opts.BeadID, info.Title)
	}

	// Guard against re-dispatching work submitted for landing (gt-v4ssj.2). Its
	// session ended on purpose in gt done and its assignee is dead by design,
	// which the dead-agent auto-force below would read as abandoned work. The
	// landing worker owns it until it lands or is handed back.
	//
	// --force does not override, unlike the operator-reservation guard: the
	// automated redispatch paths — the spec dispatcher, the scheduler — all pass
	// --force for the other guards they need, so a guard --force opens is a
	// guard none of them is actually held by. A human who needs the bead back
	// removes the label.
	if slices.Contains(info.Labels, land.LabelReadyToLand) {
		result.ErrMsg = "ready-to-land"
		return result, fmt.Errorf("%s %s is submitted for landing (%s); the landing worker owns it.\nRemove the label first to take it back",
			dispatch.SlingRefusalMarker, opts.BeadID, land.LabelReadyToLand)
	}

	// Save explicit force state before dead-agent auto-force, so the deferred
	// gate below still requires an explicit --force for deferred beads.
	explicitForce := opts.Force

	// A crew holder in hooked or in_progress is refused below by beadHolder,
	// which names the holder and carries dispatch.SlingRefusalMarker so an
	// automatic dispatcher defers the bead instead of counting a failed
	// dispatch (gt-mc3c6v).
	crewHeld := isCrewAssignee(info.Assignee) && (info.Status == "hooked" || info.Status == "in_progress")
	if (info.Status == "pinned" || info.Status == "hooked" || info.Status == "in_progress") && !opts.Force && !crewHeld {
		// Auto-force when hooked/in_progress agent's session is confirmed dead (gt-npzy, GH#1380).
		// Mirrors the dead-agent detection in the single-sling CLI path so that
		// programmatic dispatch also handles stale hooks from nuked polecats.
		if (info.Status == "hooked" || info.Status == "in_progress") && info.Assignee != "" && !isCrewAssignee(info.Assignee) && d.AgentDead(info.Assignee) {
			// A dead holder does not mean dead work: refuse when the work
			// survives on a branch or survival cannot be verified, exactly as
			// the CLI path does (gt-3qfp, gt-vm5g4). Scheduler callers read the
			// refusal as a deferral.
			if opts.ResumeBranch == "" {
				if err := d.SurvivingWorkGuard(townRoot, opts.BeadID, info.Assignee); err != nil {
					result.ErrMsg = err.Error()
					return result, err
				}
			}
			fmt.Fprintf(d.out(), "  %s Hooked agent %s has no active session, auto-forcing dispatch...\n",
				style.Warning.Render("⚠"), info.Assignee)
			opts.Force = true
		} else {
			result.ErrMsg = "already " + info.Status
			return result, fmt.Errorf("already %s (use --force to re-sling)", info.Status)
		}
	}

	// Guard against slinging deferred beads (gt-1326mw).
	// Uses explicitForce (not opts.Force) so dead-agent auto-force doesn't
	// accidentally bypass the deferred gate.
	if IsDeferredBead(info) && !explicitForce {
		result.ErrMsg = "deferred"
		return result, fmt.Errorf("bead %s is deferred (use --force to override)", opts.BeadID)
	}

	// Guard against dispatching a bead the human operator owns (gt-21pl0).
	// Mirrors the guard in the single-sling CLI path so the batch and queue
	// callers refuse one too, and read the refusal as a deferral rather than a
	// failed dispatch.
	if reason := dispatch.OperatorReservation(info.Labels, info.Assignee, op); reason != "" && !explicitForce {
		result.ErrMsg = "operator-reserved"
		return result, fmt.Errorf("%s %s is the operator's work (%s)\nAn agent does not take it. Use --force to sling it to one anyway",
			dispatch.SlingRefusalMarker, opts.BeadID, reason)
	}

	// An open bead someone already holds is not a ready bead (gt-e6sx6g): a dead
	// polecat's open bead is reclaimable, any other holder needs --force. A crew
	// holder is refused in every status (gt-ecoe7i).
	if !explicitForce {
		if holder := beadHolder(info.Status, info.Assignee, d.AgentDead); holder != "" {
			result.ErrMsg = "held by " + holder
			return result, fmt.Errorf("%s %s is held by %s\nAnother agent holds this bead. Use --force to sling it to one anyway",
				dispatch.SlingRefusalMarker, opts.BeadID, holder)
		}
	}

	st.end()

	st.begin("duplicate check")
	// Content duplicate check (gt-mcq): refuse a bead whose named tests and
	// files already appear on open or recently-closed work in this rig. Placed
	// after the already-hooked guard so an idempotent re-sling of the same bead
	// is not reported as a duplicate of itself, and skipped under --force, which
	// is the documented override.
	var dupCandidate *Duplicate
	if !opts.SkipDuplicateCheck && !opts.Force {
		var matches []DuplicateMatch
		var checkErr error
		dupCandidate, matches, checkErr = d.CheckDuplicates(townRoot, opts.BeadID, info)
		if checkErr != nil {
			fmt.Fprintf(d.out(), "  %s %v\n", style.Dim.Render("Warning:"), checkErr)
		}
		// A nil candidate is the check declining to run — a bead naming no
		// tests or files — and it comes back with no matches, so the ID-only
		// stand-in is never ranked against anything: it only names the bead.
		candidate := Duplicate{ID: opts.BeadID}
		if dupCandidate != nil {
			candidate = *dupCandidate
		}
		if opts.AdmitOverlap {
			matches = AdmitOverlaps(candidate, matches)
		}
		if decision := DecideDuplicates(candidate, matches); decision.Message != "" {
			if decision.Blocked {
				result.ErrMsg = ErrDuplicateContent.Error()
				return result, decision.Err()
			}
			_, _ = fmt.Fprint(d.out(), decision.Message)
		}
	}

	st.end()

	st.begin("blocked-work admission")
	if opts.RigName != "" {
		if err := d.VerifyInTargetRig(opts.BeadID, opts.RigName, townRoot); err != nil {
			result.ErrMsg = err.Error()
			return result, err
		}
	}

	// Blocked-work admission (gt-e3hl2): a bead whose blocking edges are still
	// open is one bd's ready board never offered, so dispatching it spends a
	// seat on work something else has to finish first. The check sits beside
	// the duplicate guard and ahead of every side effect a dispatch has — the
	// target's rig check above is a read, and the spawn below is not — and
	// --force does not open it, because the automated redispatch paths pass
	// --force for the guards they need (gt-1326mw, gt-21pl0). The override is
	// --ignore-blockers, which dispatches and leaves the comment naming the
	// actor and the blockers it went over.
	//
	// There is no dry-run branch here because the engine never dry-runs: a gt
	// sling dry run reports the refusal itself and does not reach the engine
	// (internal/cmd/sling.go), and a queued dispatch is a real one.
	blockers := Admit(info.Dependencies)
	if len(blockers) > 0 {
		if !opts.IgnoreBlockers {
			result.ErrMsg = "blocked"
			return result, errors.New(Refusal(opts.BeadID, blockers))
		}
		if err := d.RecordBlockerOverride(townRoot, opts.BeadID, overrideActor(d, opts), blockers); err != nil {
			result.ErrMsg = err.Error()
			return result, err
		}
	}

	st.end()

	st.begin("molecule burn")
	// 2. Burn stale molecules (if formula applies)
	// Settle the formula here, not at the top: resolving it reads the rig's
	// config, and a dispatch the guards above refuse should not pay for that.
	// `gt sling` resolves it in the same place, after its own guards.
	//
	// A caller that named a formula keeps it; one that did not gets the target
	// rig's default, which is what `gt sling` has always applied to a polecat
	// target. Only --hook-raw-bead asks for the bare bead (gt-4lor).
	if opts.FormulaName == "" && !opts.HookRawBead && d.DefaultFormula != nil {
		opts.FormulaName = d.DefaultFormula(townRoot, opts.RigName)
	}
	if opts.FormulaName != "" {
		existingMolecules, err := d.CollectMolecules(info, opts.BeadID, townRoot)
		if err != nil {
			result.ErrMsg = fmt.Sprintf("molecule check failed: %v", err)
			return result, fmt.Errorf("checking existing molecule bonds: %w", err)
		}
		if len(existingMolecules) > 0 {
			// Auto-burn when bead is unassigned (molecules are definitionally stale),
			// or when the assigned agent's session is dead. This unblocks an
			// automated redispatch that never passes --force.
			stale := opts.Force ||
				(info.Assignee == "" && (info.Status == "open" || info.Status == "in_progress")) ||
				(info.Assignee != "" && d.AgentDead(info.Assignee))
			if stale {
				fmt.Fprintf(d.out(), "  %s Burning %d stale molecule(s): %s\n",
					style.Warning.Render("⚠"), len(existingMolecules), strings.Join(existingMolecules, ", "))
				if err := d.BurnMolecules(existingMolecules, opts.BeadID, townRoot); err != nil {
					result.ErrMsg = fmt.Sprintf("burn failed: %v", err)
					return result, fmt.Errorf("burning stale molecules: %w", err)
				}
			} else {
				// Name the molecules for the dispatcher's log: this refusal is
				// the only record of a sling the safe-to-burn gate held back
				// (gt-mddzp).
				listed := strings.Join(existingMolecules, ", ")
				result.ErrMsg = fmt.Sprintf("has existing molecule(s): %s", listed)
				return result, fmt.Errorf("bead %s has existing molecule(s): %s (use --force)", opts.BeadID, listed)
			}
		}
	}

	st.end()

	st.begin("spawn")
	// 3. Spawn polecat
	// Last boundary before the dispatch gets expensive: a spawn allocates a
	// worktree and a session, and everything past it has to be rolled back.
	if err := canceled(ctx); err != nil {
		result.ErrMsg = err.Error()
		return result, err
	}
	spawnOpts := SpawnOptions{
		TownRoot:     townRoot,
		Force:        opts.Force,
		Account:      opts.Account,
		HookBead:     opts.BeadID,
		Agent:        opts.Agent,
		BaseBranch:   opts.BaseBranch,
		ResumeBranch: opts.ResumeBranch,
		Deliberate:   opts.Deliberate,
		// Create is always true for rig targets: Run only handles rig-targeted
		// dispatch, where a fresh polecat must be spawned. The single-sling CLI
		// path handles --create for non-rig targets via target resolution.
		Create: true,
		Steps:  opts.Steps,
	}
	spawnInfo, err := d.SpawnPolecat(opts.RigName, spawnOpts)
	if err != nil {
		result.ErrMsg = err.Error()
		return result, fmt.Errorf("failed to spawn polecat: %w", err)
	}
	result.SpawnInfo = spawnInfo
	result.PolecatName = spawnInfo.PolecatName
	spawnInfo.OriginalHold = &Hold{Status: info.Status, Assignee: info.Assignee}
	// The spawn is over on its success path too: the size of the polecat and the
	// seat it claimed are its own stages, which it reported, and what is left of
	// it ends here rather than running into the formula's time (gt-7nctk).
	st.end()

	targetAgent := spawnInfo.AgentID()
	hookWorkDir := spawnInfo.ClonePath

	rollbackSpawnedPolecat := func(rollbackBeadID, reason string) {
		fmt.Fprintf(d.out(), "  %s %s, rolling back spawned polecat %s...\n", style.Warning.Render("⚠"), reason, spawnInfo.PolecatName)
		d.RollbackArtifacts(spawnInfo, townRoot, rollbackBeadID, hookWorkDir)
		d.RestoreRawFields(rollbackBeadID, townRoot, hookWorkDir, info)
		if opts.Force && info.Status == "pinned" {
			d.RestorePinned(townRoot, opts.BeadID, info.Assignee)
		}
	}

	st.begin("formula cook")
	// 4. Cook formula (unless SkipCook)
	// Past the spawn now, so every exit below rolls the polecat back.
	if err := canceled(ctx); err != nil {
		rollbackSpawnedPolecat(opts.BeadID, "Dispatch canceled")
		result.ErrMsg = err.Error()
		return result, err
	}
	formulaCooked := opts.SkipCook
	if opts.FormulaName != "" && !formulaCooked {
		workDir := d.HookDir(townRoot, opts.BeadID, hookWorkDir)
		if err := d.Cook(opts.FormulaName, workDir, townRoot); err != nil {
			if opts.FormulaFailFatal {
				// Rollback spawned polecat on fatal cook failure
				rollbackSpawnedPolecat(opts.BeadID, "Formula cook failed")
				result.ErrMsg = fmt.Sprintf("cook failed: %v", err)
				return result, fmt.Errorf("cooking formula %s: %w", opts.FormulaName, err)
			}
			fmt.Fprintf(d.out(), "  %s Could not cook formula %s: %v\n", style.Dim.Render("Warning:"), opts.FormulaName, err)
		} else {
			formulaCooked = true
		}
	}

	st.end()

	st.begin("formula")
	// 5. Instantiate formula on bead (wisp + bond)
	beadToHook := opts.BeadID
	attachedMoleculeID := ""
	// A formula that applied keeps its name on the bead even when it poured no
	// molecule (a tracker rig): the molecule id alone does not say it ran.
	formulaApplied := false
	var allVars []string
	varsForAttachment := append([]string(nil), opts.Vars...)
	formulaVarsForAttachment := strings.Join(varsForAttachment, "\n")
	if opts.FormulaName != "" && formulaCooked {
		// Auto-inject rig command vars as defaults (user --var flags override)
		rigCmdVars := d.RigCommandVars(townRoot, opts.RigName)
		// Build per-bead vars: rig defaults first, then user vars (higher priority),
		// then spawn-derived base_branch/resume_branch (gt-a8i3: kept distinct).
		allVars = buildFormulaVars(rigCmdVars, opts.Vars, spawnInfo.BaseBranch, opts.ResumeBranch)

		// GH#gt-zqvj: Inject prior attempt context when re-dispatching an issue
		// that already has an open MR from a previous polecat. The new polecat
		// gets the old branch name so it can cherry-pick prior work instead of
		// starting from scratch.
		if priorVars := d.PriorAttempt(beadsDir, opts.BeadID); len(priorVars) > 0 {
			allVars = append(allVars, priorVars...)
			fmt.Fprintf(d.out(), "  %s Prior attempt found — context injected for polecat\n", style.Dim.Render("↻"))
		}
		varsForAttachment = append([]string(nil), allVars...)
		formulaVarsForAttachment = strings.Join(allVars, "\n")
		formulaResult, err := d.InstantiateFormula(ctx, opts.FormulaName, opts.BeadID, info.Title, hookWorkDir, townRoot, allVars)
		if err != nil {
			if opts.FormulaFailFatal {
				// Rollback spawned polecat on fatal formula failure
				rollbackSpawnedPolecat(opts.BeadID, "Formula instantiation failed")
				result.ErrMsg = fmt.Sprintf("formula failed: %v", err)
				return result, fmt.Errorf("instantiating formula %s: %w", opts.FormulaName, err)
			}
			// Best-effort: in batch mode, a formula instantiation failure should not abort or rollback the
			// spawned polecat. We still hook the raw bead so work can proceed (e.g., missing required vars).
			fmt.Fprintf(d.out(), "  %s Could not apply formula: %v (hooking raw bead)\n", style.Dim.Render("Warning:"), err)
		} else {
			fmt.Fprintf(d.out(), "  %s Formula %s applied\n", style.Bold.Render("✓"), opts.FormulaName)
			formulaApplied = true
			beadToHook = formulaResult.BeadToHook
			attachedMoleculeID = formulaResult.WispRootID
			if len(formulaResult.FormulaVars) > 0 {
				allVars = formulaResult.FormulaVars
				varsForAttachment = append([]string(nil), allVars...)
				formulaVarsForAttachment = strings.Join(allVars, "\n")
			}
		}
	}
	result.AttachedMolecule = attachedMoleculeID

	actor := d.Actor(opts)
	fieldUpdates := FieldUpdates{
		Dispatcher:       actor,
		Args:             opts.Args,
		Vars:             varsForAttachment,
		AttachedMolecule: attachedMoleculeID,
		NoMerge:          opts.NoMerge,
		ReviewOnly:       opts.ReviewOnly,
		Mode:             &opts.Mode,
		FormulaVars:      formulaVarsForAttachment,
	}
	if formulaApplied || opts.NoMerge || opts.ReviewOnly {
		fieldUpdates.AttachedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	if opts.FormulaName != "" {
		if formulaApplied {
			fieldUpdates.AttachedFormula = opts.FormulaName
		} else {
			fieldUpdates.ClearAttachment = true
			fieldUpdates.Vars = nil
			fieldUpdates.FormulaVars = ""
		}
	}

	st.end()

	st.begin("hook")
	// 6. Hook bead with retry
	if err := canceled(ctx); err != nil {
		rollbackSpawnedPolecat(beadToHook, "Dispatch canceled")
		result.ErrMsg = err.Error()
		return result, err
	}
	// Acquire per-assignee lock to serialize concurrent hook writes (issue #3114).
	assigneeUnlock, assigneeLockErr := d.LockAssignee(townRoot, targetAgent)
	if assigneeLockErr != nil {
		// The formula is instantiated and bonded by now, so this undoes it as
		// well as the spawn: a wisp this dispatch created and did not commit
		// must not block the next attempt (gt-7evi4).
		rollbackSpawnedPolecat(beadToHook, "Assignee lock failed")
		result.ErrMsg = "assignee lock failed"
		return result, fmt.Errorf("serializing hook write for %s: %w", targetAgent, assigneeLockErr)
	}
	defer assigneeUnlock()
	// A seat the pool hands out again keeps the worktree, and with it the
	// branch an earlier sling made for a different bead: hooking here would put
	// this bead's hook on that work, whose branch the other bead's landing then
	// deletes (gt-u9fqky). Read the branch at the claim, as the last look at the
	// seat before the hook write, and give the spawn back when it names another
	// bead — unless the sling is deliberately resuming it. The error carries
	// dispatch.SlingRefusalMarker, so an automatic dispatcher defers the bead
	// and asks again next tick.
	if branch, branchErr := readWorktreeBranch(d.WorktreeBranch, hookWorkDir); branchErr != nil {
		// A branch the dispatch cannot judge is not hooked past: that would
		// switch the guard off for as long as the read keeps failing. The spawn
		// is given back and the bead deferred, and the dispatcher asks again
		// next tick (gt-5wkraj). The read error stays out of the message, since
		// a git read's output can carry more than the branch.
		fmt.Fprintf(d.out(), "  %s the worktree branch of seat %s could not be read: %v\n", style.Dim.Render("Warning:"), targetAgent, branchErr)
		rollbackSpawnedPolecat(beadToHook, "Seat worktree branch unreadable")
		result.ErrMsg = fmt.Sprintf("seat %s: worktree branch unreadable", targetAgent)
		return result, newSeatBranchRefusal("%s %s: the worktree branch of seat %s could not be read after %d attempts, so the hook cannot be checked against another bead's branch; the dispatch is deferred until it can be read",
			dispatch.SlingRefusalMarker, opts.BeadID, targetAgent, worktreeBranchReadAttempts)
	} else if other := branchBead(branch); other != "" && other != opts.BeadID && branch != opts.ResumeBranch {
		rollbackSpawnedPolecat(beadToHook, "Seat worktree holds another bead's branch")
		result.ErrMsg = fmt.Sprintf("seat %s has %s checked out, named for %s", targetAgent, branch, other)
		return result, newSeatBranchRefusal("%s %s: the seat %s already has %s checked out, which carries %s's work, so the hook would be written onto another bead's branch\nResume that branch with --branch to take the work deliberately, or clear the seat's worktree first",
			dispatch.SlingRefusalMarker, opts.BeadID, targetAgent, branch, other)
	}
	// The fields ride on the hook write, one bd update and one Dolt commit,
	// unless raw metadata was stored ahead of it (then they are already there).
	hookFields := &fieldUpdates
	if !formulaApplied && (opts.NoMerge || opts.ReviewOnly) {
		hookFields = nil
		if err := d.StoreFields(townRoot, beadToHook, fieldUpdates); err != nil {
			// The dispatch never reached a hookable bead, so there is nothing
			// for a later dispatch to pick up and everything to unwind
			// (gt-7evi4).
			rollbackSpawnedPolecat(beadToHook, RawMetadataRollbackReason)
			result.ErrMsg = "raw sling metadata failed"
			return result, fmt.Errorf("storing raw sling metadata before hook: %w", err)
		}
	}
	// The bead the guards above read is from before the spawn, and a spawn
	// plus a formula takes seconds: a hold written in that window — the
	// operator parking one for themselves, a ruling added to its notes — would be
	// taken anyway, and the hook write below would overwrite the label that
	// carries it. Read the bead again now, under the assignee lock and with
	// nothing left but the hook write, and give it back rather than take it
	// (gt-0k7kb). The error carries dispatch.SlingRefusalMarker, so an
	// automatic dispatcher defers the bead and asks again next tick instead of
	// counting a failed dispatch.
	//
	// The operator's own --force stands (explicitForce, not opts.Force): a
	// person overriding a hold by hand is the one reader this read answers to,
	// and the dead-agent auto-force above is not a person's decision, exactly
	// as for the deferred and operator-reservation guards.
	// The hook write guards the assignee this dispatch last read: the claim-time re-read below, or the first read when the operator forced it.
	claimAssignee := &info.Assignee
	if !explicitForce {
		latest, readErr := d.BeadInfoInTown(townRoot, opts.BeadID)
		hold := ""
		switch {
		case readErr != nil:
			// Unknown is not free: a bead this dispatch cannot read is a bead
			// it must not take, and refusing is a deferral rather than a
			// dispatch that went wrong (gt-q6zoo's rule, read at the claim).
			hold = "its fields cannot be re-read: " + strings.SplitN(readErr.Error(), "\n", 2)[0]
		case latest == nil:
			hold = "its fields cannot be re-read: the read returned no bead"
		default:
			// The two questions the guards above asked, asked again of the
			// bead as it is now: the shared rule over the fields no guard at
			// the start reads (the human labels, the prose ruling), and the
			// deferred test, which the guard there already answers with this
			// same --force. A hooked or pinned status is deliberately not
			// re-read for a polecat holder: those are the re-slings that
			// --force, and a dead holder, are allowed to make.
			// An open bead held by someone else is a hold too (gt-e6sx6g), and a
			// crew holder is a hold in every status (gt-ecoe7i).
			hold = beadHolder(latest.Status, latest.Assignee, d.AgentDead)
			if hold == "" {
				hold = dispatch.SlingHoldFields(latest.Labels, latest.Assignee, latest.Design, latest.Notes, op)
			}
			if hold == "" && IsDeferredBead(latest) {
				hold = "deferred"
			}
		}
		if hold != "" {
			rollbackSpawnedPolecat(beadToHook, "Bead is held")
			result.ErrMsg = hold
			return result, fmt.Errorf("%s %s is held (%s): the hold was written after this dispatch read the bead, so the work is not this dispatch's to take\nRelease the hold (clear the label, or set its status back) to dispatch it, or pass --force to take it anyway",
				dispatch.SlingRefusalMarker, opts.BeadID, hold)
		}
		claimAssignee = &latest.Assignee
	}

	hookDir := d.HookDir(townRoot, beadToHook, hookWorkDir)
	// The hook write below replaces the base bead's assignee (beadToHook is the
	// wisp when a formula applies). Record the outgoing value on the base bead
	// first: assignee keeps only the last writer, so afterwards the previous
	// polecat's branch is unreachable from the bead (gt-zd7c).
	requester := opts.CallerContext
	if requester == "" {
		requester = d.Requester()
	}
	d.RecordReassignment(townRoot, opts.BeadID, info.Assignee, targetAgent, requester)
	if err := d.Hook(beadToHook, targetAgent, hookDir, townRoot, hookFields, claimAssignee); err != nil {
		// Clean up all partial dispatch state, including raw metadata stored before hook.
		rollbackSpawnedPolecat(beadToHook, "Hook failed")
		result.ErrMsg = "hook failed"
		return result, fmt.Errorf("failed to hook bead: %w", err)
	}

	fmt.Fprintf(d.out(), "  %s %s\n", style.Bold.Render("✓"), dispatch.SlingHookedLine(spawnInfo.PolecatName))
	// Labels live on the base bead even when a formula wisp was hooked.
	d.ClearOrphanLabels(townRoot, opts.BeadID, hookWorkDir)

	// 8. The bead's fields (dispatcher, args, attached_molecule, no_merge,
	// mode) were written with the hook in step 6.

	st.end()

	st.begin("session start")
	// 10. Start polecat session
	if err := canceled(ctx); err != nil {
		rollbackSpawnedPolecat(beadToHook, "Dispatch canceled")
		result.ErrMsg = err.Error()
		return result, err
	}
	pane, err := d.StartSession(spawnInfo)
	if err != nil {
		fmt.Fprintf(d.out(), "  %s Could not start session: %v, cleaning up partial state...\n", style.Dim.Render("✗"), err)
		rollbackSpawnedPolecat(beadToHook, "Session failed")
		result.ErrMsg = fmt.Sprintf("session failed: %v", err)
		return result, fmt.Errorf("starting polecat session: %w", err)
	}
	fmt.Fprintf(d.out(), "  %s Session started for %s\n", style.Bold.Render("▶"), spawnInfo.PolecatName)
	// 7. Log the dispatch event, once the session is running. The overrun guard
	// dates a bead's run from its earliest sling event, so one written before a
	// session that then failed to start would be inherited by the next sling of
	// the bead and stop that polecat for time it never ran (gt-i6recg).
	_ = d.LogFeed(events.TypeSling, actor, events.SlingPayload(beadToHook, targetAgent))
	// The sandbox's own phases were reported from inside the start, so this
	// names what is left of it — the runtime wait and the pane read (gt-7nctk).
	st.end()
	_ = pane
	// The attempt starts now, not at the sling call: the work is the session's
	// time on the bead, and the spawn before it is dispatch overhead (gt-liseq).
	if d.SpanStart != nil {
		seat := spawnInfo.RigName + "/" + spawnInfo.PolecatName
		if err := d.SpanStart(townRoot, beadToHook, seat); err != nil {
			fmt.Fprintf(d.out(), "  %s Could not record the polecat span start: %v\n", style.Dim.Render("Warning:"), err)
		}
	}

	// The dispatch is committed once the session that runs the hook is up: no
	// path below unwinds it. Only now is the pool note written, so later
	// dispatches in this process still see the bead as hooked while a dispatch
	// that rolls back leaves no note behind (gt-fvak3).
	d.NoteDispatched(townRoot, dupCandidate)

	result.Success = true
	return result, nil
}

// overrideActor is who an --ignore-blockers comment names: the operator who
// passed the flag when the dispatch carries one — a queued sling does, because
// the daemon that runs the queue is not the operator — else the caller's Actor
// dep (gt-e3hl2).
func overrideActor(d *Deps, opts Options) string {
	if actor := strings.TrimSpace(opts.BlockerOverrideActor); actor != "" {
		return actor
	}
	return d.Actor(opts)
}

// canceled reports a caller's cancellation as an error a dispatch can return.
// Run checks it at its step boundaries; see Run's doc for what that bound is
// worth and what it is not.
func canceled(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return fmt.Errorf("dispatch canceled: %w", ctx.Err())
	default:
		return nil
	}
}

// worktreeBranchReadAttempts bounds the reads of a seat's branch before the
// dispatch refuses. A read that fails once and answers on the next try is
// judged by its answer; one that keeps failing is refused (gt-5wkraj).
const worktreeBranchReadAttempts = 3

// readWorktreeBranch reads the branch of the worktree at dir, up to
// worktreeBranchReadAttempts times, and returns the last error when none of the
// reads answers.
func readWorktreeBranch(read func(dir string) (string, error), dir string) (string, error) {
	var err error
	for range worktreeBranchReadAttempts {
		var branch string
		if branch, err = read(dir); err == nil {
			return branch, nil
		}
	}
	return "", err
}

// branchBead is the bead a polecat branch names: the <bead> of
// polecat/<seat>/<bead>+<mutation>, and "" for a branch of any other shape. It
// reads the same shape landworker's beadForBranch parses, so the hook guard
// and the landing worker agree on which branch carries which bead's work
// (gt-u9fqky).
func branchBead(branch string) string {
	rest, ok := strings.CutPrefix(branch, "polecat/")
	if !ok {
		return ""
	}
	seat, rest, ok := strings.Cut(rest, "/")
	if !ok || seat == "" {
		return ""
	}
	bead, mutation, ok := strings.Cut(rest, "+")
	if !ok || bead == "" || mutation == "" || !branchBeadStarts(bead[0]) {
		return ""
	}
	return bead
}

// branchBeadStarts keeps branchBead's shape identical to landworker's
// startsBeadID: a bead id opens with an alphanumeric.
func branchBeadStarts(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// buildFormulaVars assembles the ordered var list for formula instantiation:
// rig defaults first, then user --var overrides, then spawn-derived
// base_branch/resume_branch.
//
// gt-a8i3: base_branch and resume_branch are DISTINCT and must never collapse
// into each other. base_branch (from the spawn's merge target) is the branch
// `gt done`/`gt mq submit` read for --target; resume_branch (--branch / --pr)
// is only the polecat's resumed working branch. A formula var list that
// conflated the two previously caused a resume dispatch to submit a
// self-targeted MR.
func buildFormulaVars(rigCmdVars, userVars []string, spawnBaseBranch, resumeBranch string) []string {
	vars := append(append([]string(nil), rigCmdVars...), userVars...)
	if spawnBaseBranch != "" && spawnBaseBranch != "main" {
		vars = append(vars, fmt.Sprintf("base_branch=%s", spawnBaseBranch))
	}
	if resumeBranch != "" {
		vars = append(vars, fmt.Sprintf("resume_branch=%s", resumeBranch))
	}
	return vars
}

// IsDeferredBead reports whether a bead's status is "deferred", the only
// source of deferral: bd defer, the file-mode outbox apply and the patrol's
// DeferBlocked all set it, so a description that mentions the deferral phrase
// no longer refuses the bead (gt-1326mw).
func IsDeferredBead(info *Bead) bool {
	return info.Status == "deferred"
}

// beadHolder returns the assignee holding a bead this dispatch may not take: a
// crew holder in any status, or any assignee on an open bead. It is "" when the
// bead has no assignee, is neither open nor crew-held, or belongs to a dead
// polecat. Only a polecat address is asked of agentDead; a crew address never
// is (gt-e6sx6g, gt-ecoe7i).
func beadHolder(status, assignee string, agentDead func(string) bool) string {
	assignee = strings.TrimSpace(assignee)
	if assignee == "" {
		return ""
	}
	if isCrewAssignee(assignee) {
		return assignee
	}
	if !strings.EqualFold(strings.TrimSpace(status), "open") {
		return ""
	}
	if strings.Contains(assignee, "/polecats/") && agentDead(assignee) {
		return ""
	}
	return assignee
}

// isCrewAssignee reports whether assignee is a crew address of the form
// <rig or town>/crew/<name>.
func isCrewAssignee(assignee string) bool {
	parts := strings.Split(strings.TrimSpace(assignee), "/")
	return len(parts) == 3 && parts[1] == "crew" && parts[0] != "" && parts[2] != ""
}

// RawMetadataRollbackReason marks the rollback of a dispatch that failed
// storing the raw workflow metadata a hook-less bead needs: the dispatch never
// reached a hookable bead, so the rollback is the only state left to unwind
// (gt-7evi4).
const RawMetadataRollbackReason = "Raw sling metadata failed"

// ErrRigUnavailable is the sentinel for a rig an e-stop, park or dock refuses a
// dispatch to (errors.Is). These refusals carry no dispatch refusal marker —
// the rig, not the bead, is the reason — so this is how a caller tells them
// apart from a failed sling when deciding whether to print help (gt-fudap). A
// caller across a subprocess boundary reads their text instead
// (dispatch.SlingRefusalLine).
var ErrRigUnavailable = errors.New("rig unavailable for dispatch")

// rigUnavailableError is Blocked's refusal. It wraps the operator-facing line
// so errors.Is finds ErrRigUnavailable without adding text to that line.
type rigUnavailableError struct{ msg string }

func (e *rigUnavailableError) Error() string { return e.msg }

func (e *rigUnavailableError) Is(target error) bool { return target == ErrRigUnavailable }

// RigStatusUnverified is the reason a parked-or-docked check gives when the
// rig's identity bead could not be read. The rig may be docked, so dispatch is
// refused until the read works, rather than guessing that it is available.
const RigStatusUnverified = "unverified"

// Blocked refuses a dispatch to a rig that is e-stopped, parked or docked, or
// whose status cannot be verified, and a dispatch under a Waned Ring (ringHold
// names the reason, "" when the Ring does not hold). It returns a short label
// naming the state, and the refusal to hand back. The Ring holds the town, not
// the rig, so its refusal carries its own label: "e-stop" would send the
// operator to thaw a rig, which clears nothing here (gt-j6sur).
func Blocked(townRoot, rigName string, ringHold func(townRoot string) string, estopOn func(townRoot, rigName string) (bool, error), parked func(townRoot, rigName string) (bool, string)) (string, error) {
	if reason := ringHold(townRoot); reason != "" {
		return "ring hold", &rigUnavailableError{msg: fmt.Sprintf(dispatch.RigUnavailableMarker+"rig %q: %s\nRenew the Ring with: gt ring renew", rigName, reason)}
	}
	if on, err := estopOn(townRoot, rigName); on {
		why := "E-stop active"
		if err != nil {
			why = err.Error()
		}
		return "e-stop", &rigUnavailableError{msg: fmt.Sprintf(dispatch.RigUnavailableMarker+"rig %q: %s\nClear it with: gt thaw, or gt thaw --rig %s", rigName, why, rigName)}
	}
	if blocked, reason := parked(townRoot, rigName); blocked {
		if reason == RigStatusUnverified {
			// The line keeps the "cannot sling to rig" shape so a dispatcher
			// reads it as a deferral, the same as a parked or docked rig.
			return "rig " + reason, &rigUnavailableError{msg: fmt.Sprintf(dispatch.RigUnavailableMarker+"rig %q: its identity bead could not be read, so its status is unknown\nCheck that bd can read the rig's identity bead, then retry", rigName)}
		}
		undoCmd := "gt rig unpark"
		if reason == "docked" {
			undoCmd = "gt rig undock"
		}
		return "rig " + reason, &rigUnavailableError{msg: fmt.Sprintf(dispatch.RigUnavailableMarker+"%s rig %q\n%s %s", reason, rigName, undoCmd, rigName)}
	}
	return "", nil
}
