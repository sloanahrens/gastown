package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/dispatch"
	"github.com/steveyegge/gastown/internal/events"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/lock"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/procid"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/sling"
	"github.com/steveyegge/gastown/internal/style"
	"github.com/steveyegge/gastown/internal/workspace"
)

var slingCmd = &cobra.Command{
	Use:     "sling <bead-or-formula> [target]",
	GroupID: GroupWork,
	Short:   "Assign work to an agent (THE unified work dispatch command)",
	Long: `Sling work onto an agent's hook and start working immediately.

This is THE command for assigning work in Gas Town. It handles:
  - Existing agents (crew members and named polecats)
  - Auto-spawning polecats when target is a rig
  - Formula instantiation and wisp creation

A sling does not create a convoy: the spec dispatcher is the only automatic
dispatcher, and a hand-slung bead is tracked by its own status and assignee.

Target Resolution:
  gt sling gt-abc                       # Self (current agent)
  gt sling gt-abc crew                  # Crew worker in current rig
  gt sling gp-abc greenplace               # Auto-spawn polecat in rig
  gt sling gt-abc greenplace/polecats/toast  # Specific polecat: exactly toast, or refused
  gt sling gt-abc greenplace/polecats/toast --create  # ...created as toast if missing
                                        # (new names: lowercase a-z0-9-, >3 chars, not reserved)
  gt sling gt-abc gastown --crew mel    # Crew member mel in gastown

Spawning Options (when target is a rig):
  gt sling gp-abc greenplace --create               # Create polecat if missing
  gt sling gp-abc greenplace --force                # Ignore unread mail
  gt sling gp-abc greenplace --account work         # Use specific Claude account

Content Duplicate Guard:
  Before dispatch, the bead's named test functions and file paths are compared
  against the rig's open and recently-closed beads. Two beads describing one
  defect from different vantage points share no keywords, but they do name the
  same tests. A shared test name refuses the sling: work already in flight
  always, and unstarted work only when it comes first in dispatch order
  (priority, then age, then id) and the dispatcher would sling it, so a cluster
  of overlapping ready beads dispatches one at a time even when the bead ahead
  of it is held for another reason. The spec dispatcher does not refuse an
  overlap at all, so its ready beads go out in the same tick. A shared file
  alone warns and proceeds. --force overrides.
  gt sling gt-abc greenplace --force                # Sling despite the overlap

Blocked Work:
  A bead with an unresolved blocker (one bd's ready board leaves off) is
  refused before anything is spawned, naming each open blocker and its status.
  --force does not override: the automated dispatchers pass it for the guards
  they need. Use --ignore-blockers, which dispatches and leaves a bead comment
  naming the actor and the blockers it went over.
  gt sling gt-abc greenplace --ignore-blockers      # Sling despite the blockers

Natural Language Args:
  gt sling gt-abc --args "patch release"
  gt sling mol-polecat-code-review --args "focus on security"

The --args string is stored in the bead and shown via gt prime. Since the
executor is an LLM, it interprets these instructions naturally.

Stdin Mode (for shell-quoting-safe multi-line content):
  echo "review for security issues" | gt sling gt-abc gastown --stdin
  gt sling gt-abc gastown --stdin <<'EOF'
  Focus on:
  1. SQL injection in query builders
  2. XSS in template rendering
  EOF

  # With --args on CLI, stdin goes to --message:
  echo "Extra context here" | gt sling gt-abc gastown --args "patch release" --stdin

Formula Slinging:
  gt sling mol-release greenplace       # Cook + wisp + attach + nudge
  gt sling mol-polecat-code-review --var focus=security

Formula-on-Bead (--on flag):
  gt sling mol-review --on gt-abc       # Apply formula to existing work
  gt sling shiny --on gt-abc crew       # Apply formula, sling to crew

Compare:
  gt hook <bead>      # Just attach (no action)
  gt sling <bead>     # Attach + start now (keep context)
  gt handoff <bead>   # Attach + restart (fresh context)

The propulsion principle: if it's on your hook, YOU RUN IT.

Batch Slinging:
  gt sling gt-abc gt-def gt-ghi gastown   # Sling multiple beads to a rig
  gt sling gt-abc gt-def gastown --max-concurrent 3  # Spawn 3 at a time

  When multiple beads are provided with a rig target, each bead gets its own
  polecat. This parallelizes work dispatch without running gt sling N times.
  Use --max-concurrent to throttle spawn rate and prevent Dolt server overload.`,
	Args: cobra.MinimumNArgs(1),
	RunE: runSling,
}

var (
	slingSubject     string
	slingMessage     string
	slingDryRun      bool
	slingOnTarget    string   // --on flag: target bead when slinging a formula
	slingVars        []string // --var flag: formula variables (key=value)
	slingArgs        string   // --args flag: natural language instructions for executor
	slingStdin       bool     // --stdin: read --message and/or --args from stdin
	slingHookRawBead bool     // --hook-raw-bead: hook raw bead without default formula (expert mode)

	// Flags migrated for polecat spawning (used by sling for work assignment)
	slingCreate         bool   // --create: create polecat if it doesn't exist
	slingForce          bool   // --force: force spawn even if polecat has unread mail
	slingIgnoreBlockers bool   // --ignore-blockers: dispatch over unresolved blockers, on the record
	slingAccount        string // --account: Claude Code account handle to use
	slingAgent          string // --agent: override runtime agent for this sling/spawn
	slingNoMerge        bool   // --no-merge: skip merge queue on completion (for upstream PRs/human review)
	slingNoBoot         bool   // --no-boot: skip wakeRigAgents (avoid witness/refinery boot and lock contention)
	slingMaxConcurrent  int    // --max-concurrent: throttle spawn rate in batch mode (spawns N, pauses, spawns N more)
	slingBaseBranch     string // --base-branch: override base branch for polecat worktree
	slingResumeBranch   string // --branch: resume an existing branch instead of creating a fresh one
	slingResumePR       int    // --pr: resume the head branch of an existing PR (resolves via gh)
	slingRalph          bool   // --ralph: enable Ralph Wiggum loop mode for multi-step workflows
	slingFormula        string // --formula: override formula for dispatch (default: mol-polecat-work)
	slingCrew           string // --crew: target a crew member in the specified rig
	slingReviewOnly     bool   // --review-only: mark work as review-only (no merge/commit/push)
	slingActor          string // --actor: override recorded actor (for system/daemon-originated slings)
)

func init() {
	slingCmd.Flags().StringVarP(&slingSubject, "subject", "s", "", "Context subject for the work")
	slingCmd.Flags().StringVarP(&slingMessage, "message", "m", "", "Context message for the work")
	slingCmd.Flags().BoolVarP(&slingDryRun, "dry-run", "n", false, "Show what would be done")
	slingCmd.Flags().StringVar(&slingOnTarget, "on", "", "Apply formula to existing bead (implies wisp scaffolding)")
	slingCmd.Flags().StringArrayVar(&slingVars, "var", nil, "Formula variable (key=value), can be repeated")
	slingCmd.Flags().StringVarP(&slingArgs, "args", "a", "", "Natural language instructions for the executor (e.g., 'patch release')")
	slingCmd.Flags().BoolVar(&slingStdin, "stdin", false, "Read --message and/or --args from stdin (avoids shell quoting issues)")

	// Flags for polecat spawning (when target is a rig)
	slingCmd.Flags().BoolVar(&slingCreate, "create", false, "Create polecat if it doesn't exist")
	slingCmd.Flags().BoolVar(&slingForce, "force", false, "Force spawn even if polecat has unread mail")
	slingCmd.Flags().BoolVar(&slingIgnoreBlockers, "ignore-blockers", false, "Dispatch a bead whose dependencies are still open, and record who did it in a bead comment")
	slingCmd.Flags().StringVar(&slingAccount, "account", "", "Claude Code account handle to use")
	slingCmd.Flags().StringVar(&slingAgent, "agent", "", "Override agent for this sling (e.g., claude, claude-haiku, or custom alias). A polecat_pool seat is honored or the sling is refused; the pool never swaps in the other seat")
	slingCmd.Flags().BoolVar(&slingHookRawBead, "hook-raw-bead", false, "Hook raw bead without default formula (expert mode)")
	slingCmd.Flags().BoolVar(&slingNoMerge, "no-merge", false, "Skip merge queue on completion (keep work on feature branch for review)")
	slingCmd.Flags().BoolVar(&slingNoBoot, "no-boot", false, "Skip rig boot after polecat spawn (avoids lock contention)")
	slingCmd.Flags().IntVar(&slingMaxConcurrent, "max-concurrent", 0, "Throttle spawn rate: spawn N polecats, pause, then spawn N more (0 = no throttle). Does not limit total concurrent polecats")
	slingCmd.Flags().StringVar(&slingBaseBranch, "base-branch", "", "Override base branch for polecat worktree (e.g., 'develop', 'release/v2')")
	slingCmd.Flags().StringVar(&slingResumeBranch, "branch", "", "Resume work on an existing branch instead of creating a fresh polecat branch (use to fix an existing PR)")
	slingCmd.Flags().IntVar(&slingResumePR, "pr", 0, "Resume work on the head branch of an existing PR (resolved via 'gh pr view'). Mutually exclusive with --branch.")
	slingCmd.Flags().BoolVar(&slingRalph, "ralph", false, "Enable Ralph Wiggum loop mode (fresh context per step, for multi-step workflows)")
	slingCmd.Flags().StringVar(&slingFormula, "formula", "", "Formula to apply (default: mol-polecat-work for polecat targets)")
	slingCmd.Flags().StringVar(&slingCrew, "crew", "", "Target a crew member in the specified rig (e.g., --crew mel with target gastown → gastown/crew/mel)")
	slingCmd.Flags().BoolVar(&slingReviewOnly, "review-only", false, "Mark work as review-only: assignee evaluates and reports back, must NOT merge/commit/push")
	slingCmd.Flags().StringVar(&slingActor, "actor", "", "Override the actor recorded for this sling (e.g. daemon/spec-dispatch). Default: auto-detected from role. For system/daemon-originated dispatch that has no live agent role of its own.")

	slingCmd.AddCommand(slingRespawnResetCmd)
	rootCmd.AddCommand(slingCmd)
}

var slingRespawnResetCmd = &cobra.Command{
	Use:   "respawn-reset <bead-id>",
	Short: "Reset the respawn counter for a bead",
	Long: `Reset the per-bead respawn counter so it can be slung again.

When a bead hits the respawn limit (3 attempts), gt sling blocks further
dispatches to prevent spawn storms. After investigating the root cause,
use this command to allow re-dispatch.

Only a bead whose polecat died before submitting counts toward the limit: a
sling that follows a landing rejection clears the counter by itself (gt-tatcn).

A hand sling passes the limit and clears the counter once it launches a
polecat. A hand sling is one run from a crew member's session (the overseer
included), or by a process with no role identity whose output is an
interactive terminal — the operator's own shell. Every other sling spends the
budget: the daemon and everything it starts, the scheduler, epic and capacity
dispatches, and a sling from a polecat's session. A process with no identity
and no terminal counts as automated. The --actor a caller records on the bead
does not decide this. --force gets past the limit without touching the
counter, and this command clears it (gt-jogkx).

The reset also clears the startup backoff that a failed session start set, so
the next automatic dispatch can sling the bead at once (gt-43t42k).`,
	Args: cobra.ExactArgs(1),
	RunE: runSlingRespawnReset,
}

func runSlingRespawnReset(_ *cobra.Command, args []string) error {
	beadID := args[0]
	townRoot, err := workspace.FindFromCwdOrError()
	if err != nil {
		return fmt.Errorf("not in a Gas Town workspace: %w", err)
	}
	return resetSlingRespawn(os.Stdout, townRoot, beadID)
}

// resetSlingRespawn clears beadID's respawn count, then its startup backoff,
// and only when the count reset succeeded. It reports the reset on w.
func resetSlingRespawn(w io.Writer, townRoot, beadID string) error {
	if err := polecat.ResetBeadRespawnCount(townRoot, beadID); err != nil {
		return fmt.Errorf("resetting respawn count for %s: %w", beadID, err)
	}
	dispatch.ClearStartupFailure(townRoot, beadID)
	fmt.Fprintf(w, "Reset respawn counter and startup backoff for %s. It can be slung again.\n", beadID)
	return nil
}

func runSling(cmd *cobra.Command, args []string) (retErr error) {
	ctx := context.Background()
	if cmd != nil {
		ctx = cmd.Context()
	}
	// One census of the sandbox seats for this sling: the seat decision and the
	// admission both read the seats through the router, and share one listing
	// and one probe per seat (gt-l1odqt).
	defer session.BeginSandboxCensus(nil)()
	// Per-step timing on stderr so a slow dispatch can be attributed (gt-llg8).
	slingSteps = sling.NewTimer(os.Stderr)
	return newSlingRun(slingOptionsFromFlags()).run(ctx, cmd, args)
}

// run is one gt sling: it validates the request, routes it to the batch,
// scheduler, formula or epic path, or dispatches a single bead
// itself, rolling back a spawned polecat on every exit short of the commit
// point.
func (r *slingRun) run(ctx context.Context, cmd *cobra.Command, args []string) (retErr error) {
	// The same boundary as executeSling's: a seat the pool claimed for this
	// sling stops standing when the sling returns. StartSession drops the claim
	// on the success path and the rollback drops it when no session will ever
	// exist; this catches the returns that reach neither — an error between the
	// spawn and the rollback guard, which the rollback paths alone would miss
	// (gt-t8q5).
	var seatSpawn *SpawnedPolecatInfo
	defer func() { seatSpawn.releaseSeatClaim() }()

	// Only a mistyped command keeps cobra's usage block: a refusal or a runtime
	// failure prints its reason and remediation without it (gt-fudap, gt-thnbp).
	defer func() { silenceUsageOnFailure(cmd, retErr) }()

	// Polecats cannot sling - check early before writing anything.
	// Check GT_ROLE first: coordinators (witness, refinery, etc.) may have a stale
	// GT_POLECAT in their environment from spawning polecats. Only block if the
	// parsed role is actually polecat (handles compound forms like
	// "gastown/polecats/Toast"). If GT_ROLE is unset, fall back to GT_POLECAT.
	if role := r.getenv("GT_ROLE"); role != "" {
		parsedRole, _, _ := parseRoleString(role)
		if parsedRole == RolePolecat {
			return fmt.Errorf("polecats cannot sling (use gt done for handoff)")
		}
	} else if polecatName := r.getenv("GT_POLECAT"); polecatName != "" {
		return fmt.Errorf("polecats cannot sling (use gt done for handoff)")
	}

	// Validate --branch / --pr resume flags (gh#3602).
	// These flags reuse an existing branch/PR head instead of creating a fresh
	// polecat branch, letting a polecat continue work on an existing PR.
	if r.opts.resumeBranch != "" && r.opts.resumePR != 0 {
		return slingUsageErrorf("--branch and --pr are mutually exclusive")
	}
	if (r.opts.resumeBranch != "" || r.opts.resumePR != 0) && r.opts.baseBranch != "" {
		return slingUsageErrorf("--base-branch cannot be combined with --branch or --pr (resume implies starting on the existing branch)")
	}
	if r.opts.resumePR != 0 {
		resolved, err := r.resolvePRBranch(r.opts.resumePR)
		if err != nil {
			return fmt.Errorf("resolving --pr %d: %w", r.opts.resumePR, err)
		}
		r.opts.resumeBranch = resolved
		fmt.Fprintf(r.out, "%s --pr %d resolved to branch %s\n", style.Dim.Render("→"), r.opts.resumePR, resolved)
	}

	// Handle --stdin: read message/args from stdin (avoids shell quoting issues)
	if r.opts.stdin {
		if r.opts.message != "" && r.opts.argsText != "" {
			return slingUsageErrorf("cannot use --stdin when both --message and --args are already provided")
		}
		data, err := io.ReadAll(r.stdin)
		if err != nil {
			return fmt.Errorf("reading stdin: %w", err)
		}
		stdinContent := strings.TrimRight(string(data), "\n")
		if r.opts.argsText == "" {
			// Default: stdin populates --args (the primary instruction channel)
			r.opts.argsText = stdinContent
		} else {
			// --args already set on CLI, stdin goes to --message
			r.opts.message = stdinContent
		}
	}

	// Get town root early - needed for BEADS_DIR when running bd commands
	// This ensures hq-* beads are accessible even when running from polecat worktree
	if r.townErr != nil {
		return fmt.Errorf("finding town root: %w", r.townErr)
	}
	townRoot := r.townRoot
	townBeadsDir := filepath.Join(townRoot, ".beads")

	// A gt install in flight replaces the binary a new sling's session would
	// run, so no sling starts under it (gt-2rp64). Every route below is a new
	// dispatch, and so does a dry run, whose preview would say it would sling.
	if refusal := r.refuseWhileInstallPending(townRoot); refusal != nil {
		return refusal
	}

	// Normalize target arguments: trim trailing slashes from target to handle tab-completion
	// artifacts like "gt sling sl-123 slingshot/" → "gt sling sl-123 slingshot"
	// This makes sling more forgiving without breaking existing functionality.
	// Note: an agent address is written without a trailing slash, so the trim
	// only ever touches a user-typed target.
	for i := range args {
		args[i] = strings.TrimRight(args[i], "/")
	}

	// --crew flag: expand target from "<rig>" to "<rig>/crew/<name>"
	// e.g., "gt sling gt-abc gastown --crew mel" → target becomes "gastown/crew/mel"
	if r.opts.crew != "" {
		if len(args) < 2 {
			return slingUsageErrorf("--crew requires a rig target argument (e.g., gt sling <bead> <rig> --crew %s)", r.opts.crew)
		}
		target := args[len(args)-1]
		args[len(args)-1] = target + "/crew/" + r.opts.crew
	}

	// Validate target format early, before any dispatch path (bead, formula, batch)
	// can trigger resolveTarget side-effects like polecat spawning.
	if len(args) > 1 {
		if err := ValidateTarget(args[len(args)-1]); err != nil {
			return err
		}
	}
	if len(args) == 2 {
		if redirected, err := r.workflowTargetOverride(args); err != nil {
			return err
		} else {
			args = redirected
		}
	}

	// Config-driven dispatch mode: check scheduler.max_polecats
	deferred, deferErr := r.shouldDefer()
	if deferErr != nil {
		return deferErr
	}

	// Batch mode detection: multiple beads with optional rig target
	// Pattern A (explicit rig):  gt sling gt-abc gt-def gt-ghi gastown
	// Pattern B (auto-resolve):  gt sling gt-abc gt-def gt-ghi
	// When len(args) > 2 and last arg is a rig, sling each bead to its own polecat.
	// When all args look like bead IDs, auto-resolve the rig from their prefix.
	if len(args) > 2 {
		lastArg := args[len(args)-1]
		if rigName, isRig := r.isRigName(lastArg); isRig {
			beadIDs := args[:len(args)-1]
			if deferred {
				// Reject container IDs in batch — they must be dispatched individually
				for _, id := range beadIDs {
					idType, typeErr := r.idType(id)
					if typeErr == nil && idType != "task" {
						return slingUsageErrorf("%s '%s' cannot be batch-scheduled with an explicit rig\nUse: gt sling %s (children auto-resolve rigs)", idType, id, id)
					}
				}
				return r.batchSchedule(r.opts, beadIDs, rigName, townRoot)
			}
			// Explicit rig: print tip about auto-resolve
			fmt.Fprintf(r.out, "  %s the rig can be auto-resolved from bead prefixes. "+
				"You can omit <%s>.\n",
				style.Dim.Render("Tip:"), rigName)
			return r.batchSling(r.opts, beadIDs, rigName, townBeadsDir)
		}
		// No explicit rig -- try auto-resolving from bead prefixes
		if allBeadIDs(args) {
			rigName, err := r.rigFromBeadIDs(args, filepath.Dir(townBeadsDir))
			if err != nil {
				return err
			}
			return r.batchSling(r.opts, args, rigName, townBeadsDir)
		}
	}

	// Deferred routing: formula-on-bead with rig target
	// gt sling mol-review --on gt-abc gastown  (when max_polecats > 0)
	if deferred && r.opts.on != "" && len(args) >= 2 {
		rigName, isRig := r.isRigName(args[len(args)-1])
		if isRig {
			formulaName := args[0]
			if r.opts.hookRawBead {
				formulaName = ""
			}
			beadID := r.opts.on
			return r.scheduleBead(beadID, rigName, ScheduleOptions{
				Formula:        formulaName,
				Args:           r.opts.argsText,
				Vars:           r.opts.vars,
				BaseBranch:     r.opts.baseBranch,
				ResumeBranch:   r.opts.resumeBranch,
				DryRun:         r.opts.dryRun,
				Force:          r.opts.force,
				NoMerge:        r.opts.noMerge,
				ReviewOnly:     r.opts.reviewOnly,
				Account:        r.opts.account,
				Agent:          r.opts.agent,
				HookRawBead:    r.opts.hookRawBead,
				Ralph:          r.opts.ralph,
				IgnoreBlockers: r.opts.ignoreBlockers,
			})
		}
	}

	// Deferred routing: formula-on-bead without explicit rig (auto-resolve from bead prefix)
	// gt sling mol-review --on gt-abc  (when max_polecats > 0, no explicit rig arg)
	if deferred && r.opts.on != "" {
		if len(args) >= 2 {
			// Non-rig last arg with --on in deferred mode — give clear error
			return slingUsageErrorf("'%s' is not a known rig\nUse: gt sling %s --on %s <rig>", args[len(args)-1], args[0], r.opts.on)
		}
		// Auto-resolve rig from bead prefix
		townRoot, twErr := r.townOrEnv()
		if twErr != nil {
			return twErr
		}
		rigName := r.rigForBead(townRoot, r.opts.on)
		if rigName == "" {
			return slingUsageErrorf("cannot resolve rig for bead %s\nSpecify explicitly: gt sling %s --on %s <rig>", r.opts.on, args[0], r.opts.on)
		}
		formulaName := args[0]
		if r.opts.hookRawBead {
			formulaName = ""
		}
		return r.scheduleBead(r.opts.on, rigName, ScheduleOptions{
			Formula:        formulaName,
			Args:           r.opts.argsText,
			Vars:           r.opts.vars,
			BaseBranch:     r.opts.baseBranch,
			ResumeBranch:   r.opts.resumeBranch,
			DryRun:         r.opts.dryRun,
			Force:          r.opts.force,
			NoMerge:        r.opts.noMerge,
			ReviewOnly:     r.opts.reviewOnly,
			Account:        r.opts.account,
			Agent:          r.opts.agent,
			HookRawBead:    r.opts.hookRawBead,
			Ralph:          r.opts.ralph,
			IgnoreBlockers: r.opts.ignoreBlockers,
		})
	}

	// Single bead + rig (2 args): deferred check before resolveTarget side-effects
	if deferred && len(args) == 2 {
		rigName, isRig := r.isRigName(args[1])
		if isRig {
			// Reject container IDs — they must be dispatched without a rig
			// (children auto-resolve their rigs)
			idType, err := r.idType(args[0])
			if err == nil && idType != "task" {
				return slingUsageErrorf("%s cannot be scheduled with an explicit rig\nUse: gt sling %s (children auto-resolve rigs)",
					idType, args[0])
			}
			if r.verifyBead(args[0]) != nil {
				formulaWorkDir := townRoot
				if rigBeadsDir, ok := r.rigBeadsDir(townRoot, rigName); ok {
					formulaWorkDir = filepath.Dir(rigBeadsDir)
				}
				if r.verifyFormula(args[0], formulaWorkDir, townRoot) == nil {
					// Standalone formula slinging (cook+wisp+attach) is not bead-based
					// dispatch and does not consume a scheduler slot — fall through to
					// runSlingFormula, which handles polecat spawning via resolveTarget.
					return r.slingFormula(ctx, args)
				}
			}
			beadID := args[0]
			formula := r.resolveFormula(r.opts.formula, r.opts.hookRawBead, townRoot, rigName)
			return r.scheduleBead(beadID, rigName, ScheduleOptions{
				Formula:        formula,
				Args:           r.opts.argsText,
				Vars:           r.opts.vars,
				BaseBranch:     r.opts.baseBranch,
				ResumeBranch:   r.opts.resumeBranch,
				DryRun:         r.opts.dryRun,
				Force:          r.opts.force,
				NoMerge:        r.opts.noMerge,
				ReviewOnly:     r.opts.reviewOnly,
				Account:        r.opts.account,
				Agent:          r.opts.agent,
				HookRawBead:    r.opts.hookRawBead,
				Ralph:          r.opts.ralph,
				IgnoreBlockers: r.opts.ignoreBlockers,
			})
		}
		// Non-rig target in deferred mode — reject to prevent bypassing capacity control
		return fmt.Errorf("deferred dispatch requires a rig target: gt sling %s <rig>\n'%s' is not a known rig", args[0], args[1])
	}

	// Epic auto-detection (1 arg, no rig): works for both deferred and direct
	if len(args) == 1 {
		idType, err := r.idType(args[0])
		if err == nil && idType != "task" {
			formula := r.resolveFormula(r.opts.formula, r.opts.hookRawBead, townRoot, "")

			switch idType {
			case "epic":
				if err := validateNoTaskOnlySchedulerFlags(cmd, "epic"); err != nil {
					return err
				}
				if deferred {
					return r.epicSchedule(args[0], epicScheduleOpts{
						Formula:     formula,
						HookRawBead: r.opts.hookRawBead,
						Force:       r.opts.force,
						DryRun:      r.opts.dryRun,
					})
				}
				return r.epicSling(args[0], epicScheduleOpts{
					Formula:     formula,
					HookRawBead: r.opts.hookRawBead,
					Force:       r.opts.force,
					DryRun:      r.opts.dryRun,
					NoBoot:      r.opts.noBoot,
				})
			}
		}
		// task bead with deferred + no rig: error — must specify a rig
		if deferred {
			return fmt.Errorf("deferred dispatch requires a rig target: gt sling %s <rig>", args[0])
		}
	}

	// 2-bead auto-resolve: gt sling gt-abc gt-def
	if len(args) == 2 && allBeadIDs(args) {
		if _, isRig := r.isRigName(args[1]); !isRig {
			rigName, err := r.rigFromBeadIDs(args, filepath.Dir(townBeadsDir))
			if err != nil {
				return err
			}
			return r.batchSling(r.opts, args, rigName, townBeadsDir)
		}
	}

	// Determine mode based on flags and argument types
	var beadID string
	var formulaName string
	attachedMoleculeID := ""

	if r.opts.on != "" {
		// Formula-on-bead mode: gt sling <formula> --on <bead>
		formulaName = args[0]
		beadID = r.opts.on
		// Verify both exist
		if err := r.verifyBead(beadID); err != nil {
			return err
		}
		if err := r.verifyFormula(formulaName, r.hookDir(townRoot, beadID, ""), townRoot); err != nil {
			return err
		}
	} else {
		// Could be bead mode or standalone formula mode
		firstArg := args[0]

		// Try as bead first
		if err := r.verifyBead(firstArg); err == nil {
			// It's a verified bead
			beadID = firstArg
		} else {
			// Not a verified bead - try as standalone formula
			if err := r.verifyFormula(firstArg, townRoot, townRoot); err == nil {
				// Standalone formula mode: gt sling <formula> [target]
				// Deferred dispatch is handled above for the 2-arg rig case (gh#3917).
				return r.slingFormula(ctx, args)
			}
			// Not a formula either - check if it looks like a bead ID (routing issue workaround).
			// Accept it and let the actual bd update fail later if the bead doesn't exist.
			// This fixes: gt sling bd-ka761 beads/crew/dave failing with 'not a valid bead or formula'
			if looksLikeBeadID(firstArg) {
				beadID = firstArg
			} else {
				// Neither bead nor formula
				return fmt.Errorf("'%s' is not a valid bead or formula", firstArg)
			}
		}
	}

	// A bare rig target is one dispatch, and the engine batch sling, the
	// scheduler and the spec dispatcher dispatch on owns it — handing it the
	// request here is what keeps a single sling from being a second
	// implementation of the same twelve steps (gt-hk555).
	//
	// It has to happen before the bead lock below: the engine takes that lock
	// itself, and it is not reentrant, so a sling that held it here would refuse
	// itself. The two answers the engine has no notion of stay in this layer, so
	// they run before the hand-off: --dry-run, which previews the inline path's
	// route, and the already-assigned answer, which a person at a prompt needs
	// in full.
	//
	var target, holderTarget string
	if len(args) > 1 {
		target = args[1]
		holderTarget = args[len(args)-1]
	}
	if rigName, isRig := r.isRigName(target); isRig && !r.opts.dryRun {
		return r.runRigTarget(ctx, rigName, beadID, formulaName, townRoot)
	}

	// Serialize assignment writes per bead to prevent concurrent sling races from
	// producing conflicting assignee/metadata updates.
	releaseSlingLock, err := r.lockBead(townRoot, beadID)
	if err != nil {
		return err
	}
	defer releaseSlingLock()

	// Check if bead is already assigned (guard against accidental re-sling).
	// This must happen before r.resolveTarget(), since rig targets can spawn/hook a new polecat as a side-effect.
	info, err := r.beadInfo(beadID)
	if err != nil {
		return fmt.Errorf("checking bead status: %w", err)
	}

	// Guard against slinging beads with flag-like titles (gt-e0kx5).
	// These are garbage beads created by flag-parsing bugs. Slinging them
	// causes dispatch loops where polecats bounce the work.
	if beads.IsFlagLikeTitle(info.Title) {
		return fmt.Errorf("refusing to sling bead %s: title %q looks like a CLI flag (garbage bead from flag-parsing bug)", beadID, info.Title)
	}

	// Guard against dispatching closed/tombstone beads (defense-in-depth).
	// Not bypassed by --force — if you need to re-dispatch, reopen the bead first.
	if info.Status == "closed" || info.Status == "tombstone" {
		return fmt.Errorf("bead %s is %s (work already completed)", beadID, info.Status)
	}

	// Guard against slinging deferred beads (gt-1326mw): a bead whose status is
	// deferred should not consume polecat slots.
	// Use --force to override when intentionally re-activating deferred work.
	if isDeferredBead(info) && !r.opts.force {
		return fmt.Errorf("refusing to sling deferred bead %s: %q\nDeferred work should not consume polecat slots. Use --force to override", beadID, info.Title)
	}

	// Guard against slinging a bead the human operator owns (gt-21pl0): one
	// labeled `operator`, or assigned to a person rather than to an agent
	// address. Dispatching one spends a polecat seat on work no agent can
	// finish, and silently reverses the operator's own assignment — a convoy
	// feeder re-slung gt-nj23.9 to a fresh polecat minutes after it had been
	// un-slung and assigned to the operator. The marker makes an
	// automatic dispatcher read this as a deferral rather than a failure.
	// The operator identities come from the town settings (operator.names); a
	// settings file that cannot be read refuses the sling, since taking a bead
	// the setting may reserve is what the guard exists to prevent (gt-ywuip).
	op, err := config.LoadOperatorConfig(townRoot)
	if err != nil {
		return fmt.Errorf("reading the operator identities from the town settings: %w", err)
	}
	if reason := dispatch.OperatorReservation(info.Labels, info.Assignee, op); reason != "" && !r.opts.force {
		return fmt.Errorf("%s %s is the operator's work (%s)\nAn agent does not take it. Use --force to sling it to one anyway",
			dispatch.SlingRefusalMarker, beadID, reason)
	}

	// Guard against re-slinging work submitted for landing (gt-v4ssj.2). Its
	// session ended on purpose in gt done and its assignee is dead by design,
	// which the auto-force below would read as abandoned work. The landing
	// worker owns it until it lands or is handed back; --force does not
	// override, because the automated redispatch paths pass --force. A human
	// who needs it back removes the label first.
	if slices.Contains(info.Labels, land.LabelReadyToLand) {
		return fmt.Errorf("%s %s is submitted for landing (%s); the landing worker owns it.\nRemove the label first to take it back",
			dispatch.SlingRefusalMarker, beadID, land.LabelReadyToLand)
	}

	originalStatus := info.Status
	originalAssignee := info.Assignee
	force := r.opts.force // local copy to avoid mutating package-level flag
	// A hand sling never takes a crew-held bead without --force in any status (gt-7eqkly).
	if !force && isCrewAddress(info.Assignee) {
		selfAgent := ""
		if holderTarget == "" || holderTarget == "." {
			if sa, _, _, err := r.resolveSelf(); err == nil {
				selfAgent = sa
			}
		}
		if !matchesSlingTarget(holderTarget, info.Assignee, selfAgent) {
			return fmt.Errorf("%s %s is held by %s\nAnother agent holds this bead. Use --force to sling it anyway", dispatch.SlingRefusalMarker, beadID, info.Assignee)
		}
	}
	if (info.Status == "pinned" || info.Status == "hooked" || info.Status == "in_progress") && !force {
		// Auto-force when hooked/in_progress agent's session is confirmed dead (gt-pqf9x, GH#1380).
		// This eliminates the #1 friction in re-slinging: stale hooks from
		// dead polecats blocking a re-sling without --force.
		// IMPORTANT: Stale-hook check must run BEFORE idempotency check so that
		// a dead polecat with a matching target triggers re-sling, not a no-op.
		if (info.Status == "hooked" || info.Status == "in_progress") && info.Assignee != "" && !isCrewAddress(info.Assignee) && r.agentDead(info.Assignee) {
			// The holder is gone — but that alone does not mean the work is.
			// A polecat killed mid-work (town halt, operator park, crashed
			// session) never runs `gt done`, so its branch stays on origin
			// while the bead still reads as re-slingable. Auto-forcing here
			// would spawn a second polecat from main on work that already
			// exists — the spawn storm behind gt-ibt8 (4 polecats) and
			// gt-da2x (3). Preserved work must be resumed or explicitly
			// discarded, never silently re-created.
			if r.opts.resumeBranch == "" {
				if err := r.survivingWorkGuard(townRoot, beadID, info.Assignee); err != nil {
					return err
				}
			}
			fmt.Fprintf(r.out, "%s Hooked agent %s has no active session, auto-forcing re-sling...\n",
				style.Warning.Render("⚠"), info.Assignee)
			force = true
		} else {
			// Agent is alive (or bead is pinned) — check idempotency before erroring.
			// Only resolve self-agent when needed (empty/dot target = self-sling).
			// For explicit targets, idempotency works regardless of cwd/env.
			selfAgent := ""
			skipIdempotency := false
			if holderTarget == "" || holderTarget == "." {
				sa, _, _, err := r.resolveSelf()
				if err != nil {
					// Can't determine self — skip idempotency for self-target,
					// fall through to the existing error path.
					skipIdempotency = true
				} else {
					selfAgent = sa
				}
			}
			if !skipIdempotency && matchesSlingTarget(holderTarget, info.Assignee, selfAgent) {
				if formulaName == "" {
					// Plain sling to same target: no-op.
					fmt.Fprintf(r.out, "%s Bead %s is already %s to %s, no-op\n",
						style.Dim.Render("○"), beadID, info.Status, info.Assignee)
					return nil
				}
				// Formula-on-bead with matching target: fall through so
				// formula instantiation (cook/wisp/bond) runs. The bead
				// stays hooked/pinned to the same agent — only the formula
				// work is new. We don't set force=true to avoid triggering
				// the unhook/reassign path at the force-handler below.
			} else {
				assignee := info.Assignee
				if assignee == "" {
					assignee = "(unknown)"
				}
				return fmt.Errorf("bead %s is already %s to %s\nUse --force to re-sling", beadID, info.Status, assignee)
			}
		}
	}

	// Content duplicate check (gt-mcq): refuse a bead whose named tests and
	// files already appear on open or recently-closed work in this rig. Placed
	// after the already-hooked guard so an idempotent re-sling of the same bead
	// is not reported as a duplicate of itself, and before resolveTarget so a
	// refusal costs no side effects. --force is the documented override, and a
	// dry run reports the overlap without refusing.
	var dupCandidate *duplicateCandidate
	if !force {
		var matches []duplicateMatch
		var checkErr error
		dupCandidate, matches, checkErr = r.checkDuplicates(townRoot, beadID, info)
		if checkErr != nil {
			fmt.Fprintf(r.out, "%s %v\n", style.Dim.Render("Warning:"), checkErr)
		}
		// A nil candidate is the check declining to run — a bead naming no
		// tests or files — and it comes back with no matches, so the ID-only
		// stand-in is never ranked against anything: it only names the bead.
		candidate := duplicateCandidate{ID: beadID}
		if dupCandidate != nil {
			candidate = *dupCandidate
		}
		decision := decideSlingDuplicates(candidate, matches)
		switch {
		case decision.Blocked && !r.opts.dryRun:
			return decision.Err()
		case decision.Blocked:
			fmt.Fprintf(r.out, "%s Dry run: this sling would be refused.\n", style.Dim.Render("○"))
			_, _ = fmt.Fprint(r.out, decision.Message)
		case decision.Message != "":
			_, _ = fmt.Fprint(r.out, decision.Message)
		}
	}

	// Blocked-work admission (gt-e3hl2): a bead whose blocking edges are still
	// open is one bd's ready board never offered, so a dispatch of it spends a
	// seat on work something else must finish first. The check sits beside the
	// duplicate guard and ahead of resolveTarget — this path's first side
	// effect, since a rig target spawns a polecat, which pushes a branch,
	// checks the image and creates a sandbox — and --force does not open it:
	// the automated redispatch paths pass --force for the guards they need. A
	// dry run reports the refusal without taking it, and --ignore-blockers
	// dispatches and leaves the comment naming the actor and the blockers.
	blockers := sling.Admit(info.Dependencies)
	if len(blockers) > 0 {
		refusal := sling.Refusal(beadID, blockers)
		switch {
		case r.opts.dryRun && !r.opts.ignoreBlockers:
			// A dry run reports the refusal and stops there: everything below is
			// the dispatch this refusal is the answer to.
			fmt.Fprintf(r.out, "%s Dry run: this sling would be refused.\n", style.Dim.Render("○"))
			fmt.Fprintln(r.out, refusal)
			return nil
		case r.opts.ignoreBlockers && !r.opts.dryRun:
			// The comment is the record the override is granted on, and a dry
			// run grants nothing, so it writes none.
			if err := r.recordBlockerOverride(townRoot, beadID, r.actor(), blockers); err != nil {
				return err
			}
		case !r.opts.ignoreBlockers:
			return errors.New(refusal)
		}
	}

	// The bead is sized before anything below spawns or hooks it (gt-t9kwfu).
	if err := r.slingEstimateFirst(ctx, townRoot, beadID, info.Labels); err != nil {
		return err
	}

	// What is left is a non-rig target: crew, witness, refinery, a named
	// polecat, or the caller itself (gt-hk555 moved the rig targets to the
	// engine above). These the engine does not cover, so the dispatch is
	// inline from here.
	resolved, err := r.resolveTarget(target, r.resolveTargetOptions(beadID, townRoot, force))
	if err != nil {
		return err
	}
	targetAgent := resolved.Agent
	targetPane := resolved.Pane
	hookWorkDir := resolved.WorkDir
	hookSetAtomically := resolved.HookSetAtomically
	newPolecatInfo := resolved.NewPolecatInfo
	// Hand the spawn to run's boundary: from here every exit drops the seat it
	// reserved, including the ones that never reach the rollback guard below.
	seatSpawn = newPolecatInfo
	isSelfSling := resolved.IsSelfSling
	if newPolecatInfo != nil {
		newPolecatInfo.originalHold = &beadHold{Status: originalStatus, Assignee: originalAssignee}
	}

	// Rollback guard (gt-7evi4). resolveTarget may have spawned or reused a
	// polecat; from here every exit that does not reach the commit point below
	// rolls it back exactly once. Early returns set rollbackReason at most.
	//
	// rollbackBeadID stays "" until this sling first writes to the bead, so a
	// failure before that never burns molecules or releases a hook this sling
	// did not create. It does not cover the hook itself: a sling onto a seat
	// that already existed has no spawn to give it back (gt-moxlb).
	slingCommitted := false
	rollbackBeadID := ""
	rollbackReason := ""
	// hookMayHaveLanded is set once the hook step does not promise the bead is
	// untouched: it succeeded, or it failed after a write reached bd. From then
	// on only the guarded hand-back may restore the bead; the unhook restore
	// would re-take one another sling has unhooked (gt-moxlb).
	hookMayHaveLanded := false
	// unhooked is set once a force re-sling has set the bead open and
	// unassigned, so the rollback below can give the holder's status and
	// assignee back instead of leaving the bead open while the old holder
	// still runs it, free for the dispatcher to hand to a second polecat. The
	// spawn rollback does not cover that case: it returns work only to a
	// polecat that still holds it, and the unhook below is what stops the new
	// polecat from holding it (gt-ct2ob). restoreHold is guarded, so a bead
	// another actor has since hooked stays with that actor; it runs only while
	// this sling's hook write may not have landed (see hookMayHaveLanded).
	unhooked := false
	// restoreDeclined is set when the guarded restore of the bead (the
	// hand-back, or the unhook restore) left it alone because another actor
	// holds it or it is submitted for landing. The raw-field and pinned
	// restores write without a guard, so they must not run over a bead this
	// sling no longer holds (gt-moxlb, gt-idly3).
	restoreDeclined := false
	restoreReassigned := func() {
		// The hook this sling wrote is a claim of its own. A sling that spawned
		// a polecat gives the bead back with the spawn (rollbackArtifacts); one
		// that hooked onto a seat that already existed hands it back here,
		// guarded on the bead still being held by the target in the status it
		// read. Once the hook may have landed that is the only restore, so a
		// bead it declines is left alone rather than re-taken by the unhook
		// restore below (gt-moxlb).
		handBackTried := newPolecatInfo == nil && rollbackBeadID != "" && hookMayHaveLanded
		if handBackTried {
			restoreDeclined = !r.handBack(townRoot, beadID, hookWorkDir, targetAgent, beadHold{Status: originalStatus, Assignee: originalAssignee})
		} else if unhooked {
			restoreDeclined = !r.restoreHold(townRoot, beadID, beadHold{Status: originalStatus, Assignee: originalAssignee})
		}
		unhooked = false
	}
	rollbackSpawnedPolecat := func(reason string) {
		if newPolecatInfo != nil {
			fmt.Fprintf(r.out, "%s %s, rolling back spawned polecat %s...\n", style.Warning.Render("⚠"), reason, newPolecatInfo.PolecatName)
			r.rollbackArtifacts(newPolecatInfo, r.townRoot, rollbackBeadID, hookWorkDir)
		}
		// The bead goes back to the holder this sling took it from (gt-u0zq0).
		restoreReassigned()
		if rollbackBeadID == "" {
			return // this sling has not written to the bead: nothing to restore
		}
		if restoreDeclined {
			return
		}
		r.restoreRawFields(beadID, townRoot, hookWorkDir, info)
		// Under --force, rollback's unhook can clear a pinned bead's original state.
		if force && originalStatus == "pinned" {
			r.restorePinned(townRoot, beadID, originalAssignee)
		}
	}
	defer func() {
		if slingCommitted || r.opts.dryRun {
			return
		}
		// A failure the classifier names — a bond or hook lock that never freed,
		// a contended store, an image drift, a seat already running — is the
		// town's load, not a death of the bead, and the dispatcher defers it
		// instead of failing it (gt-8d38p, gt-wsf3ht). The count this spawn
		// recorded goes back with the deferral, so a town that queues slings
		// past the bound does not spend the bead's respawn budget on its own
		// queue.
		newPolecatInfo.giveBackClassifiedRespawn(retErr)
		reason := rollbackReason
		if reason == "" {
			reason = "Sling did not complete"
			if retErr != nil {
				reason = fmt.Sprintf("Sling failed (%v)", retErr)
			}
		}
		rollbackSpawnedPolecat(reason)
	}()

	var admission *polecatAdmissionHandle
	if !r.opts.dryRun && !hookSetAtomically && strings.Contains(targetAgent, "/polecats/") {
		parts := strings.Split(targetAgent, "/")
		if len(parts) >= 3 {
			var snapshot polecatCapacitySnapshot
			admission, snapshot, err = r.admitPolecat(townRoot, parts[0], beadID, "direct-target")
			if err != nil {
				return err
			}
			defer admission.Release()
			if snapshot.Max > 0 {
				fmt.Fprintf(r.out, "%s Polecat capacity reserved (%d free of %d)\n", style.Dim.Render("○"), snapshot.Free, snapshot.Max)
			}
		}
	}
	// Inject base_branch var for formula instantiation (non-main only; formula default handles main)
	if newPolecatInfo != nil && newPolecatInfo.BaseBranch != "" && newPolecatInfo.BaseBranch != "main" {
		r.opts.vars = append(r.opts.vars, fmt.Sprintf("base_branch=%s", newPolecatInfo.BaseBranch))
	}
	// Inject resume_branch var when the polecat was attached to an existing branch
	// (gh#3602: gt sling --branch / --pr). Lets formulas tell the polecat it is
	// resuming an existing PR instead of creating a fresh branch.
	if r.opts.resumeBranch != "" {
		r.opts.vars = append(r.opts.vars, fmt.Sprintf("resume_branch=%s", r.opts.resumeBranch))
	}

	// Cross-rig guard: prevent slinging beads to polecats in the wrong rig (gt-myecw).
	// Polecats work in their rig's worktree and cannot fix code owned by another rig.
	// Skip for self-sling (user knows what they're doing) and --force overrides.
	if strings.Contains(targetAgent, "/polecats/") && !force && !isSelfSling {
		if err := r.crossRigGuard(beadID, targetAgent, townRoot); err != nil {
			rollbackReason = "Cross-rig guard failed"
			return err
		}
	}

	// Display what we're doing
	if formulaName != "" {
		fmt.Fprintf(r.out, "%s Slinging formula %s on %s to %s...\n", style.Bold.Render("🎯"), formulaName, beadID, targetAgent)
	} else {
		fmt.Fprintf(r.out, "%s Slinging %s to %s...\n", style.Bold.Render("🎯"), beadID, targetAgent)
	}

	// Handle --force when bead is already hooked/in_progress: send shutdown to old polecat and unhook (GH#1380)
	if (info.Status == "hooked" || info.Status == "in_progress") && force && info.Assignee != "" {
		fmt.Fprintf(r.out, "%s Bead already hooked to %s, forcing reassignment...\n", style.Warning.Render("⚠"), info.Assignee)
		if r.opts.dryRun {
			fmt.Fprintf(r.out, "Would unhook %s from previous assignee\n", beadID)
		} else {
			// Unhook the bead from the old owner, guarded on the holder and status read.
			if err := r.unhook(townRoot, beadID, info.Assignee, info.Status); err != nil {
				if errors.Is(err, beads.ErrGuardNotHeld) {
					return fmt.Errorf("bead %s changed since it was read; not unhooking it: %w", beadID, err)
				}
				fmt.Fprintf(r.out, "%s Could not unhook bead from old owner: %v\n", style.Dim.Render("Warning:"), err)
			} else {
				unhooked = true
			}
		}
	}

	// Issue #288: Auto-apply mol-polecat-work when slinging bare bead to polecat.
	// This ensures polecats get structured work guidance through formula-on-bead.
	// Use --hook-raw-bead to bypass for expert/debugging scenarios.
	if formulaName == "" && !r.opts.hookRawBead && strings.Contains(targetAgent, "/polecats/") {
		targetRig := ""
		if parts := strings.SplitN(targetAgent, "/", 2); len(parts) >= 1 {
			targetRig = parts[0]
		}
		formulaName = r.resolveFormula(r.opts.formula, false, townRoot, targetRig)
		if r.opts.formula != "" {
			fmt.Fprintf(r.out, "  Applying %s for polecat work...\n", formulaName)
		} else {
			fmt.Fprintf(r.out, "  Auto-applying %s for polecat work...\n", formulaName)
		}
	}

	// Guard: ensure only one molecule is attached to a work bead.
	// Checks both dependency bonds (ground truth) and description metadata.
	// When re-slinging with --force, burn ALL existing molecules before creating a new one.
	// Without this, each sling creates a new wisp bonded to the bead, leaving orphaned molecules.
	// NOTE: Uses local `force` (not `r.opts.force`) to respect auto-force paths (dead agent detection).
	if formulaName != "" {
		existingMolecules, err := r.collectMolecules(info, beadID, townRoot)
		if err != nil {
			return fmt.Errorf("checking existing molecule bonds: %w", err)
		}
		if len(existingMolecules) > 0 {
			stale := force || r.orphanMolecule(info)
			if r.opts.dryRun && stale {
				fmt.Fprintf(r.out, "  Would burn %d stale molecule(s): %s\n",
					len(existingMolecules), strings.Join(existingMolecules, ", "))
			} else if stale {
				fmt.Fprintf(r.out, "  %s Burning %d stale molecule(s) from previous assignment: %s\n",
					style.Warning.Render("⚠"), len(existingMolecules), strings.Join(existingMolecules, ", "))
				if err := r.burnMolecules(existingMolecules, beadID, townRoot); err != nil {
					return fmt.Errorf("burning stale molecules: %w", err)
				}
			} else {
				return fmt.Errorf("bead %s already has %d attached molecule(s): %s\nUse --force to replace, or --hook-raw-bead to skip formula",
					beadID, len(existingMolecules), strings.Join(existingMolecules, ", "))
			}
		}
	}

	if r.opts.dryRun {
		if formulaName != "" {
			fmt.Fprintf(r.out, "Would instantiate formula %s:\n", formulaName)
			fmt.Fprintf(r.out, "  1. bd cook %s\n", formulaName)
			fmt.Fprintf(r.out, "  2. %s\n", dryRunBondLine(townRoot, formulaName, beadID, info.Title, nil))
			fmt.Fprintf(r.out, "  3. bd update %s --status=hooked --assignee=%s\n", beadID, targetAgent)
		} else {
			fmt.Fprintf(r.out, "Would run: bd update %s --status=hooked --assignee=%s\n", beadID, targetAgent)
		}
		if originalAssignee != "" && originalAssignee != targetAgent {
			fmt.Fprintf(r.out, "Would record reassignment on %s: %s -> %s\n", beadID, originalAssignee, targetAgent)
		}
		if r.opts.subject != "" {
			fmt.Fprintf(r.out, "  subject (in nudge): %s\n", r.opts.subject)
		}
		if r.opts.message != "" {
			fmt.Fprintf(r.out, "  context: %s\n", r.opts.message)
		}
		if r.opts.argsText != "" {
			fmt.Fprintf(r.out, "  args (in nudge): %s\n", r.opts.argsText)
		}
		fmt.Fprintf(r.out, "Would inject start prompt to pane: %s\n", targetPane)
		return nil
	}

	// From here on this sling writes to the bead (formula bond, raw metadata,
	// hook), so a rollback must clean the bead as well as the polecat.
	rollbackBeadID = beadID

	// Formula-on-bead mode: instantiate formula and bond to original bead
	formulaVarsForAttachment := strings.Join(r.opts.vars, "\n")
	varsForAttachment := append([]string(nil), r.opts.vars...)
	if formulaName != "" {
		fmt.Fprintf(r.out, "  Instantiating formula %s...\n", formulaName)

		// Auto-inject rig command vars as defaults (user --var flags override)
		if parts := strings.SplitN(targetAgent, "/", 2); len(parts) >= 1 && parts[0] != "" {
			rigCmdVars := r.rigCommandVars(townRoot, parts[0])
			r.opts.vars = append(rigCmdVars, r.opts.vars...)
			varsForAttachment = append([]string(nil), r.opts.vars...)
			formulaVarsForAttachment = strings.Join(r.opts.vars, "\n")
		}

		result, err := r.instantiateFormula(ctx, formulaName, beadID, info.Title, hookWorkDir, townRoot, r.opts.vars)
		if err != nil {
			// The guard rolls back the partial artifacts: a wisp creation
			// failure (e.g., missing required vars) must not orphan a polecat.
			rollbackReason = "Formula instantiation failed"
			return fmt.Errorf("instantiating formula %s: %w", formulaName, err)
		}

		// A tracker rig pours no wisp (gt-v8ah0d), so there is nothing to report.
		if result.WispRootID != "" {
			fmt.Fprintf(r.out, "%s Formula wisp created: %s\n", style.Bold.Render("✓"), result.WispRootID)
			fmt.Fprintf(r.out, "%s Formula bonded to %s\n", style.Bold.Render("✓"), beadID)
		}

		// Record attached molecule - will be stored in BASE bead (not wisp).
		// The base bead is hooked, and its attached_molecule points to the wisp.
		// This enables:
		// - gt hook/gt prime: read base bead, follow attached_molecule to show wisp steps
		// - gt done: close attached_molecule (wisp) first, then close base bead
		// - Compound resolution: base bead -> attached_molecule -> wisp
		attachedMoleculeID = result.WispRootID
		r.steps.Step("formula")
		if len(result.FormulaVars) > 0 {
			varsForAttachment = append([]string(nil), result.FormulaVars...)
			formulaVarsForAttachment = strings.Join(result.FormulaVars, "\n")
		}

		// NOTE: We intentionally keep beadID as the ORIGINAL base bead, not the wisp.
		// The base bead is hooked so that:
		// 1. gt done closes both the base bead AND the attached molecule (wisp)
		// 2. The base bead's attached_molecule field points to the wisp for compound resolution
		// Previously, this line incorrectly set beadID = wispRootID, causing:
		// - Wisp hooked instead of base bead
		// - attached_molecule stored as self-reference in wisp (meaningless)
		// - Base bead left orphaned after gt done
	}

	actor := r.actor()
	mode := ""
	if r.opts.ralph {
		mode = "ralph"
	}
	fieldUpdates := buildSlingFieldUpdates(
		actor,
		r.opts.argsText,
		varsForAttachment,
		attachedMoleculeID,
		formulaName,
		r.opts.noMerge,
		r.opts.reviewOnly,
		mode,
		formulaVarsForAttachment,
	)

	// Hook the bead with retry and verification.
	// See: https://github.com/steveyegge/gastown/issues/148
	//
	// Acquire a per-assignee lock before writing hook_bead to serialize concurrent slings
	// targeting the same polecat. Without this, multiple concurrent slings race on the
	// same assignee's row in Dolt, causing silent rollbacks (issue #3114).
	assigneeUnlock, assigneeLockErr := r.lockAssignee(townRoot, targetAgent)
	if assigneeLockErr != nil {
		return fmt.Errorf("serializing hook write for %s: %w", targetAgent, assigneeLockErr)
	}
	defer assigneeUnlock()
	// The fields ride on the hook write, one bd update and one Dolt commit,
	// unless raw metadata was stored ahead of it (then they are already there).
	hookFields := &fieldUpdates
	if attachedMoleculeID == "" && (r.opts.noMerge || r.opts.reviewOnly) {
		hookFields = nil
		if err := r.storeFields(townRoot, beadID, fieldUpdates); err != nil {
			rollbackReason = rawSlingMetadataRollbackReason
			return fmt.Errorf("storing raw sling metadata before hook: %w", err)
		}
	}
	hookDir := r.hookDir(townRoot, beadID, hookWorkDir)
	// The hook write below replaces the assignee. Record the outgoing value
	// first: assignee keeps only the last writer, so afterwards the previous
	// polecat's branch is unreachable from the bead (gt-zd7c).
	r.recordReassignment(townRoot, beadID, originalAssignee, targetAgent, r.requester())
	// Guard the hook write on the holder this sling read at its start, or on
	// the empty holder a successful unhook left behind, so a claim written
	// while the formula or seat was built is never replaced.
	expectAssignee := originalAssignee
	if unhooked {
		expectAssignee = ""
	}
	if err := r.hook(beadID, targetAgent, hookDir, "", hookFields, &expectAssignee); err != nil {
		rollbackReason = "Hook failed"
		hookMayHaveLanded = hookWriteLanded(err)
		return err
	}
	hookMayHaveLanded = true
	r.steps.Step("hook")
	r.clearOrphanLabels(townRoot, beadID, hookWorkDir)

	fmt.Fprintf(r.out, "%s Work attached to hook (status=hooked)\n", style.Bold.Render("✓"))

	// Log sling event to activity feed
	_ = r.logFeed(events.TypeSling, actor, events.SlingPayload(beadID, targetAgent))

	// All attachment fields (dispatcher, args, no_merge, attached_molecule)
	// were stored in one read-modify-write with the hook, so sequential
	// independent updates cannot overwrite each other.
	if r.opts.argsText != "" {
		fmt.Fprintf(r.out, "%s Args stored in bead (durable)\n", style.Bold.Render("✓"))
	}
	if r.opts.noMerge {
		fmt.Fprintf(r.out, "%s No-merge mode enabled (work stays on feature branch)\n", style.Bold.Render("✓"))
	}
	if r.opts.reviewOnly {
		fmt.Fprintf(r.out, "%s Review-only mode: assignee must evaluate and report back, NOT merge/commit/push\n", style.Bold.Render("⚠"))
	}
	// Start polecat session now that attached_molecule is set.
	// This ensures polecat sees the molecule when gt prime runs on session start.
	freshlySpawned := newPolecatInfo != nil
	if freshlySpawned {
		pane, err := r.startSession(newPolecatInfo)
		if err != nil {
			// The guard rolls back the zombie artifacts (worktree, hooked bead).
			// Without rollback, next sling attempt fails with "bead already hooked" (gt-jn40ft).
			rollbackReason = "Session failed"
			return fmt.Errorf("starting polecat session: %w", err)
		}
		targetPane = pane
		r.steps.Step("session")
	}

	// Commit point (gt-7evi4): the work is hooked and any polecat this sling
	// spawned is running it. Nothing after this is rolled back.
	slingCommitted = true

	// Later dispatches in this process should see the bead in the pool even
	// though their snapshot predates its hook. The note is written here, past
	// the point where the sling can still be unwound: made beside the hook
	// write, it would outlive a rollback and leave the bead reading as hooked
	// work the tick had already given back (gt-fvak3).
	r.noteDispatched(townRoot, dupCandidate)

	// Try to inject the "start now" prompt (graceful if no tmux)
	// Skip for freshly spawned polecats - SessionManager.Start() already sent StartupNudge.
	// Skip for self-sling - agent is currently processing the sling command and will see
	// the hooked work on next turn. Nudging would inject text while agent is busy.
	if freshlySpawned {
		// Fresh polecat already got StartupNudge from SessionManager.Start()
	} else if isSelfSling {
		// Self-sling: agent already knows about the work (just slung it)
		fmt.Fprintf(r.out, "%s Self-sling: work hooked, will process on next turn\n", style.Dim.Render("○"))
	} else if targetPane == "" {
		fmt.Fprintf(r.out, "%s No pane to nudge (agent will discover work via gt prime)\n", style.Dim.Render("○"))
	} else {
		// Ensure agent is ready before nudging (prevents race condition where
		// message arrives before Claude has fully started - see issue #115)
		sessionName := r.sessionFromPane(targetPane)
		if sessionName != "" {
			if err := r.ensureAgentReady(sessionName); err != nil {
				// Non-fatal: warn and continue, agent will discover work via gt prime
				fmt.Fprintf(r.out, "%s Could not verify agent ready: %v\n", style.Dim.Render("○"), err)
			}
		}

		if err := r.injectStartPrompt(targetPane, beadID, r.opts.subject, r.opts.argsText); err != nil {
			// Graceful fallback for no-tmux mode
			fmt.Fprintf(r.out, "%s Could not nudge (no tmux?): %v\n", style.Dim.Render("○"), err)
			fmt.Fprintf(r.out, "  Agent will discover work via gt prime / bd show\n")
		} else {
			fmt.Fprintf(r.out, "%s Start prompt sent\n", style.Bold.Render("▶"))
		}
	}

	return nil
}

// runRigTarget dispatches `gt sling <bead> <rig>` on the engine in
// internal/sling — the one path batch sling, the scheduler and the spec
// dispatcher dispatch on (gt-hk555) — and boots the rig's agents the way
// the engine's callers must once the dispatch lands.
func (r *slingRun) runRigTarget(ctx context.Context, rigName, beadID, formulaName, townRoot string) error {
	// The bead is read once for the whole dispatch: the held check and the
	// estimate below answer from the same copy (gt-8oi0dz).
	info, err := r.beadInfo(beadID)
	if err != nil {
		return fmt.Errorf("checking bead status: %w", err)
	}
	if held, err := r.rigTargetHeld(rigName, beadID, formulaName, info); err != nil || held {
		return err
	}
	// The guard the engine documents as its caller's: it checks the bead's
	// prefix against the target rig before the engine burns a seat on it
	// (gt-myecw). --force has always carried a bead across rigs, so it skips.
	if !r.opts.force {
		if err := r.crossRigGuard(beadID, rigName+"/polecats/_", townRoot); err != nil {
			return err
		}
	}
	// The bead is sized before the engine hooks it, so no hand sling starts work
	// that has no estimate (gt-t9kwfu). A refusal here spends no seat.
	if err := r.slingEstimateFirst(ctx, townRoot, beadID, info.Labels); err != nil {
		return err
	}
	if formulaName == "" {
		// A bare bead keeps the rig's default formula, which the engine takes
		// from its caller rather than resolving itself.
		formulaName = r.resolveFormula(r.opts.formula, r.opts.hookRawBead, townRoot, rigName)
	}
	mode := ""
	if r.opts.ralph {
		mode = "ralph"
	}
	// executeSling itself gives back the respawn of a bond that never got the
	// town lock, for every caller of the engine (gt-8d38p). run's own deferred
	// rollback makes the matching give-back for inline targets, which never
	// reach the engine.
	if _, err := r.executeSling(r.rigTargetParams(rigName, beadID, formulaName, townRoot, mode)); err != nil {
		return err
	}
	if !r.opts.noBoot {
		r.wakeRig(rigName)
	}
	return nil
}

// resolveTargetOptions is what `gt sling` asks target resolution for: this
// run's flags, the bead, and whether the sling is a hand dispatch — a
// deliberate one clears the spawned bead's respawn count where an automated one
// is held to it (slingDeliberate, gt-jogkx). force is the run's copy, which
// the dead-holder check above may have raised.
func (r *slingRun) resolveTargetOptions(beadID, townRoot string, force bool) ResolveTargetOptions {
	return ResolveTargetOptions{
		DryRun:       r.opts.dryRun,
		Force:        force,
		Create:       r.opts.create,
		Account:      r.opts.account,
		Agent:        r.opts.agent,
		NoBoot:       r.opts.noBoot,
		HookBead:     beadID,
		BeadID:       beadID,
		TownRoot:     townRoot,
		BaseBranch:   r.opts.baseBranch,
		ResumeBranch: r.opts.resumeBranch,
		Deliberate:   handDispatch(r.identity, r.daemon, r.stdoutIsTTY),
	}
}

// rigTargetParams is the engine request `gt sling <bead> <rig>` makes: this
// run's flags, the actor the dispatch is recorded under, and whether the sling
// is a hand dispatch — a deliberate one clears the bead's respawn count where
// an automated one is held to it (slingDeliberate, gt-jogkx).
func (r *slingRun) rigTargetParams(rigName, beadID, formulaName, townRoot, mode string) SlingParams {
	return SlingParams{
		BeadID:      beadID,
		FormulaName: formulaName,
		RigName:     rigName,

		Args:                 r.opts.argsText,
		Vars:                 append([]string(nil), r.opts.vars...),
		BaseBranch:           r.opts.baseBranch,
		ResumeBranch:         r.opts.resumeBranch,
		Account:              r.opts.account,
		Agent:                r.opts.agent,
		NoMerge:              r.opts.noMerge,
		Force:                r.opts.force,
		IgnoreBlockers:       r.opts.ignoreBlockers,
		BlockerOverrideActor: r.actor(),
		HookRawBead:          r.opts.hookRawBead,
		NoBoot:               r.opts.noBoot,
		Mode:                 mode,
		ReviewOnly:           r.opts.reviewOnly,

		// One bead at a prompt: a formula that will not instantiate is this
		// sling's failure and takes its spawn down with it, where the batch path
		// hooks the raw bead and goes on to the next one.
		FormulaFailFatal: true,
		CallerContext:    r.requester(),
		TownRoot:         townRoot,
		Deliberate:       handDispatch(r.identity, r.daemon, r.stdoutIsTTY),
	}
}

// rigTargetHeld answers a bead that is already assigned, before the engine is
// asked to dispatch it. The engine's refusal is written for a programmatic
// caller that only needs to know the dispatch is off; a person at a prompt
// asking for the same work twice needs either silence or the holder's name, so
// the no-op and the reassignment detail are the cobra layer's (gt-hk555).
//
// A dead holder is not held: the dispatch below auto-forces past it, and the
// engine asks the surviving-work guard before it does.
func (r *slingRun) rigTargetHeld(rigName, beadID, formulaName string, info *beadInfo) (bool, error) {
	if r.opts.force || formulaName != "" {
		return false, nil
	}
	switch info.Status {
	case "pinned", "hooked", "in_progress":
	default:
		return false, nil
	}
	if (info.Status == "hooked" || info.Status == "in_progress") && info.Assignee != "" && r.agentDead(info.Assignee) {
		return false, nil
	}
	if matchesSlingTarget(rigName, info.Assignee, "") {
		fmt.Fprintf(r.out, "%s Bead %s is already %s to %s, no-op\n",
			style.Dim.Render("○"), beadID, info.Status, info.Assignee)
		return true, nil
	}
	assignee := info.Assignee
	if assignee == "" {
		assignee = "(unknown)"
	}
	return false, fmt.Errorf("bead %s is already %s to %s\nUse --force to re-sling", beadID, info.Status, assignee)
}

// checkCrossRigGuard validates that a bead's prefix matches the target rig.
// Polecats work in their rig's worktree and cannot fix code owned by another rig.
// Returns an error if the bead belongs to a different rig than the target polecat.
//
// When the prefix maps to town root, the guard warns rather than errors: this
// ambiguous case arises when a crew member's redirect chain is broken and their
// rig's .beads dir shares the town-level database and prefix (gt-gbu). Blocking
// here would silently swallow all polecat work for the affected rig.
//
// Truly unknown prefixes (not in routes.jsonl at all) are still hard-rejected.
func checkCrossRigGuard(beadID, targetAgent, townRoot string) error {
	beadPrefix := beads.ExtractPrefix(beadID)
	if beadPrefix == "" {
		return nil // Can't determine prefix, skip check
	}

	// Extract target rig from agent path (e.g., "gastown/polecats/Toast" → "gastown")
	targetRig := strings.SplitN(targetAgent, "/", 2)[0]
	if targetRig == "" {
		return nil
	}

	beadRig := beads.GetRigNameForPrefix(townRoot, beadPrefix)

	if beadRig != targetRig {
		if beadRig == "" {
			// GetRigNameForPrefix returns "" for two distinct cases:
			//   (a) prefix is in routes.jsonl with path="." (known town-root prefix)
			//   (b) prefix is not in routes.jsonl at all (unknown prefix)
			// GetRigPathForPrefix distinguishes them: it returns townRoot for (a),
			// empty string for (b).
			if beads.GetRigPathForPrefix(townRoot, beadPrefix) == "" {
				// Unknown prefix — no route exists, can't resolve rig.
				return fmt.Errorf("bead %s (prefix %q) is not in rig %q — prefix not in routes\n"+
					"Create the task from the rig directory: gt bead create --rig=%s --title=...\n"+
					"Use --force to override", beadID, strings.TrimSuffix(beadPrefix, "-"), targetRig, targetRig)
			}
			// Known town-root prefix — warn but allow. A crew member may have a
			// broken redirect chain causing rig beads to land in the town DB with
			// the town prefix. Blocking here silently drops all their polecat work
			// (gt-gbu). The polecat will surface any true mismatch on execution.
			fmt.Printf("  %s Bead %s has prefix %q (town root) but target is rig %q — "+
				"proceeding (broken redirect chain? see gt-gbu)\n",
				style.Warning.Render("⚠"), beadID, strings.TrimSuffix(beadPrefix, "-"), targetRig)
			return nil
		}
		return fmt.Errorf("cross-rig mismatch: bead %s (prefix %q) belongs to rig %q, but target is rig %q\n"+
			"Create the task from the target rig: gt bead create --rig=%s --title=...\n"+
			"Use --force to override", beadID, strings.TrimSuffix(beadPrefix, "-"), beadRig, targetRig, targetRig)
	}

	return nil
}

// rawSlingMetadataRollbackReason is the engine's, so the inline rollback guard
// and the engine's describe the same failure the same way.
const rawSlingMetadataRollbackReason = sling.RawMetadataRollbackReason

// rollbackSlingArtifactsFn is a seam for tests. Production uses rollbackSlingArtifacts.
var rollbackSlingArtifactsFn = rollbackSlingArtifacts

// Rollback seams allow tests to assert molecule-cleanup behavior without
// depending on full beads storage side effects.
var getBeadInfoForRollback = getBeadInfo
var collectExistingMoleculesForRollback = collectExistingMolecules
var burnExistingMoleculesForRollback = burnExistingMolecules

func rawWorkflowFieldValues(info *beadInfo) (noMerge, reviewOnly bool, attachedAt string) {
	if info == nil {
		return false, false, ""
	}
	issue := &beads.Issue{Description: info.Description}
	fields := beads.ParseAttachmentFields(issue)
	if fields == nil {
		return false, false, ""
	}
	return fields.NoMerge, fields.ReviewOnly, fields.AttachedAt
}

func restoreRollbackRawWorkflowFields(stores slingStores, beadID, townRoot, hookWorkDir string, info, originalInfo *beadInfo) (bool, error) {
	return stores.restoreRawWorkflowFields(beadID, townRoot, hookWorkDir, info, originalInfo)
}

// restoreRawWorkflowFields is restoreRollbackRawWorkflowFields in s.
func (s slingStores) restoreRawWorkflowFields(beadID, townRoot, hookWorkDir string, info, originalInfo *beadInfo) (bool, error) {
	if info == nil {
		return false, nil
	}
	originalNoMerge, originalReviewOnly, originalAttachedAt := rawWorkflowFieldValues(originalInfo)
	issue := &beads.Issue{Description: info.Description}
	fields := beads.ParseAttachmentFields(issue)
	if fields == nil {
		if !originalNoMerge && !originalReviewOnly {
			return false, nil
		}
		fields = &beads.AttachmentFields{}
	}
	if fields.NoMerge == originalNoMerge && fields.ReviewOnly == originalReviewOnly && fields.AttachedAt == originalAttachedAt {
		return false, nil
	}
	fields.NoMerge = originalNoMerge
	fields.ReviewOnly = originalReviewOnly
	fields.AttachedAt = originalAttachedAt
	newDesc := beads.SetAttachmentFields(issue, fields)
	if newDesc == info.Description {
		return false, nil
	}
	updateDir := beads.ResolveHookDir(townRoot, beadID, hookWorkDir)
	// Write only while the holder read above still holds the bead (gt-l0jqwx).
	assignee := info.Assignee
	if err := s.pinnedAt(updateDir).Update(beadID, beads.UpdateOptions{Description: &newDesc, IfAssignee: &assignee}); err != nil {
		return false, err
	}
	return true, nil
}

func clearRollbackRawWorkflowFields(stores slingStores, beadID, townRoot, hookWorkDir string, info *beadInfo) (bool, error) {
	return restoreRollbackRawWorkflowFields(stores, beadID, townRoot, hookWorkDir, info, nil)
}

func restoreRollbackRawWorkflowFieldsFromCurrent(stores slingStores, beadID, townRoot, hookWorkDir string, originalInfo *beadInfo) {
	if beadID == "" || townRoot == "" {
		return
	}
	info, err := getBeadInfoForRollback(stores, beadID)
	if err != nil {
		fmt.Printf("  %s Could not inspect bead %s for raw workflow metadata rollback: %v\n", style.Dim.Render("Warning:"), beadID, err)
		return
	}
	if restored, restoreErr := restoreRollbackRawWorkflowFields(stores, beadID, townRoot, hookWorkDir, info, originalInfo); restoreErr != nil {
		fmt.Printf("  %s Could not restore raw workflow metadata on %s: %v\n", style.Dim.Render("Warning:"), beadID, restoreErr)
	} else if restored {
		fmt.Printf("  %s Restored raw workflow metadata on %s\n", style.Dim.Render("○"), beadID)
	}
}

// restoreBeadHold puts a bead back to the status and assignee a force
// re-sling took it from — the undo of unhookFromPreviousOwner for a sling that
// failed before the new holder took the work, which no spawn rollback gives
// back once the force block has left the bead unhooked (gt-ct2ob). The write
// is guarded on the bead still being open and unassigned, so one another actor
// has since hooked is left with that actor. It reports false when the write did
// not land (declined or failed), so the caller's unguarded restores do not run
// over a bead this sling no longer holds (gt-idly3); with no hold to restore
// nothing was declined and it reports true.
func restoreBeadHold(stores slingStores, townRoot, beadID string, hold beadHold) bool {
	if townRoot == "" || beadID == "" || hold.Status == "" {
		return true
	}
	dir := beads.ResolveHookDir(townRoot, beadID, "")
	restored, err := beads.TransferIfUnassigned(stores.pinnedAt(dir), beadID, hold.Status, hold.Assignee)
	switch {
	case err != nil:
		fmt.Printf("  %s Could not restore bead %s to %s (%s): %v\n", style.Dim.Render("Warning:"), beadID, hold.Assignee, hold.Status, err)
		return false
	case !restored:
		fmt.Printf("  %s Left bead %s with whoever holds it now\n", style.Dim.Render("○"), beadID)
		return false
	}
	fmt.Printf("  %s Restored bead %s to %s (%s)\n", style.Dim.Render("○"), beadID, hold.Assignee, hold.Status)
	return true
}

// handBackHook puts a bead this sling hooked back to the status and assignee it
// held before the sling, but only while it is still held by holder — the seat
// this sling hooked it to — in the status the read found (beads.TransferIfHeld,
// atomic on both). A bead another actor has taken or moved in the meantime is
// left alone, and so is one no longer held at all (closed, released, or
// submitted for landing). It reports whether the write landed. The status is
// the pre-sling one rather than "open", so a bead re-slung out of a pin or
// another holder's hook goes back to that state instead of into the dispatch
// pool.
func handBackHook(stores slingStores, townRoot, beadID, hookWorkDir, holder string, hold beadHold) bool {
	if townRoot == "" {
		fmt.Printf("  %s Could not hand bead %s back from %s: no town root\n", style.Dim.Render("Warning:"), beadID, holder)
		return false
	}
	return handBackHeld(newPolecatWorkReleaserFn(stores, townRoot, hookWorkDir), beadID, holder, hold)
}

// handBackHeld is handBackHook over a polecatWorkReleaser, so tests run the
// real hand-back against a fake bd instead of copying its guard.
func handBackHeld(rel polecatWorkReleaser, beadID, holder string, hold beadHold) bool {
	if beadID == "" || holder == "" {
		return false
	}
	held, heldStatus, _ := heldByStatus(rel, holder, beadID)
	if !held {
		return false
	}
	status := hold.Status
	if status == "" {
		status = "open"
	}
	restored, err := rel.RestoreBead(beadID, holder, heldStatus, status, hold.Assignee)
	switch {
	case err != nil:
		fmt.Printf("  %s Could not hand bead %s back from %s: %v\n", style.Dim.Render("Warning:"), beadID, holder, err)
		return false
	case !restored:
		fmt.Printf("  %s Left bead %s with whoever holds it now\n", style.Dim.Render("○"), beadID)
		return false
	}
	assignee := hold.Assignee
	if assignee == "" {
		assignee = "(unassigned)"
	}
	fmt.Printf("  %s Handed bead %s back to %s (%s)\n", style.Dim.Render("○"), beadID, assignee, status)
	return true
}

func restorePinnedBead(stores slingStores, townRoot, beadID, assignee string) {
	if townRoot == "" || beadID == "" {
		return
	}
	restorePinnedOn(stores.pinnedAt(beads.ResolveHookDir(townRoot, beadID, "")), beadID, assignee)
}

// restorePinnedOn puts the pin back, guarded on the bead being open and
// unassigned, the state the rollback's release leaves it in. A bead another
// actor has claimed or closed since is left alone rather than overwritten
// (gt-idly3).
func restorePinnedOn(c beads.Client, beadID, assignee string) {
	restored, err := beads.TransferIfUnassigned(c, beadID, string(beads.StatusPinned), assignee)
	switch {
	case err != nil:
		fmt.Printf("  %s Could not restore pinned state for bead %s: %v\n", style.Dim.Render("Warning:"), beadID, err)
	case !restored:
		fmt.Printf("  %s Left bead %s with whoever holds it now\n", style.Dim.Render("○"), beadID)
	default:
		fmt.Printf("  %s Restored pinned state for bead %s\n", style.Dim.Render("○"), beadID)
	}
}

func tryAcquireSlingBeadLock(townRoot, beadID string) (func(), error) {
	lockDir := filepath.Join(townRoot, ".runtime", "locks", "sling")
	if err := os.MkdirAll(lockDir, 0755); err != nil {
		return nil, fmt.Errorf("creating sling lock dir: %w", err)
	}

	sweepStaleSlingFlocks(lockDir)

	safeBeadID := strings.NewReplacer("/", "_", ":", "_").Replace(beadID)
	lockPath := filepath.Join(lockDir, safeBeadID+".flock")
	unlock, err := lock.FlockTryAcquireStable(lockPath)
	if errors.Is(err, lock.ErrFlockHeld) {
		return nil, beadSlingHeld{beadID: beadID}
	}
	if err != nil {
		return nil, fmt.Errorf("acquiring sling lock for bead %s: %w", beadID, err)
	}

	return unlinkThenUnlock(lockPath, unlock), nil
}

// beadSlingHeld keeps the message a person and the CLI read; a %w wrap would
// append to it. Is matches ErrBeadSlingHeld and Unwrap reaches lock.ErrFlockHeld.
type beadSlingHeld struct{ beadID string }

func (e beadSlingHeld) Error() string {
	return fmt.Sprintf("bead %s is already being slung; retry after the current assignment completes", e.beadID)
}

func (beadSlingHeld) Is(target error) bool { return target == ErrBeadSlingHeld }

func (beadSlingHeld) Unwrap() error { return lock.ErrFlockHeld }

// unlinkThenUnlock wraps a sling lock's unlock so the sentinel file goes with
// the lock. The flock is the lock and the kernel drops it on exit, but nothing
// removed the zero-byte file, so one accumulated per bead and per assignee ever
// slung (gt-10u8). Unlinking while still holding the flock is safe only because
// every acquirer of these paths uses lock.FlockTryAcquireStable: a waiter whose
// open landed before this unlink locks the nameless inode, sees it has no name,
// and reopens rather than share the lock with a fresh file at the same path
// (gt-xtfnq).
// The extra paths are sidecars written beside the lock, such as the holder
// record; they go before the lock drops so a waiter that takes it next never
// reads a record from the sling it replaced.
func unlinkThenUnlock(path string, unlock func(), sidecars ...string) func() {
	return func() {
		_ = os.Remove(path)
		for _, sidecar := range sidecars {
			_ = os.Remove(sidecar)
		}
		unlock()
	}
}

// sweepStaleSlingFlocks removes the sentinels a sling killed before its release
// ran left behind, so a crash does not leak the file the release path cleans
// up. It removes only files it locks itself, with lock.FlockTryAcquireStable,
// so a live holder is skipped and a concurrent acquirer that already opened the
// file reopens instead of locking the inode this removes. Best-effort: an entry
// that cannot be probed is left for the next sling and never blocks this one.
func sweepStaleSlingFlocks(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".flock") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		unlock, err := lock.FlockTryAcquireStable(path)
		if err != nil {
			continue
		}
		unlinkThenUnlock(path, unlock)()
	}
}

// tryAcquireSlingAssigneeLock acquires a per-assignee file lock to serialize concurrent
// hook writes to the same polecat. The per-bead lock (tryAcquireSlingBeadLock) prevents
// double-sling of the same bead, but does not prevent concurrent slings from racing on
// the same assignee's hook_bead field in Dolt. This lock is held only during
// hookBeadWithRetry. Uses non-blocking try-acquire with retry and timeout to avoid
// indefinite blocking if a sling gets stuck.
// See: https://github.com/steveyegge/gastown/issues/3114
func tryAcquireSlingAssigneeLock(townRoot, targetAgent string) (func(), error) {
	return tryAcquireSlingAssigneeLockWith(townRoot, targetAgent, time.Sleep)
}

// ErrAssigneeLockTimeout is the sentinel every give-up on the assignee sling
// lock matches: the lock stayed held for the whole bounded wait. It is a
// sentinel rather than the message text because a caller that answers the
// timeout differently — the spec dispatcher defers the bead instead of holding
// it out of the queue — has to match it through the "serializing hook write"
// wrap (internal/sling) without reading English (gt-a4cdcd).
var ErrAssigneeLockTimeout = errors.New("assignee sling lock timed out")

// ErrBeadSlingHeld is the sentinel a per-bead sling lock held by another sling
// matches. The spec dispatcher defers the bead: the lock frees when that sling
// ends (gt-n8osqa).
var ErrBeadSlingHeld = errors.New("bead sling lock is held by another sling")

// assigneeLockTimeout is the give-up on a lock that never freed, with the
// message a person reads and Is so errors.Is reaches ErrAssigneeLockTimeout.
// The message keeps the sentence the timeout has always printed and adds the
// holder when its sidecar names one.
type assigneeLockTimeout struct {
	agent   string
	seconds int
	// holder is the clause naming who held the lock, from the holder's
	// sidecar; empty when the timeout was built without reading one.
	holder string
}

func (e assigneeLockTimeout) Error() string {
	why := "another sling may be stuck"
	if e.holder != "" {
		why = e.holder + "; " + why
	}
	return fmt.Sprintf("timed out acquiring assignee sling lock for %s after %ds (%s)", e.agent, e.seconds, why)
}

// Is reports the sentinel this timeout matches: errors.Is(err,
// ErrAssigneeLockTimeout) answers true for it however it is wrapped.
func (assigneeLockTimeout) Is(target error) bool { return target == ErrAssigneeLockTimeout }

// tryAcquireSlingAssigneeLockWith is tryAcquireSlingAssigneeLock with the
// wait between attempts explicit.
func tryAcquireSlingAssigneeLockWith(townRoot, targetAgent string, sleep func(time.Duration)) (func(), error) {
	return tryAcquireSlingAssigneeLockUsing(townRoot, targetAgent, sleep, hostHolderProbe())
}

// tryAcquireSlingAssigneeLockUsing is tryAcquireSlingAssigneeLockWith with the
// probe that judges a holder record also explicit (see holderProbe).
func tryAcquireSlingAssigneeLockUsing(townRoot, targetAgent string, sleep func(time.Duration), probe holderProbe) (func(), error) {
	lockDir := filepath.Join(townRoot, ".runtime", "locks", "sling")
	if err := os.MkdirAll(lockDir, 0755); err != nil {
		return nil, fmt.Errorf("creating sling lock dir: %w", err)
	}

	sweepStaleSlingFlocks(lockDir)

	safeAgent := strings.NewReplacer("/", "_", ":", "_").Replace(targetAgent)
	lockPath := filepath.Join(lockDir, "assignee_"+safeAgent+".flock")
	holderPath := assigneeLockHolderPath(lockPath)

	// Try non-blocking acquire with retry. hookBeadWithRetry itself has 10 retries
	// with up to 30s backoff, so we allow generous total wait time for the lock.
	const maxAttempts = 20
	const retryInterval = 500 // milliseconds
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		unlock, err := lock.FlockTryAcquireStable(lockPath)
		if err == nil {
			if err := writeAssigneeLockHolder(holderPath); err != nil {
				// A lock whose holder nobody can name is half an acquire: the
				// next timeout would print no clue. Fail closed, and take any
				// older record with it so a reader never names the sling this
				// one replaced.
				unlinkThenUnlock(lockPath, unlock, holderPath)()
				return nil, fmt.Errorf("recording the holder of the assignee sling lock for %s: %w", targetAgent, err)
			}
			return unlinkThenUnlock(lockPath, unlock, holderPath), nil
		}
		if !errors.Is(err, lock.ErrFlockHeld) {
			return nil, fmt.Errorf("acquiring assignee sling lock for %s: %w", targetAgent, err)
		}
		if attempt < maxAttempts {
			sleep(time.Duration(retryInterval) * time.Millisecond)
		}
	}

	return nil, assigneeLockTimeout{
		agent:   targetAgent,
		seconds: maxAttempts * retryInterval / 1000,
		holder:  assigneeLockHolderText(holderPath, probe),
	}
}

// slingProcessStart is when this process began: the initialisation of this
// package, which runs before main. A lock holder records it beside its pid so a
// timeout names both, and a person can look the pid up with `ps` and see
// whether it really is the sling that started then.
var slingProcessStart = time.Now()

// holderProbe is how a timeout judges the process a holder record names. The
// record outlives the process that wrote it — the kernel drops a dead holder's
// flock, while the sidecar stays until the next acquire overwrites it — so a
// record is the current holder only while the same process still runs.
type holderProbe struct {
	// gone reports whether no process with this pid exists on this host, and
	// answers true only when that is certain.
	gone func(pid int) bool
	// startToken reads a live pid's start token; ok is false when the kernel
	// will not say (procid.StartToken).
	startToken func(pid int) (string, bool)
}

// hostHolderProbe is the real probe.
func hostHolderProbe() holderProbe {
	return holderProbe{gone: holderGone, startToken: procid.StartToken}
}

// holderGone reports whether pid has no process. A non-positive pid addresses
// a process group or every process this one may signal rather than one
// process, so it is never gone.
func holderGone(pid int) bool {
	if pid <= 0 {
		return false
	}
	// Signal 0 asks the kernel whether the process exists without delivering
	// anything; naming the process can fail before the probe is sent.
	p, err := os.FindProcess(pid)
	if err != nil {
		return holderGoneAfter(err)
	}
	return holderGoneAfter(p.Signal(syscall.Signal(0)))
}

// holderGoneAfter is what holderGone decides from what the probe answered:
// only "no such process" means gone. EPERM is a process this user may not
// signal, and an error it does not recognize keeps the process counted as
// running, because a live holder read as gone would report a record as stale
// that is not.
func holderGoneAfter(err error) bool {
	return errors.Is(err, os.ErrProcessDone) || errors.Is(err, syscall.ESRCH)
}

// assigneeLockHolderPath is the holder record beside an assignee flock.
func assigneeLockHolderPath(lockPath string) string {
	return strings.TrimSuffix(lockPath, ".flock") + ".holder"
}

// writeAssigneeLockHolder records who holds the lock, for the timeout a sling
// that waits on it prints. The record is written under a temporary name and
// renamed into place, so a waiter reading at the wrong moment sees the whole
// record or the previous one, never a truncated mixture. It carries the
// kernel's start token for this pid where the kernel will give one, so a reader
// can tell this sling from a later process the kernel handed the same pid.
func writeAssigneeLockHolder(path string) error {
	pid := os.Getpid()
	record := fmt.Sprintf("pid %d started %s\n", pid, slingProcessStart.UTC().Format(time.RFC3339))
	if token, ok := procid.StartToken(pid); ok {
		record = fmt.Sprintf("pid %d started %s token %s\n", pid, slingProcessStart.UTC().Format(time.RFC3339), token)
	}
	// One fixed temporary name, not a unique one: only the flock holder
	// writes this record, and a temporary left by a writer that died is
	// replaced by the next holder's write.
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(record), 0644); err != nil {
		return fmt.Errorf("writing the temporary holder record: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("renaming the holder record into place: %w", err)
	}
	return nil
}

// assigneeLockHolderText answers a timeout's "who holds it" from the holder
// record at path. It never fails the timeout: a record that is missing, empty
// or not the shape writeAssigneeLockHolder wrote is described as such, because
// naming the holder is a clue on the error and not a condition of reporting it.
// A record whose process probe reports gone, or whose pid now carries another
// start token, is described as a stale record and never as the holder: the
// sidecar outlives a sling the kernel killed, and such a leftover is what a
// waiter reads when the holder wrote no record of its own. A record with no
// token, or one the kernel will not check, keeps its holder, since nothing in
// it is disproved. Only parsed fields are re-rendered, never the file's own
// bytes, so a file some other process wrote cannot put its text in the error
// or the log line that carries it.
func assigneeLockHolderText(path string, probe holderProbe) string {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "no holder recorded: the holder sidecar is missing"
		}
		return "no holder recorded: the holder sidecar could not be read"
	}
	fields := strings.Fields(string(data))
	if len(fields) != 4 && len(fields) != 6 {
		return "no holder recorded: the holder sidecar is not a holder record"
	}
	if fields[0] != "pid" || fields[2] != "started" {
		return "no holder recorded: the holder sidecar is not a holder record"
	}
	token := ""
	if len(fields) == 6 {
		if fields[4] != "token" {
			return "no holder recorded: the holder sidecar is not a holder record"
		}
		token = fields[5]
	}
	pid, err := strconv.Atoi(fields[1])
	if err != nil || pid <= 0 {
		return "no holder recorded: the holder sidecar is not a holder record"
	}
	started, err := time.Parse(time.RFC3339, fields[3])
	if err != nil {
		return "no holder recorded: the holder sidecar is not a holder record"
	}
	at := started.UTC().Format(time.RFC3339)
	if probe.gone(pid) {
		return fmt.Sprintf("no current holder recorded: the holder sidecar names pid %d started %s, which is no longer running", pid, at)
	}
	if token != "" {
		if now, ok := probe.startToken(pid); ok && now != token {
			return fmt.Sprintf("no current holder recorded: the holder sidecar names pid %d started %s, and that pid now names another process", pid, at)
		}
	}
	return fmt.Sprintf("held by pid %d started %s", pid, at)
}

// resolvePRBranch resolves a GitHub PR number to its head branch name via `gh pr view`.
// Used by `gt sling --pr <number>` to convert the PR number into a branch name that
// the polecat worktree can check out.
func resolvePRBranch(prNumber int) (string, error) {
	cmd := exec.Command("gh", "pr", "view", fmt.Sprintf("%d", prNumber), "--json", "headRefName", "-q", ".headRefName")
	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok && len(exitErr.Stderr) > 0 {
			return "", fmt.Errorf("gh pr view: %s", strings.TrimSpace(string(exitErr.Stderr)))
		}
		return "", fmt.Errorf("gh pr view: %w", err)
	}
	branch := strings.TrimSpace(string(out))
	if branch == "" {
		return "", fmt.Errorf("PR #%d has no headRefName (does it exist?)", prNumber)
	}
	return branch, nil
}

// rollbackSlingArtifacts cleans up artifacts left by a partial sling.
// This prevents zombie polecats that block subsequent sling attempts with "bead already hooked".
// Cleanup is best-effort: each step logs warnings but continues to clean as much as possible.
// beadID is the bead this sling touched ("" when the failure came before the
// sling wrote to any bead); it is never unhooked from a different assignee.
func rollbackSlingArtifacts(stores slingStores, spawnInfo *SpawnedPolecatInfo, townRoot, beadID, hookWorkDir string) {
	realSlingRollbackIn(townRoot, nil, stores).rollback(spawnInfo, beadID, hookWorkDir)
}
