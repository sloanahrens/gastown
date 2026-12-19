// Package cmd provides CLI commands for the gt tool.
package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/crew"
	"github.com/steveyegge/gastown/internal/deps"
	"github.com/steveyegge/gastown/internal/doltserver"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/hooks"
	"github.com/steveyegge/gastown/internal/mail"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/rig"
	"github.com/steveyegge/gastown/internal/rigaudit"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/style"
	"github.com/steveyegge/gastown/internal/suggest"
	"github.com/steveyegge/gastown/internal/supervisor"
	"github.com/steveyegge/gastown/internal/tmux"
	"github.com/steveyegge/gastown/internal/workspace"
	"golang.org/x/term"
)

var rigCmd = &cobra.Command{
	Use:     "rig",
	GroupID: GroupWorkspace,
	Short:   "Manage rigs in the workspace",
	RunE:    requireSubcommand,
	Long: `Manage rigs (project containers) in the Gas Town workspace.

A rig is a container for managing a project and its agents:
  - mayor/rig/     Mayor's working clone for this rig
  - crew/<name>/   Human workspace(s)
  - polecats/      Worker directories
  - .beads/        Rig-level issue tracking`,
}

var rigAddCmd = &cobra.Command{
	Use:   "add <name> <git-url>",
	Short: "Add a new rig to the workspace",
	Long: `Add a new rig by cloning a repository.

This creates a rig container with:
  - config.json           Rig configuration
  - .beads/               Rig-level issue tracking (initialized)
  - plugins/              Rig-level plugin directory
  - mayor/rig/            Mayor's working clone
  - crew/                 Empty crew directory (add members with 'gt crew add')
  - polecats/             Worker directory (empty)

The command also:
  - Creates ~/gt/plugins/ (town-level) if it doesn't exist
  - Creates <rig>/plugins/ (rig-level)

Use --adopt to register an existing directory instead of creating new:
  - Reads existing config.json if present
  - Auto-detects git URL from origin remote (git-url argument not required)
  - Adds an entry to mayor/town.json (registry)

For a repo you don't own, use fork mode (fetch upstream, push to fork).
See docs/guides/fork-rig-setup.md for setup, verification, and recovery.

Example:
  gt rig add gastown https://github.com/steveyegge/gastown
  gt rig add my_project git@github.com:user/repo.git --prefix mp
  gt rig add existing_rig --adopt
  gt rig add gastown https://github.com/gastownhall/gastown \
    --push-url https://github.com/you/gastown \
    --upstream-url https://github.com/gastownhall/gastown`,
	Args: cobra.RangeArgs(1, 2),
	RunE: runRigAdd,
}

var rigListCmd = &cobra.Command{
	Use:   "list",
	Short: "List all rigs in the workspace",
	Long: `List all rigs registered in the Gas Town workspace.

For each rig, displays:
  - Rig name and operational state (OPERATIONAL, PARKED, DOCKED)
  - Number of live agent sessions
  - Number of polecats and crew members

Examples:
  gt rig list          # List all rigs with status
  gt rig list --json   # Output as JSON for scripting`,
	RunE: runRigList,
}

var rigRemoveCmd = &cobra.Command{
	Use:   "remove <name>",
	Short: "Remove a rig from the registry (does not delete files)",
	Long: `Remove a rig from the Gas Town registry.

This only removes the rig entry from mayor/town.json (registry) and cleans up
the beads route. The rig's files on disk are NOT deleted.

If the rig has running tmux sessions (polecats, crew),
you must shut them down first with 'gt rig shutdown' or use --force to
kill them automatically.

To fully remove a rig, delete the directory manually after unregistering.

Examples:
  gt rig remove myproject                    # Unregister (fails if sessions running)
  gt rig remove myproject --force            # Kill sessions then unregister
  gt rig remove myproject && rm -rf myproject # Unregister and delete files`,
	Args: cobra.ExactArgs(1),
	RunE: runRigRemove,
}

var rigResetCmd = &cobra.Command{
	Use:   "reset",
	Short: "Reset rig state (handoff content, mail, stale issues)",
	Long: `Reset various rig state.

By default, resets all resettable state. Use flags to reset specific items.

Examples:
  gt rig reset              # Reset all state
  gt rig reset --handoff    # Clear handoff content only
  gt rig reset --mail       # Clear stale mail messages only
  gt rig reset --stale      # Reset orphaned in_progress issues
  gt rig reset --stale --dry-run  # Preview what would be reset`,
	RunE: runRigReset,
}

var rigShutdownCmd = &cobra.Command{
	Use:   "shutdown <rig>",
	Short: "Gracefully stop all rig agents",
	Long: `Stop all agents in a rig.

This command gracefully shuts down:
- All polecat sessions

Before shutdown, checks all polecats for uncommitted work:
- Uncommitted changes (modified/untracked files)
- Stashes
- Unpushed commits

Use --force to force immediate shutdown (prompts if uncommitted work).
Use --nuclear to bypass ALL safety checks (will lose work!).

Examples:
  gt rig shutdown greenplace
  gt rig shutdown greenplace --force
  gt rig shutdown greenplace --nuclear  # DANGER: loses uncommitted work`,
	Args: cobra.ExactArgs(1),
	RunE: runRigShutdown,
}

var rigStatusCmd = &cobra.Command{
	Use:        "status [rig]",
	SuggestFor: []string{"health", "health-check", "healthcheck"},
	Short:      "Show detailed status for a specific rig",
	Long: `Show detailed status for a specific rig including all workers.

If no rig is specified, infers the rig from the current directory.

Displays:
- Rig information (name, path, beads prefix)
- Polecats (name, state, assigned issue, session status)
- Crew members (name, branch, session status, git status)

Examples:
  gt rig status           # Infer rig from current directory
  gt rig status gastown
  gt rig status beads`,
	Args: cobra.MaximumNArgs(1),
	RunE: runRigStatus,
}

var rigStopCmd = &cobra.Command{
	Use:   "stop <rig>...",
	Short: "Stop one or more rigs (shutdown semantics)",
	Long: `Stop all agents in one or more rigs.

This command is similar to 'gt rig shutdown' but supports multiple rigs.
For each rig, it gracefully shuts down:
- All polecat sessions

Before shutdown, checks all polecats for uncommitted work:
- Uncommitted changes (modified/untracked files)
- Stashes
- Unpushed commits

Use --force to force immediate shutdown (prompts if uncommitted work).
Use --nuclear to bypass ALL safety checks (will lose work!).

Examples:
  gt rig stop gastown
  gt rig stop gastown beads
  gt rig stop --force gastown beads
  gt rig stop --nuclear gastown  # DANGER: loses uncommitted work`,
	Args: cobra.MinimumNArgs(1),
	RunE: runRigStop,
}

var rigAuditCmd = &cobra.Command{
	Use:   "audit",
	Short: "Audit the town's rigs against the town and rig settings",
	Long: `Audit the town's registered rigs against the town and rig settings.

Prints each problem and a final verdict line, and exits non-zero when the
audit finds one, so a broken town never reads as clean.

Examples:
  gt rig audit`,
	Args: cobra.NoArgs,
	RunE: runRigAudit,
}

// Flags
var (
	rigAddPrefix         string
	rigAddLocalRepo      string
	rigAddBranch         string
	rigAddPushURL        string
	rigAddUpstreamURL    string
	rigAddAdopt          bool
	rigAddAdoptURL       string
	rigAddAdoptForce     bool
	rigAddFilter         string
	rigAddSparseCheckout []string
	rigResetHandoff      bool
	rigResetMail         bool
	rigResetStale        bool
	rigResetDryRun       bool
	rigResetRole         string
	rigShutdownForce     bool
	rigShutdownNuclear   bool
	rigStopForce         bool
	rigStopNuclear       bool
	rigListJSON          bool
	rigRemoveForce       bool
)

// uncommittedWorkCheck holds what checkUncommittedWork reads: the rig's
// polecats, each clone's git status, whether stdin is a terminal, the
// confirmation prompt and where messages go. realUncommittedWorkCheck wires
// the real ones; unit tests build one with fakes.
type uncommittedWorkCheck struct {
	listPolecats func(r *rig.Rig) ([]*polecat.Polecat, error)
	workStatus   func(clonePath string) (*git.UncommittedWorkStatus, error)
	isTerminal   func() bool
	prompt       func(question string) bool
	out          io.Writer
}

func realUncommittedWorkCheck() uncommittedWorkCheck {
	return uncommittedWorkCheck{
		listPolecats: func(r *rig.Rig) ([]*polecat.Polecat, error) {
			polecatGit := git.NewGit(r.Path)
			polecatMgr := polecat.NewManager(r, polecatGit, nil, townRegistry()) // nil tmux: just listing
			return polecatMgr.List()
		},
		workStatus: func(clonePath string) (*git.UncommittedWorkStatus, error) {
			return git.NewGit(clonePath).CheckUncommittedWork()
		},
		isTerminal: func() bool { return term.IsTerminal(int(os.Stdin.Fd())) },
		prompt:     promptYesNo,
		out:        os.Stdout,
	}
}

func init() {
	rootCmd.AddCommand(rigCmd)
	rigCmd.AddCommand(rigAddCmd)
	rigCmd.AddCommand(rigListCmd)
	rigCmd.AddCommand(rigRemoveCmd)
	rigCmd.AddCommand(rigResetCmd)
	rigCmd.AddCommand(rigShutdownCmd)
	rigCmd.AddCommand(rigMenuCmd)
	rigCmd.AddCommand(rigStatusCmd)
	rigCmd.AddCommand(rigStopCmd)
	rigCmd.AddCommand(rigAuditCmd)

	rigListCmd.Flags().BoolVar(&rigListJSON, "json", false, "Output as JSON")

	rigRemoveCmd.Flags().BoolVarP(&rigRemoveForce, "force", "f", false, "Kill running tmux sessions before removing (may lose uncommitted work)")

	rigAddCmd.Flags().StringVar(&rigAddPrefix, "prefix", "", "Beads issue prefix (default: derived from name)")
	rigAddCmd.Flags().StringVar(&rigAddLocalRepo, "local-repo", "", "Local repo path to share git objects (optional)")
	rigAddCmd.Flags().StringVar(&rigAddBranch, "branch", "", "Default branch name (default: auto-detected from remote)")
	rigAddCmd.Flags().StringVar(&rigAddPushURL, "push-url", "", "Push URL for read-only upstreams, i.e. push to fork (see docs/guides/fork-rig-setup.md)")
	rigAddCmd.Flags().StringVar(&rigAddUpstreamURL, "upstream-url", "", "Upstream repository URL for fork workflows (see docs/guides/fork-rig-setup.md)")
	rigAddCmd.Flags().BoolVar(&rigAddAdopt, "adopt", false, "Adopt an existing directory instead of creating new")
	rigAddCmd.Flags().StringVar(&rigAddAdoptURL, "url", "", "Git remote URL for --adopt (default: auto-detected from origin)")
	rigAddCmd.Flags().BoolVar(&rigAddAdoptForce, "force", false, "With --adopt, register even if git remote cannot be detected")
	rigAddCmd.Flags().StringVar(&rigAddFilter, "filter", "", "Partial clone filter (e.g. \"blob:none\", \"tree:0\") to reduce clone size")
	rigAddCmd.Flags().StringSliceVar(&rigAddSparseCheckout, "sparse-checkout", nil, "Sparse checkout paths (cone mode); comma-separated or repeated")

	rigResetCmd.Flags().BoolVar(&rigResetHandoff, "handoff", false, "Clear handoff content")
	rigResetCmd.Flags().BoolVar(&rigResetMail, "mail", false, "Clear stale mail addressed to the role being reset")
	rigResetCmd.Flags().BoolVar(&rigResetStale, "stale", false, "Reset orphaned in_progress issues (no active session)")
	rigResetCmd.Flags().BoolVar(&rigResetDryRun, "dry-run", false, "Show what would be reset without making changes")
	rigResetCmd.Flags().StringVar(&rigResetRole, "role", "", "Role to reset (default: auto-detect from cwd)")

	rigShutdownCmd.Flags().BoolVarP(&rigShutdownForce, "force", "f", false, "Force immediate shutdown (prompts if uncommitted work)")
	rigShutdownCmd.Flags().BoolVar(&rigShutdownNuclear, "nuclear", false, "DANGER: Bypass ALL safety checks (loses uncommitted work!)")

	rigStopCmd.Flags().BoolVarP(&rigStopForce, "force", "f", false, "Force immediate shutdown (prompts if uncommitted work)")
	rigStopCmd.Flags().BoolVar(&rigStopNuclear, "nuclear", false, "DANGER: Bypass ALL safety checks (loses uncommitted work!)")

}

func (c uncommittedWorkCheck) confirmUnsafeProceed(force bool) bool {
	// If --force and interactive TTY, prompt.
	if force && c.isTerminal() {
		fmt.Fprintln(c.out)
		return c.prompt("Proceed anyway?")
	}

	// Otherwise block with hint.
	if force {
		fmt.Fprintf(c.out, "\n%s requires an interactive terminal. Use %s to skip all checks (DANGER: will lose work!)\n",
			style.Bold.Render("--force"), style.Bold.Render("--nuclear"))
	} else {
		fmt.Fprintf(c.out, "\nUse %s to proceed with confirmation, or %s to skip all checks (DANGER: will lose work!)\n",
			style.Bold.Render("--force"), style.Bold.Render("--nuclear"))
	}
	return false
}

// checkUncommittedWork checks polecats in a rig for uncommitted work.
// operation is the verb shown in the warning (e.g. "stop", "shutdown", "restart").
// Returns true if the caller should proceed, false if it should abort.
// When force is true and stdin is a TTY, prompts the user to confirm.
// When force is true but stdin is NOT a TTY, blocks (same as no --force).
// All user-facing messages are printed internally.
func checkUncommittedWork(r *rig.Rig, rigName, operation string, force bool) (proceed bool) {
	return realUncommittedWorkCheck().check(r, rigName, operation, force)
}

func (c uncommittedWorkCheck) check(r *rig.Rig, rigName, operation string, force bool) (proceed bool) {
	polecats, err := c.listPolecats(r)
	if err != nil {
		fmt.Fprintf(c.out, "%s Could not check polecats for uncommitted work: %v\n",
			style.Warning.Render("⚠"), err)
		return c.confirmUnsafeProceed(force)
	}
	if len(polecats) == 0 {
		return true
	}

	var problemPolecats []struct {
		name   string
		status *git.UncommittedWorkStatus
	}
	var checkErrors []struct {
		name string
		err  error
	}
	for _, p := range polecats {
		status, err := c.workStatus(p.ClonePath)
		if err != nil {
			checkErrors = append(checkErrors, struct {
				name string
				err  error
			}{p.Name, err})
			continue
		}
		if status == nil {
			checkErrors = append(checkErrors, struct {
				name string
				err  error
			}{p.Name, fmt.Errorf("no status returned")})
			continue
		}
		if !status.Clean() {
			problemPolecats = append(problemPolecats, struct {
				name   string
				status *git.UncommittedWorkStatus
			}{p.Name, status})
		}
	}
	if len(problemPolecats) == 0 && len(checkErrors) == 0 {
		return true
	}

	if len(problemPolecats) > 0 {
		fmt.Fprintf(c.out, "\n%s Cannot %s %s - polecats have uncommitted work:\n",
			style.Warning.Render("⚠"), operation, rigName)
		for _, pp := range problemPolecats {
			fmt.Fprintf(c.out, "  %s: %s\n", style.Bold.Render(pp.name), pp.status.String())
		}
	}
	if len(checkErrors) > 0 {
		fmt.Fprintf(c.out, "\n%s Could not verify uncommitted work for:\n", style.Warning.Render("⚠"))
		for _, checkErr := range checkErrors {
			fmt.Fprintf(c.out, "  %s: %v\n", style.Bold.Render(checkErr.name), checkErr.err)
		}
	}

	return c.confirmUnsafeProceed(force)
}

func runRigAdd(cmd *cobra.Command, args []string) error {
	name := args[0]

	// Handle --adopt mode: register existing directory
	if rigAddAdopt {
		return runRigAdopt(cmd, args)
	}

	// Normal add mode requires git URL
	if len(args) < 2 {
		return fmt.Errorf("git-url is required (or use --adopt to register an existing directory)")
	}
	gitURL := args[1]

	if !isGitRemoteURL(gitURL) {
		return fmt.Errorf("invalid git URL %q: expected a remote URL (e.g. https://, git@host:, ssh://, s3://, file:///abs/path)\n\nTo use a local repo as the source, pass a file:// URL. To register an already-assembled rig directory, use:\n  gt rig add %s --adopt", gitURL, name)
	}

	// Ensure beads (bd) is available before proceeding
	if err := deps.EnsureBeads(); err != nil {
		return fmt.Errorf("beads dependency check failed: %w", err)
	}

	// Find workspace
	townRoot, err := workspace.FindFromCwdOrError()
	if err != nil {
		return fmt.Errorf("not in a Gas Town workspace: %w", err)
	}

	// Load rigs config. A missing file is a town with no rigs yet; a file
	// that does not parse is damage and registering a rig must not overwrite
	// it with one entry (gt-52mgl).
	rigsPath := filepath.Join(townRoot, "mayor", "rigs.json")
	rigsConfig, err := config.LoadRigsConfigOrEmpty(rigsPath)
	if err != nil {
		return fmt.Errorf("loading rigs config: %w", err)
	}

	// Create rig manager
	g := git.NewGit(townRoot)
	mgr := rig.NewManager(townRoot, rigsConfig, g)

	fmt.Printf("Creating rig %s...\n", style.Bold.Render(name))
	fmt.Printf("  Repository: %s\n", gitURL)
	if rigAddLocalRepo != "" {
		fmt.Printf("  Local repo: %s\n", rigAddLocalRepo)
	}

	// Validate push URL if provided
	rigAddPushURL = strings.TrimSpace(rigAddPushURL)
	if rigAddPushURL != "" && !isGitRemoteURL(rigAddPushURL) {
		return fmt.Errorf("invalid push URL %q: expected a remote URL (e.g. https://, git@host:, ssh://, s3://)", rigAddPushURL)
	}

	// Validate upstream URL if provided
	rigAddUpstreamURL = strings.TrimSpace(rigAddUpstreamURL)
	if rigAddUpstreamURL != "" && !isGitRemoteURL(rigAddUpstreamURL) {
		return fmt.Errorf("invalid upstream URL %q: expected a remote URL (e.g. https://, git@host:, ssh://, s3://)", rigAddUpstreamURL)
	}

	// Validate clone filter if provided
	if rigAddFilter != "" {
		validFilters := []string{"blob:none", "tree:0"}
		valid := false
		for _, f := range validFilters {
			if rigAddFilter == f {
				valid = true
				break
			}
		}
		if !valid {
			return fmt.Errorf("invalid --filter %q: supported values are %v", rigAddFilter, validFilters)
		}
		fmt.Printf("  Partial clone: --filter=%s\n", rigAddFilter)
	}
	if len(rigAddSparseCheckout) > 0 {
		fmt.Printf("  Sparse checkout: %v\n", rigAddSparseCheckout)
	}

	startTime := time.Now()

	// Add the rig
	newRig, err := mgr.AddRig(rig.AddRigOptions{
		Name:           name,
		GitURL:         gitURL,
		PushURL:        rigAddPushURL,
		UpstreamURL:    rigAddUpstreamURL,
		BeadsPrefix:    rigAddPrefix,
		LocalRepo:      rigAddLocalRepo,
		DefaultBranch:  rigAddBranch,
		CloneFilter:    rigAddFilter,
		SparseCheckout: rigAddSparseCheckout,
	})
	if err != nil {
		return fmt.Errorf("adding rig: %w", err)
	}
	// rigs.json is saved atomically inside AddRig; no separate save needed here.

	// Route registration is handled inside AddRig, before agent bead creation, to
	// avoid "no route found" warnings (#1424). The rig identity bead is created
	// from the rig root, where the rig's beads live (gt-3lvcjz.17), after the
	// gateway workspace step (gt-vk8kt4), so the push to the gateway is attempted
	// first.
	var createIdentity func() (*beads.Issue, error)
	if prefix := newRig.Config.Prefix; prefix != "" {
		beadsWorkDir := filepath.Join(townRoot, name)
		createIdentity = func() (*beads.Issue, error) {
			return beads.CreateRigBead(beads.New(beadsWorkDir), name, &beads.RigFields{Repo: gitURL, Prefix: prefix, State: beads.RigStateActive})
		}
	}

	// With a bd gateway configured, initialize the rig's database through bd.real
	// in a temporary workspace and push the town copy, so the rig is usable through
	// the gateway at once. A gateway or identity bead failure undoes the
	// registration (rigAddAfterWorkspace), so no half-made rig stays registered and
	// the steps below run only when both succeed (gt-40865m, gt-pfuhg4).
	gatewayErr, identityErr := processRigAddWorkspace(os.Getenv).runWithIdentity(cmd.Context(), townRoot, name, newRig.Config.Prefix, createIdentity)
	// The rest of the command runs only when the registration is kept: a failed
	// gateway or identity step undoes it and returns its error (gt-pfuhg4).
	return rigAddContinue(processRigAddUndo(), townRoot, name, newRig.Config.Prefix, filepath.Join(townRoot, name), gatewayErr, identityErr, func() error {
		// Auto-assign a namepool theme that doesn't collide with other rigs (gas-21k).
		autoAssignNamepoolTheme(os.Stdout, townRoot, name, mgr)

		// Ensure hooks-base.json exists before syncing (needed for gt hooks diff).
		ensureHooksBase()

		// Sync hooks for the new rig's targets
		if err := syncRigHooks(townRoot, name); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: failed to sync hooks for new rig: %v\n", err)
		}

		// Commit town-level config changes (rigs.json, daemon.json, routes.jsonl)
		// so they aren't reverted by git restore/checkout operations.
		commitTownConfigChanges(townRoot, name)

		// Refresh tmux cycle bindings on all running sessions so the new rig's
		// prefix is recognized by C-b n/p. Without this, existing sessions have
		// a stale grep pattern that doesn't include the new prefix.
		// See: https://github.com/steveyegge/gastown/issues/2299
		refreshCycleBindingsOnExistingSessions()

		elapsed := time.Since(startTime)

		// Read default branch from rig config
		defaultBranch := "main"
		rigPath := filepath.Join(townRoot, name)
		if rigCfg, cfgErr := rig.LoadRigConfigIfPresent(rigPath); cfgErr != nil {
			rig.WarnRigConfigOnce(rigPath, cfgErr)
		} else if rigCfg != nil && rigCfg.DefaultBranch != "" {
			defaultBranch = rigCfg.DefaultBranch
		}

		fmt.Printf("\n%s Rig created in %.1fs\n", style.Success.Render("✓"), elapsed.Seconds())
		fmt.Printf("\nStructure:\n")
		fmt.Printf("  %s/\n", name)
		fmt.Printf("  ├── config.json\n")
		fmt.Printf("  ├── .repo.git/        (shared bare repo for polecats)\n")
		fmt.Printf("  ├── .beads/           (prefix: %s)\n", newRig.Config.Prefix)
		fmt.Printf("  ├── plugins/          (rig-level plugins)\n")
		fmt.Printf("  ├── mayor/rig/        (clone: %s)\n", defaultBranch)
		fmt.Printf("  ├── crew/             (empty - add crew with 'gt crew add')\n")
		fmt.Printf("  └── polecats/         (.claude/ scaffolded for polecat sessions)\n")

		fmt.Printf("\nNext steps:\n")
		fmt.Printf("  gt crew add <name> --rig %s   # Create your personal workspace\n", name)
		fmt.Printf("  cd %s/crew/<name>              # Start working\n", filepath.Join(townRoot, name))

		return nil
	})
}

// GetRigLED returns the LED indicator for a rig based on session and operational state.
// Used by both rig list and statusline for consistent indicators:
//   - 🟢 = at least one agent session running in the rig (active)
//   - ⚫ = nothing running (stopped)
//   - 🅿️ = parked (intentionally paused)
//   - 🛑 = docked (global shutdown)
func GetRigLED(running bool, opState string) string {
	// Check operational state FIRST — parked/docked overrides session state.
	// Sessions may still be running during the race window after park/dock
	// but before sessions are killed (GH#2555).
	switch opState {
	case "PARKED":
		return "🅿️"
	case "DOCKED":
		return "🛑"
	}

	if running {
		return "🟢"
	}
	return "⚫"
}

// rigStatePriority returns a sort priority for a rig's state.
// Lower values sort first: active > stopped > parked > docked.
func rigStatePriority(running bool, opState string) int {
	if running {
		return 0
	}
	switch opState {
	case "PARKED":
		return 3
	case "DOCKED":
		return 4
	default:
		return 2
	}
}

func runRigList(cmd *cobra.Command, args []string) error {
	// Find workspace
	townRoot, err := workspace.FindFromCwdOrError()
	if err != nil {
		return fmt.Errorf("not in a Gas Town workspace: %w", err)
	}
	return runRigListIn(townRoot, os.Stdout, rigListJSON, tmux.NewTmux().ListSessions)
}

// runRigListIn lists the rigs of the town at townRoot to out. Split from
// runRigList so a unit test supplies the town root, the writer and the --json
// choice. A missing rigs.json is an empty town; one that cannot be read or
// parsed is an error, never "No rigs configured." (and never text on a
// --json run).
func runRigListIn(townRoot string, out io.Writer, asJSON bool, listSessions func() ([]string, error)) error {
	rigsPath := filepath.Join(townRoot, "mayor", "rigs.json")
	rigsConfig, err := config.LoadRigsConfigOrEmpty(rigsPath)
	if err != nil {
		return fmt.Errorf("loading rigs config: %w", err)
	}

	if len(rigsConfig.Rigs) == 0 {
		if asJSON {
			_, err := fmt.Fprintln(out, "[]")
			return err
		}
		fmt.Fprintln(out, "No rigs configured.")
		fmt.Fprintf(out, "\nAdd one with: %s\n", style.Dim.Render("gt rig add <name> <git-url>"))
		return nil
	}

	// Create rig manager to get details
	g := git.NewGit(townRoot)
	mgr := rig.NewManager(townRoot, rigsConfig, g)

	type rigInfo struct {
		Name        string `json:"name"`
		BeadsPrefix string `json:"beads_prefix"`
		// RepoPath is the rig's git working clone (usually <rig>/refinery/rig, or
		// the rig root for an adopted layout), else the shared <rig>/.repo.git.
		// Plugins enumerate rigs through this list to run git against each
		// repository; an empty value means the rig has neither.
		// See rig.Rig.RepoPath and rig.Rig.BareRepoPath.
		RepoPath string `json:"repo_path"`
		Status   string `json:"status"`
		// Sessions counts the rig's live tmux sessions (polecats, crew).
		Sessions int `json:"sessions"`
		Polecats int `json:"polecats"`
		Crew     int `json:"crew"`
		// sorting fields (not exported to JSON)
		sortPrio int
	}

	var rigs []rigInfo
	allSessions, _ := listSessions()
	reg := townRegistry()

	for name := range rigsConfig.Rigs {
		prefix := reg.PrefixForRig(name)

		r, err := mgr.GetRig(name)
		if err != nil {
			rigs = append(rigs, rigInfo{Name: name, BeadsPrefix: prefix, Status: "error", sortPrio: 99})
			continue
		}

		opState, _ := getRigOperationalState(townRoot, name)

		// A bare-only rig has no working clone to report: its repository is the
		// shared .repo.git, so that is what repo_path names.
		repoPath := r.RepoPath()
		if repoPath == "" {
			repoPath = r.BareRepoPath()
		}

		sessions := countRigSessions(reg, allSessions, name)
		summary := r.Summary()
		rigs = append(rigs, rigInfo{
			Name:        name,
			BeadsPrefix: prefix,
			RepoPath:    repoPath,
			Status:      strings.ToLower(opState),
			Sessions:    sessions,
			Polecats:    summary.PolecatCount,
			Crew:        summary.CrewCount,
			sortPrio:    rigStatePriority(sessions > 0, opState),
		})
	}

	// Sort by state priority (active first), then alphabetically
	sort.Slice(rigs, func(i, j int) bool {
		if rigs[i].sortPrio != rigs[j].sortPrio {
			return rigs[i].sortPrio < rigs[j].sortPrio
		}
		return rigs[i].Name < rigs[j].Name
	})

	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(rigs)
	}

	fmt.Fprintf(out, "Rigs in %s:\n\n", townRoot)
	for _, ri := range rigs {
		if ri.Status == "error" {
			fmt.Fprintf(out, "  %s %s\n", style.Warning.Render("!"), ri.Name)
			continue
		}

		led := GetRigLED(ri.Sessions > 0, strings.ToUpper(ri.Status))
		// 🅿️ needs extra space for alignment
		space := " "
		if led == "🅿️" {
			space = "  "
		}

		fmt.Fprintf(out, "%s%s%s\n", led, space, style.Bold.Render(ri.Name))

		fmt.Fprintf(out, "   Sessions: %d\n", ri.Sessions)
		fmt.Fprintf(out, "   Polecats: %d  Crew: %d\n", ri.Polecats, ri.Crew)
		fmt.Fprintln(out)
	}

	return nil
}

var rigMenuCmd = &cobra.Command{
	Use:    "menu",
	Short:  "Show interactive rig menu in tmux",
	Long:   `Display a tmux popup menu listing all rigs with status indicators and per-rig actions.`,
	Hidden: true, // Internal command called by keybinding
	RunE:   runRigMenu,
}

func runRigMenu(cmd *cobra.Command, args []string) error {
	townRoot, err := workspace.FindFromCwdOrError()
	if err != nil {
		return fmt.Errorf("not in a Gas Town workspace: %w", err)
	}

	rigsPath := filepath.Join(townRoot, "mayor", "rigs.json")
	rigsConfig, err := config.LoadRigsConfigOrEmpty(rigsPath)
	if err != nil {
		return fmt.Errorf("loading rigs config: %w", err)
	}
	if len(rigsConfig.Rigs) == 0 {
		return fmt.Errorf("no rigs configured")
	}

	t := tmux.NewTmux()

	type menuRig struct {
		name     string
		led      string
		running  bool
		opState  string
		sortPrio int
	}

	var rigs []menuRig
	allSessions, _ := t.ListSessions()
	reg := townRegistry()
	for name := range rigsConfig.Rigs {
		opState, _ := getRigOperationalState(townRoot, name)

		running := countRigSessions(reg, allSessions, name) > 0
		led := GetRigLED(running, opState)
		rigs = append(rigs, menuRig{
			name:     name,
			led:      led,
			running:  running,
			opState:  opState,
			sortPrio: rigStatePriority(running, opState),
		})
	}

	sort.Slice(rigs, func(i, j int) bool {
		if rigs[i].sortPrio != rigs[j].sortPrio {
			return rigs[i].sortPrio < rigs[j].sortPrio
		}
		return rigs[i].name < rigs[j].name
	})

	menuArgs := []string{
		"display-menu",
		"-T", "#[align=centre,fg=cyan,bold]⛽ Rigs", //nolint:misspell // tmux uses British spelling
		"-x", "C",
		"-y", "C",
		"--",
	}

	keyIndex := 0
	for _, r := range rigs {
		// Rig name entry — opens status popup
		space := " "
		if r.led == "🅿️" {
			space = "  "
		}
		label := fmt.Sprintf("%s%s%s", r.led, space, r.name)
		key := shortcutKey(keyIndex)
		action := fmt.Sprintf("display-popup -E -w 80 -h 25 -T ' %s ' 'gt rig status %s; echo; echo \"Press any key to close\"; read -rsn1'", r.name, r.name)
		menuArgs = append(menuArgs, label, key, action)
		keyIndex++

		// Contextual actions (no shortcut keys)
		if r.running {
			menuArgs = append(menuArgs,
				"   Stop", "", fmt.Sprintf("run-shell 'gt rig stop %s'", r.name),
				"   Reboot", "", fmt.Sprintf("run-shell 'gt rig reboot %s'", r.name),
			)
		} else if r.opState == "PARKED" {
			menuArgs = append(menuArgs,
				"   Unpark", "", fmt.Sprintf("run-shell 'gt rig unpark %s'", r.name),
				"   Start", "", fmt.Sprintf("run-shell 'gt rig start %s'", r.name),
			)
		} else if r.opState == "DOCKED" {
			menuArgs = append(menuArgs,
				"   Undock", "", fmt.Sprintf("run-shell 'gt rig undock %s'", r.name),
			)
		} else {
			// Stopped but not parked/docked
			menuArgs = append(menuArgs,
				"   Start", "", fmt.Sprintf("run-shell 'gt rig start %s'", r.name),
			)
		}

		// Park/dock available for non-parked/docked rigs
		if r.opState != "PARKED" && r.opState != "DOCKED" {
			menuArgs = append(menuArgs,
				"   Park", "", fmt.Sprintf("run-shell 'gt rig park %s'", r.name),
			)
		}

		// Separator between rigs
		menuArgs = append(menuArgs, "")
	}

	tmuxPath, err := exec.LookPath("tmux")
	if err != nil {
		return fmt.Errorf("tmux not found: %w", err)
	}

	execCmd := exec.Command(tmuxPath, menuArgs...)
	execCmd.Stdin = os.Stdin
	execCmd.Stdout = os.Stdout
	execCmd.Stderr = os.Stderr
	return execCmd.Run()
}

// rigRemoveTmux is the tmux surface gt rig remove uses: every session on the
// server, and an operator stop of one of them. A test supplies both.
type rigRemoveTmux struct {
	list func() ([]string, error)
	stop func(session, reason string) error
}

func runRigRemove(cmd *cobra.Command, args []string) error {
	// Find workspace
	townRoot, err := workspace.FindFromCwdOrError()
	if err != nil {
		return fmt.Errorf("not in a Gas Town workspace: %w", err)
	}

	tm := newRigRemoveTmux(tmux.NewTmux().ListSessions, operatorSupervisor(townRoot), operatorActor("gt rig remove"))
	return removeRigIn(townRoot, args[0], rigRemoveForce, townRegistry(), tm)
}

// newRigRemoveTmux routes the stops of gt rig remove --force through sup as
// operator stops by actor, so an e-stop does not refuse them.
func newRigRemoveTmux(list func() ([]string, error), sup *supervisor.Supervisor, actor string) rigRemoveTmux {
	return rigRemoveTmux{
		list: list,
		stop: func(session, reason string) error { return sup.StopSession(session, reason, actor) },
	}
}

// removeRigIn removes rig name from the registry of the town at townRoot,
// first stopping its tmux sessions when force is set. reg supplies the
// rig's session prefix.
func removeRigIn(townRoot, name string, force bool, reg *session.PrefixRegistry, tm rigRemoveTmux) error {
	// Load rigs config
	rigsPath := filepath.Join(townRoot, "mayor", "rigs.json")
	rigsConfig, err := config.LoadRigsConfig(rigsPath)
	if err != nil {
		return fmt.Errorf("loading rigs config: %w", err)
	}

	// Get the rig's beads prefix before removing (needed for route cleanup)
	var beadsPrefix string
	if entry, ok := rigsConfig.Rigs[name]; ok && entry.BeadsConfig != nil {
		beadsPrefix = entry.BeadsConfig.Prefix
	}

	// Create rig manager
	g := git.NewGit(townRoot)
	mgr := rig.NewManager(townRoot, rigsConfig, g)

	// Only a registered rig has sessions: an unknown name's prefix falls back
	// to "gt", which would match another rig's sessions (gt-bfo4z).
	var sessions []string
	var sessErr error
	if mgr.RigExists(name) {
		var all []string
		if all, sessErr = tm.list(); sessErr != nil {
			sessErr = fmt.Errorf("listing tmux sessions: %w", sessErr)
		} else {
			sessions = rigSessionsIn(reg, all, name)
		}
	}
	if sessErr != nil {
		if !force {
			return fmt.Errorf("could not verify session state for rig %s: %w (use --force to skip check)", name, sessErr)
		}
		fmt.Printf("  %s Could not check tmux sessions: %v (proceeding due to --force)\n", style.Warning.Render("!"), sessErr)
	}
	if len(sessions) > 0 {
		if !force {
			fmt.Printf("%s Rig %s has %d running tmux session(s):\n",
				style.Warning.Render("⚠"), name, len(sessions))
			for _, s := range sessions {
				fmt.Printf("  - %s\n", s)
			}
			fmt.Printf("\nShut them down first:\n")
			fmt.Printf("  %s\n", style.Dim.Render(fmt.Sprintf("gt rig shutdown %s", name)))
			fmt.Printf("Or force removal:\n")
			fmt.Printf("  %s\n", style.Dim.Render(fmt.Sprintf("gt rig remove %s --force", name)))
			return fmt.Errorf("refusing to remove rig with running sessions")
		}

		// --force: kill all rig sessions (WARNING: may lose uncommitted work),
		// through the supervisor: an operator stop, logged and not refused by
		// an e-stop (gt-4k3fj.4.1).
		fmt.Printf("Killing %d tmux session(s) for rig %s...\n", len(sessions), name)
		var killErrors []string
		for _, s := range sessions {
			if err := tm.stop(s, "rig remove --force "+name); err != nil {
				fmt.Printf("  %s Failed to kill session %s: %v\n", style.Warning.Render("!"), s, err)
				killErrors = append(killErrors, s)
			} else {
				fmt.Printf("  Killed %s\n", s)
			}
		}
		if len(killErrors) > 0 {
			return fmt.Errorf("aborting remove: failed to kill %d session(s) (%s); rig left registered to avoid orphaned sessions",
				len(killErrors), strings.Join(killErrors, ", "))
		}
	}

	if err := mgr.RemoveRig(name); err != nil {
		if errors.Is(err, rig.ErrRigNotFound) {
			rigPath := filepath.Join(townRoot, name)
			if info, statErr := os.Stat(rigPath); statErr == nil && info.IsDir() {
				fmt.Printf("%s Rig %q is not registered but directory exists at %s\n\n",
					style.Warning.Render("!"), name, rigPath)
				fmt.Printf("This is an inconsistent state. To fix it, either:\n")
				fmt.Printf("  Adopt the directory:  %s\n",
					style.Dim.Render(fmt.Sprintf("gt rig add %s --adopt", name)))
				fmt.Printf("  Delete the directory: %s\n",
					style.Dim.Render(fmt.Sprintf("rm -rf %s", rigPath)))
				return fmt.Errorf("rig %q not in registry but directory exists", name)
			}
			// Directory doesn't exist either — suggest similar rig names
			suggestions := suggest.FindSimilar(name, mgr.ListRigNames(), 3)
			return fmt.Errorf("removing rig: %s",
				suggest.FormatSuggestion("rig", name, suggestions, ""))
		}
		return fmt.Errorf("removing rig: %w", err)
	}

	// Remove only this rig's entry: rigsConfig was loaded before the session
	// checks above, and saving it whole reverts a rig another gt process
	// registered or parked in that window (gt-4iobv).
	if err := config.DeleteRigEntry(rigsPath, name); err != nil {
		return fmt.Errorf("saving rigs config: %w", err)
	}

	// Remove route from routes.jsonl (issue #899)
	if beadsPrefix != "" {
		if err := beads.RemoveRoute(townRoot, beadsPrefix+"-"); err != nil {
			// Non-fatal: log warning but continue
			fmt.Printf("  %s Could not remove route from routes.jsonl: %v\n", style.Warning.Render("!"), err)
		}
	}

	fmt.Printf("%s Rig %s removed from registry\n", style.Success.Render("✓"), name)
	fmt.Printf("\nNote: Files at %s were NOT deleted.\n", filepath.Join(townRoot, name))
	fmt.Printf("To delete: %s\n", style.Dim.Render(fmt.Sprintf("rm -rf %s", filepath.Join(townRoot, name))))

	return nil
}

// refreshCycleBindingsOnExistingSessions forces a refresh of the tmux C-b n/p
// cycle bindings on any existing session. This is needed after gt rig add so
// the new rig's prefix is included in the grep pattern.
// Non-fatal: failure only means existing sessions need a restart to pick up the
// new prefix.
func refreshCycleBindingsOnExistingSessions() {
	t := tmux.NewTmux()
	sessions, err := t.ListSessions()
	if err != nil || len(sessions) == 0 {
		return
	}
	// Refresh bindings using any existing session as context.
	// SetCycleBindings' stale-pattern check will detect the mismatch and re-bind.
	_ = t.SetCycleBindings(sessions[0])
}

func runRigAdopt(cmd *cobra.Command, args []string) error {
	name := args[0]

	// Find workspace
	townRoot, err := workspace.FindFromCwdOrError()
	if err != nil {
		return fmt.Errorf("not in a Gas Town workspace: %w", err)
	}

	fmt.Printf("Adopting existing rig %s...\n", style.Bold.Render(name))

	// Validate --url if provided
	if rigAddAdoptURL != "" && !isGitRemoteURL(rigAddAdoptURL) {
		return fmt.Errorf("invalid git URL %q: expected a remote URL (e.g. https://, git@host:, ssh://, s3://, file:///abs/path)", rigAddAdoptURL)
	}

	// Validate --push-url if provided
	rigAddPushURL = strings.TrimSpace(rigAddPushURL)
	if rigAddPushURL != "" && !isGitRemoteURL(rigAddPushURL) {
		return fmt.Errorf("invalid push URL %q: expected a remote URL (e.g. https://, git@host:, ssh://, s3://, file:///abs/path)", rigAddPushURL)
	}

	// Validate --upstream-url if provided
	rigAddUpstreamURL = strings.TrimSpace(rigAddUpstreamURL)
	if rigAddUpstreamURL != "" && !isGitRemoteURL(rigAddUpstreamURL) {
		return fmt.Errorf("invalid upstream URL %q: expected a remote URL (e.g. https://, git@host:, ssh://, s3://, file:///abs/path)", rigAddUpstreamURL)
	}

	// Register the existing rig, under the prefix its own beads uses.
	mgr, result, err := adoptRegisterIn(townRoot, rigAdoptRequest{
		name:        name,
		gitURL:      rigAddAdoptURL,
		pushURL:     rigAddPushURL,
		upstreamURL: rigAddUpstreamURL,
		prefix:      rigAddPrefix,
		force:       rigAddAdoptForce,
		// An unreadable gateway answer is a refusal too, so adopt on a town
		// whose Dolt cannot be read now refuses instead of warning and going on
		// (gt-eqncrl).
		grantCheck: func(m *rig.Manager, database string) error { return m.CheckGatewayGrant(database) },
	}, func(workDir string) (string, error) {
		return beads.NewPlain(workDir, nil).ConfigGet("issue_prefix")
	})
	if err != nil {
		return err
	}

	// Commit town-level config changes (rigs.json, daemon.json, routes.jsonl)
	// so they aren't reverted by git restore/checkout operations.
	commitTownConfigChanges(townRoot, name)

	// Check for tracked beads and initialize database if missing (Issue #72)
	rigPath := filepath.Join(townRoot, name)
	beadsDirCandidates := []string{
		filepath.Join(rigPath, ".beads"),
		constants.LegacyRigBeadsPath(rigPath),
	}
	foundBeadsCandidate := false
	for _, beadsDir := range beadsDirCandidates {
		if _, err := os.Stat(beadsDir); err != nil {
			continue
		}
		foundBeadsCandidate = true

		// Re-init database if metadata.json is missing or dolt/ directory is missing.
		// Since bd v0.50+, dolt/ is gitignored and won't exist after clone.
		// Use mgr.InitBeads() for consistency with the non-adopt path — it handles
		// BEADS_DIR env isolation, prefix validation, custom types config, tracked-beads
		// redirect, and fallback config creation.
		metadataPath := filepath.Join(beadsDir, "metadata.json")
		needsInit := false
		if _, err := os.Stat(metadataPath); os.IsNotExist(err) {
			needsInit = true
		} else if metaBytes, readErr := os.ReadFile(metadataPath); readErr == nil {
			var meta struct {
				Backend string `json:"backend"`
			}
			if json.Unmarshal(metaBytes, &meta) == nil && meta.Backend == "dolt" {
				doltDir := filepath.Join(beadsDir, "dolt")
				if _, statErr := os.Stat(doltDir); os.IsNotExist(statErr) {
					needsInit = true
				}
			}
		}
		if needsInit {
			prefix := result.BeadsPrefix
			if prefix == "" {
				break
			}
			// Dolt server is required for beads init.
			if running, _, sErr := doltserver.IsRunning(townRoot); sErr != nil || !running {
				fmt.Printf("  %s Could not init bd database: Dolt server is not running\n", style.Warning.Render("!"))
				break
			}
			if err := mgr.InitBeads(rigPath, prefix, name); err != nil {
				fmt.Printf("  %s Could not init bd database: %v\n", style.Warning.Render("!"), err)
			} else {
				fmt.Printf("  %s Initialized beads database (Dolt)\n", style.Success.Render("✓"))
			}
		}
		break
	}

	// If no existing .beads/ candidate was found, initialize a fresh database
	// to match the behavior of the normal (non-adopt) gt rig add path.
	if !foundBeadsCandidate && result.BeadsPrefix != "" {
		// Dolt server is required for beads init.
		if running, _, sErr := doltserver.IsRunning(townRoot); sErr != nil || !running {
			fmt.Printf("  %s Could not init beads database: Dolt server is not running\n", style.Warning.Render("!"))
		} else if err := mgr.InitBeads(rigPath, result.BeadsPrefix, name); err != nil {
			fmt.Printf("  %s Could not init beads database: %v\n", style.Warning.Render("!"), err)
		} else {
			fmt.Printf("  %s Initialized beads database\n", style.Success.Render("✓"))
		}
	}

	// Post-init identity verification (gt-79g): confirm metadata.json points to
	// the rig database and that bd can actually read the expected issue_prefix
	// from it, before identity/agent beads are created against a broken database.
	if err := mgr.VerifyRigIdentity(rigPath, name, result.BeadsPrefix); err != nil {
		fmt.Printf("  %s Identity verification warning: %v\n", style.Warning.Render("!"), err)
		fmt.Printf("  Run 'gt doctor fix rig-database' to repair if needed.\n")
	}

	// Create rig identity bead if prefix is set. An existing bead is left alone;
	// a failed create undoes the registration and skips the rest of the command,
	// so no registered rig lacks the bead its status reads (gt-40865m, gt-pfuhg4).
	rigBeadID := beads.RigBeadIDWithPrefix(result.BeadsPrefix, name)
	var identityErr error
	if result.BeadsPrefix != "" {
		bd := beads.New(rigPath)

		// Check if bead already exists
		if _, err := bd.Show(rigBeadID); err != nil {
			fields := &beads.RigFields{
				Repo:   result.GitURL,
				Prefix: result.BeadsPrefix,
				State:  beads.RigStateActive,
			}
			if _, err := beads.CreateRigBead(bd, name, fields); err != nil {
				identityErr = err
			} else {
				fmt.Printf("  %s Created rig identity bead: %s\n", style.Success.Render("✓"), rigBeadID)
			}
		}
	}

	// The rest of the command runs only when the registration is kept: a failed
	// identity bead undoes it and returns its error (gt-pfuhg4).
	tail := func() error {
		// Auto-assign a namepool theme that doesn't collide with other rigs (gas-21k).
		autoAssignNamepoolTheme(os.Stdout, townRoot, name, mgr)

		// Ensure hooks-base.json exists and sync hooks for the adopted rig.
		ensureHooksBase()
		if err := syncRigHooks(townRoot, name); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: failed to sync hooks for adopted rig: %v\n", err)
		}

		// Print results
		fmt.Printf("\n%s Rig %s adopted\n", style.Success.Render("✓"), name)
		if result.FromConfig {
			fmt.Printf("  %s Read configuration from existing config.json\n", style.Dim.Render("ℹ"))
		}
		fmt.Printf("  Repository: %s\n", result.GitURL)
		fmt.Printf("  Prefix: %s\n", result.BeadsPrefix)
		if result.DefaultBranch != "" {
			fmt.Printf("  Default branch: %s\n", result.DefaultBranch)
		}
		return nil
	}
	// The gateway push runs after the identity bead, and a failed push undoes the
	// registration as in gt rig add (gt-w47f4a).
	return rigAdoptAfterIdentity(cmd.Context(), processRigAddWorkspace(os.Getenv), processRigAddUndo(), townRoot, name, result.BeadsPrefix, rigPath, identityErr, tail)
}

// resetMailRole returns the role whose mail a reset clears: the --role value
// when given, else the role detected from cwd. A bare --role name is addressed
// under the rig the reset runs in, so it takes that rig; a full address already
// names its rig and is kept as given.
func resetMailRole(roleFlag string, detected RoleInfo) RoleInfo {
	if roleFlag == "" {
		return detected
	}
	parsed, rig, name := parseRoleString(roleFlag)
	info := RoleInfo{Role: parsed, Rig: rig, Polecat: name}
	if info.Rig == "" && !strings.Contains(roleFlag, "/") {
		info.Rig = detected.Rig
	}
	return info
}

// resetMailIdentity returns the beads identity that mail addressed to the role
// is assigned to: <rig>/<name> for a polecat or crew member, <rig>/<role> for a
// rig-scoped role such as witness, and the bare role for a town-level one.
func resetMailIdentity(info RoleInfo) (string, error) {
	switch info.Role {
	case RolePolecat, RoleCrew:
		if info.Rig == "" || info.Polecat == "" {
			return "", fmt.Errorf("%s needs a rig and a name to address its mail", info.Role)
		}
		return mail.AddressToIdentity(info.ActorString()), nil
	}
	if info.Rig == "" {
		return string(info.Role), nil
	}
	return info.Rig + "/" + string(info.Role), nil
}

func runRigReset(cmd *cobra.Command, args []string) error {
	// Find workspace
	townRoot, err := workspace.FindFromCwdOrError()
	if err != nil {
		return fmt.Errorf("not in a Gas Town workspace: %w", err)
	}

	cwd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("getting current directory: %w", err)
	}

	// Determine role to reset
	roleKey := rigResetRole
	detected, detectErr := GetRoleWithContext(cwd, townRoot)
	if roleKey == "" {
		// Auto-detect using env-aware role detection
		if detectErr != nil {
			return fmt.Errorf("detecting role: %w", detectErr)
		}
		if detected.Role == RoleUnknown {
			return fmt.Errorf("could not detect role; use --role to specify")
		}
		roleKey = string(detected.Role)
	}

	// If no specific flags, reset all; otherwise only reset what's specified
	resetAll := !rigResetHandoff && !rigResetMail && !rigResetStale

	// Town beads for handoff/mail operations
	townBd := beads.New(townRoot)
	// Rig beads for issue operations (uses cwd to find .beads/)
	rigBd := beads.New(cwd)

	// Reset handoff content
	if resetAll || rigResetHandoff {
		if err := beads.ClearHandoffContent(townBd, roleKey); err != nil {
			return fmt.Errorf("clearing handoff content: %w", err)
		}
		fmt.Printf("%s Cleared handoff content for %s\n", style.Success.Render("✓"), roleKey)
	}

	// Clear stale mail messages addressed to the role being reset; the town
	// store holds every role's mail, so the sweep is scoped to that role's
	// identity.
	if resetAll || rigResetMail {
		identity, err := resetMailIdentity(resetMailRole(rigResetRole, detected))
		if err != nil {
			return fmt.Errorf("clearing mail: %w", err)
		}
		result, err := beads.ClearMail(townBd, identity, "Cleared during reset")
		if err != nil {
			return fmt.Errorf("clearing mail: %w", err)
		}
		if result.Closed > 0 || result.Cleared > 0 {
			fmt.Printf("%s Cleared mail: %d closed, %d pinned cleared\n",
				style.Success.Render("✓"), result.Closed, result.Cleared)
		} else {
			fmt.Printf("%s No mail to clear\n", style.Success.Render("✓"))
		}
	}

	// Reset stale in_progress issues
	if resetAll || rigResetStale {
		if err := runResetStale(rigBd, rigResetDryRun); err != nil {
			return fmt.Errorf("resetting stale issues: %w", err)
		}
	}

	return nil
}

// runResetStale resets in_progress issues whose assigned agent no longer has a session.
func runResetStale(bd *beads.Beads, dryRun bool) error {
	t := tmux.NewTmux()

	// Get all in_progress issues
	issues, err := bd.List(beads.ListOptions{
		Status:   "in_progress",
		Priority: -1, // All priorities
	})
	if err != nil {
		return fmt.Errorf("listing in_progress issues: %w", err)
	}

	if len(issues) == 0 {
		fmt.Printf("%s No in_progress issues found\n", style.Success.Render("✓"))
		return nil
	}

	var resetCount, skippedCount int
	var resetIssues []string

	for _, issue := range issues {
		if issue.Assignee == "" {
			continue // No assignee to check
		}

		// Parse assignee: rig/name or rig/crew/name
		sessionName, isPersistent := townRegistry().AssigneeSessionName(issue.Assignee)
		if sessionName == "" {
			continue // Couldn't parse assignee
		}

		// Check if session exists
		hasSession, err := t.HasSession(sessionName)
		if err != nil {
			// tmux error, skip this one
			continue
		}

		if hasSession {
			continue // Session exists, not stale
		}

		// For crew (persistent identities), only reset if explicitly checking sessions
		if isPersistent {
			skippedCount++
			if dryRun {
				fmt.Printf("  %s: %s %s\n",
					style.Dim.Render(issue.ID),
					issue.Assignee,
					style.Dim.Render("(persistent, skipped)"))
			}
			continue
		}

		// Session doesn't exist - this is stale
		if dryRun {
			fmt.Printf("  %s: %s (no session) → open\n",
				style.Bold.Render(issue.ID),
				issue.Assignee)
		} else {
			// Reset status to open and clear assignee
			openStatus := "open"
			emptyAssignee := ""
			if err := bd.Update(issue.ID, beads.UpdateOptions{
				Status:   &openStatus,
				Assignee: &emptyAssignee,
			}); err != nil {
				fmt.Printf("  %s Failed to reset %s: %v\n",
					style.Warning.Render("⚠"),
					issue.ID, err)
				continue
			}
		}
		resetCount++
		resetIssues = append(resetIssues, issue.ID)
	}

	if dryRun {
		if resetCount > 0 || skippedCount > 0 {
			fmt.Printf("\n%s Would reset %d issues, skip %d persistent\n",
				style.Dim.Render("(dry-run)"),
				resetCount, skippedCount)
		} else {
			fmt.Printf("%s No stale issues found\n", style.Success.Render("✓"))
		}
	} else {
		if resetCount > 0 {
			fmt.Printf("%s Reset %d stale issues: %v\n",
				style.Success.Render("✓"),
				resetCount, resetIssues)
		} else {
			fmt.Printf("%s No stale issues to reset\n", style.Success.Render("✓"))
		}
		if skippedCount > 0 {
			fmt.Printf("  Skipped %d persistent (crew) issues\n", skippedCount)
		}
	}

	return nil
}

// Helper to check if path exists
func pathExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func isAgentSessionHealthy(t *tmux.Tmux, sessionName string) bool {
	return t.CheckSessionHealth(sessionName, 0) == tmux.SessionHealthy
}

// rigPolecatSessions is the slice of polecat.SessionManager that gt rig
// shutdown and gt rig stop drive.
type rigPolecatSessions interface {
	ListPolecats() ([]polecat.SessionInfo, error)
	StopAll(force bool) error
}

// openRigPolecatSessions opens r's polecat sessions for an operator stop.
type openRigPolecatSessions func(r *rig.Rig, stopReason, actor string) rigPolecatSessions

func supervisedRigPolecatSessions(r *rig.Rig, stopReason, actor string) rigPolecatSessions {
	return supervisedPolecatSessions(tmux.NewTmux(), r, stopReason, actor)
}

// stopRigPolecats stops every polecat session of a rig and returns what went
// wrong. A session list that cannot be read is a failure, not an empty rig:
// skipping it would report the rig stopped while its sessions still run.
func stopRigPolecats(m rigPolecatSessions, force bool) []string {
	infos, err := m.ListPolecats()
	if err != nil {
		return []string{fmt.Sprintf("listing polecat sessions: %v", err)}
	}
	if len(infos) == 0 {
		return nil
	}
	fmt.Printf("  Stopping %d polecat session(s)...\n", len(infos))
	if err := m.StopAll(force); err != nil {
		return []string{fmt.Sprintf("polecat sessions: %v", err)}
	}
	return nil
}

func runRigShutdown(cmd *cobra.Command, args []string) error {
	// Find workspace
	townRoot, err := workspace.FindFromCwdOrError()
	if err != nil {
		return fmt.Errorf("not in a Gas Town workspace: %w", err)
	}
	return runRigShutdownIn(townRoot, args[0], rigShutdownForce, rigShutdownNuclear, supervisedRigPolecatSessions)
}

// runRigShutdownIn shuts down rigName of the town at townRoot. Split from
// runRigShutdown so a unit test supplies the town root, the flags and the
// session opener.
func runRigShutdownIn(townRoot, rigName string, force, nuclear bool, open openRigPolecatSessions) error {
	// Load rigs config and get rig
	rigsPath := filepath.Join(townRoot, "mayor", "rigs.json")
	rigsConfig, err := config.LoadRigsConfigOrEmpty(rigsPath)
	if err != nil {
		return fmt.Errorf("loading rigs config: %w", err)
	}

	g := git.NewGit(townRoot)
	rigMgr := rig.NewManager(townRoot, rigsConfig, g)
	r, err := rigMgr.GetRig(rigName)
	if err != nil {
		return fmt.Errorf("rig '%s' not found", rigName)
	}

	// Check all polecats for uncommitted work (unless nuclear)
	if !nuclear && !checkUncommittedWork(r, rigName, "shutdown", force) {
		return fmt.Errorf("refusing to shutdown with uncommitted work")
	}

	fmt.Printf("Shutting down rig %s...\n", style.Bold.Render(rigName))

	// 1. Stop all polecat sessions
	// An operator stop: the supervisor's Stop, logged (gt-4k3fj.4.1).
	errors := stopRigPolecats(open(r, "rig shutdown", operatorActor("gt rig shutdown")), force)

	if len(errors) > 0 {
		fmt.Printf("\n%s Some agents failed to stop:\n", style.Warning.Render("⚠"))
		for _, e := range errors {
			fmt.Printf("  - %s\n", e)
		}
		return fmt.Errorf("shutdown incomplete")
	}

	fmt.Printf("%s Rig %s shut down successfully\n", style.Success.Render("✓"), rigName)
	return nil
}

func runRigStatus(cmd *cobra.Command, args []string) error {
	reg := townRegistry()
	var rigName string

	if len(args) > 0 {
		rigName = args[0]
	} else {
		// Infer rig from current directory
		roleInfo, err := GetRole()
		if err != nil {
			return fmt.Errorf("detecting rig from current directory: %w", err)
		}
		if roleInfo.Rig == "" {
			return fmt.Errorf("could not detect rig from current directory; please specify rig name")
		}
		rigName = roleInfo.Rig
	}

	// Get rig
	townRoot, r, err := getRig(rigName)
	if err != nil {
		return err
	}

	t := tmux.NewTmux()

	// Header
	fmt.Printf("%s\n", style.Bold.Render(rigName))

	// Operational state
	opState, opSource := getRigOperationalState(townRoot, rigName)
	if opState == "OPERATIONAL" {
		fmt.Printf("  Status: %s\n", style.Success.Render(opState))
	} else if opState == "PARKED" {
		fmt.Printf("  Status: %s (%s)\n", style.Warning.Render(opState), opSource)
	} else if opState == "DOCKED" {
		fmt.Printf("  Status: %s (%s)\n", style.Dim.Render(opState), opSource)
	}

	fmt.Printf("  Path: %s\n", r.Path)
	if r.Config != nil && r.Config.Prefix != "" {
		fmt.Printf("  Beads prefix: %s-\n", r.Config.Prefix)
	}
	fmt.Println()

	// --- Parallel data gathering phase ---
	// All expensive operations (tmux health checks, beads queries, git status)
	// run concurrently. Display phase follows with pre-fetched data.
	var dataWg sync.WaitGroup

	// Polecats list (involves per-polecat beads + git queries)
	polecatGit := git.NewGit(r.Path)
	polecatMgr := polecat.NewManager(r, polecatGit, t, townRegistry())
	var polecats []*polecat.Polecat
	var polecatsErr error
	dataWg.Add(1)
	go func() {
		defer dataWg.Done()
		polecats, polecatsErr = polecatMgr.List()
	}()

	// Crew list
	crewMgr := crew.NewManager(r, git.NewGit(townRoot), townRegistry())
	var crewWorkers []*crew.CrewWorker
	var crewErr error
	dataWg.Add(1)
	go func() {
		defer dataWg.Done()
		crewWorkers, crewErr = crewMgr.List()
	}()

	dataWg.Wait()

	// --- Polecat + Crew session checks (parallel, after List completes) ---
	type polecatInfo struct {
		name       string
		state      polecat.State
		issue      string
		hasSession bool
	}
	var pInfos []polecatInfo
	type crewInfo struct {
		name       string
		hasSession bool
		branch     string
		dirty      bool
	}
	var cInfos []crewInfo

	var sessionWg sync.WaitGroup

	if polecatsErr == nil && len(polecats) > 0 {
		pInfos = make([]polecatInfo, len(polecats))
		for i, p := range polecats {
			pInfos[i] = polecatInfo{name: p.Name, state: p.State, issue: p.Issue}
			sessionWg.Add(1)
			go func(idx int, p *polecat.Polecat) {
				defer sessionWg.Done()
				sessionName := session.PolecatSessionName(reg.PrefixForRig(rigName), p.Name)
				pInfos[idx].hasSession = isAgentSessionHealthy(t, sessionName)
			}(i, p)
		}
	}

	if crewErr == nil && len(crewWorkers) > 0 {
		cInfos = make([]crewInfo, len(crewWorkers))
		for i, w := range crewWorkers {
			cInfos[i] = crewInfo{name: w.Name}
			sessionWg.Add(1)
			go func(idx int, w *crew.CrewWorker) {
				defer sessionWg.Done()
				sessionName := crewSessionName(reg, rigName, w.Name)
				cInfos[idx].hasSession = isAgentSessionHealthy(t, sessionName)
				crewGit := git.NewGit(w.ClonePath)
				cInfos[idx].branch, _ = crewGit.CurrentBranch()
				gitStatus, _ := crewGit.Status()
				if gitStatus != nil && !gitStatus.Clean {
					cInfos[idx].dirty = true
				}
			}(i, w)
		}
	}

	sessionWg.Wait()

	// --- Display phase (all data pre-fetched) ---

	// Polecats
	fmt.Printf("%s", style.Bold.Render("Polecats"))
	if polecatsErr != nil || len(polecats) == 0 {
		fmt.Printf(" (none)\n")
	} else {
		fmt.Printf(" (%d)\n", len(polecats))
		for _, pi := range pInfos {
			sessionIcon := style.Dim.Render("○")
			if pi.hasSession {
				sessionIcon = style.Success.Render("●")
			}

			// Reconcile display state with tmux session liveness.
			// Per gt-zecmc design: tmux is ground truth for observable states.
			// If session is running but beads says done, the polecat is still alive.
			// If session is dead but beads says working, show "stalled" so the
			// operator can see unsubmitted work (gt-3071b). Previously this
			// showed "done" which masked failures where polecats died before
			// running gt done, leaving work stranded in worktrees.
			displayState := pi.state
			if pi.hasSession && displayState == polecat.StateDone {
				displayState = polecat.StateWorking
			} else if !pi.hasSession && displayState == polecat.StateWorking {
				displayState = polecat.StateStalled
			}

			stateStr := string(displayState)
			if pi.issue != "" {
				stateStr = fmt.Sprintf("%s → %s", displayState, pi.issue)
			}

			fmt.Printf("  %s %s: %s\n", sessionIcon, pi.name, stateStr)
		}
	}
	fmt.Println()

	// Crew
	fmt.Printf("%s", style.Bold.Render("Crew"))
	if crewErr != nil || len(crewWorkers) == 0 {
		fmt.Printf(" (none)\n")
	} else {
		fmt.Printf(" (%d)\n", len(crewWorkers))
		for _, ci := range cInfos {
			sessionIcon := style.Dim.Render("○")
			if ci.hasSession {
				sessionIcon = style.Success.Render("●")
			}

			gitInfo := ""
			if ci.dirty {
				gitInfo = style.Warning.Render(" (dirty)")
			}

			fmt.Printf("  %s %s: %s%s\n", sessionIcon, ci.name, ci.branch, gitInfo)
		}
	}

	return nil
}

func runRigStop(cmd *cobra.Command, args []string) error {
	// Find workspace
	townRoot, err := workspace.FindFromCwdOrError()
	if err != nil {
		return fmt.Errorf("not in a Gas Town workspace: %w", err)
	}
	return runRigStopIn(townRoot, args, rigStopForce, rigStopNuclear, supervisedRigPolecatSessions)
}

// runRigStopIn stops the rigs named in rigNames in the town at townRoot.
// Split from runRigStop so a unit test supplies the town root, the flags and
// the session opener.
func runRigStopIn(townRoot string, rigNames []string, force, nuclear bool, open openRigPolecatSessions) error {
	// Load rigs config
	rigsPath := filepath.Join(townRoot, "mayor", "rigs.json")
	rigsConfig, err := config.LoadRigsConfigOrEmpty(rigsPath)
	if err != nil {
		return fmt.Errorf("loading rigs config: %w", err)
	}

	g := git.NewGit(townRoot)
	rigMgr := rig.NewManager(townRoot, rigsConfig, g)

	// Track results
	var succeeded []string
	var failed []string

	// Process each rig
	for _, rigName := range rigNames {
		r, err := rigMgr.GetRig(rigName)
		if err != nil {
			fmt.Printf("%s Rig '%s' not found\n", style.Warning.Render("⚠"), rigName)
			failed = append(failed, rigName)
			continue
		}

		// Check all polecats for uncommitted work (unless nuclear)
		if !nuclear && !checkUncommittedWork(r, rigName, "stop", force) {
			failed = append(failed, rigName)
			continue
		}

		fmt.Printf("Stopping rig %s...\n", style.Bold.Render(rigName))

		// 1. Stop all polecat sessions
		// An operator stop: the supervisor's Stop, logged (gt-4k3fj.4.1).
		errors := stopRigPolecats(open(r, "rig stop", operatorActor("gt rig stop")), force)

		if len(errors) > 0 {
			fmt.Printf("%s Some agents in %s failed to stop:\n", style.Warning.Render("⚠"), rigName)
			for _, e := range errors {
				fmt.Printf("  - %s\n", e)
			}
			failed = append(failed, rigName)
		} else {
			fmt.Printf("%s Rig %s stopped\n", style.Success.Render("✓"), rigName)
			succeeded = append(succeeded, rigName)
		}
	}

	// Summary
	if len(rigNames) > 1 {
		fmt.Println()
		if len(succeeded) > 0 {
			fmt.Printf("%s Stopped: %s\n", style.Success.Render("✓"), strings.Join(succeeded, ", "))
		}
		if len(failed) > 0 {
			fmt.Printf("%s Failed: %s\n", style.Warning.Render("⚠"), strings.Join(failed, ", "))
			return fmt.Errorf("some rigs failed to stop")
		}
	} else if len(failed) > 0 {
		return fmt.Errorf("rig failed to stop")
	}

	return nil
}

// getRigOperationalState returns the operational state and source for a rig,
// as the strings GetRigLED and rigStatePriority switch on.
//
// The derivation itself lives in internal/rig so every reader of a rig's
// state — this list, `gt status`, the doctor — agrees: a rig that reads as
// parked here and active in the report meant to warn about it is the whole
// point of OpState existing.
func getRigOperationalState(townRoot, rigName string) (state string, source string) {
	opState, source := rig.GetOpState(townRoot, rigName)
	return string(opState), source
}

func runRigAudit(cmd *cobra.Command, args []string) error {
	return rigAuditCommand(cmd.OutOrStdout(), workspace.FindFromCwdOrError)
}

// rigAuditCommand audits the town find locates, printing the report to out.
// The audit's code becomes this command's: a non-zero code returns a silent
// exit, so the report is the only output and a script sees the failure.
func rigAuditCommand(out io.Writer, find func() (string, error)) error {
	townRoot, err := find()
	if err != nil {
		return fmt.Errorf("not in a Gas Town workspace: %w", err)
	}
	code := rigaudit.Town(townRoot, func(rigName string) string {
		state, _ := getRigOperationalState(townRoot, rigName)
		return state
	}, out)
	if code != 0 {
		return NewSilentExit(code)
	}
	return nil
}

// ensureHooksBase creates ~/.gt/hooks-base.json from current defaults if it
// doesn't exist yet. Without this file, gt hooks diff has no reference point
// and cannot detect drift when default hooks change after initial setup.
// Non-fatal: missing base config is caught by gt doctor hooks-base-missing.
func ensureHooksBase() {
	if _, err := hooks.LoadBase(); err == nil {
		return // already exists
	}
	base := hooks.DefaultBase()
	if err := hooks.SaveBase(base); err != nil {
		fmt.Fprintf(os.Stderr, "  Warning: could not create hooks-base.json: %v\n", err)
		return
	}
	fmt.Printf("  Created hooks-base.json at %s\n", hooks.BasePath())
}

// syncRigHooks syncs hooks for a specific rig's targets after rig creation.
func syncRigHooks(townRoot, rigName string) error {
	targets, err := hooks.DiscoverTargets(townRoot)
	if err != nil {
		return err
	}

	synced := 0
	for _, target := range targets {
		if target.Rig != rigName {
			continue
		}
		if _, err := syncTarget(target, false); err != nil {
			fmt.Fprintf(os.Stderr, "  Warning: failed to sync hooks for %s: %v\n", target.DisplayKey(), err)
			continue
		}
		synced++
	}

	if synced > 0 {
		fmt.Printf("  Synced hooks for %d target(s)\n", synced)
	}
	return nil
}

// findRigSessions returns all tmux sessions belonging to the given rig.
// All rig sessions share the "<rigPrefix>-" prefix, so this catches polecat
// and crew sessions in one pass.
func findRigSessions(t *tmux.Tmux, reg *session.PrefixRegistry, rigName string) ([]string, error) {
	all, err := t.ListSessions()
	if err != nil {
		return nil, fmt.Errorf("listing tmux sessions: %w", err)
	}
	return rigSessionsIn(reg, all, rigName), nil
}

// rigSessionsIn returns the sessions in all that belong to rigName, whose
// prefix reg supplies.
func rigSessionsIn(reg *session.PrefixRegistry, all []string, rigName string) []string {
	prefix := reg.PrefixForRig(rigName) + "-"
	var matches []string
	for _, name := range all {
		if strings.HasPrefix(name, prefix) {
			matches = append(matches, name)
		}
	}
	return matches
}

// countRigSessions counts the sessions in all that belong to rigName: the
// rig reads as running while any of its agents has a session.
func countRigSessions(reg *session.PrefixRegistry, all []string, rigName string) int {
	return len(rigSessionsIn(reg, all, rigName))
}

// townConfigGit is the git surface commitTownConfigChanges uses. *git.Git in
// production, a recorder in a test.
type townConfigGit interface {
	Add(paths ...string) error
	CommitPaths(message string, paths ...string) error
}

// commitTownConfigChanges commits town-level config files (rigs.json, daemon.json,
// routes.jsonl, and town.json, which holds the registry on the two-file layout)
// to the town repo after rig add/adopt. Without this commit, changes are
// silently reverted by any process that does a git restore/checkout.
// settings/config.json is never committed: it carries agent tokens.
func commitTownConfigChanges(townRoot, rigName string) {
	commitTownConfigChangesWith(git.NewGit(townRoot), townRoot, rigName)
}

// commitTownConfigChangesWith is the commit for one git handle, so a test can
// watch which paths it names without touching the town repo.
//
// The commit names the town files rather than the whole index (gt-2czgm): the
// town repo is shared, and a repo-wide commit would sweep up whatever else
// happened to be staged in it.
func commitTownConfigChangesWith(g townConfigGit, townRoot, rigName string) {
	// Collect the town-level files that rig add/adopt modifies.
	files := []string{
		filepath.Join("mayor", "rigs.json"),
		filepath.Join("mayor", "town.json"),
		filepath.Join("mayor", "daemon.json"),
		filepath.Join(".beads", "routes.jsonl"),
	}

	// Only stage files that actually exist (adopt may not touch all of them).
	var toAdd []string
	for _, f := range files {
		if _, err := os.Stat(filepath.Join(townRoot, f)); err == nil {
			toAdd = append(toAdd, f)
		}
	}
	if len(toAdd) == 0 {
		return
	}

	if err := g.Add(toAdd...); err != nil {
		fmt.Fprintf(os.Stderr, "  Warning: could not stage town config files: %v\n", err)
		return
	}

	msg := fmt.Sprintf("chore: register rig %s in town config", rigName)
	if err := g.CommitPaths(msg, toAdd...); err != nil {
		// If nothing changed (already committed), git commit returns an error — that's fine.
		if !strings.Contains(err.Error(), "nothing to commit") {
			fmt.Fprintf(os.Stderr, "  Warning: could not commit town config files: %v\n", err)
		}
	}
}

// isGitRemoteURL returns true if s looks like a remote git URL rather than a
// local path. Accepts any scheme:// URL (including file:// for explicit local
// mirrors) as well as SCP-style SSH URLs.
func isGitRemoteURL(s string) bool {
	// Reject flag-like strings (defense-in-depth against argument injection)
	if strings.HasPrefix(s, "-") {
		return false
	}
	// Reject absolute paths
	if strings.HasPrefix(s, "/") {
		return false
	}
	// Reject Windows-style paths (C:\...)
	if len(s) >= 3 && s[1] == ':' && (s[2] == '/' || s[2] == '\\') {
		return false
	}
	// Reject relative paths
	if strings.HasPrefix(s, "./") || strings.HasPrefix(s, "../") {
		return false
	}
	// Reject home-relative paths
	if strings.HasPrefix(s, "~/") {
		return false
	}
	// Accept any scheme:// URL where scheme is alphanumeric (plus + - .).
	// This covers https://, ssh://, git://, s3://, file://, codecommit://, etc.
	// Git invokes git-remote-<scheme> for non-builtin schemes.
	if idx := strings.Index(s, "://"); idx > 0 {
		scheme := s[:idx]
		for _, c := range scheme {
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
				(c >= '0' && c <= '9') || c == '+' || c == '-' || c == '.') {
				return false
			}
		}
		return true
	}
	// Accept SCP-style SSH URLs (user@host:path) where user and host are non-empty
	// and host contains no slashes (distinguishes from file:// or path-like strings)
	atIdx := strings.Index(s, "@")
	colonIdx := strings.Index(s, ":")
	if atIdx > 0 && colonIdx > atIdx+1 && !strings.Contains(s[:colonIdx], "/") {
		return true
	}
	return false
}

// autoAssignNamepoolTheme picks a namepool theme for a new rig that doesn't collide
// with themes already in use by other rigs. This ensures polecat names are unique
// across rigs (gas-21k). If all built-in themes are taken, falls back to hash-based
// selection where collisions are possible but unavoidable. Progress and warnings
// go to out.
func autoAssignNamepoolTheme(out io.Writer, townRoot, rigName string, mgr *rig.Manager) {
	usedThemes := mgr.UsedNamepoolThemes(polecat.ThemeForRig)
	chosenTheme := polecat.ThemeForRigAvoiding(rigName, usedThemes)
	settingsPath := filepath.Join(townRoot, rigName, "settings", "config.json")
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0755); err != nil {
		fmt.Fprintf(out, "  %s Could not create settings directory: %v\n", style.Warning.Render("!"), err)
		return
	}
	rigSettings, err := config.LoadRigSettings(settingsPath)
	if errors.Is(err, config.ErrNotFound) {
		rigSettings = &config.RigSettings{
			Type:    "rig-settings",
			Version: 1,
		}
	} else if err != nil {
		// The file exists but does not load (a retired key, bad JSON):
		// saving a blank struct over it would drop the rig's other settings.
		fmt.Fprintf(out, "  %s Could not load %s, leaving it untouched: %v\n", style.Warning.Render("!"), settingsPath, err)
		return
	}
	// Only set namepool theme if not already configured
	if rigSettings.Namepool != nil && rigSettings.Namepool.Style != "" {
		return
	}
	rigSettings.Namepool = &config.NamepoolConfig{
		Style: chosenTheme,
	}
	if err := config.SaveRigSettings(settingsPath, rigSettings); err != nil {
		fmt.Fprintf(out, "  %s Could not save namepool theme: %v\n", style.Warning.Render("!"), err)
	} else {
		fmt.Fprintf(out, "  Namepool theme: %s (auto-assigned for cross-rig uniqueness)\n", chosenTheme)
	}
}
