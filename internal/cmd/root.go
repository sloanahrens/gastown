// Package cmd provides CLI commands for the gt tool.
package cmd

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/steveyegge/gastown/internal/cli"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/done"
	"github.com/steveyegge/gastown/internal/jev"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/style"
	"github.com/steveyegge/gastown/internal/ui"
	"github.com/steveyegge/gastown/internal/workspace"
)

var rootCmd = &cobra.Command{
	Use:               "gt", // Updated in init() based on GT_COMMAND
	Short:             "Gas Town - Multi-agent workspace manager",
	Version:           Version,
	Long:              "", // Updated in init() based on GT_COMMAND
	PersistentPreRunE: persistentPreRunE(persistentPreRun),
}

func init() {
	// Update command name based on GT_COMMAND env var
	cmdName := cli.Name()
	rootCmd.Use = cmdName
	rootCmd.Long = fmt.Sprintf(`Gas Town (%s) manages multi-agent workspaces called rigs.

It coordinates agent spawning, work distribution, and communication
across distributed teams of AI agents working on shared codebases.`, cmdName)
}

// Commands that don't require beads to be installed/checked.
// These commands should work even when bd is missing or outdated.
var beadsExemptCommands = map[string]bool{
	"version":     true,
	"help":        true,
	"completion":  true,
	"crew":        true,
	"polecat":     true,
	"status":      true,
	"status-line": true,
	"mail":        true,
	"hook":        true,
	"prime":       true,
	"nudge":       true,
	"doctor":      true,
	"repoguard":   true, // Reads git and an allowlist file; runs in a repo with no town and no beads
	"dolt":        true,
	"handoff":     true,
	"rig":         true,
	"scheduler":   true,
	"config":      true,
	"install":     true,
	"tap":         true,
	"estop":       true, // E-stop must work when Dolt is down
	"thaw":        true, // Thaw must work when Dolt is down
	"kill-all":    true, // Kill-all must work when Dolt is down
	"signal":      true, // Hook signal handlers must be fast, handle beads internally
	"metrics":     true, // Metrics reads local JSONL, no beads needed
	"jev":         true, // Reads the local usage and request logs; no beads needed
	"heartbeat":   true, // Heartbeat state update — must be fast and dependency-free
	"tail":        true, // Read-only stream; reports an unreachable bd per rig and continues
	"report":      true, // Read-only summary; reports an unreachable bd per section and exits 0
	"notify":      true, // Reads escalation config only; the pager test must work when bd does not
	"bird":        true, // Starts claude, which must work when bd is missing or outdated (gt-qipl5)

	"git-credential-forgejo": true, // Runs on every git push; reads one file, needs no bd (gt-dhjz6)

	"gate": true, // The gate model reads git, go list and saved logs; no beads (gt-gg9hv.71)

	"reboot-check": true, // Runs while the daemon pod is down, so the Mac's bd wrapper cannot report a version
	"vms":          true, // Reboot recovery (town vms start) runs while the daemon pod is down
	"deployer":     true, // The deployer runner user has no bd, and no deployer command calls it (gt-pct964)
	"images":       true, // The registry prune Job runs it where bd cannot report a version, and no command under it calls bd (gt-ci6tem)
}

// Commands exempt from the town root branch warning.
// These are commands that help fix the problem or are diagnostic.
var branchCheckExemptCommands = map[string]bool{
	"version":     true,
	"help":        true,
	"completion":  true,
	"doctor":      true, // Used to fix the problem
	"status-line": true, // tmux hot path; never run git freshness checks here
	"estop":       true, // Emergency stop must always work
	"thaw":        true, // Thaw must always work
	"kill-all":    true, // Kill-all must always work
	"install":     true, // Initial setup
	"scheduler":   true, // Daemon hot path; scheduler handles beads internally
	"bird":        true, // Runs claude; a branch warning before every session is noise (gt-qipl5)

	"git-credential-forgejo": true, // Its stdout is git's credential answer; nothing else may reach it (gt-dhjz6)
}

// persistentPreRunE wraps body, the root pre-run, with the gt-li1y8b rule: a
// command that fails after its flags and arguments parsed prints its error and
// no usage block, while a mistake in the command line keeps the block. Cobra
// reports an unknown flag or an Args validator's refusal before this runs, but
// checks required flags and flag groups after it, so those two checks run first,
// while the block still prints, and only then is it silenced. A check a command
// makes inside its RunE, an argument count included, prints its error alone.
func persistentPreRunE(body func(*cobra.Command, []string) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		if err := cmd.ValidateRequiredFlags(); err != nil {
			return err
		}
		if err := cmd.ValidateFlagGroups(); err != nil {
			return err
		}
		cmd.SilenceUsage = true
		return body(cmd, args)
	}
}

// persistentPreRun runs before every command.
func persistentPreRun(cmd *cobra.Command, args []string) error {
	// Check if binary was built properly (via make build, not raw go build).
	// Raw go build produces unsigned binaries that macOS may kill.
	// Warning only - doesn't block execution.
	// Skip warning when Build was set by a package manager (e.g. Homebrew sets
	// Build to "Homebrew" via ldflags but doesn't set BuiltProperly).
	// Also skip under `go test`: test binaries never carry the ldflags `make
	// build` sets, so this would otherwise os.Exit(1) every test that calls
	// persistentPreRun on a macOS agent shell (gt-2nu).
	if BuiltProperly == "" && Build == "dev" && runtime.GOOS == "darwin" && !testing.Testing() {
		fmt.Fprintln(os.Stderr, "ERROR: This binary was built with 'go build' directly.")
		fmt.Fprintln(os.Stderr, "       macOS will SIGKILL unsigned binaries. Use 'make build' instead.")
		if gtRoot := workspace.TownRootFromEnv(os.Getenv); gtRoot != "" {
			fmt.Fprintf(os.Stderr, "       Run from: %s\n", gtRoot)
		}
		os.Exit(1)
	}

	// Initialize CLI theme (dark/light mode support)
	initCLITheme()

	// gt done can autosave and push; prove ownership before shared pre-run writes.
	if err := donePolecatGuard(cmd, os.Getenv, doneCwd(), done.GitTopLevel); err != nil {
		return err
	}

	// Listed commands join their town's in-flight list before running, so a
	// daemon drain waits for them; a draining town refuses the command here.
	if err := holdInFlight(cmd, args, detectTownRootFromCwd); err != nil {
		return err
	}

	// Town-running commands refuse to start on a town config file that does
	// not parse (gt-fcxe9.10) or against a bd whose schema level or JSON
	// contract gt does not know (gt-7iwy0.1). Read-only commands skip this
	// and keep working on whatever bd is installed.
	if err := gateTownCommand(cmd, processTownStartGate); err != nil {
		return err
	}

	// Log command usage telemetry (fire-and-forget, excludes tap/signal)
	logCommandUsage(cmd, args)

	// Initialize session prefix registry and agent registry from town root.
	// Try CWD detection first, then fall back to GT_TOWN_ROOT / GT_ROOT env vars.
	// Env var fallback ensures commands invoked from outside the town directory
	// (e.g., "gt agents menu" via a cross-socket tmux binding) still connect to
	// the correct town socket rather than silently using the wrong server.
	if townRoot := detectTownRootFromCwd(); townRoot != "" {
		if err := session.InitRegistry(townRoot); err != nil {
			fmt.Fprintf(os.Stderr, "WARNING: failed to initialize town registry: %v\n", err)
		}
	}

	beadsExempt := isCommandOrAncestorExempt(cmd, beadsExemptCommands)
	branchExempt := isCommandOrAncestorExempt(cmd, branchCheckExemptCommands)

	// Check town root branch (warning only, non-blocking)
	if !branchExempt {
		warnIfTownRootOffMain()
	}

	// Touch polecat session heartbeat on every gt command (gt-qjtq: ZFC liveness fix).
	// This is best-effort and non-blocking — the heartbeat file signals that the agent
	// is alive and actively running gt commands. Used by isSessionProcessDead to
	// determine liveness without PID signal probing.
	touchPolecatHeartbeat()

	// Skip beads check for exempt commands
	if beadsExempt {
		return nil
	}

	// Check beads version (non-blocking - warn only)
	if err := CheckBeadsVersion(); err != nil {
		fmt.Fprintf(os.Stderr, "\n%s beads (bd) version issue:\n", style.Bold.Render("⚠️  WARNING:"))
		fmt.Fprintf(os.Stderr, "   %v\n", err)
		fmt.Fprintf(os.Stderr, "   Run %s for details.\n\n", style.Dim.Render("gt doctor"))
	}
	return nil
}

// townRegistry returns the session prefix registry persistentPreRun loaded for
// this invocation. It is the one place command code reads the process-wide
// registry: command entry points call it and hand the registry down, and every
// helper below them takes it as a parameter, so unit tests pass their own and
// never depend on session.DefaultRegistry().
func townRegistry() *session.PrefixRegistry {
	return session.DefaultRegistry()
}

func isCommandOrAncestorExempt(cmd *cobra.Command, exemptions map[string]bool) bool {
	for c := cmd; c != nil; c = c.Parent() {
		if exemptions[c.Name()] {
			return true
		}
	}
	return false
}

// isDoneCommand reports whether cmd is the top-level `gt done` command.
// It must not match subcommands that merely share the name (a nested
// `gt dog done`, say), or they would trip the polecat-only
// worktree guard (gt-lt7).
func isDoneCommand(cmd *cobra.Command) bool {
	return cmd != nil && cmd.Name() == "done" &&
		cmd.Parent() != nil && cmd.Parent() == cmd.Root()
}

// doneNeedsPolecatWorktree reports whether cmd is a polecat's gt done, which
// must prove it runs in the assigned polecat worktree before pre-run writes.
// A crew submission has no polecat worktree and neither autosaves nor
// pushes; runDoneCrew checks its own worktree (gt-3e7tk). Crew must be
// detected positively (gt-avwp2): a polecat that lost its env hits the
// guard and fails there.
func doneNeedsPolecatWorktree(cmd *cobra.Command, getenv func(string) string, cwd string) bool {
	return isDoneCommand(cmd) && !done.IsCrewRun(getenv, cwd)
}

// donePolecatGuard refuses a polecat's gt done run from anywhere but its own
// worktree, before persistentPreRun writes anything shared.
func donePolecatGuard(cmd *cobra.Command, getenv func(string) string, cwd string, topLevel func(dir string) (string, error)) error {
	if !doneNeedsPolecatWorktree(cmd, getenv, cwd) {
		return nil
	}
	_, err := done.ResolvePolecatWorktreeIn(cwd, getenv, topLevel)
	return err
}

// doneCwd is the process cwd, or "" when it is unavailable (the polecat
// guard then reports the missing directory).
func doneCwd() string {
	cwd, _ := os.Getwd()
	return cwd
}

// initCLITheme initializes the CLI color theme based on settings and environment.
func initCLITheme() {
	// Try to load town settings for CLITheme config
	var configTheme string
	if townRoot, err := workspace.FindFromCwd(); err == nil && townRoot != "" {
		settingsPath := config.TownSettingsPath(townRoot)
		if settings, err := config.LoadOrCreateTownSettings(settingsPath); err == nil {
			configTheme = settings.CLITheme
		}
	}

	// Initialize theme with config value (env var takes precedence inside InitTheme)
	ui.InitTheme(configTheme)
	ui.ApplyThemeMode()
}

// touchPolecatHeartbeat touches the session heartbeat file for polecat agents.
// Called from persistentPreRun on every gt command. The heartbeat signals that
// the agent process is alive and actively running gt commands. Used by
// isSessionProcessDead to determine liveness without PID signal probing (gt-qjtq).
//
// This is best-effort: errors are silently ignored. Non-polecat sessions and
// sessions without GT_SESSION are skipped silently.
func touchPolecatHeartbeat() {
	sessionName := os.Getenv("GT_SESSION")
	if sessionName == "" {
		return
	}

	// Only polecats and crew need heartbeats — they're the ones checked by
	// isSessionProcessDead for stale session detection.
	role := os.Getenv("GT_ROLE")
	if !strings.Contains(role, "polecat") && !strings.Contains(role, "crew") {
		return
	}

	townRoot := detectTownRootFromCwd()
	if townRoot == "" {
		return
	}

	polecat.TouchSessionHeartbeat(townRoot, sessionName)
}

// warnIfTownRootOffMain prints a warning if the town root is not on main branch.
// This is a non-blocking warning to help catch accidental branch switches.
func warnIfTownRootOffMain() {
	// Find town root (silently - don't error if not in workspace)
	townRoot, err := workspace.FindFromCwd()
	if err != nil || townRoot == "" {
		return
	}

	// Check if it's a git repo
	gitDir := townRoot + "/.git"
	if _, err := os.Stat(gitDir); os.IsNotExist(err) {
		return
	}

	// Get current branch
	gitCmd := exec.Command("git", "branch", "--show-current")
	gitCmd.Dir = townRoot
	out, err := gitCmd.Output()
	if err != nil {
		return
	}

	branch := strings.TrimSpace(string(out))
	if branch == "" || branch == "main" || branch == "master" || branch == "gt_managed" {
		return
	}

	// Town root is on wrong branch - warn the user
	fmt.Fprintf(os.Stderr, "\n%s Town root is on branch '%s' (should be 'main')\n",
		style.Bold.Render("⚠️  WARNING:"), branch)
	fmt.Fprintf(os.Stderr, "   This can cause gt commands to fail. Run: %s\n\n",
		style.Dim.Render("gt doctor fix town-root-branch"))
}

// Execute runs the root command and returns an exit code.
// The caller (main) should call os.Exit with this code.
func Execute() int {
	installSessionGate()

	strictCompletionCmd(rootCmd)
	err := rootCmd.Execute()
	finishJevChecks()
	if err != nil {
		// Silent and coded exits carry their own status; other errors were
		// already printed by cobra and exit 1.
		return exitCodeForError(err)
	}
	return 0
}

// finishJevChecks lets the Jev shadow scrub checks a command started write
// their lines before the process ends, bounded by the Jev client's own timeout.
// A command with no sampled request has nothing to wait for.
func finishJevChecks() {
	ctx, cancel := context.WithTimeout(context.Background(), jev.DefaultTimeout)
	defer cancel()
	if err := jev.WaitShadowChecks(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "gt: jev scrub checks still running at exit: %v\n", err)
	}
}

// Command group IDs - used by subcommands to organize help output
const (
	GroupWork      = "work"
	GroupAgents    = "agents"
	GroupComm      = "comm"
	GroupServices  = "services"
	GroupWorkspace = "workspace"
	GroupConfig    = "config"
	GroupDiag      = "diag"
)

func init() {
	// Prefix matching stays off: with it on, "gt stat" ran "gt status" and a
	// truncated word in a formula, hook or script ran whatever command it
	// happened to prefix (deep review G4-11, gt-fcxe9.6). Use Aliases for
	// shortcuts.
	cobra.EnablePrefixMatching = false

	// Define command groups (order determines help output order)
	rootCmd.AddGroup(
		&cobra.Group{ID: GroupWork, Title: "Work Management:"},
		&cobra.Group{ID: GroupAgents, Title: "Agent Management:"},
		&cobra.Group{ID: GroupComm, Title: "Communication:"},
		&cobra.Group{ID: GroupServices, Title: "Services:"},
		&cobra.Group{ID: GroupWorkspace, Title: "Workspace:"},
		&cobra.Group{ID: GroupConfig, Title: "Configuration:"},
		&cobra.Group{ID: GroupDiag, Title: "Diagnostics:"},
	)

	// Put help and completion in a sensible group
	rootCmd.SetHelpCommandGroupID(GroupDiag)
	rootCmd.SetCompletionCommandGroupID(GroupConfig)

	// Global flags can be added here
	// rootCmd.PersistentFlags().StringVar(&cfgFile, "config", "", "config file")
}

// buildCommandPath walks the command hierarchy to build the full command path.
// For example: "gt mail send", "gt status", etc.
func buildCommandPath(cmd *cobra.Command) string {
	var parts []string
	for c := cmd; c != nil; c = c.Parent() {
		parts = append([]string{c.Name()}, parts...)
	}
	return strings.Join(parts, " ")
}

// requireSubcommand is the RunE of every parent command. Without a RunE,
// cobra shows help and exits 0 for a missing or unknown subcommand like
// "gt mol foobar", so a typo'd formula step "succeeds" and a misnamed
// "gt tap guard" hook allows every tool call (gt-fcxe9.6). It fails with
// exit status 2, which a Claude Code PreToolUse hook treats as block.
// TestParentCommandsAreNotHelpOnly enforces it on the whole tree.
func requireSubcommand(cmd *cobra.Command, args []string) error {
	// A typo'd subcommand is a mistake in the command line, so its usage
	// block stays; the root pre-run silences the block before this runs
	// (gt-li1y8b). This overrides a parent's own SilenceUsage: no parent that
	// uses this RunE opts out.
	cmd.SilenceUsage = false
	return &ExitCodeError{Code: 2, Err: subcommandError(cmd, args)}
}

// strictCompletionCmd adds cobra's default completion command now, instead
// of lazily inside Execute, and gives it requireSubcommand: cobra builds it
// with no Run, so "gt completion <typo>" printed help and exited 0.
func strictCompletionCmd(root *cobra.Command) {
	root.InitDefaultCompletionCmd()
	for _, c := range root.Commands() {
		if c.Name() == "completion" && c.HasSubCommands() && !c.Runnable() {
			c.RunE = requireSubcommand
		}
	}
}

func subcommandError(cmd *cobra.Command, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("requires a subcommand\n\nRun '%s --help' for usage", buildCommandPath(cmd))
	}
	unknown := args[0]
	errMsg := fmt.Sprintf("unknown command %q for %q", unknown, buildCommandPath(cmd))
	// Use cobra's suggestion engine (Levenshtein + SuggestFor lists). cobra
	// only defaults the distance on its own unknown-command path, so without
	// this a RunE parent suggested prefixes only.
	if cmd.SuggestionsMinimumDistance <= 0 {
		cmd.SuggestionsMinimumDistance = 2
	}
	if suggestions := cmd.SuggestionsFor(unknown); len(suggestions) > 0 {
		errMsg += "\n\nDid you mean"
		if len(suggestions) == 1 {
			errMsg += " this?\n"
		} else {
			errMsg += " one of these?\n"
		}
		for _, s := range suggestions {
			errMsg += fmt.Sprintf("\t%s %s\n", buildCommandPath(cmd), s)
		}
	}
	errMsg += fmt.Sprintf("\nRun '%s --help' for available commands", buildCommandPath(cmd))
	return fmt.Errorf("%s", errMsg)
}

// checkHelpFlag checks if --help or -h is the first argument and shows help if so.
// Returns true if help was shown, false otherwise.
//
// This is needed for commands with DisableFlagParsing: true, which bypass
// Cobra's automatic help flag handling.
//
// We only check the FIRST argument to avoid false positives like:
//
//	gt commit -m "--help"  # User wants message "--help", not help output
//
// This covers the common case (gt commit --help) without breaking edge cases.
func checkHelpFlag(cmd *cobra.Command, args []string) (bool, error) {
	if len(args) > 0 && (args[0] == "--help" || args[0] == "-h") {
		return true, cmd.Help()
	}
	return false, nil
}
