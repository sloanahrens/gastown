package cmd

import (
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/doctor"
	"github.com/steveyegge/gastown/internal/workspace"
)

var (
	doctorVerbose  bool
	doctorRig      string
	doctorSlow     string
	doctorLiveFire bool
	doctorCheck    []string
	doctorPodTown  string
	// doctorKubeconfig is the host kubeconfig --check admin-kubeconfig reads.
	doctorKubeconfig string
)

var doctorCmd = &cobra.Command{
	Use:     "doctor",
	GroupID: GroupDiag,
	Short:   "Run read-only health checks on the workspace",
	Long: `Run read-only diagnostic checks on the Gas Town workspace.

Doctor checks for common configuration issues, missing files,
and other problems that could affect workspace operation. It never
changes anything: a repair is a separate, named invocation,
'gt doctor fix <check>' (see 'gt doctor fix --help').

Workspace checks:
  - town-config-exists       Check mayor/town.json exists
  - town-config-valid        Check mayor/town.json is valid
  - rigs-registry-exists     Check the rig registry exists (fixable)
  - rigs-registry-valid      Check registered rigs exist (fixable)
  - mayor-exists             Check mayor/ directory structure
  - disk-space               Check filesystem has sufficient free space

Town root protection:
  - town-git                 Verify town root is under version control
  - town-root-branch         Verify town root is on main branch (fixable)
  - foreign-remotes          Detect git remotes from unrelated repos (fixable)
  - branch-protection        Verify the post-checkout hook protects the town root branch (fixable)

Infrastructure checks:
  - beads-binary             Check that beads (bd) is installed and meets minimum version
  - daemon                   Check if daemon is running (fixable)
  - town-beads-config        Verify town .beads/config.yaml exists (fixable)
  - dolt-remote-leftovers    Warn on Dolt remotes, git-remote-cache dirs and sync.remote (report only)
  - dolt-commit-rate         Warn when a Dolt database made more commits in 24h than the configured limit
  - dolt-pause-marker        Warn on a stale or unreadable daemon/dolt.pause marker
  - tracker                  Check the town tracker answers ready (database ping and write probe)
  - census-budget            Check every bd caller stays within its calls-per-minute budget
  - seat-providers           Report seat names with no provider on each per-seat profile's gateway
  - seat-name-room           Report rigs with fewer seat names than the pool can seat, when per-seat accounts are on
  - wrap-host-commands       Report gt host commands the wrapper config omits

Cleanup checks (fixable):
  - orphan-sessions          Detect orphaned tmux sessions
  - slot-debris              Detect stale container-gate containers and owner files (fixable)
  - stalled-polecats         Detect polecats with dead sessions and unpushed work (fixable)
  - orphan-processes         Detect orphaned Claude processes
  - session-name-format      Detect crew sessions with outdated naming format
  - wisp-gc                  Report abandoned wisps (>1h) bd gc would collect (report only)
  - misclassified-wisps      Detect issues that should be wisps (purges to wisps table, fixable)
  - jsonl-bloat              Detect stale/bloated issues.jsonl vs live database
  - stale-beads-redirect     Detect stale files in .beads directories with redirects
  - test-leaks               Detect test fixture state leaked into the live town (report only)

Clone divergence checks:
  - clone-divergence         Detect clones significantly behind origin/main
  - default-branch-all-rigs  Verify default_branch exists on remote for all rigs
  - worktree-gitdir-valid    Verify worktree .git files reference existing paths (fixable)

Crew workspace checks:
  - crew-state               Validate crew worker state.json files (fixable)

Migration checks (fixable):
  - sparse-checkout          Detect legacy sparse checkout across all rigs

Rig checks (with --rig flag):
  - rig-is-git-repo          Verify rig is a valid git repository
  - git-exclude-configured   Check .git/info/exclude has Gas Town dirs (fixable)
  - bare-repo-exists         Verify .repo.git exists when worktrees depend on it (fixable)
  - polecat-clones-valid     Verify polecat directories are valid clones
  - beads-config-valid       Verify beads configuration (fixable)
  - editorial-required       Warn when a rig has an om rubric but review isn't required

Routing checks (fixable):
  - routes-config            Check beads routing configuration
  - prefix-mismatch          Detect rigs.json vs routes.jsonl prefix mismatches (fixable)
  - database-prefix          Detect database vs routes.jsonl prefix mismatches (fixable)

Lifecycle checks (fixable):
  - lifecycle-defaults          Ensure the daemon patrol config has all lifecycle patrol entries (fixable)

Formula overlay checks (fixable):
  - overlay-health           Check formula overlay step IDs are valid (fixable)

Directive checks:
  - unused-directives        Detect directive files not named for an agent role

Migration checks:
  - town-claude-md           Check town-root CLAUDE.md matches embedded version (fixable)

Session hook checks:
  - session-hooks            Check settings.json use session-start.sh
  - session-hooks-live       Check every live session started with the managed hooks
  - claude-settings          Check Claude settings.json match templates (fixable)
  - deprecated-merge-queue-keys  Detect stale deprecated keys in merge_queue config (fixable)
  - stale-task-dispatch      Detect stale task-dispatch guard in settings.json (fixable)

Dolt checks:
  - dolt-binary              Check that dolt is installed and meets minimum version
  - dolt-metadata            Check dolt metadata tables exist
  - dolt-server-reachable    Check dolt sql-server is reachable
  - dolt-orphaned-databases  Detect orphaned dolt databases

Patrol checks:
  - patrol-hooks-wired       Verify daemon triggers patrols
  - patrol-not-stuck         Detect stale wisps (>1h)
  - patrol-plugins-accessible Verify plugin directories

The checks marked (fixable) above are repairable one at a time:
  gt doctor fix <check>          repair exactly that check
  gt doctor fix --help           the fixer's flags

Use --rig to check a specific rig instead of the entire workspace.
Use --check <name>, or a bare check name ('gt doctor daemon'), to run only the
named check (repeatable).
Use --slow to highlight slow checks (default threshold: 1s, e.g. --slow=500ms).
Use --live-fire to add hooks-live-fire (spawns a real claude -p session
against a live polecat settings.json to verify a PreToolUse guard actually
blocks end-to-end — slow, token-cost-bearing, not run by default).

Use --check mac-town-state --pod-town <listing> to compare the Mac town's
configuration files with the pod claim. The listing has one line per file in
the claim, each line ` + doctor.PodTownListingFormat + `. The check refuses to run without --pod-town.
Use --check mac-crew-hooks to find a crew clone whose core.hooksPath points at
a missing directory or whose .git/config cannot be read. It reads each main
clone's .git/config without running git, needs no --pod-town, and never
repairs. Run it on a native gt on the Mac: a pod town has no crew clones, so
it warns there instead of passing.

Use --check admin-kubeconfig to find a kubeconfig context that reaches the
control cluster with an embedded credential. It reads the kubeconfig named by
--kubeconfig, else $KUBECONFIG, else $HOME/.kube/config, and never writes it.
Run it on a native gt on the Mac: a pod refuses, because the kubeconfig it
checks is the host's. A kubeconfig it cannot read fails the run.

Use --check data-unit to check the data compose unit (gt-data): the Dolt and bd
services healthy in docker compose ps, the gateway's /readyz with the daemon
token, and every token file in the town's gateway token directory
(.runtime/bd-gateway/tokens) at mode 0600. The unit is read through the same
project and file as gt dolt start, and the check never starts or repairs
anything. When the cluster has a bd-gateway Deployment, the check reads the
in-cluster gateway instead: the Deployment Available, its Service with an
endpoint, and the workspace hash in the X-Bd-Workspace header of a 200 answer to
a GET of the gateway's /v1/stats, sent with BD_GATEWAY_URL and the token in
BD_GATEWAY_TOKEN_FILE, equal to the manifest hash of the town copy. A 401 or 403
answer means the gateway refused the token. Without the flag it reports SKIPPED
and never fails.`,
	RunE: runDoctor,
}

func init() {
	doctorCmd.Flags().BoolVarP(&doctorVerbose, "verbose", "v", false, "Show detailed output")
	doctorCmd.Flags().StringVar(&doctorRig, "rig", "", "Check specific rig only")
	doctorCmd.Flags().StringVar(&doctorSlow, "slow", "", "Highlight slow checks (optional threshold, default 1s)")
	// Allow --slow without a value (uses default 1s)
	doctorCmd.Flags().Lookup("slow").NoOptDefVal = "1s"
	doctorCmd.Flags().BoolVar(&doctorLiveFire, "live-fire", false, "Include hooks-live-fire (spawns a real claude -p session; slow, token-cost-bearing)")
	doctorCmd.Flags().StringArrayVar(&doctorCheck, "check", nil, "Run only the named check (repeatable)")
	doctorCmd.Flags().StringVar(&doctorPodTown, "pod-town", "", "Pod claim listing that mac-town-state compares the Mac town with (- reads it from standard input)")
	doctorCmd.Flags().StringVar(&doctorKubeconfig, "kubeconfig", "", "Host kubeconfig that --check admin-kubeconfig reads (default $KUBECONFIG else $HOME/.kube/config)")
	doctorCmd.AddCommand(doctorFixCmd)
	rootCmd.AddCommand(doctorCmd)
}

func runDoctor(cmd *cobra.Command, args []string) error {
	// Find town root
	townRoot, err := workspace.FindFromCwdOrError()
	if err != nil {
		return fmt.Errorf("not in a Gas Town workspace: %w", err)
	}

	// Read-only: gt doctor never mutates. Repairs are a separate, named
	// invocation, 'gt doctor fix <check>' (gt-638go.3).
	ctx := &doctor.CheckContext{
		TownRoot: townRoot,
		RigName:  doctorRig,
		Verbose:  doctorVerbose,
	}

	names := doctorCheckNames(doctorCheck, args)
	if err := podTownRefusal(names, doctorPodTown); err != nil {
		return err
	}

	d := newDoctorForCommand(doctorRig)
	if doctorLiveFire {
		// Opt-in only: spawns a real claude -p subprocess, so it never runs
		// as part of a default (unwrapped) 'gt doctor' invocation.
		d.Register(doctor.NewHooksLiveFireCheck())
	}
	if doctorPodTown == "-" {
		// Opt-in: the pod claim listing comes from standard input, not a file.
		listing, err := io.ReadAll(cmd.InOrStdin())
		if err != nil {
			return fmt.Errorf("reading the pod claim listing from standard input: %w", err)
		}
		d.Register(doctor.NewMacTownStateCheckFromListing(listing))
	} else if doctorPodTown != "" {
		// Opt-in: the check needs the pod claim's listing, which only the
		// cutover operator has, so a default run never registers it.
		d.Register(doctor.NewMacTownStateCheck(doctorPodTown))
	}
	if slices.Contains(names, doctor.MacCrewHooksCheckName) {
		// Opt-in by name: on a pod town it finds no crew clones and warns, so a
		// default run never registers it.
		d.Register(doctor.NewMacCrewHooksCheck())
	}
	if err := registerAdminKubeconfigIfNamed(d, names, doctorKubeconfig, os.Getenv); err != nil {
		return err
	}
	registerDataUnitCheck(d, names, doltComposeRealDeps(), realBdGatewayClusterDeps(bdGatewayPusherFromEnv(os.Getenv)))
	if err := selectDoctorChecks(d, names); err != nil {
		return err
	}

	// Parse slow threshold (0 = disabled)
	var slowThreshold time.Duration
	if doctorSlow != "" {
		var err error
		slowThreshold, err = time.ParseDuration(doctorSlow)
		if err != nil {
			return fmt.Errorf("invalid --slow duration %q: %w", doctorSlow, err)
		}
	}

	// Run checks with streaming output
	fmt.Println() // Initial blank line
	report := d.RunStreaming(ctx, os.Stdout, slowThreshold)

	// Print summary (checks were already printed during streaming)
	report.PrintSummaryOnly(os.Stdout, doctorVerbose, slowThreshold)

	// Exit with error code if there are errors
	if report.HasErrors() {
		return fmt.Errorf("doctor found %d error(s)", report.Summary.Errors)
	}

	return nil
}

// doctorCheckNames joins the --check flag values and the positional arguments
// into one list of check names, so 'gt doctor daemon' selects what
// 'gt doctor --check daemon' does instead of running every check (gt-m2lqo).
func doctorCheckNames(flagNames, args []string) []string {
	names := make([]string, 0, len(flagNames)+len(args))
	names = append(names, flagNames...)
	return append(names, args...)
}

// podTownRefusal refuses a run that names mac-town-state without the listing it
// compares against: without one the check has no pod side, so it must not be
// skipped into a clean run.
func podTownRefusal(names []string, podTown string) error {
	if podTown == "" && slices.Contains(names, doctor.MacTownStateCheckName) {
		return fmt.Errorf("%s needs --pod-town <listing> naming the pod claim's listing file, or - for standard input", doctor.MacTownStateCheckName)
	}
	return nil
}

// registerAdminKubeconfigIfNamed registers the admin-kubeconfig check only for a
// run that names it: opt-in by name, because the kubeconfig it reads is the
// Mac's, not the pod's, so a default run, or a run naming other checks, never
// registers it and never reads a kubeconfig.
func registerAdminKubeconfigIfNamed(d *doctor.Doctor, names []string, kubeconfigFlag string, getenv func(string) string) error {
	if !slices.Contains(names, doctor.AdminKubeconfigCheckName) {
		return nil
	}
	return registerAdminKubeconfigCheck(d, kubeconfigFlag, getenv)
}

// registerAdminKubeconfigCheck registers the admin-kubeconfig check over the
// host kubeconfig. The kubeconfig is the Mac's, so a pod refuses, through the
// refusal the command gives too.
func registerAdminKubeconfigCheck(d *doctor.Doctor, kubeconfigFlag string, getenv func(string) string) error {
	if err := adminKubeconfigPodRefusal(doctor.AdminKubeconfigCheckName, getenv); err != nil {
		return err
	}
	path, err := resolveAdminKubeconfigPath(kubeconfigFlag, getenv)
	if err != nil {
		return err
	}
	d.Register(adminKubeconfigRequiredCheck{doctor.NewAdminKubeconfigCheck(path)})
	return nil
}

// adminKubeconfigRequiredCheck is doctor.AdminKubeconfigCheck with a kubeconfig
// it could not read reported as an error. The check itself reads a missing file
// as skipped, and a skipped check does not fail a doctor run, so without this
// a missing kubeconfig would pass the run the check was named for.
type adminKubeconfigRequiredCheck struct {
	*doctor.AdminKubeconfigCheck
}

func (c adminKubeconfigRequiredCheck) Run(ctx *doctor.CheckContext) *doctor.CheckResult {
	result := c.AdminKubeconfigCheck.Run(ctx)
	if result.Status == doctor.StatusSkipped {
		result.Status = doctor.StatusError
	}
	return result
}

// registerWrapHostCommands registers the wrap-host-commands check over the
// operator's home wrapper config, so a default doctor run reports host
// commands missing from ~/.config/gt/wrap.json.
func registerWrapHostCommands(d *doctor.Doctor) {
	registerWrapHostCommandsIn(d, os.UserHomeDir)
}

// registerWrapHostCommandsIn registers the check with the given home lookup.
// A lookup that fails leaves the home empty, so the check warns instead of
// passing as if no wrapper config existed.
func registerWrapHostCommandsIn(d *doctor.Doctor, userHomeDir func() (string, error)) {
	home, err := userHomeDir()
	if err != nil {
		home = ""
	}
	d.Register(doctor.NewWrapHostCommandsCheck(home))
}

// selectDoctorChecks narrows d to the named checks, from --check or from
// positional arguments. Doctor.Only drops a name nothing registers, so a typo
// beside a real name would run the real one and exit 0; every unknown name is
// refused instead (gt-uh7hy).
func selectDoctorChecks(d *doctor.Doctor, names []string) error {
	if len(names) == 0 {
		return nil
	}
	known := make(map[string]bool, len(d.Checks()))
	for _, c := range d.Checks() {
		known[c.Name()] = true
	}
	var unknown []string
	for _, n := range names {
		if !known[n] {
			unknown = append(unknown, n)
		}
	}
	if len(unknown) > 0 {
		return fmt.Errorf("no registered check matches %s (run 'gt doctor --help' to list checks)", strings.Join(unknown, ", "))
	}
	d.Only(names)
	return nil
}

func newDoctorForCommand(rig string) *doctor.Doctor {
	d := doctor.NewDoctor()

	// Register workspace-level checks first (fundamental)
	d.RegisterAll(doctor.WorkspaceChecks()...)

	d.Register(doctor.NewGlobalStateCheck())

	// Disk space check — most fundamental resource check. Low disk space is the
	// root cause of cascading failures (Dolt data loss, polecat death, lost commits).
	// Must run before infrastructure checks that might fail confusingly on full disks.
	d.Register(doctor.NewDiskSpaceCheck())
	d.Register(doctor.NewEventsLogCheck())
	d.Register(doctor.NewReviewsLogCheck())
	// bd call budgets: a caller whose average passes its row in
	// internal/beads/census_budgets.go fails the check (gt-gojo0).
	d.Register(doctor.NewCensusBudgetCheck())

	// Container-suite gate slot: informational check exposing the Docker
	// VM's CPU/memory bound so operators can see why container-backed
	// suites contend even when host-idle looks fine (gt-bcsq).
	d.Register(doctor.NewContainerCapacityCheck())

	// Container-gate debris: containers a dead suite left running that the
	// gate now walks past, and the owner files of slots nobody holds. Its
	// fix is the same reap 'gt slot reap' runs (gt-ul1k).
	d.Register(doctor.NewSlotDebrisCheck())

	// macOS SDK: a cgo build fails on any SDK whose stubs declare an
	// architecture ld rejects, and the linker names neither the SDK nor the
	// remedy (gt-1a0t).
	d.Register(doctor.NewMacOSSDKCheck())

	// Infrastructure prerequisites — these must pass before any check that
	// shells out to bd/dolt or queries the database. Order matters:
	// 1. bd binary exists
	// 2. dolt binary exists
	// 3. Dolt server is reachable (everything downstream depends on this)
	d.Register(doctor.NewBeadsBinaryCheck())
	d.Register(doctor.NewDoltBinaryCheck())
	d.Register(doctor.NewClaudeBinaryCheck())
	d.Register(doctor.NewGroqCompoundCheck())
	d.Register(doctor.NewDoltServerReachableCheck())
	// Surface the silent Dolt-outage gap: Dolt down + dolt_server patrol
	// disabled means no automatic detection/recovery (gt-9war).
	d.Register(doctor.NewDoltServerPatrolCheck())

	d.Register(doctor.NewTownGitCheck())
	d.Register(doctor.NewTownRootBranchCheck())
	d.Register(doctor.NewForeignRemoteCheck())
	d.Register(doctor.NewJsonlBackupOriginCheck())
	d.Register(doctor.NewPreCheckoutHookCheck())
	// Claude settings must be fixed BEFORE the daemon starts, so sessions
	// launched by the daemon find correct settings files. If daemon runs first,
	// its EnsureSettingsForRole sees stale files → returns early → sessions
	// start with missing PATH exports. See gt-99u.
	d.Register(doctor.NewClaudeSettingsCheck())
	d.Register(doctor.NewDaemonCheck())
	d.Register(doctor.NewDaemonLivenessCheck()) // Verify daemon heartbeat is fresh AND advancing, not just fresh
	d.Register(doctor.NewOMTokenExpiryCheck())  // Warns 30 days before the om subscription token the daemon container runs on expires; skipped unless daemon.om_token_meta is set
	d.Register(doctor.NewTmuxGlobalEnvCheck())
	d.Register(doctor.NewTownBeadsConfigCheck())
	d.Register(doctor.NewCustomTypesCheck())
	d.Register(doctor.NewCustomStatusesCheck())
	d.Register(doctor.NewFormulaCheck())
	d.Register(doctor.NewOverlayHealthCheck())
	d.Register(doctor.NewUnusedDirectiveCheck())
	d.Register(doctor.NewDirectiveDriftCheck()) // Deployed central directives vs the repo at the installed commit (gt-3lvcjz.14)
	d.Register(doctor.NewPrefixConflictCheck())
	d.Register(doctor.NewRigNameMismatchCheck())
	d.Register(doctor.NewEventsJournalCheck())      // Warns while any store has the events journal on (gt-7iwy0.7, Q135)
	d.Register(doctor.NewBeadsConfigDriftCheck())   // A tracked .beads/config.yaml change never reaches the live store (gt-z4mlnf)
	d.Register(doctor.NewRigConfigSyncCheck())      // Check all registered rigs have config.json
	d.Register(doctor.NewStaleDoltPortCheck())      // Check for stale Dolt port files
	d.Register(doctor.NewStaleSQLServerInfoCheck()) // Check for stale sql-server.info files (GH#2770)
	d.Register(doctor.NewPrefixMismatchCheck())
	d.Register(doctor.NewDatabasePrefixCheck())
	d.Register(doctor.NewIdleTimeoutCheck())         // Verify dolt.idle-timeout: "0" for all rigs
	d.Register(doctor.NewDoltRemoteLeftoversCheck()) // Warn on Dolt remotes, caches and sync.remote left from remote sync (ADR 0002)
	d.Register(doctor.NewDoltCommitRateCheck())      // Commits-per-day meter: warn above operational.dolt.commits_per_day_warn (gt-8z769.4)
	d.Register(doctor.NewDoltPauseCheck())           // Warn on a stale or unreadable daemon/dolt.pause marker (gt-8z769.2)
	d.Register(doctor.NewRoutesCheck())
	d.Register(doctor.NewRigRoutesJSONLCheck())
	d.Register(doctor.NewRoutingModeCheck())
	d.Register(doctor.NewMalformedSessionNameCheck())
	d.Register(doctor.NewOrphanSessionCheck())
	d.Register(doctor.NewZombieSessionCheck())
	d.Register(doctor.NewStalledPolecatCheck())
	d.Register(doctor.NewOrphanProcessCheck())
	d.Register(doctor.NewDoltOrphanServersCheck()) // Detect orphaned test 'dolt sql-server' processes (gt-twil)
	d.Register(doctor.NewDoltStrayServersCheck())  // Detect Dolt servers a beads workspace started for itself, and port files pointing at them (gt-4js4f)
	d.Register(doctor.NewRigBDBinaryCheck())       // Detect executable bd binaries left in rig worktrees (gt-r4wg5)
	d.Register(doctor.NewBdShimFlagsCheck())       // Compare the bd shim's flag table with the installed bd after an upgrade (gt-3uwjv)
	d.Register(doctor.NewWispGCCheck())
	d.Register(doctor.NewCheckMisclassifiedWisps())
	d.Register(doctor.NewCheckJSONLBloat())
	d.Register(doctor.NewStaleBeadsRedirectCheck())
	d.Register(doctor.NewBeadsRedirectTargetCheck())
	d.Register(doctor.NewStaleRuntimeFilesCheck())
	d.Register(doctor.NewCloneDivergenceCheck())
	d.Register(doctor.NewDefaultBranchAllRigsCheck())
	d.Register(doctor.NewIdentityCollisionCheck())
	d.Register(doctor.NewLinkedPaneCheck())
	d.Register(doctor.NewSocketSplitBrainCheck())
	d.Register(doctor.NewTmuxTestSocketCheck())
	d.Register(doctor.NewTestLeakCheck())
	d.Register(doctor.NewThemeCheck())
	d.Register(doctor.NewCrashReportCheck())
	d.Register(doctor.NewEnvVarsCheck())

	// Patrol system checks
	d.Register(doctor.NewPatrolHooksWiredCheck())
	d.Register(doctor.NewRigConfigCoverageCheck()) // Unparked rigs missing from the daemon's rig lists or settings (gt-mrdxio)
	d.Register(doctor.NewRigNamepoolCheck())       // Rig name list and limit must be set for the rig (gt-rbgtoh)
	d.Register(doctor.NewPatrolNotStuckCheck())
	d.Register(doctor.NewPatrolPluginsAccessibleCheck())
	d.Register(doctor.NewPatrolPluginDriftCheck())
	d.Register(doctor.NewTrackerCheck())
	d.Register(doctor.NewTrackerOpenerCheck())
	d.Register(doctor.NewRigBeadsCheck())
	d.Register(doctor.NewOrphanedRoleOverridesCheck())

	// Config architecture checks
	d.Register(doctor.NewSettingsCheck())
	// Seat providers: every seat name the town may hand out must have a
	// provider on each per-seat sandbox profile's gateway (gt-rbpuzs).
	d.Register(newSeatProvidersCheck(workspace.FindFromCwdOrError, doctor.NewSeatProvidersCheck))
	d.Register(newSeatNameRoomCheck(workspace.FindFromCwdOrError))
	d.Register(doctor.NewSessionHookCheck())
	d.Register(doctor.NewRuntimeGitignoreCheck())
	d.Register(doctor.NewBeadsExposureCheck())
	d.Register(doctor.NewLegacyGastownCheck())
	registerWrapHostCommands(d)
	// NOTE: ClaudeSettingsCheck moved before DaemonCheck (gt-99u race fix)
	d.Register(doctor.NewDeprecatedMergeQueueKeysCheck())
	d.Register(doctor.NewHooksPathAllRigsCheck())

	// Sparse checkout migration (runs across all rigs, not just --rig mode)
	d.Register(doctor.NewSparseCheckoutCheck())

	// Priming subsystem check
	d.Register(doctor.NewPrimingCheck().InContainer(config.InContainerMode))

	// Town-root CLAUDE.md version check (migration check for behavioral norms)
	d.Register(doctor.NewTownCLAUDEmdCheck().InContainer(config.InContainerMode))

	// Crew workspace checks
	d.Register(doctor.NewCrewStateCheck())
	d.Register(doctor.NewCommandsCheck())

	// Lifecycle config checks
	d.Register(doctor.NewTownConfigParseCheck())
	d.Register(doctor.NewTownConfigSecretsCheck())
	d.Register(doctor.NewConfigLayoutCheck())
	d.Register(doctor.NewRigDatabaseCheck())
	d.Register(doctor.NewLifecycleDefaultsCheck())

	// Hook attachment checks
	d.Register(doctor.NewHookAttachmentValidCheck())
	d.Register(doctor.NewHookSingletonCheck())
	d.Register(doctor.NewOrphanedAttachmentsCheck())

	// Convoys were retired (gt-gzhin.6): close the ones the feeder left open.
	d.Register(doctor.NewConvoyRetirementCheck())

	// Hooks sync check
	d.Register(doctor.NewStaleTaskDispatchCheck())
	d.Register(doctor.NewHooksSyncCheck())
	d.Register(doctor.NewHooksBaseCheck())
	// Live sessions whose last start reported hooks:absent, or never
	// reported (gt-4k3fj.8.4).
	d.Register(doctor.NewSessionHooksCheck())

	// Dolt data health checks (binary + server reachability moved to top as prerequisites)
	d.Register(doctor.NewDoltMetadataCheck())
	d.Register(doctor.NewDoltOrphanedDatabaseCheck())
	d.Register(doctor.NewUnregisteredBeadsDirsCheck())
	d.Register(doctor.NewNullAssigneeCheck())

	// Worktree gitdir validity (runs across all rigs, or specific rig with --rig)
	d.Register(doctor.NewWorktreeGitdirCheck())

	// Rig-specific checks (only when --rig is specified)
	if rig != "" {
		d.RegisterAll(doctor.RigChecks()...)
	}

	return d
}

// seatProviderRow is one sandbox profile as the seat-providers check's profiles
// seam states it. internal/doctor's own row type is unexported, so this aliases
// its underlying struct and the check's constructor supplies it by inference.
type seatProviderRow = struct {
	Name    string
	Gateway string
	PerSeat bool
}

// townSeam turns a seam over the town root into one the check can call: a
// failed resolution is the seam's error, which the check reports as unverified.
func townSeam[T any](town func() (string, error), use func(string) (T, error)) func() (T, error) {
	return func() (T, error) {
		root, err := town()
		if err != nil {
			var zero T
			return zero, err
		}
		return use(root)
	}
}

// seatProviderProfiles is the profiles seam: every sandbox profile of the town
// settings at path, sorted by name, with the gateway defaults applied. A
// settings file that does not load, or is missing, is an error the check
// reports as unverified, never ok.
func seatProviderProfiles[P ~seatProviderRow](path string) func() ([]P, error) {
	return func() ([]P, error) {
		ts, err := config.LoadTownSettings(path)
		if err == nil && ts == nil {
			err = fmt.Errorf("no town settings at %s", path)
		}
		if err != nil {
			return nil, err
		}
		profiles := make([]P, 0, len(ts.Sandboxes))
		for _, name := range slices.Sorted(maps.Keys(ts.Sandboxes)) {
			p := ts.Sandboxes[name].WithDefaults()
			profiles = append(profiles, P{Name: name, Gateway: p.Gateway, PerSeat: p.ForgejoPerSeat})
		}
		return profiles, nil
	}
}

// newSeatProvidersCheck wires the seat-providers check to the town the process
// runs in: its sandbox profiles, the seat names any rig may hand out, and each
// per-seat profile's gateway.
func newSeatProvidersCheck[P ~seatProviderRow](findTown func() (string, error), newCheck func(func() ([]P, error), func() ([]string, error), func(string, []string) ([]string, error)) *doctor.SeatProvidersCheck) *doctor.SeatProvidersCheck {
	return newCheck(
		townSeam(findTown, func(root string) ([]P, error) {
			return seatProviderProfiles[P](config.TownSettingsPath(root))()
		}),
		townSeam(findTown, townSeatNames),
		gatewayMissingSeatProviders,
	)
}
