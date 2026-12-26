package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/spf13/cobra"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/daemon"
	"github.com/steveyegge/gastown/internal/events"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/rig"
	"github.com/steveyegge/gastown/internal/seatfacts"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/style"
	"github.com/steveyegge/gastown/internal/tmux"
	"github.com/steveyegge/gastown/internal/util"
	"github.com/steveyegge/gastown/internal/workspace"
)

// Polecat command flags
var (
	polecatListJSON  bool
	polecatListAll   bool
	polecatForce     bool
	polecatRemoveAll bool
)

var polecatCmd = &cobra.Command{
	Use:     "polecat",
	Aliases: []string{"polecats"},
	GroupID: GroupAgents,
	Short:   "Manage polecats (persistent identity, ephemeral sessions)",
	RunE:    requireSubcommand,
	Long: `Manage polecat lifecycle in rigs.

Polecats have PERSISTENT IDENTITY but EPHEMERAL SESSIONS. Each polecat has
a permanent agent bead and CV chain that accumulates work history across
assignments. Sessions and sandboxes are ephemeral — spawned for specific
tasks, cleaned up on completion — but the identity persists.

A polecat is either:
  - Working: Actively doing assigned work
  - Stalled: Session crashed mid-work (needs Witness intervention)
  - Zombie: Finished but gt done failed (needs cleanup)
  - Nuked: Session ended, identity persists (ready for next assignment)

Self-cleaning model: When work completes, the polecat runs 'gt done',
which pushes the branch, submits to the merge queue, and exits. The
Witness then nukes the sandbox. The polecat's identity (agent bead)
persists with agent_state=nuked, preserving work history.

Session vs sandbox: The Claude session cycles frequently (handoffs,
compaction). The git worktree (sandbox) persists until nuke. Work
survives session restarts.

Cats build features. Dogs clean up messes.`,
}

var polecatListCmd = &cobra.Command{
	Use:   "list [rig]",
	Short: "List polecats in a rig",
	Long: `List polecats in a rig or all rigs.

In the transient model, polecats exist only while working. The list shows
all polecats with their states:
  - working: Actively working on an issue
  - done: Completed work, waiting for cleanup
  - stuck: Needs assistance

A filled ● marks a listed session; for a sandbox seat its record exists in the
sandbox registry and the tmux inside it is not asked.

Examples:
  gt polecat list greenplace
  gt polecat list --all
  gt polecat list greenplace --json`,
	RunE: runPolecatList,
}

var polecatAddCmd = &cobra.Command{
	Use:        "add <rig> <name>",
	Short:      "Add a new polecat to a rig (DEPRECATED)",
	Deprecated: "use 'gt polecat identity add' instead. This command will be removed in v1.0.",
	Long: `Add a new polecat to a rig.

DEPRECATED: Use 'gt polecat identity add' instead. This command will be removed in v1.0.

Creates a polecat directory, clones the rig repo, creates a work branch,
and initializes state.

Example:
  gt polecat identity add greenplace Toast  # Preferred
  gt polecat add greenplace Toast           # Deprecated`,
	Args: cobra.ExactArgs(2),
	RunE: runPolecatAdd,
}

var polecatRemoveCmd = &cobra.Command{
	Use:   "remove <rig>/<polecat>... | <rig> --all",
	Short: "Remove polecats from a rig",
	Long: `Remove one or more polecats from a rig.

Fails if session is running (stop first).
Warns if uncommitted changes exist.
Use --force to bypass checks.

Examples:
  gt polecat remove greenplace/Toast
  gt polecat remove greenplace/Toast greenplace/Furiosa
  gt polecat remove greenplace --all
  gt polecat remove greenplace --all --force`,
	Args: cobra.MinimumNArgs(1),
	RunE: runPolecatRemove,
}

var polecatStatusCmd = &cobra.Command{
	Use:   "status <rig>/<polecat>",
	Short: "Show detailed status for a polecat",
	Long: `Show detailed status for a polecat.

Displays comprehensive information including:
  - Current lifecycle state (working, done, stuck, idle)
  - Assigned issue (if any)
  - Session status (running/stopped, attached/detached)
  - Session creation time
  - Last activity time

NOTE: The argument is <rig>/<polecat> — a single argument with a slash
separator, NOT two separate arguments. For example: greenplace/Toast

Examples:
  gt polecat status greenplace/Toast
  gt polecat status greenplace/Toast --json`,
	Args: cobra.ExactArgs(1),
	RunE: runPolecatStatus,
}

var (
	polecatStatusJSON                    bool
	polecatGitStateJSON                  bool
	polecatGCDryRun                      bool
	polecatNukeAll                       bool
	polecatNukeDryRun                    bool
	polecatNukeForce                     bool
	polecatNukeAcknowledgeUnpreserved    bool
	polecatCheckRecoveryJSON             bool
	polecatCheckRecoveryReconcileCleanup bool
	polecatCheckRecoveryBatchJSON        bool
	polecatCheckRecoveryBatchReconcile   bool
	polecatPoolInitDryRun                bool
	polecatPoolInitSize                  int
)

var polecatGCCmd = &cobra.Command{
	Use:   "gc <rig>",
	Short: "Garbage collect stale polecat branches",
	Long: `Garbage collect stale polecat branches in a rig.

Polecats use unique timestamped branches (polecat/<name>-<timestamp>) to
prevent drift issues. Over time, these branches accumulate when stale
polecats are repaired.

This command removes orphaned branches:
  - Branches for polecats that no longer exist
  - Old timestamped branches (keeps only the current one per polecat)

Examples:
  gt polecat gc greenplace
  gt polecat gc greenplace --dry-run`,
	Args: cobra.ExactArgs(1),
	RunE: runPolecatGC,
}

var polecatNukeCmd = &cobra.Command{
	Use:   "nuke <rig>/<polecat>... | <rig> --all",
	Short: "Completely destroy a polecat (session, worktree, branch, agent bead)",
	Long: `Completely destroy a polecat and all its artifacts.

This is the nuclear option for post-merge cleanup. It:
  1. Kills the Claude session (if running)
  2. Deletes the git worktree (bypassing all safety checks)
  3. Deletes the polecat branch
  4. Closes the agent bead (if exists)

SAFETY CHECKS: The command refuses to nuke a polecat if:
  - cleanup_status is dirty, unknown, or missing
  - Worktree fallback detects unpushed/uncommitted/stashed changes
  - Polecat has an open merge request (MR bead or active_mr)
  - Polecat has work on its hook

Use --force to bypass safety checks (LOSES WORK).
Use --dry-run to see what would happen and safety check status.

PRESERVATION: before deleting anything, nuke pushes the polecat's branch to
origin (falling back to <branch>-<sha7> when the plain push is rejected as
non-fast-forward) and refuses to proceed unless a remote ref is confirmed to
contain the branch tip. --force alone does not override that refusal: it takes
--force AND --acknowledge-unpreserved to delete a branch whose only copy is
local.

Examples:
  gt polecat nuke greenplace/Toast
  gt polecat nuke greenplace/Toast greenplace/Furiosa
  gt polecat nuke greenplace --all
  gt polecat nuke greenplace --all --dry-run
  gt polecat nuke greenplace/Toast --force  # bypass safety checks`,
	Args: cobra.MinimumNArgs(1),
	RunE: runPolecatNuke,
}

var polecatGitStateCmd = &cobra.Command{
	Use:   "git-state <rig>/<polecat>",
	Short: "Show git state for pre-kill verification",
	Long: `Show git state for a polecat's worktree.

Used by the Witness for pre-kill verification to ensure no work is lost.
Returns whether the worktree is clean (safe to kill) or dirty (needs cleanup).
A sandbox seat commits inside its sandbox, so it answers unknown rather than a
verdict read from the pod-side worktree.

Checks:
  - Working tree: uncommitted changes
  - Unpushed commits: commits ahead of origin/main
  - Stashes: stashed changes

Examples:
  gt polecat git-state greenplace/Toast
  gt polecat git-state greenplace/Toast --json`,
	Args: cobra.ExactArgs(1),
	RunE: runPolecatGitState,
}

var polecatCheckRecoveryCmd = &cobra.Command{
	Use:   "check-recovery <rig>/<polecat>",
	Short: "Check if polecat needs recovery vs safe to nuke",
	Long: `Check recovery status of a polecat based on cleanup_status, active_mr, and merge queue state.

Used by the Witness to determine appropriate cleanup action:
  - SAFE_TO_NUKE: cleanup_status is 'clean', active_mr is terminal, AND work submitted to merge queue
  - NEEDS_MQ_SUBMIT: git is clean but work was never submitted to the merge queue
  - NEEDS_RECOVERY: cleanup_status, active_mr, or fallback git predicates require recovery

This prevents accidental data loss when cleaning up dormant polecats.
The Witness should escalate NEEDS_RECOVERY and NEEDS_MQ_SUBMIT cases.

Examples:
  gt polecat check-recovery greenplace/Toast
  gt polecat check-recovery greenplace/Toast --json`,
	Args: cobra.ExactArgs(1),
	RunE: runPolecatCheckRecovery,
}

var polecatCheckRecoveryBatchCmd = &cobra.Command{
	Use:   "check-recovery-batch <rig>",
	Short: "Check recovery status for every polecat in a rig in one pass",
	Long: `Check recovery status for every polecat in a rig, fleet-wide, in one process.

Answers the same SAFE_TO_NUKE / NEEDS_MQ_SUBMIT / PENDING_MR / SUBMITTED /
NEEDS_RECOVERY question as 'gt polecat check-recovery' for each polecat in the
rig, but without spawning one 'gt polecat check-recovery' subprocess per
polecat.

check-recovery's per-polecat cost is dominated by bd subprocess round trips:
one bulk merge-request fetch, shared by every polecat in the sweep, replaces
what would otherwise be that many repeated full-table scans (see gt-b839,
follow-up to gt-ct3). Each polecat that reaches the full check reads its own
agent bead by ID, so the sweep makes no bulk agent-bead read (agent bead
retirement, gt-cpoc12). Each polecat's git-state check still runs
per-worktree — that part is unavoidable and not a bd cost.

Examples:
  gt polecat check-recovery-batch greenplace
  gt polecat check-recovery-batch greenplace --json`,
	Args: cobra.ExactArgs(1),
	RunE: runPolecatCheckRecoveryBatch,
}

var (
	polecatStaleJSON      bool
	polecatStaleThreshold int
	polecatStaleCleanup   bool
	polecatStaleDryRun    bool
	polecatPruneDryRun    bool
	polecatPruneRemote    bool
	polecatPruneAllRigs   bool
	polecatPruneApply     bool
)

var polecatStaleCmd = &cobra.Command{
	Use:   "stale <rig>",
	Short: "Detect stale polecats that may need cleanup",
	Long: `Detect stale polecats in a rig that are candidates for cleanup.

A polecat is considered stale if:
  - No active tmux session
  - Way behind main (>threshold commits) OR no agent bead
  - Has no uncommitted work that could be lost

The default threshold is 20 commits behind main.

Use --cleanup to automatically nuke stale polecats that are safe to remove.
Use --dry-run with --cleanup to see what would be cleaned.

Examples:
  gt polecat stale greenplace
  gt polecat stale greenplace --threshold 50
  gt polecat stale greenplace --json
  gt polecat stale greenplace --cleanup
  gt polecat stale greenplace --cleanup --dry-run`,
	Args: cobra.ExactArgs(1),
	RunE: runPolecatStale,
}

var polecatPruneCmd = &cobra.Command{
	Use:   "prune [rig]",
	Short: "Prune stale polecat branches (local and remote)",
	Long: `Prune stale polecat branches in a rig.

Finds and deletes polecat branches that are no longer needed:
  - Branches fully merged to main
  - Branches whose remote tracking branch was deleted (post-merge cleanup)
  - Branches for polecats that no longer exist (orphaned)

Uses safe deletion (git branch -d) — only removes fully merged branches.
Also cleans up remote polecat branches that are fully merged.

Use --dry-run to preview what would be pruned.
Use --remote to also prune remote polecat branches on origin.

--all-rigs sweeps the local polecat branches of every rig in the town config
instead of one rig. It deletes only branches already merged into that rig's
origin/<default branch>, keeps any branch checked out in one of its
worktrees, and lists the unmerged ones it keeps. It is a dry run until
--apply is given, and a rig it cannot read is reported and skipped.

Examples:
  gt polecat prune greenplace
  gt polecat prune greenplace --dry-run
  gt polecat prune greenplace --remote
  gt polecat prune --all-rigs
  gt polecat prune --all-rigs --apply`,
	// --all-rigs replaces the rig argument rather than adding to it: the
	// sweep takes its rigs from the town config.
	Args: func(cmd *cobra.Command, args []string) error {
		if polecatPruneAllRigs {
			if len(args) > 0 {
				return fmt.Errorf("--all-rigs takes no rig argument, got %q", args[0])
			}
			return nil
		}
		return cobra.ExactArgs(1)(cmd, args)
	},
	RunE: runPolecatPrune,
}

var polecatPoolInitCmd = &cobra.Command{
	Use:   "pool-init <rig>",
	Short: "Initialize a persistent polecat pool for a rig",
	Long: `Initialize a persistent polecat pool for a rig.

Creates N polecats with identities and worktrees in IDLE state,
ready for immediate work assignment via gt sling.

Pool size is determined by (in priority order):
  1. --size flag
  2. polecat_pool_size in rig config.json
  3. Default: 4

Polecat names come from:
  1. polecat_names in rig config.json (if specified)
  2. The rig's name pool theme (default: mad-max)

Existing polecats are preserved — only new ones are created
to reach the target pool size.

Examples:
  gt polecat pool-init gastown
  gt polecat pool-init gastown --size 6
  gt polecat pool-init gastown --dry-run`,
	Args: cobra.ExactArgs(1),
	RunE: runPolecatPoolInit,
}

func init() {
	// List flags
	polecatListCmd.Flags().BoolVar(&polecatListJSON, "json", false, "Output as JSON")
	polecatListCmd.Flags().BoolVar(&polecatListAll, "all", false, "List polecats in all rigs")

	// Remove flags
	polecatRemoveCmd.Flags().BoolVarP(&polecatForce, "force", "f", false, "Force removal, bypassing checks")
	polecatRemoveCmd.Flags().BoolVar(&polecatRemoveAll, "all", false, "Remove all polecats in the rig")

	// Status flags
	polecatStatusCmd.Flags().BoolVar(&polecatStatusJSON, "json", false, "Output as JSON")

	// Git-state flags
	polecatGitStateCmd.Flags().BoolVar(&polecatGitStateJSON, "json", false, "Output as JSON")

	// GC flags
	polecatGCCmd.Flags().BoolVar(&polecatGCDryRun, "dry-run", false, "Show what would be deleted without deleting")

	// Nuke flags
	polecatNukeCmd.Flags().BoolVar(&polecatNukeAll, "all", false, "Nuke all polecats in the rig")
	polecatNukeCmd.Flags().BoolVar(&polecatNukeDryRun, "dry-run", false, "Show what would be nuked without doing it")
	polecatNukeCmd.Flags().BoolVarP(&polecatNukeForce, "force", "f", false, "Force nuke, bypassing all safety checks (LOSES WORK)")
	polecatNukeCmd.Flags().BoolVar(&polecatNukeAcknowledgeUnpreserved, "acknowledge-unpreserved", false, "With --force, delete a branch whose only copy is local (LOSES WORK)")

	// Check-recovery flags
	polecatCheckRecoveryCmd.Flags().BoolVar(&polecatCheckRecoveryJSON, "json", false, "Output as JSON")
	polecatCheckRecoveryCmd.Flags().BoolVar(&polecatCheckRecoveryReconcileCleanup, "reconcile-cleanup", false, "Safely rewrite stale dirty cleanup_status to clean when live recovery predicates prove no work is at risk")

	// Check-recovery-batch flags
	polecatCheckRecoveryBatchCmd.Flags().BoolVar(&polecatCheckRecoveryBatchJSON, "json", false, "Output as JSON")
	polecatCheckRecoveryBatchCmd.Flags().BoolVar(&polecatCheckRecoveryBatchReconcile, "reconcile-cleanup", false, "Safely rewrite stale dirty cleanup_status to clean when live recovery predicates prove no work is at risk")

	// Stale flags
	polecatStaleCmd.Flags().BoolVar(&polecatStaleJSON, "json", false, "Output as JSON")
	polecatStaleCmd.Flags().IntVar(&polecatStaleThreshold, "threshold", 20, "Commits behind main to consider stale")
	polecatStaleCmd.Flags().BoolVar(&polecatStaleCleanup, "cleanup", false, "Automatically nuke stale polecats")
	polecatStaleCmd.Flags().BoolVar(&polecatStaleDryRun, "dry-run", false, "Show what would be cleaned without doing it")

	// Prune flags
	polecatPruneCmd.Flags().BoolVar(&polecatPruneDryRun, "dry-run", false, "Show what would be pruned without doing it")
	polecatPruneCmd.Flags().BoolVar(&polecatPruneRemote, "remote", false, "Also prune remote polecat branches on origin")
	polecatPruneCmd.Flags().BoolVar(&polecatPruneAllRigs, "all-rigs", false, "Sweep the local polecat branches of every rig (dry run unless --apply)")
	polecatPruneCmd.Flags().BoolVar(&polecatPruneApply, "apply", false, "With --all-rigs, delete the merged branches instead of listing them")

	// Pool-init flags
	polecatPoolInitCmd.Flags().BoolVar(&polecatPoolInitDryRun, "dry-run", false, "Show what would be created without doing it")
	polecatPoolInitCmd.Flags().IntVar(&polecatPoolInitSize, "size", 0, "Pool size (overrides rig config)")

	// Add subcommands
	polecatCmd.AddCommand(polecatListCmd)
	polecatCmd.AddCommand(polecatAddCmd)
	polecatCmd.AddCommand(polecatRemoveCmd)
	polecatCmd.AddCommand(polecatStatusCmd)
	polecatCmd.AddCommand(polecatGitStateCmd)
	polecatCmd.AddCommand(polecatCheckRecoveryCmd)
	polecatCmd.AddCommand(polecatCheckRecoveryBatchCmd)
	polecatCmd.AddCommand(polecatGCCmd)
	polecatCmd.AddCommand(polecatNukeCmd)
	polecatCmd.AddCommand(polecatStaleCmd)
	polecatCmd.AddCommand(polecatPruneCmd)
	polecatCmd.AddCommand(polecatPoolInitCmd)

	rootCmd.AddCommand(polecatCmd)
}

// PolecatListItem represents a polecat in list output.
type PolecatListItem struct {
	Rig   string        `json:"rig"`
	Name  string        `json:"name"`
	State polecat.State `json:"state"`
	Issue string        `json:"issue,omitempty"`
	// Agent is the coding agent the seat runs, from the seat's intent record
	// (written at sling time). Empty for a seat whose record names none.
	Agent string `json:"agent,omitempty"`
	// MRID and MRStatus are the polecat's merge request from one bulk
	// rig-wide query: MRID is the MR bead — the agent bead's active_mr when
	// set, else the open MR this worker submitted — and MRStatus is its queue
	// state (open|ready|blocked|merged|rejected|missing). A polecat with no MR
	// in this rig reports neither field.
	MRID          string `json:"mr_id,omitempty"`
	MRStatus      string `json:"mr_status,omitempty"`
	CleanupStatus string `json:"cleanup_status,omitempty"`
	ActiveMR      string `json:"active_mr,omitempty"`
	// CleanupStatusSource and GitStateSource label where cleanup_status and the
	// git facts came from, so a consumer can tell a recorded self-report from a
	// live measurement: cleanup_status is always "recorded" (it is written once
	// by gt done and never re-derived), while git_state_source is "live" when
	// the worktree was probed, "unknown" (with git_state_reason) when that probe
	// failed, and "recorded" when no probe was attempted at all and the reuse
	// verdict fell back to the recorded hint (claude-41j.1 D9).
	CleanupStatusSource  string   `json:"cleanup_status_source,omitempty"`
	GitStateSource       string   `json:"git_state_source,omitempty"`
	GitStateReason       string   `json:"git_state_reason,omitempty"`
	Branch               string   `json:"branch,omitempty"`
	Verdict              string   `json:"verdict,omitempty"`
	Reason               string   `json:"reason,omitempty"`
	Reusable             bool     `json:"reusable"`
	SafeToNuke           bool     `json:"safe_to_nuke"`
	NeedsRecovery        bool     `json:"needs_recovery"`
	NeedsMQSubmit        bool     `json:"needs_mq_submit"`
	MQStatus             string   `json:"mq_status,omitempty"`
	CountsTowardCapacity bool     `json:"counts_toward_capacity"`
	ReuseStatus          string   `json:"reuse_status,omitempty"`
	Blockers             []string `json:"blockers,omitempty"`
	// SessionRunning is true when the seat's session is listed: for a sandbox
	// seat its record exists in the sandbox registry, tmux inside is not asked,
	// and the patrol has not sampled its session gone (gt-kxlgzr, gt-6o9a9i).
	SessionRunning   bool   `json:"session_running"`
	Zombie           bool   `json:"zombie,omitempty"`
	Foreign          bool   `json:"foreign,omitempty"`
	BeadLookupFailed bool   `json:"bead_lookup_failed,omitempty"`
	SessionName      string `json:"session_name,omitempty"`
}

// effectivePolecatState returns the observable state used by polecat list output.
// Active work is ground truth for working; tmux liveness alone is not enough
// because persistent polecats may keep a reusable live session after completion.
// Zombie entries are never auto-rewritten.
//
// spawning says the agent bead is still inside its spawn grace (see
// polecatInventoryItem.Spawning): the dispatch is in flight, so the "session
// dead + work assigned → stalled" rewrite below must not fire. A grace applied
// in the inventory but undone here is the same polecat read two ways (gt-yteq).
func effectivePolecatState(item PolecatListItem, spawning bool) polecat.State {
	state := item.State
	// A running session only implies working when there is active work attached.
	// Without an issue, rewriting idle/done to working recreates "Issue: (none)".
	if item.SessionRunning && item.Issue != "" && item.CountsTowardCapacity && (state == polecat.StateDone || state == polecat.StateIdle) {
		return polecat.StateWorking
	}
	// When session is dead but beads still says "working", mark as stalled
	// (not done — work was interrupted, not completed). The manager's loadFromBeads
	// now returns StateStalled for this case, but list reconciliation may override.
	if !item.SessionRunning && !item.Zombie && state == polecat.StateWorking {
		if spawning {
			return polecat.StateSpawning
		}
		return polecat.StateStalled
	}
	return state
}

// polecatSpawnGraceWindow resolves the window a dispatched-but-not-live polecat
// is read as spawning before it becomes stalled, from the same town thresholds
// the Witness uses (config.RecoveryThresholds.HeartbeatStartupGrace, default
// 5m), so list and witness agree on when spawning ends. An unreadable town root
// yields the compiled-in default: the grace only ever delays a stalled verdict,
// so failing to read the config must not fail it off (gt-yteq).
func polecatSpawnGraceWindow(townRoot string) time.Duration {
	if strings.TrimSpace(townRoot) == "" {
		return config.DefaultRecoveryHeartbeatStartupGrace
	}
	return config.LoadOperationalConfig(townRoot).GetRecoveryConfig().HeartbeatStartupGraceD()
}

// polecatAgentMRDetails renders the agent and merge-request fields for one
// polecat line — "agent=wisp mr=gt-wisp-1c6 mr_status=ready" — or "" when the
// polecat has neither. Fields are omitted, never shown empty, so a line only
// ever claims what the rig-wide join actually found.
func polecatAgentMRDetails(p PolecatListItem) string {
	fields := make([]string, 0, 3)
	if p.Agent != "" {
		fields = append(fields, "agent="+p.Agent)
	}
	if p.MRID != "" {
		details := "mr=" + p.MRID
		if p.MRStatus != "" {
			details += " " + p.MRStatus
		}
		fields = append(fields, details)
	}
	return strings.Join(fields, " ")
}

// polecatReuseDetailLine renders one polecat's "reuse: ..." detail line, or ""
// when the polecat has no reuse status to report.
//
// The provenance of each cleanup input is marked inline (claude-41j.1 D9):
// cleanup_status is always a recorded self-report, so it is tagged as such
// rather than left to look like state measured now, and the git facts behind
// the verdict say whether they were "live", "unknown" (with the reason that
// failed the probe), or a "recorded" hint standing in for a probe that never
// ran. A reader must be able to tell which side of that line the verdict came
// from without asking the JSON.
func polecatReuseDetailLine(p PolecatListItem) string {
	if p.ReuseStatus == "" {
		return ""
	}
	details := "reuse: " + p.ReuseStatus
	if p.CleanupStatus != "" {
		details += " cleanup=" + p.CleanupStatus
		if p.CleanupStatusSource != "" {
			details += " (" + p.CleanupStatusSource + ")"
		}
	}
	if p.GitStateSource != "" {
		details += " git=" + p.GitStateSource
		if p.GitStateReason != "" {
			details += " (" + p.GitStateReason + ")"
		}
	}
	if p.ActiveMR != "" {
		details += " active_mr=" + p.ActiveMR
	}
	return details
}

type reuseMRShower interface {
	Show(issueID string) (*beads.Issue, error)
}

func activeMRBlocksReuse(bd reuseMRShower, mrID, sourceHint string, requireGitSafe, gitSafe bool) bool {
	assessment := polecat.AssessActiveMR(bd, polecat.ActiveMRInput{ActiveMR: mrID, SourceIssueHint: sourceHint, RequireGitSafe: requireGitSafe, GitSafe: gitSafe})
	return assessment.Pending
}

func polecatReuseStatus(state polecat.State, cleanupStatus, activeMR, branch string, activeMRBlocks, staleCleanupSafe bool) string {
	facts := polecat.WorkstateFacts{State: state, CleanupStatus: polecat.CleanupStatus(cleanupStatus), ActiveMR: activeMR, Branch: branch, HookBeadSafe: true}
	if activeMRBlocks {
		facts.ActiveMRBlocker = "active_mr=" + activeMR + " status=open"
	}
	if staleCleanupSafe {
		// Caller has already established the CanIgnoreStaleCleanupStatus
		// predicates hold (workTerminal/hookSafe/activeMRSafe/gitSafe); a
		// terminal work ref is the only fact NewWorkstateInput needs from us
		// to reach the same conclusion through ResolveIgnoreCleanupStatus.
		facts.AssignedBeadTerminal = true
	}
	return polecat.DecideWorkstate(polecat.NewWorkstateInput(facts)).ReuseStatus
}

// getPolecatManager creates a polecat manager for the given rig.
func getPolecatManager(rigName string) (*polecat.Manager, *rig.Rig, error) {
	_, r, err := getRig(rigName)
	if err != nil {
		return nil, nil, err
	}

	polecatGit := git.NewGit(r.Path)
	t := tmux.NewTmux()
	mgr := supervisedPolecatManager(r, polecatGit, t, operatorActor("gt polecat"), nil)

	return mgr, r, nil
}

// preloadRigSeats warms the reads one rig's seat build makes, in ONE bd sql
// round trip: the wisps table for the agent-bead join (gt-92zx) and the MR
// index, and the issues table for the agent-bead and MR rows and the
// active-work listing (gt-0hmt2), each carrying the dependency rows
// ListMergeRequests hydrates from (gt-7dctf). They share a statement because
// one caller wants all of it at once and each read is a subprocess (gt-59p7e).
//
// A failure is a warning on warn, never fatal to the list: every reader falls
// back to its own per-call query. On a rig the route table puts on the tracker
// there is nothing to warm and nothing is read, so nothing is warned — the
// per-call path is that rig's only path (gt-p85pw.108).
//
// The gateway's refusal of the preload's bd sql with HTTP 403 is the policy as
// written: sql is write class and the read token is excluded (gt-bbclhr). The
// dashboard is one long-lived process that polls, so once that refusal is seen
// the process stops asking: every later call sends nothing and warns nothing
// (gt-uv89bw).
func preloadRigSeats(warn io.Writer, bd *beads.Beads, rigName string) {
	if preloadSeatsRefused.Load() {
		return
	}
	err := bd.PreloadBeads([]string{"gt:agent", "gt:merge-request"}, polecatSummaryWorkStatuses)
	if err == nil {
		return
	}
	if gatewayRefusedSQL(err) {
		preloadSeatsRefused.Store(true)
	}
	fmt.Fprintf(warn, "warning: failed to preload beads in %s: %v\n", rigName, err)
}

// preloadSeatsRefused is set once this process has seen the bd gateway refuse
// the preload's bd sql with HTTP 403. It is process-wide because the dashboard
// that polls is one process; the refusal does not change while it runs.
var preloadSeatsRefused atomic.Bool

// bdSQLVerb is the bd verb the gateway names in a refusal of the preload's
// read, as the refusal's text carries it.
const bdSQLVerb = "sql"

// gatewayRefusedSQL reports whether err is the bd gateway's HTTP 403 refusal of
// a bd sql call, by the wording gtwrap produces. It is the same convention
// beads' allowStaleAnswer reads for the --allow-stale refusal (gt-d3v0iu). Any
// other error is a warning for that call only.
func gatewayRefusedSQL(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "refused the call with HTTP 403") && strings.Contains(msg, bdSQLVerb)
}

// buildRigSeats gathers one rig's polecat rows for `gt polecat list`: a seat
// per known worktree, plus a decided row for any zombie/foreign orphan tmux
// session, in the same order the listing used to produce them when this was
// inline in runPolecatList's per-rig loop. Called once per rig — concurrently
// across rigs, bounded by polecatSeatPoolSize — so `--all` overlaps every
// rig's Dolt round trips instead of paying them one rig after another
// (gt-92zx).
func buildRigSeats(r *rig.Rig, sessions polecatSessionSet, spawnWindow time.Duration, now time.Time) []polecatSeat {
	return buildRigSeatsFor(r, sessions, spawnWindow, now, "")
}

// buildRigSeatsFor is buildRigSeats narrowed to one polecat when only is set:
// just that worktree's seat, and no orphan-session rows. `gt polecat status`
// uses it so the state it prints comes out of the same row builder `gt polecat
// list` renders, not a second derivation that can disagree (gt-aj7).
func buildRigSeatsFor(r *rig.Rig, sessions polecatSessionSet, spawnWindow time.Duration, now time.Time, only string) []polecatSeat {
	return buildRigSeatsOn(os.Stderr, beads.New(r.Path), r, sessions, spawnWindow, now, only)
}

// buildRigSeatsOn is buildRigSeatsFor reading through bd, the rig's beads
// wrapper, and writing its warnings to warn. The build is the same; the caller
// passes the wrapper in so a test can run every bd call of the build through
// the wrapper's runner, and the writer in so that test can read the warnings.
func buildRigSeatsOn(warn io.Writer, bd *beads.Beads, r *rig.Rig, sessions polecatSessionSet, spawnWindow time.Duration, now time.Time, only string) []polecatSeat {
	return buildRigSeatsReading(warn, bd, r, sessions, spawnWindow, now, only, nil)
}

// seatFieldsReader answers a seat's agent fields; nil is townSeatAgentFields.
type seatFieldsReader func(townRoot, rigName, polecatName string, beadFields *beads.AgentFields) (*beads.AgentFields, error)

// buildRigSeatsReading reads each seat's fields once through seatRead (nil: townSeatAgentFields).
func buildRigSeatsReading(warn io.Writer, bd *beads.Beads, r *rig.Rig, sessions polecatSessionSet, spawnWindow time.Duration, now time.Time, only string, seatRead seatFieldsReader) []polecatSeat {
	// The filesystem read and the session filter are the two cheap facts that
	// decide whether this rig has anything to report. Both are local (a
	// directory listing, an in-memory lookup), so they come first: the
	// queries below are the expensive part — several Dolt CLI round trips per
	// rig — and a rig with no polecat directory and no tmux session has no row
	// to build out of any of them (gt-8q0s).
	polecatNames, err := listPolecatDirectoryNames(r.Path)
	if err != nil {
		fmt.Fprintf(warn, "warning: failed to list polecats in %s: %v\n", r.Name, err)
		return nil
	}
	sessionPolecats := sessions.polecatsForRig(r.Name)
	if only != "" {
		polecatNames = filterPolecatNames(polecatNames, only)
		sessionPolecats = nil
	}
	if len(polecatNames) == 0 && len(sessionPolecats) == 0 {
		return nil
	}

	// PreloadBeads makes the tracker decision itself: it reads the town's
	// route table and returns without a store read on a tracker rig, which is
	// what preloadRigSeats' contract above says. Asking unconditionally leaves
	// one decision, made by the beads package from the route that names this
	// wrapper's beads directory; a second opinion here could disagree with it
	// (a rig name is not that route) and would read the table again on every
	// Dolt rig (gt-mmgum).
	preloadRigSeats(warn, bd, r.Name)

	// No merge-request index is read: the row builder leaves MRID, MRStatus and
	// ActiveMR empty (gt-t9yiiw), and the env takes the zero index until a later
	// bead removes the parameter (gt-z3hbwr).

	// One read per seat feeds the hook map, the read-ahead batch and the seat. A
	// failed read keeps no fields and lists as holding work, never as free. The
	// read is given no bead fields: the list takes none of a seat's state or
	// work from an agent bead.
	if seatRead == nil {
		seatRead = townSeatAgentFields
	}
	townRoot := filepath.Dir(r.Path)
	fieldsBySeat := make(map[string]*beads.AgentFields, len(polecatNames))
	seatReadErrs := make(map[string]error)
	for _, name := range polecatNames {
		fields, err := seatRead(townRoot, r.Name, name, nil)
		if err != nil {
			seatReadErrs[name] = err
			continue
		}
		fieldsBySeat[name] = fields
	}
	hooks := polecatHookBeads(polecatNames, func(name string) *beads.AgentFields {
		return fieldsBySeat[name]
	})
	activeWork, activeWorkErr := listActivePolecatWorkByName(bd, r.Name, hooks)
	if activeWorkErr != nil {
		fmt.Fprintf(warn, "warning: failed to list active polecat work in %s: %v\n", r.Name, activeWorkErr)
		activeWork = nil
	}

	// Track known polecat names from filesystem for zombie detection. This is
	// exactly the set of worktree directories, so it is built here rather than
	// accumulated by the seat loop below — which runs later, on the probe
	// pool.
	knownNames := make(map[string]bool, len(polecatNames))
	for _, name := range polecatNames {
		knownNames[name] = true
	}

	// Every bead a seat looks up by id, read in one batch before the seats
	// resolve (gt-9bjd3): the hook, the source issue (the assigned work, or the
	// last one) and the work the listing found. Each seat is then served from
	// memory rather than one bd show per polecat. The ids are the seats' own
	// values. active_mr is left out: nothing writes the field since the merge
	// queue was deleted, so a read-ahead of it could fetch only stale residue
	// (gt-5aqaqp).
	hookIDs := make([]string, 0, 4*len(polecatNames))
	for _, name := range polecatNames {
		if w := activeWork[name]; w != nil {
			hookIDs = append(hookIDs, w.ID)
		}
		if fields := fieldsBySeat[name]; fields != nil {
			hookIDs = append(hookIDs, strings.TrimSpace(fields.HookBead), strings.TrimSpace(fields.LastSourceIssue))
		}
	}
	hookIssues := newPolecatHookIssues(bd, hookIDs)

	var seats []polecatSeat
	for _, name := range polecatNames {
		fields := fieldsBySeat[name]
		// An unreadable record's error becomes this seat's active-work error.
		seatWorkErr := activeWorkErr
		if err := seatReadErrs[name]; err != nil {
			seatWorkErr = err
		}
		// Grace is dated by the seat's own clock: a seat that still says
		// spawning and was written inside the window is a dispatch in flight,
		// not a stall.
		env := polecatListInventoryEnv(r.Path, r.Name, name, hookIssues,
			polecatSpawnFacts{
				UpdatedAt: polecatListSpawnClock(townRoot, r.Name, name),
				Grace:     spawnWindow,
				Now:       now,
			})
		seats = append(seats, polecatSeat{
			rigName:       r.Name,
			name:          name,
			fields:        fields,
			activeWork:    activeWork[name],
			activeWorkErr: seatWorkErr,
			sessions:      sessions,
			env:           env,
		})
	}

	// Discover zombie (and foreign) tmux sessions: sessions without matching
	// worktree directories. Genuine zombies occur when a worktree is deleted
	// but the tmux session persists (incomplete nuke or session naming
	// mismatch) — those still have an intent record. A session with no worktree
	// AND no intent record was never dispatched as a polecat at all (e.g. a
	// hermetic test's session escaping onto the wrong socket, gt-yav3);
	// report it as foreign, not zombie, so it never counts toward capacity or
	// gets restart/nuke treatment aimed at real polecats.
	for _, polecatName := range sessionPolecats {
		sessionName, _ := sessions.lookup(r.Name, polecatName)
		if knownNames[polecatName] {
			continue
		}
		presence, err := orphanSessionPresence(townRoot, r.Name, polecatName)
		if err != nil {
			fmt.Fprintf(warn, "warning: failed to read the intent record of %s/polecats/%s: %v — the session cannot be confirmed foreign, treating as zombie\n", r.Name, polecatName, err)
		}
		// Classified here, not on the pool: an orphan session is decided from
		// session and intent-record presence alone, so it needs no probe. It still
		// takes its place in `seats` to keep the output order.
		orphan := classifyOrphanSession(r.Name, polecatName, sessionName, presence)
		seats = append(seats, polecatSeat{decided: &orphan})
	}

	return seats
}

// polecatListSpawnClock dates a seat's spawn grace from its intent record: the
// record's sling time, else its last write.
//
// A record silent on both times, an absent record and an unreadable record all
// answer the zero time, so the seat gets no grace.
func polecatListSpawnClock(townRoot, rigName, polecatName string) time.Time {
	rec, err := intent.Read(townRoot, polecatIntentSeat(rigName, polecatName))
	if err != nil {
		return time.Time{}
	}
	if !rec.SlungAt.IsZero() {
		return rec.SlungAt
	}
	if !rec.UpdatedAt.IsZero() {
		return rec.UpdatedAt
	}
	return time.Time{}
}

// filterPolecatNames returns names narrowed to the one entry equal to only.
func filterPolecatNames(names []string, only string) []string {
	for _, n := range names {
		if n == only {
			return []string{n}
		}
	}
	return nil
}

// rigSeatBuilder builds one rig's rows for `gt polecat list`. It is the seam
// that lets the pool below be driven by a fake in tests, without a filesystem
// or a Dolt.
type rigSeatBuilder func(*rig.Rig) []polecatSeat

// buildAllRigSeats fills one slot per rig, in rig order, by running build
// concurrently across a bounded pool sized like the seat probe.
//
// CONCURRENT-USE PRECONDITION: build runs on several goroutines at once, one
// per rig. The rigs are independent (each owns its own *beads.Beads over its
// own directory), but buildRigSeats also reads the shared polecatSessionSet,
// so anything added to it must stay read-only under concurrent use.
//
// Results are indexed by rig slot, never appended, so the flattened listing is
// byte-for-byte what the serial loop produced regardless of which rig's Dolt
// round trips land first — the same order contract resolvePolecatSeats holds
// for seats.
func buildAllRigSeats(rigs []*rig.Rig, build rigSeatBuilder) [][]polecatSeat {
	rigSeats := make([][]polecatSeat, len(rigs))

	workers := polecatSeatPoolSize()
	if workers > len(rigs) {
		workers = len(rigs)
	}
	if workers <= 1 {
		// A single rig, or a one-core host, falls back to the serial path
		// rather than paying for goroutines that cannot overlap.
		for i, r := range rigs {
			rigSeats[i] = build(r)
		}
		return rigSeats
	}

	var next atomic.Int64
	var wg sync.WaitGroup
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go func() {
			defer wg.Done()
			for {
				i := int(next.Add(1)) - 1
				if i >= len(rigs) {
					return
				}
				rigSeats[i] = build(rigs[i])
			}
		}()
	}
	wg.Wait()
	return rigSeats
}

// polecatListRigArgNote names a rig argument that --all discards, so
// `gt polecat list <rig> --all` does not read as a filtered list. The rows
// still cover every rig: operator runbooks run this with --json and filter on
// .rig, so the note goes to stderr and the command never filters or refuses.
func polecatListRigArgNote(all bool, args []string) string {
	if !all || len(args) == 0 {
		return ""
	}
	return fmt.Sprintf("--all lists every rig; the rig argument %s is ignored", args[0])
}

// polecatListRunningLegend returns the legend line `gt polecat list` appends
// when a row prints the filled session mark: the session is listed, and for a
// sandbox seat its record exists and the patrol has not sampled its session
// gone (gt-kxlgzr, gt-6o9a9i).
func polecatListRunningLegend(rows []PolecatListItem) string {
	for _, p := range rows {
		if p.SessionRunning {
			return style.Success.Render("●") + " = session listed; for a sandbox seat its record exists and the patrol has not sampled its session gone"
		}
	}
	return ""
}

func runPolecatList(cmd *cobra.Command, args []string) error {
	if note := polecatListRigArgNote(polecatListAll, args); note != "" {
		fmt.Fprintln(cmd.ErrOrStderr(), note)
	}
	var rigs []*rig.Rig

	if polecatListAll {
		// List all rigs
		allRigs, err := getAllRigs()
		if err != nil {
			return err
		}
		rigs = allRigs
	} else {
		// Need a rig name
		if len(args) < 1 {
			return fmt.Errorf("rig name required (or use --all)")
		}
		_, r, err := getPolecatManager(args[0])
		if err != nil {
			return err
		}
		rigs = []*rig.Rig{r}
	}

	// Collect polecats from all rigs
	sessions, err := loadPolecatSessionSet(townRegistry(), newPoolSessionLister())
	if err != nil {
		return fmt.Errorf("listing tmux sessions: %w", err)
	}
	// Spawn grace: the window the Witness gives a dispatched session before it
	// would call it stalled (config.RecoveryThresholds.HeartbeatStartupGrace,
	// default 5m). An unreadable town root falls back to the compiled-in
	// default rather than switching grace off — grace only ever delays the
	// stalled verdict (gt-yteq). One clock for the whole listing, so every
	// polecat is judged against the same instant.
	townRoot, _ := workspace.FindFromCwd()
	spawnWindow := polecatSpawnGraceWindow(townRoot)
	now := time.Now()
	// Every rig's rows, in rig order, fetched concurrently (bounded, same
	// pool sizing as the seat probe below): each rig only pays a handful of
	// Dolt CLI round trips, not CPU-bound work, so overlapping them is what
	// keeps `--all` from paying every rig's list time serially (gt-92zx) —
	// the previous per-rig loop is what made a many-rig town time out.
	rigSeats := buildAllRigSeats(rigs, func(r *rig.Rig) []polecatSeat {
		return buildRigSeats(r, sessions, spawnWindow, now)
	})
	var seats []polecatSeat
	for _, s := range rigSeats {
		seats = append(seats, s...)
	}

	// One probe per seat, fanned out across a bounded pool. Order is preserved,
	// so this is the serial listing with its measuring overlapped.
	allPolecats := polecatListRows(resolvePolecatSeats(seats))

	// Output
	if polecatListJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(allPolecats)
	}

	if len(allPolecats) == 0 {
		fmt.Println("No polecats found.")
		return nil
	}

	fmt.Printf("%s\n\n", style.Bold.Render("Polecats"))
	for _, p := range allPolecats {
		// Session indicator
		sessionStatus := style.Dim.Render("○")
		if p.SessionRunning {
			sessionStatus = style.Success.Render("●")
		}

		// State color
		stateStr := string(p.State)
		switch p.State {
		case polecat.StateWorking:
			stateStr = style.Info.Render(stateStr)
		case polecat.StateSpawning:
			// Starting up, not broken: informational, like working.
			stateStr = style.Info.Render(stateStr)
		case polecat.StateSubmitted:
			// Finished and waiting for the landing worker: not broken either.
			stateStr = style.Info.Render(stateStr)
		case polecat.StateStuck:
			stateStr = style.Warning.Render(stateStr)
		case polecat.StateStalled:
			stateStr = style.Error.Render(stateStr)
		case polecat.StateReviewNeeded:
			stateStr = style.Warning.Render(stateStr)
		case polecat.StateDone:
			stateStr = style.Success.Render(stateStr)
		case polecat.StateZombie:
			stateStr = style.Error.Render(stateStr)
		case polecat.StateForeign:
			stateStr = style.Dim.Render(stateStr)
		default:
			stateStr = style.Dim.Render(stateStr)
		}

		fmt.Printf("  %s %s/%s  %s\n", sessionStatus, p.Rig, p.Name, stateStr)
		if p.Issue != "" {
			fmt.Printf("    %s\n", style.Dim.Render(p.Issue))
		}
		if details := polecatAgentMRDetails(p); details != "" {
			fmt.Printf("    %s\n", style.Dim.Render(details))
		}
		if line := polecatReuseDetailLine(p); line != "" {
			fmt.Printf("    %s\n", style.Dim.Render(line))
		}
		if p.BeadLookupFailed && p.SessionName != "" {
			fmt.Printf("    %s\n", style.Warning.Render("session: "+p.SessionName+" (no worktree, bead lookup FAILED — unconfirmed zombie, do not treat as foreign)"))
		} else if p.Zombie && p.SessionName != "" {
			fmt.Printf("    %s\n", style.Dim.Render("session: "+p.SessionName+" (no worktree)"))
		} else if p.Foreign && p.SessionName != "" {
			fmt.Printf("    %s\n", style.Dim.Render("session: "+p.SessionName+" (no worktree, no bead — foreign session)"))
		}
	}
	if legend := polecatListRunningLegend(allPolecats); legend != "" {
		fmt.Printf("\n%s\n", style.Dim.Render(legend))
	}

	return nil
}

// beadPresence is the tri-state result of an intent-record lookup for an orphan
// tmux session. Collapsing "no record" and "lookup failed" into a single bool
// (as an earlier version of this function did) meant one Dolt hiccup relabeled
// every genuine zombie as foreign and hid it from nuke/restart consideration —
// see the gt-yav3 MR1 bounce.
type beadPresence int

const (
	// beadAbsent means the lookup succeeded and found no record: the session
	// never had one (e.g. a hermetic test's session escaping onto the wrong
	// socket) and is genuinely foreign.
	beadAbsent beadPresence = iota
	// beadPresent means the lookup succeeded and found a record: the session
	// belongs to a real polecat whose worktree is gone — a genuine zombie.
	beadPresent
	// beadLookupFailed means the lookup itself errored (e.g. an unreadable
	// record): presence is unknown, so the caller must not assume absence.
	beadLookupFailed
)

// orphanSessionPresence reads an orphan session's presence from its seat's
// intent record. The agent-bead listing does not decide it.
func orphanSessionPresence(townRoot, rigName, polecatName string) (beadPresence, error) {
	present, err := intent.Exists(townRoot, intent.Seat{Rig: rigName, Role: constants.RolePolecat, Name: polecatName})
	switch {
	case err != nil:
		return beadLookupFailed, err
	case present:
		return beadPresent, nil
	}
	return beadAbsent, nil
}

// classifyOrphanSession builds the list entry for a tmux session that parses
// as a polecat name in rigName but has no matching worktree directory.
// presence reports whether the seat has an intent record for that name. A
// confirmed absence (beadAbsent) is foreign, never a zombie. A confirmed presence
// (beadPresent) is a genuine zombie. A failed lookup (beadLookupFailed) fails
// safe as an unconfirmed zombie — never silently downgraded to foreign, which
// would hide a real zombie — and is flagged loud via BeadLookupFailed so
// callers/output don't mistake it for a confirmed reading.
func classifyOrphanSession(rigName, polecatName, sessionName string, presence beadPresence) PolecatListItem {
	switch presence {
	case beadAbsent:
		return PolecatListItem{
			Rig:            rigName,
			Name:           polecatName,
			State:          polecat.StateForeign,
			SessionRunning: true,
			Foreign:        true,
			SessionName:    sessionName,
		}
	case beadLookupFailed:
		return PolecatListItem{
			Rig:              rigName,
			Name:             polecatName,
			State:            polecat.StateZombie,
			SessionRunning:   true,
			Zombie:           true,
			BeadLookupFailed: true,
			SessionName:      sessionName,
		}
	default: // beadPresent
		return PolecatListItem{
			Rig:            rigName,
			Name:           polecatName,
			State:          polecat.StateZombie,
			SessionRunning: true,
			Zombie:         true,
			SessionName:    sessionName,
		}
	}
}

func runPolecatAdd(cmd *cobra.Command, args []string) error {
	// Emit deprecation warning
	fmt.Fprintf(os.Stderr, "%s 'gt polecat add' is deprecated. Use 'gt polecat identity add' instead.\n",
		style.Warning.Render("Warning:"))
	fmt.Fprintf(os.Stderr, "         This command will be removed in v1.0.\n\n")

	rigName := args[0]
	polecatName := args[1]

	mgr, _, err := getPolecatManager(rigName)
	if err != nil {
		return err
	}

	fmt.Printf("Adding polecat %s to rig %s...\n", polecatName, rigName)

	p, err := mgr.Add(polecatName)
	if err != nil {
		return fmt.Errorf("adding polecat: %w", err)
	}

	fmt.Printf("%s Polecat %s added.\n", style.SuccessPrefix, p.Name)
	fmt.Printf("  %s\n", style.Dim.Render(p.ClonePath))
	fmt.Printf("  Branch: %s\n", style.Dim.Render(p.Branch))

	return nil
}

func runPolecatRemove(cmd *cobra.Command, args []string) error {
	targets, err := resolvePolecatTargets(args, polecatRemoveAll)
	if err != nil {
		return err
	}

	if len(targets) == 0 {
		fmt.Println("No polecats to remove.")
		return nil
	}

	// Remove each polecat
	t := tmux.NewTmux()
	var removeErrors []string
	removed := 0

	for _, p := range targets {
		// Check if session is running
		if !polecatForce {
			polecatMgr := polecat.NewSessionManager(t, p.r, townRegistry())
			running, _ := polecatMgr.IsRunning(p.polecatName)
			if running {
				removeErrors = append(removeErrors, fmt.Sprintf("%s/%s: session is running (stop first or use --force)", p.rigName, p.polecatName))
				continue
			}
		}

		fmt.Printf("Removing polecat %s/%s...\n", p.rigName, p.polecatName)

		if err := p.mgr.Remove(p.polecatName, polecatForce); err != nil {
			if errors.Is(err, polecat.ErrHasChanges) {
				removeErrors = append(removeErrors, fmt.Sprintf("%s/%s: has uncommitted changes (use --force)", p.rigName, p.polecatName))
			} else {
				removeErrors = append(removeErrors, fmt.Sprintf("%s/%s: %v", p.rigName, p.polecatName, err))
			}
			continue
		}

		fmt.Printf("  %s removed\n", style.Success.Render("✓"))
		removed++
	}

	// Report results
	if len(removeErrors) > 0 {
		fmt.Printf("\n%s Some removals failed:\n", style.Warning.Render("Warning:"))
		for _, e := range removeErrors {
			fmt.Printf("  - %s\n", e)
		}
	}

	if removed > 0 {
		fmt.Printf("\n%s Removed %d polecat(s).\n", style.SuccessPrefix, removed)
	}

	if len(removeErrors) > 0 {
		return fmt.Errorf("%d removal(s) failed", len(removeErrors))
	}

	return nil
}

// polecatListRow builds the single row `gt polecat list` would print for one
// polecat, by the same seat pipeline. ok is false when that pipeline cannot
// produce one (the tmux listing failed, or the worktree is not a listed seat);
// the caller then keeps the manager's own reading rather than failing status.
func polecatListRow(reg *session.PrefixRegistry, r *rig.Rig, name string) (PolecatListItem, bool) {
	sessions, err := loadPolecatSessionSet(reg, newPoolSessionLister())
	if err != nil {
		return PolecatListItem{}, false
	}
	townRoot, _ := workspace.FindFromCwd()
	seats := buildRigSeatsFor(r, sessions, polecatSpawnGraceWindow(townRoot), time.Now(), name)
	if len(seats) != 1 {
		return PolecatListItem{}, false
	}
	return seats[0].resolve(), true
}

// polecatAssignedIssue is the issue a polecat's row reports as assigned work:
// none for a spawning seat. loadFromBeads gives a spawning seat the hook_bead
// of its claim as Issue, which is a claim and not yet hooked work (gt-9d12ys).
func polecatAssignedIssue(state polecat.State, issue string) string {
	if state == polecat.StateSpawning {
		return ""
	}
	return issue
}

// polecatListRows drops the issue of every spawning row, in place.
func polecatListRows(rows []PolecatListItem) []PolecatListItem {
	for i := range rows {
		rows[i].Issue = polecatAssignedIssue(rows[i].State, rows[i].Issue)
	}
	return rows
}

// reconcilePolecatWithListRow makes p report the state and issue the list row
// does. The row is the fuller reading — it also consults the agent bead's
// agent_state and the spawn grace — so it wins wherever the two differ.
func reconcilePolecatWithListRow(p *polecat.Polecat, row PolecatListItem) {
	p.State = row.State
	p.Issue = row.Issue
}

// PolecatStatus represents detailed polecat status for JSON output.
type PolecatStatus struct {
	Rig            string        `json:"rig"`
	Name           string        `json:"name"`
	State          polecat.State `json:"state"`
	Issue          string        `json:"issue,omitempty"`
	ClonePath      string        `json:"clone_path"`
	Branch         string        `json:"branch"`
	SessionRunning bool          `json:"session_running"`
	SessionID      string        `json:"session_id,omitempty"`
	Attached       bool          `json:"attached,omitempty"`
	Windows        int           `json:"windows,omitempty"`
	CreatedAt      string        `json:"created_at,omitempty"`
	LastActivity   string        `json:"last_activity,omitempty"`
}

func runPolecatStatus(cmd *cobra.Command, args []string) error {
	rigName, polecatName, err := parseAddress(args[0])
	if err != nil {
		return err
	}

	mgr, r, err := getPolecatManager(rigName)
	if err != nil {
		return err
	}

	// Get polecat info
	p, err := mgr.Get(polecatName)
	if err != nil {
		return fmt.Errorf("polecat '%s' not found in rig '%s'", polecatName, rigName)
	}

	// State and issue come from the row `gt polecat list` shows for this
	// polecat. Manager.Get derives state from hooked/assigned issues alone, so
	// an agent bead still saying agent_state=working with no live session read
	// "idle" here while list read "stalled" — the two surfaces disagreeing on
	// the one signal the witness acts on (gt-aj7).
	if row, ok := polecatListRow(townRegistry(), r, polecatName); ok {
		reconcilePolecatWithListRow(p, row)
	}

	// Get session info
	t := tmux.NewTmux()
	polecatMgr := polecat.NewSessionManager(t, r, townRegistry())
	sessInfo, err := polecatMgr.Status(polecatName)
	if err != nil {
		// Non-fatal - continue without session info
		sessInfo = &polecat.SessionInfo{
			Polecat: polecatName,
			Running: false,
		}
	}

	// JSON output
	if polecatStatusJSON {
		status := PolecatStatus{
			Rig:            rigName,
			Name:           polecatName,
			State:          p.State,
			Issue:          p.Issue,
			ClonePath:      p.ClonePath,
			Branch:         p.Branch,
			SessionRunning: sessInfo.Running,
			SessionID:      sessInfo.SessionID,
			Attached:       sessInfo.Attached,
			Windows:        sessInfo.Windows,
		}
		if !sessInfo.Created.IsZero() {
			status.CreatedAt = sessInfo.Created.Format("2006-01-02 15:04:05")
		}
		if !sessInfo.LastActivity.IsZero() {
			status.LastActivity = sessInfo.LastActivity.Format("2006-01-02 15:04:05")
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(status)
	}

	// Human-readable output
	fmt.Printf("%s\n\n", style.Bold.Render(fmt.Sprintf("Polecat: %s/%s", rigName, polecatName)))

	// State with color
	stateStr := string(p.State)
	switch p.State {
	case polecat.StateWorking, polecat.StateSubmitted:
		stateStr = style.Info.Render(stateStr)
	case polecat.StateStuck:
		stateStr = style.Warning.Render(stateStr)
	case polecat.StateStalled:
		stateStr = style.Error.Render(stateStr)
	case polecat.StateReviewNeeded:
		stateStr = style.Warning.Render(stateStr)
	case polecat.StateDone:
		stateStr = style.Success.Render(stateStr)
	default:
		stateStr = style.Dim.Render(stateStr)
	}
	fmt.Printf("  State:         %s\n", stateStr)

	// Issue
	if p.Issue != "" {
		fmt.Printf("  Issue:         %s\n", p.Issue)
	} else {
		fmt.Printf("  Issue:         %s\n", style.Dim.Render("(none)"))
	}

	// Clone path and branch
	fmt.Printf("  Clone:         %s\n", style.Dim.Render(p.ClonePath))
	fmt.Printf("  Branch:        %s\n", style.Dim.Render(p.Branch))

	// Session info
	fmt.Println()
	fmt.Printf("%s\n", style.Bold.Render("Session"))

	if sessInfo.Running {
		fmt.Printf("  Status:        %s\n", style.Success.Render("running"))
		fmt.Printf("  Session ID:    %s\n", style.Dim.Render(sessInfo.SessionID))

		if sessInfo.Attached {
			fmt.Printf("  Attached:      %s\n", style.Info.Render("yes"))
		} else {
			fmt.Printf("  Attached:      %s\n", style.Dim.Render("no"))
		}

		if sessInfo.Windows > 0 {
			fmt.Printf("  Windows:       %d\n", sessInfo.Windows)
		}

		if !sessInfo.Created.IsZero() {
			fmt.Printf("  Created:       %s\n", sessInfo.Created.Format("2006-01-02 15:04:05"))
		}

		if !sessInfo.LastActivity.IsZero() {
			// Show relative time for activity
			ago := formatActivityTime(sessInfo.LastActivity)
			fmt.Printf("  Last Activity: %s (%s)\n",
				sessInfo.LastActivity.Format("15:04:05"),
				style.Dim.Render(ago))
		}
	} else {
		fmt.Printf("  Status:        %s\n", style.Dim.Render("not running"))
	}

	return nil
}

// formatActivityTime returns a human-readable relative time string.
func formatActivityTime(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%d seconds ago", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%d minutes ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%d hours ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%d days ago", int(d.Hours()/24))
	}
}

// GitState represents the git state of a polecat's worktree.
type GitState struct {
	Clean                    bool     `json:"clean"`
	UncommittedFiles         []string `json:"uncommitted_files"`
	UnpushedCommits          int      `json:"unpushed_commits"`
	ComparisonBase           string   `json:"comparison_base,omitempty"`
	UnpreservedPatchCount    int      `json:"unpreserved_patch_count"`
	StashCount               int      `json:"stash_count"`                  // Current-branch stashes: per-polecat risk.
	SharedStashCount         int      `json:"shared_stash_count,omitempty"` // Other branch stashes visible through the shared repo.
	PreservationCheckFailed  bool     `json:"preservation_check_failed,omitempty"`
	PreservationCheckFailure string   `json:"preservation_check_failure,omitempty"`
}

func runPolecatGitState(cmd *cobra.Command, args []string) error {
	rigName, polecatName, err := parseAddress(args[0])
	if err != nil {
		return err
	}

	mgr, r, err := getPolecatManager(rigName)
	if err != nil {
		return err
	}

	// Verify polecat exists
	p, err := mgr.Get(polecatName)
	if err != nil {
		return fmt.Errorf("polecat '%s' not found in rig '%s'", polecatName, rigName)
	}

	reads := polecatGitStateReadsFor(filepath.Dir(r.Path), rigName, polecatName)
	return reportPolecatGitState(os.Stdout, r.Name, polecatName, p.ClonePath, polecatSessionNameIn(rigName, polecatName), reads, polecatGitStateJSON)
}

// polecatGitStateReads is what the git-state command asks about one seat: the
// agent name its intent record answers (an unreadable record is an error), the
// sandbox probe (ok false is a host seat), and the reader for a host seat's
// pod-side worktree.
type polecatGitStateReads struct {
	agent    func() (string, error)
	probe    func(agent, sessionName string) (polecat.LiveGitState, bool)
	gitState func(worktreePath string) (*GitState, error)
}

// polecatGitStateReadsFor builds the real reads for one polecat. Agent names
// come from its intent record alone, because the sandbox probe finds a seat by
// agent name; a seat whose record is silent records none, so it is a host seat,
// the manager's own rule, even when a sandbox record is present.
func polecatGitStateReadsFor(townRoot, rigName, polecatName string) polecatGitStateReads {
	return polecatGitStateReads{
		agent: func() (string, error) {
			fields, err := townSeatAgentFields(townRoot, rigName, polecatName, nil)
			if err != nil {
				return "", err
			}
			if fields == nil {
				return "", nil
			}
			return strings.TrimSpace(fields.Agent), nil
		},
		probe:    sandboxSeatProbeFor(townRoot, nil),
		gitState: getGitState,
	}
}

// polecatGitStateUnknown is the --json answer for a seat whose state cannot be
// read from the host. It carries no clean field: whether such a seat's work is
// clean is not knowable from the pod-side worktree.
type polecatGitStateUnknown struct {
	Source string `json:"source"`
	Reason string `json:"reason"`
}

// reportPolecatGitState prints one seat's git state. A sandbox seat is answered
// by the probe and its pod-side worktree — a stale leftover it never writes —
// is not read, so the command can never print a clean verdict for it. A host
// seat is measured from clonePath and rendered exactly as before.
func reportPolecatGitState(w io.Writer, rigName, polecatName, clonePath, sessionName string, reads polecatGitStateReads, jsonOut bool) error {
	if reads.probe != nil {
		agent, err := reads.agent()
		if err != nil {
			return reportPolecatGitStateUnknown(w, rigName, polecatName, fmt.Sprintf("could not read the polecat's seat record: %v", err), jsonOut)
		}
		if live, sandboxed := reads.probe(agent, sessionName); sandboxed {
			reason := strings.TrimSpace(live.FailedReason)
			if reason == "" {
				reason = fmt.Sprintf("git state of sandbox %s is unknown", sessionName)
			}
			return reportPolecatGitStateUnknown(w, rigName, polecatName, reason+"; the pod-side worktree is not the seat's work", jsonOut)
		}
	}
	state, err := reads.gitState(clonePath)
	if err != nil {
		return fmt.Errorf("getting git state: %w", err)
	}
	return reportHostSeatGitState(w, rigName, polecatName, state, jsonOut)
}

// reportPolecatGitStateUnknown prints the answer for a seat whose git state the
// host cannot measure, and never a clean verdict.
func reportPolecatGitStateUnknown(w io.Writer, rigName, polecatName, reason string, jsonOut bool) error {
	if jsonOut {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(polecatGitStateUnknown{Source: polecat.GitStateSourceUnknown, Reason: reason})
	}
	fmt.Fprintf(w, "%s\n\n", style.Bold.Render(fmt.Sprintf("Git State: %s/%s", rigName, polecatName)))
	fmt.Fprintf(w, "  Verdict:       %s\n", style.Warning.Render("unknown: "+reason))
	return nil
}

// reportHostSeatGitState prints a host seat's measured git state.
func reportHostSeatGitState(w io.Writer, rigName, polecatName string, state *GitState, jsonOut bool) error {
	// JSON output
	if jsonOut {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(state)
	}

	// Human-readable output
	fmt.Fprintf(w, "%s\n\n", style.Bold.Render(fmt.Sprintf("Git State: %s/%s", rigName, polecatName)))

	// Working tree status
	if len(state.UncommittedFiles) == 0 {
		fmt.Fprintf(w, "  Working Tree:  %s\n", style.Success.Render("clean"))
	} else {
		fmt.Fprintf(w, "  Working Tree:  %s\n", style.Warning.Render("dirty"))
		fmt.Fprintf(w, "  Uncommitted:   %s\n", style.Warning.Render(fmt.Sprintf("%d files", len(state.UncommittedFiles))))
		for _, f := range state.UncommittedFiles {
			fmt.Fprintf(w, "                 %s\n", style.Dim.Render(f))
		}
	}

	// Unpushed commits
	if state.ComparisonBase != "" {
		fmt.Fprintf(w, "  Comparison:   %s (%d unpreserved patch(es))\n", style.Dim.Render(state.ComparisonBase), state.UnpreservedPatchCount)
	}
	if state.UnpushedCommits == 0 {
		fmt.Fprintf(w, "  Unpushed:      %s\n", style.Success.Render("0 commits"))
	} else {
		fmt.Fprintf(w, "  Unpushed:      %s\n", style.Warning.Render(fmt.Sprintf("%d commits ahead", state.UnpushedCommits)))
	}

	// Stashes
	if state.StashCount == 0 {
		fmt.Fprintf(w, "  Branch Stashes: %s\n", style.Dim.Render("0"))
	} else {
		fmt.Fprintf(w, "  Branch Stashes: %s\n", style.Warning.Render(fmt.Sprintf("%d", state.StashCount)))
	}
	if state.SharedStashCount > 0 {
		fmt.Fprintf(w, "  Shared Stashes: %s\n", style.Dim.Render(fmt.Sprintf("%d (repo-wide, not this branch)", state.SharedStashCount)))
	}

	// Verdict
	fmt.Fprintln(w)
	if state.Clean {
		fmt.Fprintf(w, "  Verdict:       %s\n", style.Success.Render("CLEAN (safe to kill)"))
	} else {
		fmt.Fprintf(w, "  Verdict:       %s\n", style.Error.Render("DIRTY (needs cleanup)"))
	}

	return nil
}

// getGitState checks the git state of a worktree.
func getGitState(worktreePath string) (*GitState, error) {
	return getGitStateWithTargets(worktreePath, nil)
}

func getGitStateWithTargets(worktreePath string, targets []string) (*GitState, error) {
	return gitStateOf(git.NewGit(worktreePath), targets)
}

// gitStateReader is what gitStateOf reads from a worktree.
type gitStateReader interface {
	CheckUncommittedWork() (*git.UncommittedWorkStatus, error)
	CurrentBranch() (string, error)
	BranchPreservationStatus(localBranch, remote string, targets []string) (git.BranchPreservationStatus, error)
	StashCountAll() (int, error)
	Rev(ref string) (string, error)
	ListRemoteRefsWithHashes(remote, prefix string) ([]git.RemoteRef, error)
}

var _ gitStateReader = (*git.Git)(nil)

// headHeadsOriginBranch reports whether HEAD's commit heads a branch origin
// lists, in which case the worktree's commits are already on origin. A failed
// HEAD read or listing answers false: the caller keeps its unpushed count.
func headHeadsOriginBranch(worktreeGit gitStateReader) bool {
	head, err := worktreeGit.Rev("HEAD")
	if err != nil {
		return false
	}
	refs, err := worktreeGit.ListRemoteRefsWithHashes("origin", "refs/heads/")
	if err != nil {
		return false
	}
	for _, ref := range refs {
		if ref.Hash == head {
			return true
		}
	}
	return false
}

// gitStateOf is getGitStateWithTargets on a given worktree reader.
func gitStateOf(worktreeGit gitStateReader, targets []string) (*GitState, error) {
	state := &GitState{
		Clean:            true,
		UncommittedFiles: []string{},
	}

	workStatus, err := worktreeGit.CheckUncommittedWork()
	if err != nil {
		return nil, fmt.Errorf("git status: %w", err)
	}
	if workStatus.HasUncommittedChanges {
		// getGitStateWithTargets feeds check-recovery, checkPolecatSafety's
		// pre-nuke gate, and `gt polecat git-state`'s "safe to kill" verdict —
		// destructive/near-destructive consumers, not the reuse gate. The
		// index-skew relaxation (NonRuntimeNonSkewPaths,
		// CleanExcludingRuntimeAndIndexSkew) is scoped to reuse eligibility
		// only (see IndexSkewFiles' doc comment); this path stays on
		// NonRuntimePaths so a genuinely dirty seat still blocks here even if
		// gt-ui2x's reuse gate has cleared it (gt-ui2x om review).
		state.UncommittedFiles = workStatus.NonRuntimePaths()
		if len(state.UncommittedFiles) > 0 {
			state.Clean = false
		}
	}
	if workStatus.StashCount > 0 {
		state.StashCount = workStatus.StashCount
		state.Clean = false
	}

	branch, _ := worktreeGit.CurrentBranch()
	if preservation, preserveErr := worktreeGit.BranchPreservationStatus(branch, "origin", targets); preserveErr == nil {
		state.ComparisonBase = preservation.ComparisonBase
		state.UnpreservedPatchCount = preservation.UnpreservedPatchCount
		if preservation.UnpreservedPatchCount > 0 {
			// gt-dah9j9's rule: a HEAD that heads a branch on origin is pushed
			// work, not unpushed work. A failed HEAD read or listing is not
			// evidence either way, so the count stands and the tree stays dirty.
			if headHeadsOriginBranch(worktreeGit) {
				state.UnpushedCommits = 0
				state.UnpreservedPatchCount = 0
			} else {
				state.UnpushedCommits = preservation.UnpreservedPatchCount
				state.Clean = false
			}
		}
	} else {
		// gt-14a: an error here means we could not prove there are zero
		// unpushed commits — not that there are zero. Silently leaving
		// UnpushedCommits at 0 and state.Clean untouched previously let a
		// transient/unresolvable comparison-ref failure masquerade as a
		// clean worktree, reproducing the fail-open gt-7kr already fixed
		// in manager.go's workstateInputForPolecat. Fail closed instead.
		state.Clean = false
		state.PreservationCheckFailed = true
		state.PreservationCheckFailure = preserveErr.Error()
	}

	// Check for stashes using Git.StashCount() which filters by current branch.
	// Without branch filtering, worktrees see repo-wide stashes and produce
	// false "NEEDS_RECOVERY" verdicts for worktrees with zero stashes of their own.
	if totalStashes, stashErr := worktreeGit.StashCountAll(); stashErr == nil && totalStashes > state.StashCount {
		state.SharedStashCount = totalStashes - state.StashCount
	}

	return state, nil
}

// RecoveryStatus represents whether a polecat needs recovery or is safe to nuke.
type RecoveryStatus struct {
	Rig                  string                `json:"rig"`
	Polecat              string                `json:"polecat"`
	CleanupStatus        polecat.CleanupStatus `json:"cleanup_status"`
	NeedsRecovery        bool                  `json:"needs_recovery"`
	Verdict              string                `json:"verdict"` // SAFE_TO_NUKE, PENDING_MR, SUBMITTED, NEEDS_RECOVERY, NEEDS_MQ_SUBMIT, or WORKING
	Reason               string                `json:"reason,omitempty"`
	Reusable             bool                  `json:"reusable"`
	SafeToNuke           bool                  `json:"safe_to_nuke"`
	NeedsMQSubmit        bool                  `json:"needs_mq_submit"`
	CountsTowardCapacity bool                  `json:"counts_toward_capacity"`
	ReuseStatus          string                `json:"reuse_status,omitempty"`
	Branch               string                `json:"branch,omitempty"`
	Issue                string                `json:"issue,omitempty"`
	MQStatus             string                `json:"mq_status,omitempty"` // "submitted", "not_submitted", "not_required", "unknown"
	ActiveMR             string                `json:"active_mr,omitempty"`
	Blockers             []string              `json:"blockers,omitempty"`
	Diagnostics          []string              `json:"diagnostics,omitempty"`
	RecoveryActions      []string              `json:"recovery_actions,omitempty"`
	Reconciled           bool                  `json:"reconciled,omitempty"`
	// CleanupStatusSource is always "recorded": cleanup_status is the polecat's
	// own self-report from gt done, never a live measurement. GitStateSource
	// says whether the git facts behind the verdict were measured ("live"),
	// failed to be measured ("unknown", with GitStateReason), or never measured
	// at all ("recorded" — the recorded hint stood in). See
	// polecat.RecordedCleanupBlocks.
	CleanupStatusSource string `json:"cleanup_status_source,omitempty"`
	GitStateSource      string `json:"git_state_source,omitempty"`
	GitStateReason      string `json:"git_state_reason,omitempty"`
	// SandboxPhase is the phase the gateway reported for a sandbox seat whose
	// sandbox it still lists (Running, Stopped, Error...), empty when the seat
	// has no such sandbox or the gateway did not say (gt-dtel4n).
	SandboxPhase string `json:"sandbox_phase,omitempty"`
}

func runPolecatCheckRecovery(cmd *cobra.Command, args []string) error {
	rigName, polecatName, err := parseAddress(args[0])
	if err != nil {
		return err
	}

	mgr, r, err := getPolecatManager(rigName)
	if err != nil {
		return err
	}

	// Verify polecat exists and get info
	p, err := mgr.Get(polecatName)
	if err != nil {
		return fmt.Errorf("polecat '%s' not found in rig '%s'", polecatName, rigName)
	}

	bd := beads.New(r.Path)
	status := checkRecoveryForPolecat(bd, r, rigName, polecatName, p, polecatCheckRecoveryReconcileCleanup)

	// JSON output
	if polecatCheckRecoveryJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(status)
	}

	// Human-readable output
	renderCheckRecoveryText(os.Stdout, status)

	return nil
}

// runPolecatCheckRecoveryBatch answers check-recovery for every polecat in a
// rig within one process, sharing a single bulk merge-request fetch across all
// of them (gt-b839, follow-up to gt-ct3) instead of paying for it, per polecat,
// the way N independent 'gt polecat check-recovery' subprocess invocations
// would. Each polecat that reaches the full check reads its agent bead by ID;
// there is no bulk agent-bead read (agent bead retirement, gt-cpoc12). A seat
// the sweep can settle from its seat record and the one session read pays none
// of the per-polecat probes.
func runPolecatCheckRecoveryBatch(cmd *cobra.Command, args []string) error {
	rigName := args[0]

	mgr, r, err := getPolecatManager(rigName)
	if err != nil {
		return err
	}

	bd := beads.New(r.Path)
	// The merge-request preload degrades into a warning, so a failed one leaves
	// every polecat to its own per-ID bd list instead of the sweep silently
	// reporting the same wrong data for all of them — the same
	// degrade-per-query pattern loadBeadsBatch uses for runPolecatList
	// (gt-ls4u). It stays a store-side preload (PreloadMergeRequests) because
	// the wisp index it warms is engine state no Client method exposes
	// (gt-7iwy0.4.7 notes).
	//
	// There is no bulk agent-bead read: a polecat that reaches the full check
	// reads its agent bead by ID, as the single 'gt polecat check-recovery'
	// invocation does (agent bead retirement, gt-cpoc12).
	if err := bd.PreloadMergeRequests(); err != nil {
		fmt.Fprintf(os.Stderr, "warning: failed to preload merge requests in %s: %v — falling back to per-polecat bd list\n", rigName, err)
	}

	polecatNames, err := listPolecatDirectoryNames(r.Path)
	if err != nil {
		return fmt.Errorf("listing polecats in %s: %w", rigName, err)
	}

	// One session read for the whole sweep. A failed read proves no seat
	// session-less, so every polecat then gets the full check.
	sessions, sessionErr := loadPolecatSessionSet(townRegistry(), newPoolSessionLister())
	if sessionErr != nil {
		fmt.Fprintf(os.Stderr, "warning: failed to list tmux sessions: %v — every seat gets the full check\n", sessionErr)
	}

	// The record is the seat's own account of its turn, and the batch's
	// record-only shortcut reads it alone (gt-1qmign).
	townRoot := filepath.Dir(r.Path)
	record := func(rigName, polecatName string, beadFields *beads.AgentFields) (*beads.AgentFields, error) {
		return townSeatAgentFields(townRoot, rigName, polecatName, beadFields)
	}

	statuses := make([]RecoveryStatus, 0, len(polecatNames))
	for _, polecatName := range polecatNames {
		p, err := mgr.Get(polecatName)
		if err != nil {
			// Vanished between the directory listing and mgr.Get (e.g. nuked
			// mid-sweep) — not this sweep's job to report on a polecat that no
			// longer exists.
			continue
		}
		if sessionErr == nil {
			if idle, ok := recoveryBatchRecordShortcut(sessions, rigName, polecatName, p, record); ok {
				statuses = append(statuses, idle)
				continue
			}
		}
		statuses = append(statuses, checkRecoveryForPolecat(bd, r, rigName, polecatName, p, polecatCheckRecoveryBatchReconcile))
	}

	if polecatCheckRecoveryBatchJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(statuses)
	}

	for _, status := range statuses {
		renderCheckRecoveryText(os.Stdout, status)
		fmt.Fprintln(os.Stdout)
	}
	return nil
}

// recoveryBatchRecordRead answers a seat's agent fields from its intent record.
// The batch calls it with nil bead fields, so the record alone decides, and a
// nil or failed answer sends the seat to the full check. A test replaces it to
// drive the record's answer.
type recoveryBatchRecordRead func(rigName, polecatName string, beadFields *beads.AgentFields) (*beads.AgentFields, error)

// recoveryBatchRecordShortcut answers a polecat from its seat record alone: the
// record is read with nil bead fields, so no preloaded agent bead and no
// per-directory probe is involved. A record that cannot be read, or that is
// silent (nil fields), sends the seat to the full check. A record that
// recoveryBatchIdle does not clear reports its agent state in its reason. The
// record carries no merge-request or push state, so ActiveMR, PushFailed and
// MRFailed read empty and nothing from a bead is copied into the answer.
func recoveryBatchRecordShortcut(sessions polecatSessionSet, rigName, polecatName string, p *polecat.Polecat, record recoveryBatchRecordRead) (RecoveryStatus, bool) {
	if p.Issue != "" {
		return RecoveryStatus{}, false
	}
	fields, err := record(rigName, polecatName, nil)
	if err != nil || fields == nil {
		return RecoveryStatus{}, false
	}
	_, hasSession := sessions.lookup(rigName, polecatName)
	if !recoveryBatchIdle(fields, hasSession) {
		return RecoveryStatus{Rig: rigName, Polecat: polecatName, Reason: "record-state-" + fields.AgentState}, false
	}
	return idleRecoveryStatus(rigName, polecatName, p, fields), true
}

// recoveryBatchIdle reports whether the seat's fields alone clear it: nothing
// is on the hook, no session is alive, the agent state is done or idle, and the
// recorded cleanup status is clean with no active MR and no failed MR.
// Fields recording anything else, or no cleanup status, go to the full check,
// which probes the worktree.
func recoveryBatchIdle(fields *beads.AgentFields, hasSession bool) bool {
	if fields == nil || hasSession || fields.HookBead != "" {
		return false
	}
	if !polecat.CleanupStatus(fields.CleanupStatus).IsSafe() || fields.ActiveMR != "" || fields.MRFailed {
		return false
	}
	state := beads.AgentState(fields.AgentState)
	return state == beads.AgentStateDone || state == beads.AgentStateIdle
}

// idleRecoveryStatus is the check-recovery report for a seat recoveryBatchIdle
// cleared: the one the full check gives an idle, clean polecat, with the
// idle-from-agent-bead reason so a reader can tell which path answered.
func idleRecoveryStatus(rig, name string, p *polecat.Polecat, fields *beads.AgentFields) RecoveryStatus {
	branch := p.Branch
	if branch == "" {
		branch = fields.Branch
	}
	return RecoveryStatus{
		Rig:                  rig,
		Polecat:              name,
		CleanupStatus:        polecat.CleanupStatus(fields.CleanupStatus),
		CleanupStatusSource:  polecat.CleanupStatusSourceRecorded,
		Verdict:              polecat.WorkstateVerdictSafeToNuke,
		Reason:               "idle-from-agent-bead",
		Reusable:             true,
		SafeToNuke:           true,
		NeedsRecovery:        false,
		CountsTowardCapacity: false,
		ReuseStatus:          "idle-" + fields.CleanupStatus,
		Branch:               branch,
		Issue:                p.Issue,
		MQStatus:             "not_required",
	}
}

// checkRecoveryForPolecat computes one polecat's RecoveryStatus. It is the
// per-polecat body both runPolecatCheckRecovery (a single polecat) and
// runPolecatCheckRecoveryBatch (every polecat in a rig, sharing one bd instance
// and its preloaded merge requests) drive; the two callers differ only in how
// many times they call it.
func checkRecoveryForPolecat(bd recoveryBeads, r *rig.Rig, rigName, polecatName string, p *polecat.Polecat, reconcileCleanup bool) RecoveryStatus {
	return checkRecoveryForPolecatWith(sandboxSeatEnv{probe: sandboxSeatProbeWithPhase(filepath.Dir(r.Path), nil, session.GatewaySandboxPhase)}, bd, r, rigName, polecatName, p, reconcileCleanup)
}

// checkRecoveryForPolecatWith is checkRecoveryForPolecat with the sandbox probe
// passed in: a running sandbox seat's host worktree is a stale leftover, so its
// git facts come from the gateway and the host clone is never measured
// (gt-qq6rg.2). A seat whose sandbox the gateway affirms gone is judged from
// what survives on the host, its worktree or the shared repo's branch ref
// (gt-zgoo3).
func checkRecoveryForPolecatWith(sandboxEnv sandboxSeatEnv, bd recoveryBeads, r *rig.Rig, rigName, polecatName string, p *polecat.Polecat, reconcileCleanup bool) RecoveryStatus {
	assignee := fmt.Sprintf("%s/polecats/%s", rigName, polecatName)
	// The intent record decides the seat's agent fields; an unreadable record
	// refuses the check below rather than letting a bead or a git guess stand in
	// for it. A silent record gives the check no fields.
	fields, seatErr := sandboxEnv.readSeatFields(filepath.Dir(r.Path), rigName, polecatName, nil)
	var sandboxLive polecat.LiveGitState
	sandboxed := false
	// sandboxGone records the gateway's affirmative answer before the host
	// worktree is measured: the lost-work rule reads it even when the
	// measurement itself fails closed (gt-zgoo3).
	sandboxGone := false
	if fields != nil && sandboxEnv.probe != nil {
		sandboxLive, sandboxed = sandboxEnv.probe(strings.TrimSpace(fields.Agent), polecatSessionNameIn(rigName, polecatName))
		if sandboxed {
			sandboxGone = sandboxLive.Source == polecat.GitStateSourceLive
			sandboxLive = sandboxEnv.judgeGoneSeat(sandboxLive, p.ClonePath, r.Path, strings.TrimSpace(fields.Branch))
		}
	}

	status := RecoveryStatus{
		Rig:          rigName,
		Polecat:      polecatName,
		Branch:       p.Branch,
		Issue:        p.Issue,
		SandboxPhase: sandboxLive.SandboxPhase,
	}
	if seatErr != nil {
		// An unreadable record decides nothing about the seat, so it blocks
		// recovery rather than letting the bead or a git guess answer for it.
		status.CleanupStatus, status.ReuseStatus = polecat.CleanupUnknown, "idle-recovery-needed"
		status.NeedsRecovery, status.Verdict = true, polecat.WorkstateVerdictNeedsRecovery
		status.Reason = "seat_record lookup_error: " + seatErr.Error()
		status.SafeToNuke, status.Reusable, status.CountsTowardCapacity = false, false, true
		status.Blockers = append(status.Blockers, status.Reason)
		return status
	}
	beadTerminal := isAssignedBeadTerminal(bd, status.Issue)
	// targetRefs is resolved once below, inside whichever branch actually
	// applies (no-agent-bead vs. agent-bead-found) — the agent-bead-found
	// branch has an extra sourceHint input, so resolving it here unconditionally
	// used to mean the agent-bead-found branch immediately discarded and
	// recomputed it, paying for recoveryTargetRefs' bd lookups (including a
	// FindMRForBranchAny call) twice per check-recovery invocation (gt-ct3).
	var targetRefs []string
	var targetRefLookupFailed bool
	var mrForBranch *beads.Issue
	var mrForBranchErr error
	var input polecat.WorkstateInput
	// gt-2h6: a worktree directory that is structurally gone (not merely a
	// git command that failed) can never self-report a fresh CleanupStatus,
	// so a missing/unknown status here must not permanently veto recovery.
	// See ResolveIgnoreCleanupStatus for the full gating rationale.
	worktreeStructurallyMissing := polecat.IsStructuralWorktreeError(polecat.VerifyWorktreeExists(p.ClonePath))
	facts := polecat.WorkstateFacts{State: p.State, CleanupStatus: polecat.CleanupUnknown, Branch: p.Branch, HookBeadSafe: true, WorktreeStructurallyMissing: worktreeStructurallyMissing}
	var gitState *GitState
	var gitErr error
	gitStateLoaded := false
	loadGitState := func() {
		if gitStateLoaded {
			return
		}
		if sandboxed {
			gitState, gitErr = sandboxSeatGitState(sandboxLive)
		} else {
			gitState, gitErr = getGitStateWithTargets(p.ClonePath, targetRefs)
		}
		gitStateLoaded = true
	}

	if fields == nil {
		targetRefs, targetRefLookupFailed, mrForBranch, mrForBranchErr = recoveryTargetRefs(bd, status.Issue, status.ActiveMR, status.Branch)
		// No seat record answers - fall back to a live git check.
		//
		// gt-14a: this branch must not derive a confident CleanupClean straight
		// from a narrow local git check ("no dirty files, no stash, no
		// unpushed commits" => clean). That is exactly the gitSafe-implies-clean
		// promotion gt-7kr (d32b9f5) removed from workstateInputForPolecat in
		// manager.go. A silent record means hook_bead, active_mr and push/mr
		// failure flags are all unverifiable here, not that they're absent;
		// treating that as "clean" reintroduced the fail-open for this code path
		// specifically. facts.CleanupStatus already defaults to CleanupUnknown,
		// which NewWorkstateInput/DecideWorkstate correctly fail closed on, so
		// leave it there and only use live git facts as supplementary evidence,
		// same as the record-answered branch below does via
		// applyGitStateToWorkstateFacts.
		//
		// Still honor mgr.Get's canonical hooked-issue detection without a record
		// to read hook_bead from, so a silent record does not drop the hook-bead
		// safety signal either. Treat any resolved hook bead as unconditionally
		// unsafe here (rather than looking it up via hookBeadSafeForCleanup): the
		// record is silent, so a bd lookup used to decide "safe" would be trusting
		// the same unreliable data source this branch exists to distrust.
		if hookBead := recoveryHookBead(bd, assignee, nil, nil, p); hookBead != "" {
			facts.HookBead = hookBead
			facts.HookBeadSafe = false
		}
		// Read straight off p.Issue, so it stands even when no seat record
		// answers (gt-pldt).
		facts.AssignedBeadTerminal = beadTerminal
		loadGitState()
		applyGitStateToWorkstateFacts(&facts, p.ClonePath, gitState, gitErr)
		applyWorkLandedToWorkstateFacts(&facts, nil, p.ClonePath, r.Path, bd, facts.HookBead, p.Branch)
		input = polecat.NewWorkstateInput(facts)
	} else {
		// Use the seat's record fields, then overlay direct git and MQ facts.
		// gt-ui2x: a record answer never opens the missing-cleanup hatch, so
		// facts.AgentBeadRead stays false here.
		facts.CleanupStatus = polecat.CleanupStatus(fields.CleanupStatus)
		status.ActiveMR = fields.ActiveMR
		facts.ActiveMR = fields.ActiveMR
		// The record's hook_bead is the hook reference. The agent bead's HookBead
		// column is no longer written, so it does not override the record
		// (ruling 2026-12-01).
		hookBead := recoveryHookBead(bd, assignee, nil, fields, p)
		hookDisposition := hookBeadSafeForCleanup(bd, hookBead)
		sourceHint := agentSourceIssueHint(status.Issue, fields)
		targetRefs, targetRefLookupFailed, mrForBranch, mrForBranchErr = recoveryTargetRefs(bd, status.Issue, status.ActiveMR, status.Branch, sourceHint)
		if status.Issue == "" && sourceHint != "" {
			status.Issue = sourceHint
		}
		if !beadTerminal && sourceHint != "" {
			beadTerminal = isAssignedBeadTerminal(bd, sourceHint)
		}
		applyHookDispositionToWorkstateFacts(&facts, hookBead, hookDisposition)
		// A paused seat's blocked hook can be one the queue took back; the
		// nuke gate already reads that handback as clearable, so recovery must
		// not keep reporting hook-still-set for work the seat no longer holds
		// (gt-srtykn).
		facts.HookHandedBack = recoveryHookHandedBack(bd, hookBead, fields.AgentState, assignee, hookDisposition)
		facts.MRFailed = fields.MRFailed
		partialSpawn, diagnostic := partialSpawnWithoutDurableHook(bd, fields, assignee, status.Issue)
		if diagnostic != "" {
			status.Diagnostics = append(status.Diagnostics, diagnostic)
		}
		activeMRAssessment := polecat.ActiveMRAssessment{}
		if fields.ActiveMR != "" {
			var gitSafe bool
			if sandboxed {
				gitSafe = sandboxSeatGitSafe(sandboxLive)
			} else {
				gitSafe = activeMRGitSafeForWorktree(p.ClonePath)
			}
			// hq-kr3hm: a dangling active_mr used to report PENDING_MR forever,
			// telling an agent to PRESERVE a polecat whose work already landed.
			// The landed probe is what separates "gone and finished" from
			// "gone and still at risk" — see AssessActiveMRWithLandedEvidence.
			activeMRAssessment = polecat.AssessActiveMRWithLandedEvidence(bd, polecat.ActiveMRInput{
				ActiveMR:        fields.ActiveMR,
				SourceIssueHint: sourceHint,
				RequireGitSafe:  true,
				GitSafe:         gitSafe,
			}, func() polecat.LandedEvidence {
				if sandboxed {
					return polecat.LandedEvidence{} // the host clone says nothing about what a sandbox pushed
				}
				return polecat.ProbeWorkLandedOnRef(p.ClonePath, status.Branch, "origin")
			})
			if status.Issue == "" && activeMRAssessment.SourceIssue != "" {
				status.Issue = activeMRAssessment.SourceIssue
			}
			if activeMRAssessment.SourceTerminal {
				facts.ActiveMRSourceTerminal = true
			}
			if activeMRAssessment.Pending {
				facts.ActiveMRBlocker = activeMRAssessment.Reason
			}
		}
		facts.PartialSpawnWithoutDurableHook = partialSpawn
		// Settled here, before the ignore-gate diagnostic below reads
		// facts.WorkTerminal(), so that diagnostic and the classifier agree;
		// the MQ verdict reads this one fact as submission evidence, so a
		// terminal hook bead or active-MR source is not folded in (gt-pldt).
		facts.AssignedBeadTerminal = beadTerminal
		// gt-hsg: cleanup-status ignoring for BOTH the "partial spawn never
		// durably hooked" case and the "stale dirty status, live facts prove
		// safe" case used to be decided here, ad hoc, with the partial-spawn
		// branch setting IgnoreCleanupStatus unconditionally — never checking
		// hookSafe/activeMRSafe/gitSafe at all. That is precisely the
		// ungated fail-open promotion gt-7kr removed from manager.go,
		// reintroduced here under a different precondition. Load git state
		// unconditionally and let NewWorkstateInput's single, shared
		// ResolveIgnoreCleanupStatus gate decide from the full fact set
		// instead of duplicating (and drifting from) that policy here.
		loadGitState()
		applyGitStateToWorkstateFacts(&facts, p.ClonePath, gitState, gitErr)
		if !sandboxed {
			applyWorkLandedToWorkstateFacts(&facts, nil, p.ClonePath, r.Path, bd, facts.HookBead, p.Branch)
		} else if sandboxGone {
			// The record may name no branch; the host judgement above resolved
			// the one the sandbox pushed, so the lost-work check asks origin
			// about that branch instead of the blank record (gt-pemnyi).
			applySandboxLostWorkFacts(&facts, sandboxEnv, bd, r.Path, polecat.SandboxSeatFieldsWithBranch(fields, sandboxLive), hookBead, sourceHint, polecatName)
		}
		// gt-ivvgu: this diagnostic used to call ResolveIgnoreCleanupStatus
		// directly with hand-computed predicates (partialSpawn,
		// worktreeStructurallyMissing, hookDisposition.Safe,
		// !activeMRAssessment.Pending, directGitSafe) — a second, drifting copy
		// of the fail-closed policy NewWorkstateInput already resolves from the
		// same facts. Build the input first and read its verdict instead, so the
		// diagnostic and the classifier can never disagree.
		input = polecat.NewWorkstateInput(facts)
		if !facts.CleanupStatus.IsSafe() {
			// claude-41j.1 D9 splits this diagnostic in two, because the record
			// can now be ignored for either of two reasons: a live git probe
			// answered and superseded a git-derived status, or the narrow
			// partial-spawn/gone-worktree/agent-bead-read hatches resolved a
			// missing one.
			switch {
			case !polecat.RecordedCleanupBlocks(facts.CleanupStatus, facts.GitStateSource):
				status.Diagnostics = append(status.Diagnostics, fmt.Sprintf("ignored_cleanup_status=%s cleanup_status_source=%s git_state_source=%s live_git_supersedes=recorded", facts.CleanupStatus, polecat.CleanupStatusSourceRecorded, facts.GitStateSource))
			case input.IgnoreCleanupStatus:
				status.Diagnostics = append(status.Diagnostics, fmt.Sprintf("ignored_cleanup_status=%s partial_spawn=%v worktree_missing=%v seat_record=answered direct_git_state=safe work_ref=terminal", facts.CleanupStatus, facts.PartialSpawnWithoutDurableHook, facts.WorktreeStructurallyMissing))
			}
		}
	}

	status.CleanupStatus = input.CleanupStatus
	applyMQFactsToWorkstateInput(&input, &status, bd, p.ClonePath, targetRefs, targetRefLookupFailed, gitState, gitErr, mrForBranch, mrForBranchErr)
	disposition := polecat.DecideWorkstate(input)
	// The workstate verdict does not model the agentpause marker, so overlay the
	// same park refusal `gt polecat list` applies (WithParked) or a parked seat
	// reports reusable here while the allocator refuses it (gt-b2jk0).
	// WithParked only clears Reusable and rewords Reason/ReuseStatus/Blockers:
	// verdict, safe_to_nuke, needs_recovery and counts_toward_capacity stay as
	// DecideWorkstate computed them.
	if reason, parked := polecat.ParkedReuseBlocker(filepath.Dir(r.Path), rigName, polecatName); parked {
		disposition = disposition.WithParked(reason)
	}
	applyWorkstateDispositionToRecoveryStatus(&status, disposition)

	if reconcileCleanup {
		reconcileCleanupStatusIfSafe(&status, filepath.Dir(r.Path), polecatIntentSeat(rigName, polecatName), p, fields)
	}

	return status
}

// renderCheckRecoveryText writes the human-readable check-recovery report for
// status. It must switch on exactly the same status.Verdict value the JSON
// encoder marshals (see runPolecatCheckRecovery) — gt-u4x was a live divergence
// where this switch had no case for WorkstateVerdictWorking and silently fell
// into a "default means SAFE_TO_NUKE" branch, printing a false clearance for
// an actively working polecat while --json on the same struct, same instant,
// correctly reported verdict=WORKING/safe_to_nuke=false. Any verdict without
// an explicit case below must fail closed (NOT render as SAFE_TO_NUKE) so a
// future new verdict can't silently reintroduce that split.
func renderCheckRecoveryText(w io.Writer, status RecoveryStatus) {
	fmt.Fprintf(w, "%s\n\n", style.Bold.Render(fmt.Sprintf("Recovery Status: %s/%s", status.Rig, status.Polecat)))
	cleanup := string(status.CleanupStatus)
	if status.CleanupStatusSource != "" {
		// The recorded hint is labeled where a human reads it, not only in
		// the JSON: an unlabeled cleanup_status reads like live state.
		cleanup += " (" + status.CleanupStatusSource + ")"
	}
	if status.GitStateSource != "" {
		cleanup += " git=" + status.GitStateSource
		if status.GitStateReason != "" {
			cleanup += " (" + status.GitStateReason + ")"
		}
	}
	fmt.Fprintf(w, "  Cleanup Status:  %s\n", cleanup)
	if status.Branch != "" {
		fmt.Fprintf(w, "  Branch:          %s\n", status.Branch)
	}
	if status.Issue != "" {
		fmt.Fprintf(w, "  Issue:           %s\n", status.Issue)
	}
	if status.ActiveMR != "" {
		fmt.Fprintf(w, "  Active MR:       %s\n", status.ActiveMR)
	}
	if len(status.Diagnostics) > 0 {
		fmt.Fprintf(w, "  Diagnostics:     %s\n", strings.Join(status.Diagnostics, "; "))
	}
	fmt.Fprintln(w)

	switch status.Verdict {
	case polecat.WorkstateVerdictNeedsMQSubmit:
		fmt.Fprintf(w, "  Verdict:         %s\n", style.Warning.Render("NEEDS_MQ_SUBMIT"))
		fmt.Fprintf(w, "  MQ Status:       %s\n", status.MQStatus)
		fmt.Fprintln(w)
		fmt.Fprintf(w, "  %s Work is pushed but was never submitted to the merge queue.\n", style.Warning.Render("⚠"))
		fmt.Fprintln(w, "  Submit to MQ before cleanup, or the branch will be orphaned.")
	case polecat.WorkstateVerdictPendingMR:
		fmt.Fprintf(w, "  Verdict:         %s\n", style.Warning.Render("PENDING_MR"))
		fmt.Fprintln(w)
		fmt.Fprintln(w, "  Work is waiting on an active merge request; preserve this polecat until it lands.")
	case polecat.WorkstateVerdictSubmitted:
		fmt.Fprintf(w, "  Verdict:         %s\n", style.Success.Render("SUBMITTED"))
		fmt.Fprintln(w)
		fmt.Fprintln(w, "  Work is submitted for landing and the landing worker owns it. Leave this polecat alone — nothing to recover, nothing to restart.")
		if len(status.Blockers) > 0 {
			// Report-only: the verdict does not refuse on these, but landing
			// reads the pushed branch, so a reader should see what a live
			// probe measured in the worktree without re-probing by hand.
			fmt.Fprintln(w)
			fmt.Fprintln(w, "  Reported, not refused (landing reads the pushed branch):")
			for _, blocker := range status.Blockers {
				fmt.Fprintf(w, "    - %s\n", blocker)
			}
		}
	case polecat.WorkstateVerdictNeedsRecovery:
		fmt.Fprintf(w, "  Verdict:         %s\n", style.Error.Render("NEEDS_RECOVERY"))
		if status.Reason != "" {
			// The predicate family the classifier used, so the text names the
			// same thing --json's reason field does (gt-3r1h).
			fmt.Fprintf(w, "  Reason:          %s\n", status.Reason)
		}
		fmt.Fprintln(w)
		if len(status.Blockers) > 0 {
			fmt.Fprintf(w, "  %s Cleanup refused by these predicate(s):\n", style.Warning.Render("⚠"))
			for _, blocker := range status.Blockers {
				fmt.Fprintf(w, "    - %s\n", blocker)
			}
			if len(status.RecoveryActions) > 0 {
				fmt.Fprintln(w)
				fmt.Fprintln(w, "  Recovery action(s):")
				for _, action := range status.RecoveryActions {
					fmt.Fprintf(w, "    - %s\n", action)
				}
			}
		} else {
			// DecideWorkstate names a blocker for every refusal
			// (WorkstateDisposition.Blockers), so a status that reaches here
			// was assembled without it. Report that gap concretely instead of
			// the former "refused by an unknown recovery predicate", which
			// told the reader nothing and forced an escalation every time
			// (gt-3r1h).
			fmt.Fprintf(w, "  %s Cleanup refused, but this status names no blocker (reason=%q).\n", style.Warning.Render("⚠"), status.Reason)
			fmt.Fprintln(w, "  DecideWorkstate names a blocker for every refusal, so this status did not come from it. Report the gap before acting.")
		}
		fmt.Fprintln(w, "  Escalate for recovery before cleanup.")
	case polecat.WorkstateVerdictWorking:
		fmt.Fprintf(w, "  Verdict:         %s\n", style.Error.Render("WORKING"))
		fmt.Fprintln(w)
		fmt.Fprintf(w, "  %s Polecat is actively working; NOT safe to nuke.\n", style.Warning.Render("⚠"))
		if len(status.Blockers) > 0 {
			fmt.Fprintln(w, "  Blocker(s):")
			for _, blocker := range status.Blockers {
				fmt.Fprintf(w, "    - %s\n", blocker)
			}
		}
	case polecat.WorkstateVerdictSafeToNuke:
		fmt.Fprintf(w, "  Verdict:         %s\n", style.Success.Render("SAFE_TO_NUKE"))
		if status.Reason != "" {
			// Same field --json reports: "landed" tells the reader the seat was
			// cleared by landing evidence, not by finding nothing to clear.
			fmt.Fprintf(w, "  Reason:          %s\n", status.Reason)
		}
		if status.MQStatus != "" {
			fmt.Fprintf(w, "  MQ Status:       %s\n", status.MQStatus)
		}
		fmt.Fprintln(w)
		fmt.Fprintf(w, "  %s Safe to nuke - no work at risk.\n", style.Success.Render("✓"))
	default:
		fmt.Fprintf(w, "  Verdict:         %s\n", style.Error.Render(status.Verdict))
		fmt.Fprintln(w)
		fmt.Fprintf(w, "  %s Unrecognized verdict %q — treating as NOT safe to nuke. Escalate.\n", style.Warning.Render("⚠"), status.Verdict)
	}
}

// applyHookDispositionToWorkstateFacts installs the live classification of a
// hook reference on the facts the classifier reads. The four fields are one
// answer, and a set half-copied by hand is how the reference gets read as if
// it were the bead (gt-eqiid).
func applyHookDispositionToWorkstateFacts(facts *polecat.WorkstateFacts, hookBead string, d polecat.HookBeadDisposition) {
	facts.HookBead = hookBead
	facts.HookBeadSafe = d.Safe
	facts.HookBeadTerminal = d.Terminal
	facts.HookBeadSubmitted = d.Submitted
}

// applyWorkLandedToWorkstateFacts records the landing evidence for the leftover
// commits of the worktree at worktreePath (gt-jol0i). Bead choice and the
// landed probe live in polecat.ApplyWorkLanded, which the reuse gate calls too;
// this only opens the worktree, so every caller of the verdict asks one
// predicate. rigPath is the seat's rig root, whose config names its landing
// target.
func applyWorkLandedToWorkstateFacts(facts *polecat.WorkstateFacts, open workLandedOpener, worktreePath, rigPath string, store polecat.IssueReader, hookBead, branch string) {
	if worktreePath == "" {
		return
	}
	if open == nil {
		open = openWorkLandedGit
	}
	polecat.ApplyWorkLanded(facts, open(worktreePath), store, rigPath, hookBead, branch)
}

// applyLiveWorkLandedToWorkstateFacts is applyWorkLandedToWorkstateFacts for a
// seat whose git facts may or may not have been measured. Landed evidence only
// clears commits a live probe counted: on recorded or unknown facts there is no
// measured leftover to explain, and a landed head would waive an unmeasured
// status. The list path (buildPolecatInventoryItem) and the pool's seat read
// (poolPolecatSeatStateWith) both call this, so a seat is counted the way the
// list shows it (gt-wfxa2).
func applyLiveWorkLandedToWorkstateFacts(facts *polecat.WorkstateFacts, open workLandedOpener, worktreePath, rigPath string, store polecat.IssueReader, hookBead, branch string) {
	if facts.GitStateSource != polecat.GitStateSourceLive {
		return
	}
	applyWorkLandedToWorkstateFacts(facts, open, worktreePath, rigPath, store, hookBead, branch)
}

// workLandedOpener opens the repository the landed probe reads; tests supply
// one over a modeled repository.
type workLandedOpener func(worktreePath string) land.WorkLandedRepo

func openWorkLandedGit(worktreePath string) land.WorkLandedRepo { return git.NewGit(worktreePath) }

func applyGitStateToWorkstateFacts(facts *polecat.WorkstateFacts, worktreePath string, gitState *GitState, gitErr error) {
	// claude-41j.1 D9: the git facts applied here are a live measurement, and
	// the verdict now re-derives from them — the recorded cleanup_status is
	// demoted to a hint (polecat.RecordedCleanupBlocks). Label the provenance
	// before any early return, including the clean case: "the probe ran and
	// found nothing" is exactly the answer that supersedes a stale record.
	facts.GitStateSource = polecat.GitStateSourceLive
	if gitErr != nil {
		facts.GitCheckFailed = true
		facts.GitCheckFailedReason = recoveryGitStateBlocker(worktreePath, gitState, gitErr)
		facts.GitStateSource = polecat.GitStateSourceUnknown
		return
	}
	if gitState != nil && gitState.PreservationCheckFailed {
		facts.GitCheckFailed = true
		facts.GitCheckFailedReason = fmt.Sprintf("git_state=unknown path=%s: unpushed-commit check failed: %s", worktreePath, gitState.PreservationCheckFailure)
		facts.GitStateSource = polecat.GitStateSourceUnknown
		return
	}
	if gitState == nil || gitState.Clean {
		return
	}
	if gitState.UnpushedCommits > 0 {
		facts.UnpushedCommits = gitState.UnpushedCommits
	}
	if gitState.StashCount > 0 {
		facts.StashCount = gitState.StashCount
	}
	if len(gitState.UncommittedFiles) > 0 {
		facts.GitDirty = true
		facts.GitDirtyReason = fmt.Sprintf("git_state=has_uncommitted uncommitted_files=%d", len(gitState.UncommittedFiles))
	}
	// A state that says it is not clean while naming no counted fact still has
	// to block. It is reachable through the sandbox seat's host answer, whose
	// LiveGitState carries the dirt flag but no file paths; a host measurement
	// (gitStateOf) always names the fact that cleared Clean, so no host-seat
	// verdict changes today. The guard stays unconditional: any future state
	// that reports "not clean" without a counted fact must block rather than
	// pass (gt-zgoo3).
	if !gitState.Clean && facts.UnpushedCommits == 0 && facts.StashCount == 0 && !facts.GitDirty {
		facts.GitDirty = true
		facts.GitDirtyReason = "git_state=has_uncommitted"
	}
}

// mrForBranch/mrForBranchErr is the FindMRForBranchAny(status.Branch) result
// the caller already resolved via recoveryTargetRefs. FindMRForBranchAny scans
// every gt:merge-request bead in the rig's Dolt db, so reusing it here instead
// of querying again saves a second full scan on every check-recovery call for
// a branch with submittable work (gt-ct3).
//
// bd is taken as issueShower rather than *beads.Beads because that is all this
// needs (one Show call): a nil *beads.Beads converts to a NON-nil interface and
// then reaches isMQNotRequiredSource's nil guard as a live pointer, so the
// guard passes and Show is called on a nil receiver. Narrowing the parameter to
// the interface keeps that guard meaningful and lets tests inject a fake.
//
// The assigned-bead terminality is read off the input rather than passed in as
// its own argument: it is a fact about the bead, and a caller-free parameter
// slot is somewhere a wider notion of "terminal work ref" can be handed in
// unnoticed — that is exactly how the MQ verdict widened to "submitted" for a
// terminal hook bead (gt-pldt).
func applyMQFactsToWorkstateInput(input *polecat.WorkstateInput, status *RecoveryStatus, bd issueShower, worktreePath string, targetRefs []string, targetRefLookupFailed bool, gitState *GitState, gitErr error, mrForBranch *beads.Issue, mrForBranchErr error) {
	if status.Branch == "" {
		return
	}
	input.MQCheckRequired = true
	input.HasSubmittableWork = hasSubmittableWorkForRecovery(worktreePath, targetRefs, gitState, gitErr)
	input.MQNotRequired = isMQNotRequiredSource(bd, status.Issue)
	if targetRefLookupFailed {
		input.MQLookupFailed = true
	}
	if !input.HasSubmittableWork || input.MQNotRequired || input.AssignedBeadTerminal {
		return
	}
	if mrForBranchErr != nil {
		input.MQLookupFailed = true
		return
	}
	input.MRSubmitted = mrForBranch != nil
}

func applyWorkstateDispositionToRecoveryStatus(status *RecoveryStatus, disposition polecat.WorkstateDisposition) {
	status.Verdict = disposition.Verdict
	status.Reason = disposition.Reason
	status.Reusable = disposition.Reusable
	status.SafeToNuke = disposition.SafeToNuke
	status.NeedsRecovery = disposition.NeedsRecovery
	status.NeedsMQSubmit = disposition.NeedsMQSubmit
	status.CountsTowardCapacity = disposition.CountsTowardCapacity
	status.ReuseStatus = disposition.ReuseStatus
	status.MQStatus = disposition.MQStatus
	status.Blockers = disposition.Blockers
	// Provenance travels with the verdict everywhere it is reported, so a
	// consumer of check-recovery output can tell the recorded cleanup hint from
	// the live git measurement behind a verdict (claude-41j.1 D9).
	status.CleanupStatusSource = disposition.CleanupStatusSource
	status.GitStateSource = disposition.GitStateSource
	status.GitStateReason = disposition.GitStateReason
	// Only a verdict that actually refuses carries recovery actions. SUBMITTED
	// and WORKING report their blockers report-only (liveGitRiskBlockers), and
	// synthesizing "preserve ... before cleanup" out of those would tell a
	// --json consumer to recover a seat the same status says to leave alone
	// (gt-eqiid).
	if disposition.NeedsRecovery {
		status.RecoveryActions = recoveryActionsForBlockers(disposition.Blockers)
	}
}

// recoveryBeads is the bead store check-recovery reads: the Client surface the
// check reads issues through, plus the merge-request lookup that is still a
// *Beads method. *beads.Beads and a beadsfake-backed test store both implement
// it.
type recoveryBeads interface {
	beads.Client
	FindMRForBranchAny(branch string) (*beads.Issue, error)
}

type issueShower interface {
	Show(issueID string) (*beads.Issue, error)
}

func cleanupStatusBlocker(status polecat.CleanupStatus) string {
	switch status {
	case polecat.CleanupClean:
		return ""
	case "":
		return "cleanup_status=<missing>"
	case polecat.CleanupUnknown:
		return "cleanup_status=unknown"
	default:
		return fmt.Sprintf("cleanup_status=%s", status)
	}
}

func cleanupStatusBlockerForRecovery(status polecat.CleanupStatus, partialSpawnWithoutHook bool) string {
	if partialSpawnWithoutHook && (status == "" || status == polecat.CleanupUnknown) {
		return ""
	}
	return cleanupStatusBlocker(status)
}

func agentHookBead(agentIssue *beads.Issue, fields *beads.AgentFields) string {
	if agentIssue != nil && agentIssue.HookBead != "" {
		return agentIssue.HookBead
	}
	if fields != nil {
		return fields.HookBead
	}
	return ""
}

// assignedIssueLookup is the direct-tracking-model query (status=hooked,
// assignee=<polecat>, plus the open/in_progress statuses it also covers)
// that manager.go's loadFromBeads treats as the primary source of truth for
// whether a polecat is actively holding work.
type assignedIssueLookup interface {
	GetAssignedIssue(assignee string) (*beads.Issue, error)
}

// recoveryHookBead resolves the hook-bead safety signal for check-recovery.
//
// gt-14a: agentHookBead only reads the legacy agent-bead hook_bead field,
// which the direct-tracking model (hq-l6mm5, see loadFromBeads in
// manager.go) no longer keeps populated for every polecat. Relying on it
// alone let a genuinely hooked, actively working polecat (status=hooked
// work bead, live session) read as unhooked here while mgr.Get's primary
// tier still saw it correctly — the hook-bead safety signal must not depend
// on a field that can be legitimately empty under the current dispatch
// model. Fall back to the polecat's own canonically-detected issue whenever
// mgr.Get classified it as actively working.
//
// gt-ido: those two signals both bottom out empty exactly when mgr.Get's own
// State/Issue read (p) is itself the thing that's stale or racing the
// direct-tracking bead update — the legacy field and the "trust p" fallback
// can agree on "" while a bead assigned to this polecat is still open/hooked.
// Re-derive the same direct-tracking fact manager.go's primary tier uses,
// independently, as a last-resort check before concluding there is truly no
// hook: it is the one signal here that isn't sourced from p.
func recoveryHookBead(bd assignedIssueLookup, assignee string, agentIssue *beads.Issue, fields *beads.AgentFields, p *polecat.Polecat) string {
	if hookBead := agentHookBead(agentIssue, fields); hookBead != "" {
		return hookBead
	}
	if p != nil && p.State == polecat.StateWorking && p.Issue != "" {
		return p.Issue
	}
	if bd != nil && assignee != "" {
		if issue, err := bd.GetAssignedIssue(assignee); err == nil && issue != nil {
			return issue.ID
		}
	}
	return ""
}

func activeMRGitSafeForWorktree(worktreePath string) bool {
	g := git.NewGit(worktreePath)
	branch, err := g.CurrentBranch()
	if err != nil || branch == "" {
		return false
	}
	status, err := g.CheckUncommittedWork()
	if err != nil || !status.CleanExcludingRuntime() || status.StashCount > 0 || status.UnpushedCommits > 0 {
		return false
	}
	pushed, unpushed, err := g.BranchPushedToRemote(branch, "origin")
	if err != nil {
		return false
	}
	return pushed && unpushed == 0
}

// classifyHookBeadRef resolves a hook-bead reference and classifies it, handing
// back the bead it resolved to so a caller that must act on the blocked one —
// rename moves a live assignment — does not read it a second time. The lookup
// stays here; the policy is polecat.ClassifyHookBead, so no path drifts from
// the Manager's (hookBeadSafeForWorkstate) or the nuke gate's reading of the
// same reference.
func classifyHookBeadRef(bd issueShower, hookBead string) (*beads.Issue, polecat.HookBeadDisposition) {
	if hookBead == "" {
		return nil, polecat.HookBeadDisposition{Safe: true}
	}
	if bd == nil {
		// Unverifiable, not absent: fail closed the way an unreadable bead does.
		return nil, polecat.HookBeadDisposition{Blocker: fmt.Sprintf("hook_bead=%s status=unverified", hookBead)}
	}
	issue, err := bd.Show(hookBead)
	return issue, polecat.ClassifyHookBead(hookBead, issue, err)
}

// hookBeadSafeForCleanup is classifyHookBeadRef's disposition, for callers that
// only need to know whether the reference blocks a cleanup.
func hookBeadSafeForCleanup(bd issueShower, hookBead string) polecat.HookBeadDisposition {
	_, disposition := classifyHookBeadRef(bd, hookBead)
	return disposition
}

// reconcileCleanupStatusIfSafe rewrites a stale cleanup_status to clean when
// the predicates allow it. The write is the seat's intent record, the same
// record gt done's cleanup self-report writes (recordCleanupStatusInIntent in
// internal/done), so no agent bead is involved.
func reconcileCleanupStatusIfSafe(status *RecoveryStatus, townRoot string, seat intent.Seat, p *polecat.Polecat, fields *beads.AgentFields) {
	previous, ok := cleanupStatusReconcileCandidate(status, p, fields)
	if !ok {
		return
	}
	// A seat this write cannot name is a failed reconcile, not a skipped one:
	// SetCleanupStatus on the zero seat would write a record the readers never
	// look up while the report claims the status is clean.
	if townRoot == "" || seat.Role == "" {
		failCleanupReconcile(status, cleanupReconcileFailedBlocker+": seat unavailable")
		return
	}
	if err := intent.SetCleanupStatus(townRoot, seat, string(polecat.CleanupClean), cleanupReconcileActor, time.Now()); err != nil {
		failCleanupReconcile(status, fmt.Sprintf("%s: %v", cleanupReconcileFailedBlocker, err))
		return
	}
	status.CleanupStatus = polecat.CleanupClean
	status.Reconciled = true
	status.Diagnostics = append(status.Diagnostics, fmt.Sprintf("reconciled_cleanup_status=clean previous=%s", previous))
}

// cleanupReconcileFailedBlocker is the blocker a failed cleanup_status
// reconcile adds. It is a constant because the recovery action for it is
// derived by matching that blocker, exactly as the stash action matches
// git_state=has_stash (gt-y6mhx).
const cleanupReconcileFailedBlocker = "cleanup_reconcile_failed"

// cleanupReconcileActor is the writer named to SetCleanupStatus. That write
// records no actor (gt-v8ivf9), so the value only keeps the call shaped like
// recordCleanupStatusInIntent's "gt done".
const cleanupReconcileActor = "gt polecat check-recovery"

// failCleanupReconcile turns a SAFE_TO_NUKE status into NEEDS_RECOVERY after a
// failed reconcile. The verdict flips together with the flags DecideWorkstate
// derived from the old verdict, or --json would report safe_to_nuke true beside
// needs_recovery true.
//
// The rest of the status is rebuilt to the shape a native NEEDS_RECOVERY
// carries for the same recorded cleanup_status — the cleanup predicate's block
// in DecideWorkstate: reason from cleanupStatusBlockReason, reuse_status
// idle-recovery-needed, counts_toward_capacity true, and the recovery actions
// for its blockers (gt-y6mhx).
func failCleanupReconcile(status *RecoveryStatus, blocker string) {
	status.NeedsRecovery = true
	status.Verdict = polecat.WorkstateVerdictNeedsRecovery
	status.Reason = cleanupStatusBlockReason(status.CleanupStatus)
	status.SafeToNuke = false
	status.Reusable = false
	status.CountsTowardCapacity = true
	status.ReuseStatus = "idle-recovery-needed"
	status.Blockers = append(status.Blockers, blocker)
	status.RecoveryActions = recoveryActionsForBlockers(status.Blockers)
}

// cleanupStatusBlockReason names a recorded cleanup_status the way
// DecideWorkstate's cleanup predicate does when it blocks on one, so a status
// this file rebuilds by hand reads like one the classifier produced
// (workstate.go: reason "cleanup-"+status, with a missing or unknown status
// reported as cleanup-unknown).
func cleanupStatusBlockReason(status polecat.CleanupStatus) string {
	if status == "" || status == polecat.CleanupUnknown {
		return "cleanup-unknown"
	}
	return "cleanup-" + string(status)
}

// cleanupStatusReconcileCandidate allows a reconcile only when the agent state
// is done (a turn-ended seat's record) or idle (the agent bead's, while the
// record is silent). Working, stuck and awaiting-gate refuse.
func cleanupStatusReconcileCandidate(status *RecoveryStatus, p *polecat.Polecat, fields *beads.AgentFields) (polecat.CleanupStatus, bool) {
	if status == nil || p == nil || fields == nil {
		return "", false
	}
	previous := polecat.CleanupStatus(fields.CleanupStatus)
	if previous == "" || previous == polecat.CleanupClean {
		return previous, false
	}
	agentState := beads.AgentState(fields.AgentState)
	if p.State != polecat.StateIdle || (agentState != beads.AgentStateDone && agentState != beads.AgentStateIdle) {
		return previous, false
	}
	if status.NeedsRecovery || status.Verdict != "SAFE_TO_NUKE" {
		return previous, false
	}
	if status.Branch != "" && status.MQStatus != "submitted" && status.MQStatus != "not_required" {
		return previous, false
	}
	return previous, true
}

func agentSourceIssueHint(currentIssue string, fields *beads.AgentFields) string {
	if currentIssue != "" {
		return currentIssue
	}
	if fields == nil {
		return ""
	}
	if fields.LastSourceIssue != "" {
		return fields.LastSourceIssue
	}
	return fields.HookBead
}

func partialSpawnWithoutDurableHook(bd issueShower, fields *beads.AgentFields, assignee, currentIssue string) (bool, string) {
	if bd == nil || fields == nil || fields.AgentState != "spawning" || fields.HookBead == "" || currentIssue != "" {
		return false, ""
	}
	issue, err := bd.Show(fields.HookBead)
	if err != nil || issue == nil {
		return false, ""
	}
	if (issue.Status == beads.StatusHooked && issue.Assignee == assignee) || issue.Assignee == assignee {
		return false, ""
	}
	return true, fmt.Sprintf("partial_spawn_without_durable_hook agent_state=%s hook_bead=%s hook_status=%s hook_assignee=%q", fields.AgentState, fields.HookBead, issue.Status, issue.Assignee)
}

func recoveryGitStateBlocker(worktreePath string, gitState *GitState, gitErr error) string {
	if gitErr != nil {
		return fmt.Sprintf("git_state=unknown path=%s: %v", worktreePath, gitErr)
	}
	if gitState == nil || gitState.Clean {
		return ""
	}
	if gitState.UnpushedCommits > 0 {
		return fmt.Sprintf("git_state=has_unpushed unpushed_commits=%d", gitState.UnpushedCommits)
	}
	if gitState.StashCount > 0 {
		return fmt.Sprintf("git_state=has_stash stash_count=%d", gitState.StashCount)
	}
	return fmt.Sprintf("git_state=has_uncommitted uncommitted_files=%d", len(gitState.UncommittedFiles))
}

func recoveryActionsForBlockers(blockers []string) []string {
	for _, blocker := range blockers {
		switch {
		case strings.HasPrefix(blocker, "git_state=has_stash"):
			return []string{"preserve branch-owned stash entries to auditable recovery refs before cleanup, then rerun check-recovery"}
		case strings.HasPrefix(blocker, cleanupReconcileFailedBlocker):
			// The recorded cleanup_status still blocks reuse: the write that
			// would have cleared it failed, so the seat stays at recovery
			// until an operator clears it by hand or makes the write succeed
			// (gt-y6mhx).
			return []string{"write cleanup_status=" + string(polecat.CleanupClean) + " on the agent bead (or rerun check-recovery --reconcile-cleanup once the write succeeds), then rerun check-recovery"}
		}
	}
	return nil
}

func activeMRBlocker(bd issueShower, mrID, sourceHint string, requireGitSafe, gitSafe bool) string {
	assessment := polecat.AssessActiveMR(bd, polecat.ActiveMRInput{
		ActiveMR:        mrID,
		SourceIssueHint: sourceHint,
		RequireGitSafe:  requireGitSafe,
		GitSafe:         gitSafe,
	})
	if assessment.Pending {
		return assessment.Reason
	}
	return ""
}

func hasSubmittableWorkForRecovery(worktreePath string, targetRefs []string, gitState *GitState, gitErr error) bool {
	return hasSubmittableWork(git.NewGit(worktreePath), targetRefs, gitState, gitErr)
}

// recoveryBranchGit is the git hasSubmittableWork reads.
type recoveryBranchGit interface {
	CurrentBranch() (string, error)
	BranchTargetStatus(localBranch, remote string, targets []string) (git.BranchPreservationStatus, error)
	BranchPushedToRemote(localBranch, remote string) (bool, int, error)
}

func hasSubmittableWork(g recoveryBranchGit, targetRefs []string, gitState *GitState, gitErr error) bool {
	branch, _ := g.CurrentBranch()
	if status, err := g.BranchTargetStatus(branch, "origin", targetRefs); err == nil {
		return status.UnpreservedPatchCount > 0
	}
	if branch, err := g.CurrentBranch(); err == nil && branch != "" && !isRecoveryBaseBranch(branch) {
		if pushed, _, err := g.BranchPushedToRemote(branch, "origin"); err == nil && pushed {
			return true
		}
	}
	return gitErr != nil || (gitState != nil && (gitState.UnpushedCommits > 0 || gitState.PreservationCheckFailed))
}

func isRecoveryBaseBranch(branch string) bool {
	return branch == "main" || branch == "master" || strings.HasPrefix(branch, "integration/")
}

// recoveryTargetRefs also returns the MR bead it found (if any) for branch,
// via FindMRForBranchAny, so callers that separately need "is there an MR
// for this branch" (e.g. applyMQFactsToWorkstateInput's submitted check) can
// reuse it instead of re-running the same lookup — FindMRForBranchAny scans
// every gt:merge-request bead in the rig's Dolt db, so repeating it per
// check-recovery invocation was a real, measured cost (gt-ct3).
func recoveryTargetRefs(bd recoveryBeads, issueID, activeMR, branch string, extraIssueIDs ...string) (refs []string, lookupFailed bool, mrForBranch *beads.Issue, mrForBranchErr error) {
	appendMRTarget := func(issue *beads.Issue) {
		if fields := beads.ParseMRFields(issue); fields != nil && fields.Target != "" {
			refs = append(refs, fields.Target)
		}
	}
	if bd != nil {
		if activeMR != "" {
			if issue, err := bd.Show(activeMR); err == nil {
				appendMRTarget(issue)
			} else if !errors.Is(err, beads.ErrNotFound) {
				lookupFailed = true
			}
		}
		if branch != "" {
			mrForBranch, mrForBranchErr = bd.FindMRForBranchAny(branch)
			if mrForBranchErr == nil {
				appendMRTarget(mrForBranch)
			} else if !errors.Is(mrForBranchErr, beads.ErrNotFound) {
				lookupFailed = true
			}
		}
		// sourceHint (the caller's extraIssueIDs) is frequently identical to
		// issueID (agentSourceIssueHint returns status.Issue verbatim whenever
		// it's non-empty) — dedupe before showing, or the same bead gets a
		// second bd subprocess call for no new information (gt-ct3).
		for _, candidateIssueID := range uniqueStrings(append([]string{issueID}, extraIssueIDs...)) {
			if candidateIssueID == "" {
				continue
			}
			if issue, err := bd.Show(candidateIssueID); err == nil {
				appendAttachmentTargets(&refs, issue)
			} else if !errors.Is(err, beads.ErrNotFound) {
				lookupFailed = true
			}
		}
	}
	return uniqueStrings(refs), lookupFailed, mrForBranch, mrForBranchErr
}

func appendAttachmentTargets(refs *[]string, issue *beads.Issue) {
	attachment := beads.ParseAttachmentFields(issue)
	if attachment == nil {
		return
	}
	appendBaseBranchVars(refs, attachment.FormulaVars)
	for _, value := range attachment.AttachedVars {
		appendBaseBranchVars(refs, value)
	}
}

func appendBaseBranchVars(refs *[]string, vars string) {
	for _, line := range strings.Split(vars, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok || strings.TrimSpace(key) != "base_branch" {
			continue
		}
		if value = strings.TrimSpace(value); value != "" {
			*refs = append(*refs, value)
		}
	}
}

func uniqueStrings(values []string) []string {
	seen := make(map[string]bool, len(values))
	var out []string
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}

// mrFinder is the subset of *beads.Beads that applyMQCheck needs. It lets us
// unit-test the verdict logic without a real bd binary.
type mrFinder interface {
	FindMRForBranchAny(branch string) (*beads.Issue, error)
}

// isAssignedBeadTerminal reports whether the polecat's assigned bead (if any)
// is in a terminal status (closed/tombstone). Returns false on any lookup
// failure — callers must only use this to *skip* further escalation, never to
// escalate, so a false negative is safe.
func isAssignedBeadTerminal(bd issueShower, issueID string) bool {
	if issueID == "" || bd == nil {
		return false
	}
	issue, err := bd.Show(issueID)
	if err != nil || issue == nil {
		return false
	}
	return beads.IssueStatus(issue.Status).IsTerminal()
}

// isMQNotRequiredSource reports whether the source bead intentionally bypasses
// the internal merge queue. The caller still gates this on SAFE_TO_NUKE so dirty
// or unpushed local work is never hidden by source metadata.
func isMQNotRequiredSource(bd issueShower, issueID string) bool {
	if issueID == "" || bd == nil {
		return false
	}
	issue, err := bd.Show(issueID)
	if err != nil || issue == nil {
		return false
	}
	attachment := beads.ParseAttachmentFields(issue)
	if attachment == nil {
		return false
	}
	if attachment.NoMerge || attachment.ReviewOnly {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(attachment.MergeStrategy), "local")
}

// applyMQCheck mutates status based on merge-queue state for the polecat's
// branch. If beadTerminal is true, the assigned bead is already closed, so
// there is nothing to submit and we leave the verdict as SAFE_TO_NUKE.
//
// This guard fixes the zombie-restart loop documented in bead aa-55d8:
// a closed "no-op audit" bead (e.g. aa-xtee) used to report NEEDS_MQ_SUBMIT
// forever, causing witness patrols to restart the polecat on every cycle.
func applyMQCheck(status *RecoveryStatus, bd mrFinder, beadTerminal, hasSubmittableWork, mqNotRequired bool) {
	if !hasSubmittableWork || mqNotRequired {
		// No commits/content ahead of the integration branch means gt done had
		// nothing to enqueue; treating that as missing MQ submission causes
		// recovery loops on no-op/report-only assignments.
		status.MQStatus = "not_required"
		return
	}
	if beadTerminal {
		// Work exists, but the bead is already terminal.
		status.MQStatus = "submitted"
		return
	}
	mr, mrErr := bd.FindMRForBranchAny(status.Branch)
	if mrErr != nil {
		// Can't verify MQ — fail closed until the queue state can be checked.
		status.MQStatus = "unknown"
		status.NeedsRecovery = true
		status.Verdict = "NEEDS_RECOVERY"
		status.Blockers = append(status.Blockers, fmt.Sprintf("mq_lookup_error: %v", mrErr))
		return
	}
	if mr != nil {
		status.MQStatus = "submitted"
		return
	}
	// Work was pushed but never entered the merge queue
	status.MQStatus = "not_submitted"
	status.NeedsRecovery = true
	status.Verdict = "NEEDS_MQ_SUBMIT"
}

func runPolecatGC(cmd *cobra.Command, args []string) error {
	rigName := args[0]

	mgr, r, err := getPolecatManager(rigName)
	if err != nil {
		return err
	}

	fmt.Printf("Garbage collecting stale polecat branches in %s...\n\n", r.Name)

	if polecatGCDryRun {
		// Dry run - the same plan the real run executes
		plan, err := mgr.PlanStaleBranches()
		if err != nil {
			return fmt.Errorf("planning cleanup: %w", err)
		}

		total := len(plan.InUse) + len(plan.Preserved) + len(plan.Delete)
		if total == 0 {
			fmt.Println("No polecat branches found.")
			return nil
		}

		for _, branch := range plan.Delete {
			fmt.Printf("  Would delete: %s\n", style.Dim.Render(branch))
		}
		for _, branch := range plan.InUse {
			fmt.Printf("  Keep (in use): %s\n", style.Success.Render(branch))
		}
		for _, p := range plan.Preserved {
			fmt.Printf("  Keep (unpushed work): %s: %s\n", style.Warning.Render(p.Name), p.Reason)
		}

		fmt.Printf("\nWould delete %d branch(es), keep %d\n", len(plan.Delete), total-len(plan.Delete))
		return nil
	}

	// Actually clean up
	deleted, err := mgr.CleanupStaleBranches()
	if err != nil {
		return fmt.Errorf("cleanup failed: %w", err)
	}

	if deleted == 0 {
		fmt.Println("No stale branches to clean up.")
	} else {
		fmt.Printf("%s Deleted %d stale branch(es).\n", style.SuccessPrefix, deleted)
	}

	return nil
}

// splitLines splits a string into non-empty lines.
func splitLines(s string) []string {
	var lines []string
	for _, line := range strings.Split(s, "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// NukeRefusedExitCode is the exit status `gt polecat nuke` returns when the
// safety check refuses the nuke. It is distinct from 1 (an ordinary failure)
// and from 2 (a usage error) so a caller that shells out — the daemon's reap
// pass — can tell "refused" from "failed" without matching the refusal text.
const NukeRefusedExitCode = 3

// nukeSafetyRefusal is the pre-nuke safety gate. --force and --dry-run bypass
// it, exactly as they did when this was inline. Otherwise, when any target is
// blocked it prints the blocked list to w and returns an ExitCodeError carrying
// NukeRefusedExitCode; a clean pass returns nil.
//
// The refusal is an error, not a success, because the nuke did not happen: the
// caller must not read exit 0 as "removed". The checked function is a parameter
// so the gate can be exercised without a live Dolt or git state.
func nukeSafetyRefusal(w io.Writer, targets []polecatTarget, force, dryRun bool,
	check func(polecatTarget) *SafetyCheckResult) error {
	if force || dryRun {
		return nil
	}
	var blocked []*SafetyCheckResult
	for _, p := range targets {
		if result := check(p); result.Blocked {
			blocked = append(blocked, result)
		}
	}
	if len(blocked) == 0 {
		return nil
	}
	displaySafetyCheckBlockedTo(w, blocked)
	return &ExitCodeError{
		Code: NukeRefusedExitCode,
		Err:  fmt.Errorf("blocked: %d polecat(s) failed nuke safety checks: %s", len(blocked), formatSafetyCheckBlockers(blocked)),
	}
}

func runPolecatNuke(cmd *cobra.Command, args []string) error {
	targets, err := resolvePolecatTargets(args, polecatNukeAll)
	if err != nil {
		return err
	}

	if len(targets) == 0 {
		fmt.Println("No polecats to nuke.")
		return nil
	}

	// Safety checks: refuse to nuke polecats with active work unless --force is set
	if err := nukeSafetyRefusal(os.Stderr, targets, polecatNukeForce, polecatNukeDryRun, checkPolecatSafety); err != nil {
		return err
	}

	// A --dry-run reports the run it replaces and stops here: no session, no
	// worktree and no branch is touched, so none of the nuke below applies.
	if polecatNukeDryRun {
		blocked := previewNukeDryRunBatch(os.Stdout, targets, polecatNukeForce, townRegistry(), nukePreviewDeps{})
		if blocked > 0 {
			fmt.Printf("\n%s %s\n", style.Warning.Render("⚠"), dryRunNukeSummary(len(targets), blocked))
		} else {
			fmt.Printf("\n%s %s\n", style.Info.Render("ℹ"), dryRunNukeSummary(len(targets), blocked))
		}
		return nil
	}

	// Nuke each polecat
	var nukeErrors []string
	nuked := 0
	batchPurge := len(targets) > 1
	purgeRigs := make(map[string]*rig.Rig)

	for _, p := range targets {
		if polecatNukeForce {
			fmt.Printf("%s Nuking %s/%s (--force)...\n", style.Warning.Render("⚠"), p.rigName, p.polecatName)
		} else {
			fmt.Printf("Nuking %s/%s...\n", p.rigName, p.polecatName)
		}

		if err := nukePolecatFullWithOptions(p.polecatName, p.rigName, p.mgr, p.r, nukePolecatOptions{
			Force:                  polecatNukeForce,
			AcknowledgeUnpreserved: polecatNukeAcknowledgeUnpreserved,
			PurgeClosedEphemerals:  !batchPurge,
		}); err != nil {
			nukeErrors = append(nukeErrors, fmt.Sprintf("%s/%s: %v", p.rigName, p.polecatName, err))
			continue
		}

		nuked++
		if batchPurge {
			purgeRigs[p.r.Path] = p.r
		}
	}
	if batchPurge && len(purgeRigs) > 0 {
		for _, r := range purgeRigs {
			purgeClosedEphemeralBeads(beads.New(r.Path), beads.FindTownRoot(r.Path), r.Path)
		}
	}

	// Report results
	if len(nukeErrors) > 0 {
		fmt.Printf("\n%s Some nukes failed:\n", style.Warning.Render("Warning:"))
		for _, e := range nukeErrors {
			fmt.Printf("  - %s\n", e)
		}
	}

	if nuked > 0 {
		fmt.Printf("\n%s Nuked %d polecat(s).\n", style.SuccessPrefix, nuked)
	}

	// Final cleanup: Kill any orphaned Claude processes that escaped the session termination.
	// This catches processes that called setsid() or were reparented during session shutdown.
	cleanupOrphanedProcesses()

	if len(nukeErrors) > 0 {
		return fmt.Errorf("%d nuke(s) failed", len(nukeErrors))
	}

	return nil
}

// nukePreviewDeps are the collaborators a --dry-run preview reads through, each
// nil meaning the production one. They are fields rather than arguments of
// previewNukeDryRunBatch so a unit test can inject the checks that read live
// Dolt, git and session state without a live town.
type nukePreviewDeps struct {
	// Check evaluates one target's nuke safety, once per target. nil:
	// checkPolecatSafety.
	Check func(polecatTarget) *SafetyCheckResult
	// ListSafety prints the safety detail for a target whose result the caller
	// already evaluated. nil: displayDryRunSafetyCheck.
	ListSafety func(polecatTarget, *SafetyCheckResult)
	// PreserveRisk names the preserve blocker a --force nuke of the target
	// would meet. nil: the unpreservedBranchRefusal of a run without
	// --acknowledge-unpreserved.
	PreserveRisk func(polecatTarget) nukePreviewRefusal
}

// nukePreviewRefusal is why a preview reports a polecat as refused: the clause
// that completes "Would refuse to nuke <rig>/<name> ..." and the detail lines
// that tell an operator what to change. The zero value means the nuke would
// proceed.
type nukePreviewRefusal struct {
	Clause string
	Detail []string
}

// nukePreviewSafetyRefusal is the refusal nukeSafetyRefusal raises for the
// whole batch when no --force is given: the same clause, so the preview and the
// real run phrase the refusal alike.
var nukePreviewSafetyRefusal = nukePreviewRefusal{Clause: "without --force"}

// previewNukeDryRunBatch prints the --dry-run preview for every target and
// reports how many of them the run it replaces would refuse.
//
// The preview models the COMMAND, not each polecat alone. nukeSafetyRefusal
// refuses the whole batch as soon as one target is blocked, so a clean target
// beside a blocked one is not "Would nuke" — the batch it belongs to nukes
// nothing, and a preview that promised to nuke it disagreed with the run it
// claims to describe. --force bypasses that gate, but not every gate: a forced
// run still stops at preserveFailureBlocker when its self-preserve push fails,
// so a target exposed to that is refused here too (gt-y6mhx).
func previewNukeDryRunBatch(w io.Writer, targets []polecatTarget, force bool, reg *session.PrefixRegistry,
	deps nukePreviewDeps) int {
	check := deps.Check
	if check == nil {
		check = checkPolecatSafety
	}
	listSafety := deps.ListSafety
	if listSafety == nil {
		listSafety = displayDryRunSafetyCheck
	}
	preserveRisk := deps.PreserveRisk
	if preserveRisk == nil {
		preserveRisk = func(p polecatTarget) nukePreviewRefusal {
			return unpreservedBranchRefusal(p, polecatNukeAcknowledgeUnpreserved)
		}
	}

	// One evaluation per target, shared by this batch's header, listing and
	// count: deciding them from separate reads let a polecat be judged twice
	// and the three disagree (gt-y6mhx).
	results := make([]*SafetyCheckResult, len(targets))
	batchBlocked := false
	for i, p := range targets {
		results[i] = check(p)
		batchBlocked = batchBlocked || results[i].Blocked
	}

	refused := 0
	for i, p := range targets {
		var refusal nukePreviewRefusal
		if force {
			refusal = preserveRisk(p)
		} else if batchBlocked {
			refusal = nukePreviewSafetyRefusal
		}
		if previewNukeDryRun(w, p, refusal, reg, results[i], listSafety) {
			refused++
		}
	}
	return refused
}

// previewNukeDryRun prints one polecat's --dry-run preview to w and reports
// whether it would be refused: refusal is the reason the run it belongs to
// would stop, decided by the batch. The session and worktree are the ones the
// nuke will stop and delete: the rig's registered session prefix, not the rig
// name, and the Manager's clone path, not polecats/<name>.
func previewNukeDryRun(w io.Writer, p polecatTarget, refusal nukePreviewRefusal, reg *session.PrefixRegistry,
	result *SafetyCheckResult, listSafety func(polecatTarget, *SafetyCheckResult)) bool {
	if refusal.Clause != "" {
		fmt.Fprintf(w, "Would refuse to nuke %s/%s %s:\n", p.rigName, p.polecatName, refusal.Clause)
		for _, line := range refusal.Detail {
			fmt.Fprintf(w, "  - %s\n", line)
		}
	} else {
		fmt.Fprintf(w, "Would nuke %s/%s:\n", p.rigName, p.polecatName)
	}
	fmt.Fprintf(w, "  - Kill session: %s\n", session.PolecatSessionName(reg.PrefixForRig(p.rigName), p.polecatName))
	fmt.Fprintf(w, "  - Delete worktree: %s\n", p.mgr.ClonePath(p.polecatName))
	fmt.Fprintf(w, "  - Delete branch (if exists)\n")
	fmt.Fprintf(w, "  - Reset agent bead: %s\n", polecatBeadIDForRig(p.r, p.rigName, p.polecatName))

	// The listing reports the same result this preview counted, so it cannot
	// reach a different verdict from the one above.
	listSafety(p, result)
	fmt.Fprintln(w)
	return refusal.Clause != ""
}

// unpreservedBranchRefusal is the preserveFailureBlocker a forced nuke of
// target would meet if its self-preserve push failed, for a preview that must
// not push: a branch whose work no remote ref holds is the one whose deletion
// would lose it, and that push is the only thing covering it. acknowledged is
// --acknowledge-unpreserved, with which the real run proceeds regardless. It
// reports nothing for a polecat with no branch, or with no local ref to
// preserve — the cases the nuke itself passes without pushing.
func unpreservedBranchRefusal(target polecatTarget, acknowledged bool) nukePreviewRefusal {
	if acknowledged {
		return nukePreviewRefusal{}
	}
	info, err := target.mgr.Get(target.polecatName)
	if err != nil || info == nil || info.Branch == "" {
		return nukePreviewRefusal{}
	}
	g := nukePreserveRepo(info, target.r)
	if g == nil {
		return nukePreviewRefusal{}
	}
	if exists, err := g.BranchExists(info.Branch); err != nil || !exists {
		return nukePreviewRefusal{}
	}
	status, err := g.BranchPreservationStatus(info.Branch, "origin", nil)
	if err != nil {
		return nukePreviewRefusal{}
	}
	return unpreservedBranchRefusalFor(target, info.Branch, status)
}

// unpreservedBranchRefusalFor is the refusal for a branch whose preservation
// status the caller already read: work no remote ref holds is what deleting the
// local branch would lose, and the self-preserve push is the only thing that
// covers it.
func unpreservedBranchRefusalFor(target polecatTarget, branch string, status git.BranchPreservationStatus) nukePreviewRefusal {
	if status.Preserved || status.UnpreservedPatchCount == 0 {
		return nukePreviewRefusal{}
	}
	return nukePreviewRefusal{
		Clause: "under --force unless its self-preserve push succeeds",
		Detail: []string{
			fmt.Sprintf("branch %s has %d commit(s) no remote ref holds; if that push fails the run is refused without %s",
				branch, status.UnpreservedPatchCount, NukeAcknowledgeUnpreservedFlag),
			fmt.Sprintf("Push %s/%s by hand, or re-run with: gt polecat nuke %s/%s --force %s",
				target.rigName, target.polecatName, target.rigName, target.polecatName, NukeAcknowledgeUnpreservedFlag),
		},
	}
}

// nukePreserveRepo is the repo that holds the polecat's branch, in the order
// the nuke's own preserve step looks for it: the departed seat's worktree,
// which has the session's latest commits, then the rig's bare repo. nil means
// neither exists, so there is no local branch to preserve.
func nukePreserveRepo(info *polecat.Polecat, r *rig.Rig) *git.Git {
	if info != nil && info.ClonePath != "" {
		if _, err := os.Stat(info.ClonePath); err == nil {
			return git.NewGit(info.ClonePath)
		}
	}
	bareRepoPath := filepath.Join(r.Path, ".repo.git")
	if stat, err := os.Stat(bareRepoPath); err == nil && stat.IsDir() {
		return git.NewGitWithDir(bareRepoPath, "")
	}
	return nil
}

func dryRunNukeSummary(total, blocked int) string {
	if blocked > 0 {
		return fmt.Sprintf("Would refuse to nuke %d of %d polecat(s) without --force.", blocked, total)
	}
	return fmt.Sprintf("Would nuke %d polecat(s).", total)
}

// nukePolecatFull performs the complete cleanup sequence for a single polecat:
// 1. Kill tmux session
// 2. Delete worktree (via RemoveWithOptions with nuclear=true)
// 3. Delete git branch
// 4. Close agent bead
// This is the canonical cleanup path used by both `polecat nuke` and `polecat stale --cleanup`.
func nukePolecatFull(polecatName, rigName string, mgr *polecat.Manager, r *rig.Rig) error {
	return nukePolecatFullWithOptions(polecatName, rigName, mgr, r, nukePolecatOptions{PurgeClosedEphemerals: true})
}

type nukePolecatOptions struct {
	Force                 bool
	PurgeClosedEphemerals bool
	// AcknowledgeUnpreserved is the explicit acknowledgement required, together
	// with Force, to delete a polecat whose branch tip could not be shown to
	// exist on the remote. Force alone is NOT enough: an unpreserved branch
	// looks exactly like a routine nuke from the outside, so the operator has
	// to name the loss. See NukeAcknowledgeUnpreservedFlag.
	AcknowledgeUnpreserved bool
	// Deps overrides the collaborators a nuke reaches for. Production leaves it
	// nil, which is every production choice; a unit test injects the ones whose
	// production version starts a process (a tmux kill, a bd call), which the
	// unit tier refuses.
	Deps *nukeDeps
}

// nukeDeps is the nuke's process-starting collaborators, each nil meaning the
// production one. See nukePolecatOptions.Deps.
type nukeDeps struct {
	// ShellCheck refuses a nuke run from a shell inside the polecat's
	// worktree. nil: the Manager's own check against the process directory.
	ShellCheck func(polecatName string) error
	// Reserve parks the seat out of reuse for the nuke's duration, so a sling
	// cannot claim it mid-removal (gt-hbcl4d). nil: the Manager's ReserveForNuke.
	Reserve func(name string, refuse func() string) (release func() error, err error)
	// ClaimEnv is the seat environment the live-claim refuse function reads, so
	// a test can plant a sling claim. Its zero value keeps the production read
	// and clock (gt-hbcl4d).
	ClaimEnv sandboxSeatEnv
	// Polecat is the seat's record at Step 2: its branch and clone path. nil:
	// mgr.Get. A test answers a branch that names a bead, which the Manager's
	// own git reads cannot be set to (gt-e2968o).
	Polecat func(name string) (*polecat.Polecat, error)
	// Sessions stops the seat's tmux session. nil: the operator supervisor's
	// polecat session manager over a fresh tmux.
	Sessions polecatSessionStopper
	// Releaser is the bead surface the hooked-work release writes through.
	// nil: bd, through newPolecatWorkReleaserFn.
	Releaser polecatWorkReleaser
	// SurvivingWork answers whether a bead's polecat branch still carries
	// unmerged work. nil: nukeSurvivingWorkFn.
	SurvivingWork func(beadID string) (string, error)
	// MoleculeBeads is the database the molecule burn reads and writes.
	// nil: bd, in the rig's repo directory.
	MoleculeBeads beads.Client
	// Preserve is the self-preserve push of the polecat's branch, for a unit
	// test that has no git to push from. nil: preserveBranchBeforeNuke on the
	// worktree or bare repo that holds the branch.
	Preserve func(branch string) (preserveOutcome, error)
	// SupersededHead is the worktree HEAD, its landed verdict, and any read
	// that failed, for a host seat (gt-5qp3ps).
	SupersededHead func(worktreePath, branch string) (string, land.WorkLandedVerdict, error)
	// WriteRef points a ref at a commit in the rig's bare repo.
	WriteRef func(ref, commit string) error
	// BranchTip reads a local branch's sha for a kept superseded head (gt-6fnjsr).
	// nil: the rig's bare repo, where a rig with none is a failed read.
	BranchTip func(branch string) (string, error)
	// SeatOrigin says where the seat's work is: whether it is a sandbox seat
	// and, if so, the tip of its branch on origin. nil: the production read,
	// wired where the preserve step runs.
	SeatOrigin nukeSeatOrigin
	// RemoveSandbox removes the sandbox a nuked seat held and its registry
	// record, for the seat Step 1's Stop does not reach. nil:
	// polecat.RemoveStoppedSandbox over the rig's town root.
	RemoveSandbox func(sessionID string) error
	// ForgetKept removes the nuked seat's kept sandbox-seat record. nil: the
	// daemon's removal under the rig's town root.
	ForgetKept func(rig, name string) error
	// ReadHook reads a seat with no polecat record's hooked bead from its
	// seat record. nil: readAgentHookBeadFn.
	ReadHook func() string
	// Out receives the nuke's own step lines (session, preserve, worktree,
	// branch); the helpers it calls keep their writers. nil: os.Stdout.
	Out io.Writer
}

// nukeSeatOrigin answers whether the seat is a sandbox seat and, for one, the
// tip origin holds for its branch (empty when origin does not hold it). An
// error means the seat's kind or its origin ref could not be read, and the
// nuke must not treat the host's local ref as the seat's work (gt-wz5ct4).
type nukeSeatOrigin func(branch string) (tip string, sandboxed bool, err error)

// polecatSessionStopper is the session surface the nuke's first step uses.
// *polecat.SessionManager implements it.
type polecatSessionStopper interface {
	Stop(polecat string, force bool) error
}

// NukeAcknowledgeUnpreservedFlag is the flag that makes
// nukePolecatOptions.AcknowledgeUnpreserved true on the command line. It is a
// separate flag from --force so that repeating a previous --force invocation
// cannot reach it.
const NukeAcknowledgeUnpreservedFlag = "--acknowledge-unpreserved"

// preserveOutcome is the result of the pre-nuke self-preserve push.
type preserveOutcome struct {
	// RemoteRef is the remote ref verified to contain the branch tip.
	RemoteRef string
	// AlreadyThere is true when the tip was reachable from the remote before
	// this call pushed anything.
	AlreadyThere bool
}

// preserveBranchBeforeNuke pushes branch's tip to remote so that the worktree
// and local branch can be deleted without losing work. It FAILS CLOSED: it
// returns nil only when a remote ref is confirmed to contain the tip, and the
// caller must not delete anything otherwise.
//
// The old version of this step treated every push failure as non-fatal and
// still reported the branch as preserved, so a nuke whose self-preserve push
// was rejected (non-fast-forward: the remote branch had moved on) deleted the
// worktree and local branch while claiming success. Nothing was lost only
// because the commits happened to exist on a sibling ref (gt-yxys).
//
// git.PreserveBranch does the work: it skips a tip the remote already holds,
// and otherwise pushes from a checkout whose HEAD is the branch — the branch's
// own worktree, or a temporary one under workRoot (gt-7cps5).
func preserveBranchBeforeNuke(g branchPreserver, branch, remote, workRoot string) (preserveOutcome, error) {
	result, err := g.PreserveBranch(branch, remote, workRoot)
	if err != nil {
		// Returned as it happened: a push that did not leave the tip on the
		// remote carries git.ErrBranchNotPreserved, anything before it does
		// not, and the nuke blocks on either.
		return preserveOutcome{}, err
	}
	return preserveOutcome{RemoteRef: result.RemoteRef, AlreadyThere: result.AlreadyThere}, nil
}

// keepSupersededHead writes refs/superseded/<bead>/<first 12 of head> at the
// worktree's HEAD when the landing judged it superseded (gt-5qp3ps). A bead id
// that is not a safe ref component writes nothing, and a failed judgment logs
// one line and writes nothing. It returns the ref it wrote and the head that ref
// names, or two empty strings when it wrote none (gt-6fnjsr).
func keepSupersededHead(out io.Writer, deps *nukeDeps, rigPath, worktreePath, branch string) (ref, head string) {
	bead := polecat.SeatBeadID("", branch)
	if worktreePath == "" || !beads.IsBeadIDToken(bead) || strings.Contains(bead, "..") {
		return "", ""
	}
	judge, write := deps.SupersededHead, deps.WriteRef
	if judge == nil {
		judge = func(path, br string) (string, land.WorkLandedVerdict, error) {
			state := func() (*GitState, error) { return getGitState(path) }
			return judgeSupersededHead(state, git.NewGit(path), beads.New(rigPath), rigPath, br)
		}
	}
	if write == nil {
		// Production only: the unit tier starts no git, so this write is not run there.
		write = func(ref, commit string) error {
			return git.NewGitWithDir(filepath.Join(rigPath, ".repo.git"), "").UpdateRef(ref, commit)
		}
	}
	head, verdict, err := judge(worktreePath, branch)
	if err != nil {
		fmt.Fprintf(out, "  %s could not judge the head of %s: %v\n", style.Warning.Render("⚠"), branch, err)
		return "", ""
	}
	if verdict.Reason != land.WorkLandedSuperseded || len(head) < 12 {
		return "", ""
	}
	ref = fmt.Sprintf("refs/superseded/%s/%s", bead, head[:12])
	if err := write(ref, head); err != nil {
		fmt.Fprintf(out, "  %s could not keep superseded head at %s: %v\n", style.Warning.Render("⚠"), ref, err)
		return "", ""
	}
	fmt.Fprintf(out, "  %s superseded head kept at %s\n", style.Success.Render("✓"), ref)
	return ref, head
}

// supersededKeepsTip reports whether head, a kept superseded head, is the local
// branch's tip (gt-6fnjsr). A failed read is no match, so the caller pushes.
func supersededKeepsTip(deps *nukeDeps, rigPath, branch, head string) bool {
	tip := deps.BranchTip
	if tip == nil {
		tip = func(name string) (string, error) {
			bare := filepath.Join(rigPath, ".repo.git")
			if _, err := os.Stat(bare); err != nil {
				return "", err
			}
			return git.NewGitWithDir(bare, "").Rev("refs/heads/" + name)
		}
	}
	got, err := tip(branch)
	return err == nil && strings.TrimSpace(got) == head
}

// judgeSupersededHead reads the worktree's HEAD and its ApplyWorkLanded verdict.
// A failed state or HEAD read, and an unreadable bead (a probe failure), return
// their error with no head: the caller logs it and keeps nothing.
func judgeSupersededHead(state func() (*GitState, error), repo land.WorkLandedRepo, store polecat.IssueReader, rigPath, branch string) (head string, verdict land.WorkLandedVerdict, err error) {
	gs, err := state()
	if err != nil {
		return "", land.WorkLandedVerdict{}, fmt.Errorf("read git state of %s: %w", branch, err)
	}
	rev, err := repo.Rev("HEAD")
	if err != nil {
		return "", land.WorkLandedVerdict{}, fmt.Errorf("read HEAD of %s: %w", branch, err)
	}
	facts := polecat.WorkstateFacts{UnpushedCommits: gs.UnpushedCommits}
	polecat.ApplyWorkLanded(&facts, repo, store, rigPath, "", branch)
	verdict = land.WorkLandedVerdict{Landed: facts.WorkLanded, Reason: facts.WorkLandedReason, Detail: facts.WorkLandedDetail}
	if verdict.Reason == land.WorkProbeFailed {
		return "", verdict, fmt.Errorf("judge the landing of %s: %s", branch, verdict.Detail)
	}
	return strings.TrimSpace(rev), verdict, nil
}

// branchPreserver is the part of *git.Git the preserve step drives: a unit test
// hands in one whose preserve fails without a repository to run git in.
type branchPreserver interface {
	PreserveBranch(branch, remote, workRoot string) (git.PreserveResult, error)
}

// preserveWorkRoot is where a preserve push that finds no checkout of its
// branch adds a temporary one: the rig's .runtime, beside its .repo.git, never
// /tmp. The town root's .runtime — where the bead put it — is refused by this
// repository's own guard: internal/git's protectedTownRuntimePath treats a
// worktree target under <town>/.runtime as a mutation of the town root
// (ErrUnsafeTownRootGitMutation), and gt-7cps5 does not change what that guard
// protects. The rig's .runtime is on the same host disk and outside every
// checkout, so it meets the bead's requirement (a durable directory that is
// removed on every path) without touching the guard.
func preserveWorkRoot(rigPath string) string {
	return filepath.Join(rigPath, ".runtime", "preserve")
}

// preserveFailureBlocker decides whether a nuke may proceed after its
// self-preserve push failed. It returns nil only for an explicit override:
// --force AND the acknowledgement flag. Anything else is a hard stop, so a
// failed preserve can never be mistaken for a successful one.
func preserveFailureBlocker(rigName, polecatName string, force, acknowledged bool, cause error) error {
	if cause == nil {
		return nil
	}
	if force && acknowledged {
		return nil
	}
	remediation := fmt.Sprintf("  Push %s/%s by hand, or re-run with:\n    gt polecat nuke %s/%s --force %s",
		rigName, polecatName, rigName, polecatName, NukeAcknowledgeUnpreservedFlag)
	if force {
		remediation = fmt.Sprintf("  The %s override is required as well as --force.\n%s",
			NukeAcknowledgeUnpreservedFlag, remediation)
	}
	return fmt.Errorf("refusing to nuke %s/%s: %v\n"+
		"  The worktree and local branch were NOT deleted.\n%s",
		rigName, polecatName, cause, remediation)
}

// nukeSeatOriginFromReads is the seat question with its reads passed in: the
// agent name and seat kind of polecatGitStateReadsFor, and origin's tip read.
// A silent intent record is a host seat, even when a sandbox record is present;
// an unreadable one leaves the seat's kind unknown, which is an error because an
// unknown seat cannot be shown to be a host seat.
func nukeSeatOriginFromReads(reads polecatGitStateReads, originTip func(branch string) (string, error), sessionName string) nukeSeatOrigin {
	return func(branch string) (string, bool, error) {
		agent, err := reads.agent()
		if err != nil {
			return "", false, fmt.Errorf("the polecat's agent bead is unreadable, so the seat kind is unknown: %w", err)
		}
		if _, sandboxed := reads.probe(agent, sessionName); !sandboxed {
			return "", false, nil
		}
		tip, err := originTip(branch)
		if err != nil {
			return "", true, fmt.Errorf("the seat is a sandbox seat and origin's refs/heads/%s could not be read: %w", branch, err)
		}
		return tip, true, nil
	}
}

// rigOriginTip reads a branch's tip on origin through the rig's bare repository
// at rigPath/.repo.git. An empty tip with no error means origin lacks the branch.
func rigOriginTip(rigPath string) func(branch string) (string, error) {
	return func(branch string) (string, error) {
		return git.NewGitWithDir(filepath.Join(rigPath, ".repo.git"), "").RemoteBranchTip("origin", branch)
	}
}

// sha7 is a commit id shortened for a message an operator reads.
func sha7(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// preservedRefWords phrases where the nuke found a branch's tip already on
// origin so no reader takes it for a landing of unmerged work: the branch's
// own remote copy is a backup, another branch's ref is neither, and only the
// rig's target branch means merged (gt-wz5ct4). target may be a branch name
// or its remote-tracking ref.
func preservedRefWords(branch, ref, target string) string {
	if ref == "origin/"+branch {
		return fmt.Sprintf("already on origin as %s (the branch's own remote copy)", ref)
	}
	if target != "" && ref == "origin/"+strings.TrimPrefix(target, "origin/") {
		return fmt.Sprintf("already merged into %s", ref)
	}
	return fmt.Sprintf("already on origin in %s (another branch holds it)", ref)
}

func nukePolecatFullWithOptions(polecatName, rigName string, mgr *polecat.Manager, r *rig.Rig, opts nukePolecatOptions) error {
	deps := opts.Deps
	if deps == nil {
		deps = &nukeDeps{}
	}
	out := deps.Out
	if out == nil {
		out = os.Stdout
	}

	// Refuse before any step mutates state: the session kill, molecule burn and
	// hooked-work release below cannot be undone when removal later refuses
	// because the operator's shell is inside this worktree.
	shellCheck := deps.ShellCheck
	if shellCheck == nil {
		shellCheck = mgr.CheckShellOutsideWorktree
	}
	if err := shellCheck(polecatName); err != nil {
		return err
	}

	// Park the seat before the first change so a sling cannot take it while it
	// is removed (gt-hbcl4d); --force skips the live-claim check (gt-gfxvut).
	// The defer lifts the park on a later refusal or failure; after a successful
	// removal the seat record is gone and Resume is a no-op.
	reserve := deps.Reserve
	if reserve == nil {
		reserve = mgr.ReserveForNuke
	}
	var refuse func() string
	if !opts.Force {
		refuse = func() string {
			townRoot := filepath.Dir(r.Path)
			read := deps.ClaimEnv.intentRead
			if read == nil {
				read = intent.Read
			}
			// A claim the nuke cannot read must refuse, not read as a clean
			// seat (gt-hbcl4d); slingClaimReason keeps its empty answer for
			// the safety check, whose own seat read refuses.
			if _, err := read(townRoot, polecatIntentSeat(rigName, polecatName)); err != nil {
				return fmt.Sprintf("cannot read the seat record: %v", err)
			}
			return slingClaimReason(deps.ClaimEnv, townRoot, rigName, polecatName)
		}
	}
	release, err := reserve(polecatName, refuse)
	if err != nil {
		return err
	}
	defer func() {
		if releaseErr := release(); releaseErr != nil {
			fmt.Fprintf(out, "  %s could not lift the nuke park on %s: %v — run `gt agent resume` to clear it\n",
				style.Warning.Render("⚠"), polecatName, releaseErr)
		}
	}()

	readHook := deps.ReadHook
	if readHook == nil {
		readHook = func() string { return readAgentHookBeadFn(r, rigName, polecatName) }
	}

	// Step 1: Kill tmux session unconditionally to prevent ghost sessions
	// when IsRunning fails to detect the session.
	//
	// The kill runs before the preserve check on purpose: a live polecat keeps
	// committing, so a branch verified while its session is still running can
	// grow a new unpushed commit before the worktree is deleted.
	//
	// An operator verb ending the session: the supervisor's Stop, logged and
	// not refused by an e-stop or a park (gt-4k3fj.4.1).
	sessMgr := deps.Sessions
	if sessMgr == nil {
		sessMgr = supervisedPolecatSessions(tmux.NewTmux(), r, "polecat nuke", operatorActor("gt polecat nuke"))
	}
	// sessionAbsent and worktreeAbsent, with a not-found agent bead, mean the
	// polecat was gone before this nuke: there was nothing to nuke (gt-g7nf8x).
	var sessionAbsent, worktreeAbsent bool
	if err := sessMgr.Stop(polecatName, true); err != nil {
		sessionAbsent = errors.Is(err, polecat.ErrSessionNotFound)
		if !sessionAbsent {
			fmt.Fprintf(out, "  %s session kill failed: %v\n", style.Warning.Render("⚠"), err)
		}
	} else {
		fmt.Fprintf(out, "  %s killed session\n", style.Success.Render("✓"))
	}

	// Step 2: Get polecat info before deletion (for branch name + hooked work bead)
	getPolecat := deps.Polecat
	if getPolecat == nil {
		getPolecat = mgr.Get
	}
	polecatInfo, getErr := getPolecat(polecatName)
	var branchToDelete string
	if getErr == nil && polecatInfo != nil {
		branchToDelete = polecatInfo.Branch
	}

	// Step 2.75: Self-preserve push before nuke (gt-4vr guardrail, gt-yxys
	// fail-closed). The worktree and local branch are about to be destroyed, so
	// this is the last chance to get unpushed commits onto the remote. A failed
	// push stops the nuke instead of being reported as "preserved".
	var preservedRef string
	// supersededLocal is the ref kept in place of a push (gt-6fnjsr).
	var supersededLocal string
	// alreadyOnRemote distinguishes "this run pushed the branch" from "the work
	// was already reachable", which Step 4 reports differently: a merged branch
	// is not waiting on the refinery.
	var alreadyOnRemote bool
	// onOriginUnmerged marks a sandbox seat's branch found on origin: it is not
	// merged, so Step 4 must not report it as already on the target branch.
	var onOriginUnmerged bool
	// seatTip is the sha origin held for that branch, for Step 4.
	var seatTip string
	if branchToDelete != "" {
		// Where the seat's work is. A sandbox seat works inside its sandbox and
		// pushes from there, so the host's local ref of its branch stays at the
		// spawn base — an ancestor of main that says nothing about the work
		// (gt-wz5ct4). Only a host seat's local ref is the seat's work.
		seatOrigin := deps.SeatOrigin
		if seatOrigin == nil {
			seatOrigin = nukeSeatOriginFromReads(
				polecatGitStateReadsFor(filepath.Dir(r.Path), rigName, polecatName),
				rigOriginTip(r.Path),
				polecatSessionNameIn(rigName, polecatName),
			)
		}
		tip, sandboxed, seatErr := seatOrigin(branchToDelete)

		// Pick a repo that holds the branch's ref. Which checkout the push runs
		// from is decided inside PreserveBranch, from the worktrees' HEADs; this
		// only has to find one repository that can read the branch.
		// Use ClonePath from the polecat record — the worktree lives at
		// <rig>/polecats/<name>/<rigName>/, not <rig>/polecats/<name>/.
		var candidates []*git.Git
		if deps.Preserve == nil && !sandboxed && seatErr == nil {
			if polecatInfo != nil && polecatInfo.ClonePath != "" {
				if _, statErr := os.Stat(polecatInfo.ClonePath); statErr == nil {
					candidates = append(candidates, git.NewGit(polecatInfo.ClonePath))
				}
			}
			bareRepoPath := filepath.Join(r.Path, ".repo.git")
			if info, statErr := os.Stat(bareRepoPath); statErr == nil && info.IsDir() {
				candidates = append(candidates, git.NewGitWithDir(bareRepoPath, ""))
			}
		}
		var pushGit *git.Git
		for _, candidate := range candidates {
			if exists, err := candidate.BranchExists(branchToDelete); err == nil && exists {
				pushGit = candidate
				break
			}
		}
		preserve := deps.Preserve
		if preserve == nil {
			preserve = func(branch string) (preserveOutcome, error) {
				return preserveBranchBeforeNuke(pushGit, branch, "origin", preserveWorkRoot(r.Path))
			}
		}

		// A host seat's superseded head is kept in a ref before the push (gt-5qp3ps).
		var keptRef, keptHead string
		if !sandboxed && seatErr == nil {
			keptRef, keptHead = keepSupersededHead(out, deps, r.Path, polecatInfo.ClonePath, branchToDelete)
		}

		switch {
		case seatErr != nil:
			// The seat's kind, or the origin ref of a sandbox seat, could not be
			// read: an unknown seat cannot be shown to be a host seat, and its
			// host ref is the false "nothing to preserve" this bead removes.
			// Fail closed through the override a failed push takes.
			if blocker := preserveFailureBlocker(rigName, polecatName, opts.Force, opts.AcknowledgeUnpreserved, seatErr); blocker != nil {
				return blocker
			}
			fmt.Fprintf(out, "  %s %v\n  %s proceeding under --force with %s — %s will be deleted with no remote copy\n",
				style.Error.Render("✗"), seatErr, style.Warning.Render("⚠"),
				NukeAcknowledgeUnpreservedFlag, branchToDelete)
		case sandboxed && tip != "":
			preservedRef = "origin/" + branchToDelete
			onOriginUnmerged = true
			seatTip = tip
			fmt.Fprintf(out, "  %s the seat's branch is on origin at %s; the host's local ref is a placeholder\n",
				style.Success.Render("✓"), sha7(tip))
		case sandboxed:
			fmt.Fprintf(out, "  %s the seat's work is not on origin: no refs/heads/%s there, so this nuke has no remote copy of it\n",
				style.Warning.Render("⚠"), branchToDelete)
		case pushGit == nil && deps.Preserve == nil:
			// Not in any local ref: there is no committed copy of this branch
			// to lose, so the nuke can proceed. Uncommitted work in the
			// worktree is what the safety gates above are for.
			fmt.Fprintf(out, "  %s branch %s has no local ref — nothing to preserve\n",
				style.Dim.Render("○"), branchToDelete)
		case keptRef != "" && supersededKeepsTip(deps, r.Path, branchToDelete, keptHead):
			// The kept ref holds the branch's tip. A push would put the superseded head
			// back on origin under the name the daemon deletes (gt-rj521s), so skip it.
			supersededLocal = keptRef
			fmt.Fprintf(out, "  %s skipping the push of %s: its superseded head is kept at %s\n",
				style.Success.Render("✓"), branchToDelete, keptRef)
		default:
			outcome, preserveErr := preserve(branchToDelete)
			if preserveErr == nil {
				preservedRef = outcome.RemoteRef
				alreadyOnRemote = outcome.AlreadyThere
				if outcome.AlreadyThere {
					words := preservedRefWords(branchToDelete, outcome.RemoteRef, r.DefaultBranch())
					fmt.Fprintf(out, "  %s %s %s\n", style.Success.Render("✓"), branchToDelete, words)
				} else {
					fmt.Fprintf(out, "  %s preserved branch %s as %s\n", style.Success.Render("✓"), branchToDelete, outcome.RemoteRef)
					if outcome.RemoteRef != "origin/"+branchToDelete {
						fmt.Fprintf(out, "  %s origin/%s was not fast-forwardable; work parked on %s instead\n",
							style.Warning.Render("⚠"), branchToDelete, outcome.RemoteRef)
					}
				}
			}

			if blocker := preserveFailureBlocker(rigName, polecatName, opts.Force, opts.AcknowledgeUnpreserved, preserveErr); blocker != nil {
				return blocker
			}
			if preserveErr != nil {
				fmt.Fprintf(out, "  %s %v\n  %s proceeding under --force with %s — %s will be deleted with no remote copy\n",
					style.Error.Render("✗"), preserveErr, style.Warning.Render("⚠"),
					NukeAcknowledgeUnpreservedFlag, branchToDelete)
			}
		}
	}

	// Step 2.76: Remove the sandbox the seat held and its registry record, the
	// seat Step 1's Stop leaves behind: Stop removes only an errored sandbox,
	// so a finished seat kept both and the dispatcher held it (gt-mex8vo). It
	// runs whatever Stop returned, after the preserve step that can stop the
	// nuke, and before the molecule burn and the worktree removal. Its failure
	// stops the nuke before both, leaving them for a retry, unless --force with
	// --acknowledge-unpreserved lets it proceed.
	// filepath.Dir(r.Path) is the town root: a loaded rig's Path is the town root joined with its name.
	if err := removeNukedSeatSandbox(deps.RemoveSandbox, polecat.WithSandboxSeatLock, filepath.Dir(r.Path), rigName, polecatName,
		polecatSessionNameIn(rigName, polecatName), opts.Force, opts.AcknowledgeUnpreserved, out); err != nil {
		return err
	}

	// Step 2.8: Burn any molecule attached to the polecat's hooked work bead.
	// Without this, nuked polecats leave orphan molecule refs that block re-sling.
	// The stale attached_molecule in the work bead's description causes sling to
	// fail with "bead already has N attached molecule(s)" on re-dispatch (gt-npzy).
	// It runs after the preserve gate: a refused nuke leaves the molecule, its
	// steps and bonds alone, so a resume still has its workflow state.
	if getErr == nil && polecatInfo != nil && polecatInfo.Issue != "" {
		nukeCleanupMolecules(polecatInfo.Issue, r, deps.MoleculeBeads)
	}

	// Step 2.9: Give the hooked work bead back (gt-vm5g4). Without this the
	// bead stays hooked to a polecat that no longer exists: `gt session restart`
	// fails with "polecat not found" and the work waits for a witness patrol to
	// notice. Compare-and-release, so a bead already re-slung elsewhere is left
	// alone. It runs after the preserve gate (a refused nuke keeps its work) and
	// before removal, which resets the agent bead itself.
	//
	// Work that survives on a polecat branch (polecat.WorkSurvival: unmerged
	// patches, local or on origin) keeps the hook instead, as does an unknown
	// answer: releasing it would let a re-sling start a fresh polecat from main
	// over that work (gt-ibt8, gt-da2x). Removal below applies the same rule.
	// The resume comment is written only once the final state is known.
	var infoForHook *polecat.Polecat
	if getErr == nil {
		infoForHook = polecatInfo
	}
	releaser := deps.Releaser
	if releaser == nil {
		releaser = newPolecatWorkReleaserFn(slingStores{}, beads.FindTownRoot(r.Path), "")
	}
	survives := deps.SurvivingWork
	if survives == nil {
		survives = func(beadID string) (string, error) { return nukeSurvivingWorkFn(r.Path, beadID) }
	}
	hookedWork := startNukeHookedWork(
		releaser,
		survives,
		rigName, polecatName, infoForHook,
		readHook,
	)

	// Step 3: Delete worktree (nuclear=true to bypass safety checks for stale polecats)
	if err := mgr.RemoveWithOptions(polecatName, polecat.RemoveOptions{
		Force:   opts.Force,
		Nuclear: true,
		Judged:  hookedWork.judged(),
	}); err != nil {
		if errors.Is(err, polecat.ErrPolecatNotFound) {
			fmt.Fprintf(out, "  %s worktree already gone\n", style.Dim.Render("○"))
			worktreeAbsent = true
		} else {
			return fmt.Errorf("worktree removal failed: %w", err)
		}
	} else {
		fmt.Fprintf(out, "  %s deleted worktree\n", style.Success.Render("✓"))
	}

	// Step 4: Delete local branch (if we know it)
	// Local branch can always be deleted (worktree is already gone).
	// Remote branch is never deleted during nuke — the merge pipeline owns
	// remote branch cleanup after a successful merge (formerly gt mq
	// post-merge, now removed). This prevents the race where nuke deletes the
	// branch before the merge has landed. (gt-v5ku)
	if branchToDelete != "" {
		deleteErr := deleteRigPolecatBranch(r.Path, branchToDelete)
		if deleteErr != nil {
			fmt.Fprintf(out, "  %s branch delete: %v\n", style.Dim.Render("○"), deleteErr)
		} else {
			fmt.Fprintf(out, "  %s deleted local branch %s\n", style.Success.Render("✓"), branchToDelete)
		}
		// Only claim preservation for a ref this run actually verified. When the
		// override let an unpreserved branch through, say so — silence here is
		// how a nuke reports success after destroying the only copy (gt-yxys).
		switch {
		case supersededLocal != "":
			fmt.Fprintf(out, "  %s %s is kept locally at %s; the nuke left any origin copy as it was\n",
				style.Dim.Render("○"), branchToDelete, supersededLocal)
		case preservedRef != "" && onOriginUnmerged:
			fmt.Fprintf(out, "  %s %s is on origin at %s; the landing worker takes it from there\n",
				style.Dim.Render("○"), branchToDelete, sha7(seatTip))
		case preservedRef != "" && alreadyOnRemote:
			fmt.Fprintf(out, "  %s %s's work already on %s\n", style.Dim.Render("○"), branchToDelete, preservedRef)
		case preservedRef != "":
			fmt.Fprintf(out, "  %s remote ref %s preserved for the landing worker\n", style.Dim.Render("○"), preservedRef)
		case opts.AcknowledgeUnpreserved:
			fmt.Fprintf(out, "  %s %s deleted with no remote copy (%s)\n",
				style.Warning.Render("⚠"), branchToDelete, NukeAcknowledgeUnpreservedFlag)
		default:
			fmt.Fprintf(out, "  %s %s had no remote copy to report\n",
				style.Warning.Render("⚠"), branchToDelete)
		}
	}

	// Step 4.5: Report the hooked work bead's final state; a kept hook gets the
	// resume comment now that removal can no longer change it.
	hookedWork.finish()

	// Step 4.6: Forget the seat's kept sandbox-seat record. Only the daemon's end
	// clears it, so a nuke left it to raise sandbox.seat_kept and to be read by a
	// new seat of the same name (gt-0qrsul). The seat is already reset: a failed
	// removal is a warning.
	forgetKept := deps.ForgetKept
	if forgetKept == nil {
		forgetKept = func(rig, name string) error {
			return daemon.ForgetKeptSandboxSeat(beads.FindTownRoot(r.Path), rig, name)
		}
	}
	if err := forgetKept(rigName, polecatName); err != nil {
		fmt.Fprintf(out, "  %s kept sandbox-seat record: %v\n", style.Warning.Render("⚠"), err)
	}

	// Step 5: Purge closed ephemeral beads (wisps) accumulated during sessions.
	// Without this, closed wisps from mol-polecat-work steps, mol-witness-patrol
	// cycles, etc. accumulate across sessions and pollute bd ready/list (hq-6161m).
	if opts.PurgeClosedEphemerals {
		purgeClosedEphemeralBeads(beads.New(r.Path), beads.FindTownRoot(r.Path), r.Path)
	}

	// A seat with no session, no worktree and no intent record was gone before
	// this nuke: name what is missing instead of "Nuked 1 polecat(s)". A record
	// the seat owns keeps success; an unreadable one says so (gt-g7nf8x).
	if sessionAbsent && worktreeAbsent {
		present, err := intent.Exists(filepath.Dir(r.Path), polecatIntentSeat(rigName, polecatName))
		if err != nil {
			fmt.Fprintf(out, "  %s seat record: %v\n", style.Warning.Render("⚠"), err)
		} else if !present {
			return fmt.Errorf("no polecat %s/%s: no session, no worktree, no seat record", rigName, polecatName)
		}
	}

	// gt-7kr: destruction left no audit trail — nuke never emitted a feed
	// event. Best-effort: never fail the nuke over the feed.
	reason := "nuked"
	if opts.Force {
		reason = "nuked --force"
	}
	_ = events.LogFeed(events.TypeKill, nukeActorIdentity(), events.KillPayload(rigName, polecatName, reason))

	return nil
}

// nukeSurvivingWorkFn is the shared surviving-work predicate for a rig; a
// seam for tests.
var nukeSurvivingWorkFn = polecat.SurvivingWorkForIssue

// nukeHookedWork carries a nuke's hooked work bead from the release decision
// (before the sandbox is removed) to the final report (after).
type nukeHookedWork struct {
	rel      polecatWorkReleaser
	survives func(beadID string) (string, error)
	agentID  string
	beadID   string
	// verdict is the survival answer the pre-removal decision rested on; it is
	// handed to removal so the two steps cannot reach different verdicts for
	// this bead (gt-kud90).
	verdict polecat.SurvivalVerdict
}

// startNukeHookedWork decides what happens to the nuked polecat's hooked work
// bead before the sandbox is removed. The bead is the polecat record's issue
// or, for a polecat reaped before its nuke, the bead readHook names.
// Only a bead still held by this polecat is touched. Surviving work
// — or an unknown answer — keeps the hook for now; otherwise the bead is
// released through the shared compare-and-release helper. Returns nil when
// there is nothing left to settle after removal.
func startNukeHookedWork(rel polecatWorkReleaser, survives func(beadID string) (string, error),
	rigName, polecatName string, p *polecat.Polecat, readHook func() string) *nukeHookedWork {
	beadID := ""
	if p != nil {
		beadID = p.Issue
	}
	if beadID == "" && readHook != nil {
		beadID = readHook()
	}
	if beadID == "" {
		return nil
	}
	h := &nukeHookedWork{rel: rel, survives: survives, agentID: fmt.Sprintf("%s/polecats/%s", rigName, polecatName), beadID: beadID}
	if held, _ := heldBy(rel, h.agentID, beadID); !held {
		return nil
	}
	h.verdict = polecat.VerdictFrom(survives(beadID))
	if h.verdict.NothingToProtect() {
		// Released before removal, but the verdict still rides into removal
		// through judged(): unassignWorkBeads then replays it instead of asking
		// the rig's git a second time, which for a rig with no .repo.git would
		// fail closed and keep the hook the nuke has just released (gt-3lvcjz.4).
		// finish() sees the bead is no longer held and does nothing.
		h.release()
	}
	return h
}

// judged reports the verdict this nuke reached for its hooked bead before
// removal, so removal's unassignWorkBeads replays it instead of asking about
// the same bead a second time (gt-kud90). A nothing-to-protect verdict rides
// too: the bead was released already, and the replay is what lets removal
// record the reassignment without opening the rig's git, which for a rig with
// no .repo.git would fail closed and keep a hook the nuke has released.
func (h *nukeHookedWork) judged() map[string]polecat.SurvivalVerdict {
	if h == nil {
		return nil
	}
	return map[string]polecat.SurvivalVerdict{h.beadID: h.verdict}
}

func (h *nukeHookedWork) release() {
	if out := releasePolecatWork(h.rel, h.agentID, h.beadID); !out.Released && out.SkipNote != "" {
		fmt.Printf("  %s hooked work %s not released: %s\n", style.Dim.Render("○"), h.beadID, out.SkipNote)
	}
}

// finish settles a kept hook once removal (and the local branch delete) is
// over. Survival is asked again — the verdict carried from before removal is
// stale by now, because deleting the local branch can drop the last copy of the
// work — and the hook that stays gets a comment built from the final answer:
// the resume command for a branch, or the command to re-check an unknown one.
func (h *nukeHookedWork) finish() {
	if h == nil || h.verdict.NothingToProtect() {
		// Nothing was kept: the bead was released before removal and removal
		// replayed that verdict, so there is no hook to settle.
		return
	}
	if held, _ := heldBy(h.rel, h.agentID, h.beadID); !held {
		return
	}
	verdict := polecat.VerdictFrom(h.survives(h.beadID))
	branch := verdict.SurvivesOn()
	rigName := strings.SplitN(h.agentID, "/", 2)[0]
	var note, text string
	switch {
	case branch != "":
		note = "work survives on " + branch
		text = fmt.Sprintf("gt polecat nuke: %s was nuked with its work preserved on branch %s. "+
			"The bead stays hooked so a re-sling does not start a fresh polecat from main over that work.\n"+
			"Resume it:          gt sling %s %s --branch %s\n"+
			"Discard and redo:   gt sling %s %s --force",
			h.agentID, branch, h.beadID, rigName, branch, h.beadID, rigName)
	case verdict.Unknown():
		note = "could not verify surviving work"
		text = fmt.Sprintf("gt polecat nuke: %s was nuked; hook kept: could not verify surviving work; "+
			"run gt polecat surviving-work %s", h.agentID, h.beadID)
	default:
		h.release()
		return
	}
	fmt.Printf("  %s Kept %s hooked: %s\n", style.Dim.Render("○"), h.beadID, note)
	if err := h.rel.Annotate(h.beadID, text); err != nil {
		fmt.Printf("  %s Could not annotate %s: %v\n", style.Dim.Render("Warning:"), h.beadID, err)
	}
}

// readAgentHookBeadFn is a seam for tests.
var readAgentHookBeadFn = readAgentHookBead

// readAgentHookBeadWith answers the work bead a seat's intent record holds,
// read at the town root derived from the rig's path. A silent or unreadable
// record answers no work bead; an unreadable one also warns, naming the seat.
// An empty answer leaves a bead assigned to the removed seat, which the
// dead-hooked patrol reaps, and never makes a seat read as free (gt-cleg72).
func readAgentHookBeadWith(warn io.Writer, r *rig.Rig, rigName, polecatName string,
	readFacts func(townRoot string, seat intent.Seat) (seatfacts.Facts, error)) string {
	seat := polecatIntentSeat(rigName, polecatName)
	facts, err := readFacts(filepath.Dir(r.Path), seat)
	if err != nil {
		fmt.Fprintf(warn, "  %s could not read the intent record of %s/polecats/%s: %v; answering no work bead\n",
			style.Warning.Render("Warning:"), rigName, polecatName, err)
		return ""
	}
	if _, bead, answered := seatfacts.State(facts); answered {
		return bead
	}
	return ""
}

// readAgentHookBead returns the work bead of a polecat's seat record when the
// record answers, and "" when it is silent or unreadable.
func readAgentHookBead(r *rig.Rig, rigName, polecatName string) string {
	return readAgentHookBeadWith(os.Stderr, r, rigName, polecatName, seatfacts.Read)
}

// nukeActorIdentity returns a best-effort identity string for the agent or
// operator performing a nuke, for feed-event attribution. Falls back to
// "unknown" rather than failing the nuke over an identity lookup.
func nukeActorIdentity() string {
	roleInfo, err := GetRole()
	if err != nil {
		return "unknown"
	}
	return formatActorIdentity(roleInfo)
}

// formatActorIdentity renders a RoleInfo as a feed-attribution actor string.
// Pulled out of nukeActorIdentity so the formatting itself is testable
// without a real Gas Town workspace on disk.
func formatActorIdentity(roleInfo RoleInfo) string {
	switch roleInfo.Role {
	case RoleCrew:
		return fmt.Sprintf("%s/crew/%s", roleInfo.Rig, roleInfo.Polecat)
	case RolePolecat:
		return fmt.Sprintf("%s/%s", roleInfo.Rig, roleInfo.Polecat)
	default:
		return string(roleInfo.Role)
	}
}

// nukeCleanupMolecules burns any molecule attached to a work bead during polecat nuke.
// This prevents stale attached_molecule references from blocking re-dispatch (gt-npzy).
// Best-effort: failures are logged but don't abort the nuke.
//
// store, when non-nil, is the database to use instead of bd; the nuke's tests
// inject an in-memory one, because the unit tier starts no bd process.
func nukeCleanupMolecules(workBeadID string, r *rig.Rig, store beads.Client) {
	// Use mayor/rig as workDir so ResolveBeadsDir finds the Dolt-backed
	// .beads/ directory, not the gitignored rig-root .beads/. Without this,
	// detach/close operations route to the wrong database and the stale
	// molecule attachment persists on the work bead. (gt--1up)
	bd := store
	if bd == nil {
		bd = beads.New(filepath.Join(r.Path, "mayor", "rig"))
	}

	// Fetch the work bead to check for attached molecules
	issue, err := bd.Show(workBeadID)
	if err != nil {
		fmt.Printf("  %s molecule cleanup: could not fetch work bead %s: %v\n",
			style.Dim.Render("○"), workBeadID, err)
		return
	}

	attachment := beads.ParseAttachmentFields(issue)
	if attachment == nil || attachment.AttachedMolecule == "" {
		return // No molecule attached — nothing to clean up
	}

	moleculeID := attachment.AttachedMolecule

	// Force-close descendant steps before detaching (prevents orphaned step beads).
	// Uses force variant since nuke is destructive — must succeed even for beads in
	// invalid states. Best-effort — log but proceed in nuke path.
	if _, err := forceCloseDescendants(bd, moleculeID); err != nil {
		style.PrintWarning("nuke: could not close descendants of %s: %v", moleculeID, err)
	}

	// Detach the molecule with audit trail
	if _, detachErr := beads.DetachMoleculeWithAudit(bd, workBeadID, beads.DetachOptions{
		Operation: "burn",
		Reason:    "polecat nuked: cleaning stale molecule",
	}); detachErr != nil {
		fmt.Printf("  %s molecule detach failed for %s: %v\n",
			style.Warning.Render("⚠"), moleculeID, detachErr)
		return
	}

	// Remove dependency bonds so stale molecule discovery does not block re-dispatch.
	removeMoleculeBonds(bd, workBeadID, moleculeID)

	// Force-close the orphaned wisp root so it doesn't linger
	if closeErr := bd.ForceCloseWithReason("burned: polecat nuked", moleculeID); closeErr != nil {
		fmt.Printf("  %s molecule root close failed for %s: %v\n",
			style.Warning.Render("⚠"), moleculeID, closeErr)
	} else {
		fmt.Printf("  %s burned stale molecule %s from work bead %s\n",
			style.Success.Render("✓"), moleculeID, workBeadID)
	}
}

// cleanupOrphanedProcesses kills Claude processes that survived session termination.
// Uses aggressive zombie detection via tmux session verification.
func cleanupOrphanedProcesses() {
	results, err := util.CleanupZombieClaudeProcesses()
	for _, line := range orphanSweepLines(results, err) {
		fmt.Println(line)
	}
}

// orphanSweepLines formats the outcome of the host orphan sweep. A host with no
// tmux server has nothing to sweep and yields util.ErrTmuxNoServer, which is
// reported as a skip rather than a failure.
func orphanSweepLines(results []util.ZombieCleanupResult, err error) []string {
	if err != nil {
		if errors.Is(err, util.ErrTmuxNoServer) {
			return []string{fmt.Sprintf("  %s host orphan sweep skipped: no tmux server, so no process was looked at", style.Dim.Render("○"))}
		}
		return []string{fmt.Sprintf("  %s orphan cleanup check failed: %v", style.Dim.Render("○"), err)}
	}

	var killed, escalated int
	for _, r := range results {
		switch r.Signal {
		case "SIGTERM", "SIGKILL":
			killed++
		case "UNKILLABLE":
			escalated++
		}
	}

	var lines []string
	if killed > 0 {
		lines = append(lines, fmt.Sprintf("  %s cleaned up %d orphaned process(es)", style.Success.Render("✓"), killed))
	}
	if escalated > 0 {
		lines = append(lines, fmt.Sprintf("  %s %d process(es) survived SIGKILL (unkillable)", style.Warning.Render("⚠"), escalated))
	}
	return lines
}

func runPolecatStale(cmd *cobra.Command, args []string) error {
	rigName := args[0]
	mgr, r, err := getPolecatManager(rigName)
	if err != nil {
		return err
	}

	fmt.Printf("Detecting stale polecats in %s (threshold: %d commits behind main)...\n\n", r.Name, polecatStaleThreshold)

	staleInfos, err := mgr.DetectStalePolecats(polecatStaleThreshold)
	if err != nil {
		return fmt.Errorf("detecting stale polecats: %w", err)
	}

	if len(staleInfos) == 0 {
		fmt.Println("No polecats found.")
		return nil
	}

	// JSON output
	if polecatStaleJSON {
		return json.NewEncoder(os.Stdout).Encode(staleInfos)
	}

	// Summary counts
	var staleCount, safeCount int
	for _, info := range staleInfos {
		if info.IsStale {
			staleCount++
		} else {
			safeCount++
		}
	}

	// Display results
	for _, info := range staleInfos {
		statusIcon := style.Success.Render("●")
		statusText := "active"
		if info.IsStale {
			statusIcon = style.Warning.Render("○")
			statusText = "stale"
		}

		fmt.Printf("%s %s (%s)\n", statusIcon, style.Bold.Render(info.Name), statusText)

		// Session status
		if info.HasActiveSession {
			fmt.Printf("    Session: %s\n", style.Success.Render("running"))
		} else {
			fmt.Printf("    Session: %s\n", style.Dim.Render("stopped"))
		}

		// Commits behind
		if info.CommitsBehind > 0 {
			behindStyle := style.Dim
			if info.CommitsBehind >= polecatStaleThreshold {
				behindStyle = style.Warning
			}
			fmt.Printf("    Behind main: %s\n", behindStyle.Render(fmt.Sprintf("%d commits", info.CommitsBehind)))
		}

		// Agent state
		if info.AgentState != "" {
			fmt.Printf("    Agent state: %s\n", info.AgentState)
		} else {
			fmt.Printf("    Agent state: %s\n", style.Dim.Render("no bead"))
		}

		// Uncommitted work
		if info.HasUncommittedWork {
			fmt.Printf("    Uncommitted: %s\n", style.Error.Render("yes"))
		}

		// Reason
		fmt.Printf("    Reason: %s\n", info.Reason)
		fmt.Println()
	}

	// Summary
	fmt.Printf("Summary: %d stale, %d active\n", staleCount, safeCount)

	// Cleanup if requested
	if polecatStaleCleanup && staleCount > 0 {
		fmt.Println()
		if polecatStaleDryRun {
			fmt.Printf("Would clean up %d stale polecat(s):\n", staleCount)
			for _, info := range staleInfos {
				if info.IsStale {
					fmt.Printf("  - %s: %s\n", info.Name, info.Reason)
				}
			}
		} else {
			fmt.Printf("Cleaning up %d stale polecat(s)...\n", staleCount)
			nuked := 0
			batchPurge := staleCount > 1
			for _, info := range staleInfos {
				if !info.IsStale {
					continue
				}
				fmt.Printf("Nuking %s...\n", info.Name)
				if err := nukePolecatFullWithOptions(info.Name, rigName, mgr, r, nukePolecatOptions{
					PurgeClosedEphemerals: !batchPurge,
				}); err != nil {
					fmt.Printf("  %s (%v)\n", style.Error.Render("failed"), err)
				} else {
					nuked++
				}
			}
			if batchPurge && nuked > 0 {
				purgeClosedEphemeralBeads(beads.New(r.Path), beads.FindTownRoot(r.Path), r.Path)
			}
			fmt.Printf("\n%s Nuked %d stale polecat(s).\n", style.SuccessPrefix, nuked)

			// Clean up any orphaned processes that survived session termination
			cleanupOrphanedProcesses()
		}
	}

	return nil
}

func runPolecatPrune(cmd *cobra.Command, args []string) error {
	// The all-rigs sweep is a separate path by design: it must not inherit
	// the single-rig form's delete-by-default behavior or its no-remote rule,
	// and it answers a contradicting flag instead of quietly ignoring it.
	if polecatPruneAllRigs {
		switch {
		case polecatPruneRemote:
			return fmt.Errorf("--remote is not supported with --all-rigs: the sweep only reads local refs")
		case polecatPruneApply && polecatPruneDryRun:
			return fmt.Errorf("--apply and --dry-run contradict each other")
		}
		return runPolecatPruneAllRigs(os.Stdout, polecatPruneApply)
	}
	if polecatPruneApply {
		return fmt.Errorf("--apply requires --all-rigs")
	}

	rigName := args[0]

	mgr, r, err := getPolecatManager(rigName)
	if err != nil {
		return err
	}
	return pruneRigPolecatBranches(mgr, r)
}

// pruneRigPolecatBranches prunes one rig's stale polecat branches in the
// rig's shared bare repo, the repo gt polecat prune runs its branch
// operations in.
func pruneRigPolecatBranches(mgr *polecat.Manager, r *rig.Rig) error {
	repoGit, err := getRigGit(r.Path)
	if err != nil {
		return err
	}

	fmt.Printf("Pruning stale polecat branches in %s...\n", r.Name)

	// First, prune stale remote-tracking refs so we detect deleted remote branches
	if err := repoGit.FetchPrune("origin"); err != nil {
		if polecatPruneRemote {
			return fmt.Errorf("refreshing origin before remote prune: %w", err)
		}
		fmt.Printf("  %s fetch --prune: %v (continuing anyway)\n", style.Warning.Render("⚠"), err)
	}

	// Prune local branches that are merged or have no remote
	pruned, err := repoGit.PruneStaleBranches("polecat/*", polecatPruneDryRun)
	if err != nil {
		return fmt.Errorf("pruning local branches: %w", err)
	}

	if len(pruned) == 0 {
		fmt.Println("No stale local polecat branches found.")
	} else {
		verb := "Pruned"
		if polecatPruneDryRun {
			verb = "Would prune"
		}
		for _, b := range pruned {
			fmt.Printf("  %s %s (%s)\n", style.Success.Render("✓"), b.Name, b.Reason)
		}
		fmt.Printf("\n%s %d local branch(es).\n", verb, len(pruned))
	}

	// Optionally prune remote polecat branches
	if polecatPruneRemote {
		fmt.Println()
		fmt.Println("Pruning remote polecat branches...")

		hasOpenPR := func(branch, headSHA string) bool { return remotePolecatBranchHasOpenPR(repoGit, branch, headSHA) }
		remoteResult, remoteErr := pruneRemotePolecatBranches(os.Stdout, managerStateLookup(mgr), hasOpenPR, repoGit, polecatPruneDryRun)
		if remoteErr != nil {
			return remoteErr
		}

		reportRemotePolecatPrune(os.Stdout, remoteResult, polecatPruneDryRun)
	}

	return nil
}

// reportRemotePolecatPrune prints the summary of a --remote prune. A run
// that pruned nothing because branches are PR-protected must not say no
// stale branches were found: that says the opposite of what happened.
func reportRemotePolecatPrune(out io.Writer, res remotePolecatPruneResult, dryRun bool) {
	if res.Pruned > 0 {
		verb := "Pruned"
		if dryRun {
			verb = "Would prune"
		}
		fmt.Fprintf(out, "\n%s %d remote branch(es).\n", verb, res.Pruned)
	} else if res.OpenPR == 0 {
		fmt.Fprintln(out, "No stale remote polecat branches found.")
	}
	if res.OpenPR > 0 {
		fmt.Fprintf(out, "\n%s %d remote branch(es) left in place: open PR exists (gas-fk4).\n", style.Dim.Render("○"), res.OpenPR)
	}
}

// minRemoteBranchPruneAge is the minimum time a generated polecat branch must
// have existed before --remote pruning will even consider deleting it,
// regardless of what beads/tmux report about its owning polecat. Ancestry
// alone cannot tell a truly stale, abandoned branch apart from one that
// belongs to a polecat still mid-spawn in the very dispatch burst that
// triggered this prune run: a brand-new branch with zero commits ahead of
// the base is trivially "merged" into it, exactly like a merged-and-abandoned
// one (gt-527j). This grace window is a backstop for state that has not
// propagated yet, independent of the liveness lookup below.
const minRemoteBranchPruneAge = 15 * time.Minute

// polecatStateLookup resolves a polecat's current lifecycle state by name.
// The production implementation wraps a *polecat.Manager's Get; tests
// substitute a deterministic fake so a remote-prune decision never depends
// on a live beads/tmux backend to be exercised.
type polecatStateLookup func(name string) (polecat.State, error)

// managerStateLookup adapts a polecat.Manager (nil-safe) to a
// polecatStateLookup. A nil manager yields a nil lookup, which
// remotePolecatBranchEligibleForPrune treats as "cannot verify" and fails
// closed.
func managerStateLookup(mgr *polecat.Manager) polecatStateLookup {
	if mgr == nil {
		return nil
	}
	return func(name string) (polecat.State, error) {
		p, err := mgr.Get(name)
		if err != nil {
			return "", err
		}
		return p.State, nil
	}
}

// remotePolecatBranchEligibleForPrune reports whether branch may even be
// considered for remote pruning, before the ancestry/merge-preservation
// check runs. It fails closed — returns false — on every case it cannot
// positively clear: an unparseable branch name, an undecodable or too-young
// generated timestamp, a missing state lookup, or a polecat whose live state
// could not be read. Only a branch that is old enough AND whose owning
// polecat is demonstrably not live (idle/done, or no such identity exists
// any more) is eligible; the caller still has to prove it is actually
// preserved on the target branch on top of that (git branch -d semantics —
// unmerged work is never deleted).
func remotePolecatBranchEligibleForPrune(lookup polecatStateLookup, branch string, now time.Time) bool {
	meta, ok := polecat.ParseGeneratedBranchName(branch)
	if !ok || meta.Polecat == "" {
		return false
	}

	generatedAt, ok := meta.GeneratedAt()
	if !ok || now.Sub(generatedAt) < minRemoteBranchPruneAge {
		return false
	}

	if lookup == nil {
		return false
	}
	state, err := lookup(meta.Polecat)
	if err != nil {
		// A definitive "no such polecat identity" means nothing can be live
		// under this name any more. Any other error (beads/tmux unreadable,
		// timeout, ...) is an unknown state, which fails closed.
		return errors.Is(err, polecat.ErrPolecatNotFound)
	}
	return state.IsReuseEligible()
}

// remotePolecatBranchHasOpenPR reports whether a remote polecat branch carries
// an open pull request, in which case --remote pruning must leave it alone. It
// fails closed: a lookup that errors is reported as "protected", because the
// only error that could mean otherwise is a definitive "no such PR". One
// consequence is that a rig whose origin is not a GitHub repo has no --remote
// pruning at all — the same outcome the retired gt mq post-merge branch delete
// reached when the guard was introduced there (gas-fk4).
//
// It is a package-level var, like the prune flags above it, because
// runPolecatPrune's tests drive real local file remotes: the lookup resolves the
// repo through the GitHub CLI, so against a local remote it reports *every*
// branch as PR-protected and would mask every other pruning rule under test.
var remotePolecatBranchHasOpenPR = func(repoGit *git.Git, branch, headSHA string) bool {
	return repoGit.HasOpenPullRequest(git.PullRequestRef{Branch: branch, HeadSHA: headSHA})
}

// remotePolecatPruneResult reports what a --remote prune pass did. The two
// counts are reported separately because a branch held back for an open pull
// request is not the same outcome as finding nothing to prune: the operator
// needs to see that stale branches exist and why they were kept.
type remotePolecatPruneResult struct {
	Pruned int // deleted, or on a dry run what would be deleted
	OpenPR int // left in place because an open pull request still points at them
}

// remotePruneRepo is the git surface of --remote pruning. *git.Git
// implements it; unit tests use an in-memory set of remote refs.
type remotePruneRepo interface {
	RemoteDefaultBranch() string
	CleanDefaultBranchBaseRef(remote, defaultBranch string) string
	FetchPrune(remote string) error
	ListPushRemoteRefsWithHashes(remote, prefix string) ([]git.RemoteRef, error)
	PushRemoteRefTargetStatus(remote string, ref git.RemoteRef, target string) (git.BranchPreservationStatus, error)
	DeleteRemoteBranchIfAt(remote, branch, expectedHash string) error
}

var _ remotePruneRepo = (*git.Git)(nil)

// pruneRemotePolecatBranches deletes (or on a dry run lists) the remote
// polecat branches that are safe to prune, reporting each to out. hasOpenPR
// is the open-PR guard; runPolecatPrune passes remotePolecatBranchHasOpenPR.
func pruneRemotePolecatBranches(out io.Writer, lookup polecatStateLookup, hasOpenPR func(branch, headSHA string) bool, repoGit remotePruneRepo, dryRun bool) (remotePolecatPruneResult, error) {
	var result remotePolecatPruneResult
	defaultBranch := repoGit.RemoteDefaultBranch()
	target := repoGit.CleanDefaultBranchBaseRef("origin", defaultBranch)
	if targetRemote := git.RemoteForRef(target); targetRemote != "" && targetRemote != "origin" {
		if err := repoGit.FetchPrune(targetRemote); err != nil {
			return result, fmt.Errorf("refreshing %s before remote prune: %w", targetRemote, err)
		}
	}
	remoteRefs, lsErr := repoGit.ListPushRemoteRefsWithHashes("origin", "refs/heads/polecat/")
	if lsErr != nil {
		return result, fmt.Errorf("listing remote refs: %w", lsErr)
	}

	now := time.Now()
	for _, ref := range remoteRefs {
		if !strings.HasPrefix(ref.Name, "refs/heads/") {
			continue
		}
		branch := strings.TrimPrefix(ref.Name, "refs/heads/")
		if !remotePolecatBranchEligibleForPrune(lookup, branch, now) {
			continue
		}

		status, statusErr := repoGit.PushRemoteRefTargetStatus("origin", ref, target)
		if statusErr != nil || !status.Preserved {
			continue
		}

		// Deleting a branch that has an open pull request makes GitHub
		// auto-close the PR as "closed" (not "merged"), destroying the PR
		// audit trail (gas-fk4). The guard sits after every other gate, as it
		// did in the retired gt mq post-merge cleanup, so only branches
		// this pass would otherwise delete are reported as PR-protected.
		if hasOpenPR(branch, ref.Hash) {
			fmt.Fprintf(out, "  %s Skipping remote branch %s: open PR exists (gas-fk4)\n", style.Dim.Render("○"), branch)
			result.OpenPR++
			continue
		}

		if dryRun {
			fmt.Fprintf(out, "  Would delete remote: %s\n", style.Dim.Render(branch))
			result.Pruned++
			continue
		}
		if delErr := repoGit.DeleteRemoteBranchIfAt("origin", branch, ref.Hash); delErr != nil {
			fmt.Fprintf(out, "  %s remote %s: %v\n", style.Warning.Render("⚠"), branch, delErr)
			continue
		}
		fmt.Fprintf(out, "  %s deleted remote %s\n", style.Success.Render("✓"), branch)
		result.Pruned++
	}

	return result, nil
}

// runPolecatPoolInit creates a persistent polecat pool for a rig.
// Creates N polecats with identities and worktrees in IDLE state.
// Existing polecats are preserved — only new ones are created.
func runPolecatPoolInit(cmd *cobra.Command, args []string) error {
	rigName := args[0]

	mgr, r, err := getPolecatManager(rigName)
	if err != nil {
		return err
	}

	// Determine pool size: flag > rig config > default. A config.json that
	// exists but does not decode stops the command: the operator is here to
	// configure this rig, so silently using defaults would write the wrong
	// pool (gt-w8dw5).
	rigCfg, cfgErr := rig.LoadRigConfigIfPresent(r.Path)
	if cfgErr != nil {
		return fmt.Errorf("reading %s: %w", filepath.Join(r.Path, "config.json"), cfgErr)
	}
	poolSize := 4 // default
	if rigCfg != nil && rigCfg.PolecatPoolSize > 0 {
		poolSize = rigCfg.PolecatPoolSize
	}
	if polecatPoolInitSize > 0 {
		poolSize = polecatPoolInitSize
	}

	// Determine names: rig config > name pool theme
	var fixedNames []string
	if rigCfg != nil && len(rigCfg.PolecatNames) > 0 {
		fixedNames = rigCfg.PolecatNames
	}

	// List existing polecats to avoid recreating them
	existing, err := mgr.List()
	if err != nil {
		return fmt.Errorf("listing existing polecats: %w", err)
	}
	existingNames := make(map[string]bool)
	for _, p := range existing {
		existingNames[p.Name] = true
	}

	fmt.Printf("Initializing persistent polecat pool for %s (target size: %d)\n", rigName, poolSize)
	if len(existing) > 0 {
		fmt.Printf("  Existing polecats: %d\n", len(existing))
	}

	// Build the list of names to create
	var namesToCreate []string
	if len(fixedNames) > 0 {
		// Use configured names, skip ones that already exist
		for _, name := range fixedNames {
			if len(namesToCreate)+len(existingNames) >= poolSize {
				break
			}
			if !existingNames[name] {
				namesToCreate = append(namesToCreate, name)
			}
		}
	} else {
		// Use name pool allocation for new names
		namePool := mgr.GetNamePool()
		namePool.Reconcile(existingNamesList(existing))
		for len(namesToCreate)+len(existingNames) < poolSize {
			name, allocErr := namePool.Allocate()
			if allocErr != nil {
				return fmt.Errorf("allocating polecat name: %w", allocErr)
			}
			if !existingNames[name] {
				namesToCreate = append(namesToCreate, name)
			}
		}
	}

	if len(namesToCreate) == 0 {
		fmt.Printf("\n%s Pool already at target size (%d polecats).\n", style.Bold.Render("✓"), len(existing))
		return nil
	}

	if polecatPoolInitDryRun {
		fmt.Printf("\nWould create %d polecat(s):\n", len(namesToCreate))
		for _, name := range namesToCreate {
			fmt.Printf("  %s %s\n", style.Dim.Render("→"), name)
		}
		return nil
	}

	// Create each polecat
	fmt.Printf("\nCreating %d polecat(s)...\n", len(namesToCreate))
	created := createPoolPolecats(os.Stdout, namesToCreate, mgr.Add)

	fmt.Printf("\n%s Pool initialized: %d created, %d total (target: %d)\n",
		style.Bold.Render("✓"), created, created+len(existing), poolSize)

	// Sync hooks so all polecat settings.json files reflect current defaults.
	// Pool-init may run long after rig-add, when gt defaults have changed.
	townRoot, twErr := workspace.FindFromCwdOrError()
	if twErr == nil {
		ensureHooksBase()
		if err := syncRigHooks(townRoot, rigName); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: failed to sync hooks after pool-init: %v\n", err)
		}
	}

	return nil
}

// createPoolPolecats adds each name in names with add and writes the loop's
// status lines to out. It returns how many polecats were created. The seat's
// state lives in its intent record, so creation writes no agent-bead state.
func createPoolPolecats(out io.Writer, names []string, add func(string) (*polecat.Polecat, error)) int {
	created := 0
	for _, name := range names {
		fmt.Fprintf(out, "  %s Creating %s...", style.Dim.Render("→"), name)
		p, addErr := add(name)
		if addErr != nil {
			fmt.Fprintf(out, " %s %v\n", style.Warning.Render("FAILED"), addErr)
			continue
		}
		fmt.Fprintf(out, " %s (%s)\n", style.Success.Render("✓"), style.Dim.Render(p.ClonePath))
		created++
	}
	return created
}

// existingNamesList extracts polecat names from a slice of Polecat pointers.
func existingNamesList(polecats []*polecat.Polecat) []string {
	names := make([]string, len(polecats))
	for i, p := range polecats {
		names[i] = p.Name
	}
	return names
}
