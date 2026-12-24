package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gofrs/flock"

	"github.com/steveyegge/gastown/internal/atomicfile"
	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/imagevalues"
	"github.com/steveyegge/gastown/internal/jobledger"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/polecatimage"
	"github.com/steveyegge/gastown/internal/promote"
	"github.com/steveyegge/gastown/internal/sweeprunner"
	"github.com/steveyegge/gastown/internal/tiersweep"
	"github.com/steveyegge/gastown/internal/util"
)

// The tier_sweep job runs origin/main's shell tests through the Go runner
// (internal/shelltier) and its integration and race tiers through the Go
// command (cmd/tier-sweep), on an interval: the tiers `make gate` does not run,
// which landings gate only for the submissions that can move them
// (gt-vsct7.5). It replaces the overseer's
// hourly :37 cron, so it is silent while green and costs nothing while main is
// unchanged.
//
// A cycle checks origin/main out detached in one fixed private worktree outside
// the town root (landingWorkRoot), runs the shell tier every time and the
// integration and race tiers after it. It runs no `make gate`:
// every landing already gates the merged tree (gt-vsct7.8).
//
// The integration stage takes the container-gate slot and starts as soon as the
// shell stage ends: the sweep runs on its own Docker engine, so no CI gate
// shares one with it (gt-qpeei.8).
//
// Three things it deliberately does not do. It does not revert a red main: a
// sweep RED files a bead, and the landing worker's red-main owner decides the
// revert. It does not write `red-main` beads: that label's close-on-green is
// the post-land runner's, so a sweep bead under it would be closed by an
// unrelated green landing. It does not hold a gate-class slot: the sweep's own
// role is <rig>/tier-sweep, and the command's inner `gt slot run` calls inherit
// that role and ride the one hold reentrantly instead of taking a slot each.

const (
	// defaultTierSweepInterval is how long one cycle holds this job off.
	defaultTierSweepInterval = time.Hour

	// tierSweepShellBudget bounds the shell stage, and
	// tierSweepIntegrationBudget the integration stage (integration and race in
	// one run). They are compiled in named constants: a stage that outlives its
	// budget is RED with reason timeout, never GREEN.
	tierSweepShellBudget       = 20 * time.Minute
	tierSweepIntegrationBudget = 90 * time.Minute

	// tierSweepRunBudget bounds one whole cycle: both stages, the container-gate
	// slot wait included.
	tierSweepRunBudget = 2 * time.Hour

	// tierSweepStuckAfter is how long a cycle may run before the trigger calls
	// it stuck and names its step: twice the sum of the stage budgets, so a
	// cycle still inside its own bounds is never named (gt-gg9hv.37).
	tierSweepStuckAfter = 2 * (tierSweepShellBudget + tierSweepIntegrationBudget)

	// tierSweepStuckLogGap is how often the stuck line repeats while the cycle
	// stays stuck. An hour is enough for a reader to find it, and it keeps the
	// heartbeat's every-tick check from filling the log.
	tierSweepStuckLogGap = time.Hour

	// tierSweepStuckKey is the attention item's key for a cycle past its bound:
	// one item standing while the guard holds, cleared when the cycle ends.
	tierSweepStuckKey = "tier_sweep.stuck"

	// tierSweepLogTailLines is how much of a stage's output the daemon log
	// keeps. The whole log is written to the state file's log path.
	tierSweepLogTailLines = 20

	// tierSweepTierCommand runs the integration and race tiers, taking the tier
	// names as arguments. Its summary, progress and unknown-tier lines are the
	// text the parsers below read. The command is resolved in the checked-out
	// tree, so a sweep runs the Go source main has.
	tierSweepTierCommand = "go run ./cmd/tier-sweep"

	// tierSweepShellRunner is the shell stage's command in place of the tier
	// script: the Go runner that runs every shell test in the manifest
	// (gt-u560q.4). It takes no per-script filter, so the sweep bead names it
	// whatever unit is red.
	tierSweepShellRunner = "go run ./internal/shelltier/cmd/shelltier --all"

	// tierSweepShellScriptBudget is the --budget passed to the shell runner: the
	// per-script limit, 10m. The whole stage is bounded by tierSweepShellBudget.
	tierSweepShellScriptBudget = "10m"

	// tierSweepShellCommand is the Go shell stage's full command. A red shell
	// unit's sweep bead names the command that ran for its rig (Command on the
	// tier result), which is this one in a tree that ships the Go runner.
	tierSweepShellCommand = tierSweepShellRunner + " --budget " + tierSweepShellScriptBudget

	// The Go commands run only in a tree that ships their directories: the shell
	// stage's own runner at tierSweepShellDir, the tier sweep at tierSweepTierDir.
	// The shell stage runs cmd/tier-sweep where the tree ships it without the
	// runner, and the rig's script where it ships neither (resolveIn, gt-j0wki).
	tierSweepShellDir = "internal/shelltier/cmd/shelltier"
	tierSweepTierDir  = "cmd/tier-sweep"

	// tierSweepScriptPath is the rig's own tier script. A checked-out tree that
	// ships no Go command runs it with the tiers as arguments (resolveIn).
	tierSweepScriptPath = "scripts/tier-sweep.sh"

	// tierSweepNoCommandReason is the RED reason of a stage whose tree ships
	// neither the Go command nor the script. Nothing ran, so nothing is green.
	tierSweepNoCommandReason = "no tier-sweep command in this tree"

	// tierSweepRedLabel marks a bead the sweep filed for one failing unit. It
	// is deliberately not landworker.LabelRedMain: the post-land runner's
	// close-on-green would close a sweep bead on an unrelated landing.
	tierSweepRedLabel = "tier-sweep-red"

	// tierSweepFlakeLabel marks a sweep bead whose tier flaked (gt-72kqkn).
	tierSweepFlakeLabel = "tier-sweep-flake"

	// tierSweepLedgerJob is the job name a cycle's run carries in the town's job
	// ledger, which the job list and the overdue rule read.
	tierSweepLedgerJob = "tier_sweep"

	// tierSweepOutcomeOK is the outcome every recorded cycle carries. A RED sweep
	// is a result, not a failed job, so it is recorded ok too.
	tierSweepOutcomeOK = "ok"

	// tierSweepStatDurationMS is the ledger stat holding a cycle's duration.
	tierSweepStatDurationMS = "duration_ms"

	// tierSweepCacheTrimLedgerJob is the job name a run's cache trim figures carry (gt-oh2ywo).
	tierSweepCacheTrimLedgerJob = "sweep_cache_trim"

	// tierSweepRetryMinGap is the least time between a red cycle and the early
	// re-run its closed fix beads allow, so a sweep that stays red on every new
	// landing cannot loop faster than this.
	tierSweepRetryMinGap = 10 * time.Minute

	// tierSweepImagesRetryGap is the least time between a cycle whose images
	// stage failed and the re-run that retries it. The images build is
	// remote: a failure is often a runner or network fault that clears on its
	// own, so the sweep retries it well before the hourly interval instead of
	// letting the green tip wait an hour (gt-bfvhqt).
	tierSweepImagesRetryGap = 15 * time.Minute

	// tierSweepImagesRetryMax caps the images retries recorded for one green
	// sha. A failure that survives this many re-runs is not the transient kind
	// the early retry is for, so the sweep waits for the interval and the
	// attention item instead of looping (gt-bfvhqt).
	tierSweepImagesRetryMax = 3

	// defaultTierSweepStaleAfter is how old the last sweep may be before a
	// pending upgrade restart stops deferring the next one (gt-zvqn8). Every
	// landing that changes the binary leaves a restart pending, so during a run
	// of landings the flag is set almost continuously and an unbounded deferral
	// starves the only gate over the integration and race tiers. Ninety minutes
	// is an hour and a half: a sweep that missed its own hour has missed half of
	// the next one too.
	defaultTierSweepStaleAfter = 90 * time.Minute

	// tierSweepNoName stands in for the failing unit when a RED summary named
	// none.
	tierSweepNoName = "(no failing unit named)"

	// tierSweepRunnerNoResult is the RED reason a tier takes when the runner
	// wrote no result the daemon could read: a launch that failed, a stage
	// budget that passed with no file, or a file it cannot read. It is never
	// GREEN: a run whose result never arrived judged nothing (gt-z4ppb).
	tierSweepRunnerNoResult = "runner: no result"

	// tierSweepRunnerPollInterval is how long the daemon waits between reads of
	// a running run's result.json. The file appears by rename when the run
	// ends, so the read is cheap and the interval only bounds the latency of a
	// finished run showing up.
	tierSweepRunnerPollInterval = 5 * time.Second

	// tierSweepRunnerTeardownBudget bounds the steps that remove a run's
	// containers, network and volume once its result is read. A teardown that
	// outlives it leaves objects behind, which the next sweep's names do not
	// collide with (the run id is in every name) but the operator has to
	// remove by hand; it never fails the stage, whose verdict is already in.
	tierSweepRunnerTeardownBudget = 5 * time.Minute

	// tierSweepRunnerImageBudget bounds putting the runner image where the run
	// can reach it: the look in the sweep engine, the wait for another sweep's
	// load to finish, and the save|load of the image when it is missing. An
	// image that cannot be confirmed or loaded within it is RED, never a run
	// against an image nobody confirmed (gt-c3sue).
	tierSweepRunnerImageBudget = 10 * time.Minute

	// tierSweepPreflightDeclineInterval is how often the capacity preflight's
	// decline line is logged while the reason stands. A deferred cycle retries
	// on the next heartbeat, so the figures would otherwise be one line a
	// minute for as long as the node is short (gt-gg9hv.38).
	tierSweepPreflightDeclineInterval = time.Hour

	// tierSweepPolecatImage is the repository make polecat-image tags
	// (POLE_IMAGE), so a run naming anything else starts an image no build on
	// this town wrote. TestTierSweepRunnerImageMatchesMakefile holds it to the
	// Makefile's default (gt-c3sue).
	tierSweepPolecatImage = "gastown-polecat"

	// tierSweepFullCommitLen is the length of a full git commit hash. A
	// revision that long is the module's vcs.revision, which a build outside
	// make records, and make never tags an image with it (gt-c3sue).
	tierSweepFullCommitLen = 40
)

// The tier verdicts, the words the script's summary line uses.
const (
	tierSweepGreen = "GREEN"
	tierSweepRed   = "RED"
)

// tierSweepStarvedAlertAfter is how many cycles in a row may starve the same
// tier before its verdict is stale enough to raise an attention item: a tier
// an earlier stage always cuts off never runs, so a regression in it would
// otherwise stay hidden (gt-r2e0h).
const tierSweepStarvedAlertAfter = 3

// tierSweepState is one rig's sweep record, .runtime/tier-sweep/<rig>.json.
// gt report --hour reads the same file (internal/cmd/report.go).
//
// Three writers own it, tierSweepStampOwed, tierSweepRigCycle and
// tierSweepStampConfirmed, and all run on the one tier_sweep goroutine
// triggerTierSweep single-flights with tierSweepRunning: the record's
// read-modify-writes never interleave, and a fourth writer needs that guard or
// a lock of its own (gt-o3hb4, gt-upeqb5).
type tierSweepState struct {
	LastRun time.Time `json:"last_run"`
	// LastSHA is the tip the last cycle saw: every tier that cycle ran was
	// judged there.
	LastSHA string `json:"last_sha"`
	// Partial is true while the last cycle stopped before running every stage
	// it planned. Tiers then holds the tiers that cycle judged at LastSHA plus
	// the verdicts carried forward for the tiers it never reached, and the tip
	// owes the rest of itself to the next one (gt-icmdq).
	Partial bool `json:"partial,omitempty"`
	// EarlyRun is true while an early re-run wrote the record rather than the
	// hourly town-wide cycle. An early re-run runs inside the interval, so its
	// record is no evidence about a town-wide cycle that deferred, and the
	// cadence run reading it re-derives the tip instead of taking it for a
	// deferred cycle's (gt-1911b).
	EarlyRun bool `json:"early_run,omitempty"`
	// LastGreenSHA is the tip of the last cycle that covered every tier the
	// rig's script offers of the ones the sweep is scheduled to cover, and was
	// green throughout. It is the skip key: while origin/main equals it there
	// is nothing new to sweep.
	LastGreenSHA string `json:"last_green_sha"`
	// LastGreenAt is when the cycle that set LastGreenSHA finished, so a reader
	// can date the green tip. It moves exactly when LastGreenSHA does, and a
	// record written before the field existed reads as the zero time (gt-igrpge).
	LastGreenAt time.Time `json:"last_green_at,omitempty"`
	// LastGreenConfirmedAt is when a cycle last found origin/main still at
	// LastGreenSHA and skipped: the time the green tip was last re-confirmed
	// without a sweep. LastGreenAt dates the cycle that proved the tip and never
	// moves while main idles, so this field carries the age of the evidence
	// where LastGreenAt carries the age of the proof; a record written before
	// the field existed reads as the zero time (gt-upeqb5).
	LastGreenConfirmedAt time.Time `json:"last_green_confirmed_at,omitzero"`
	// RedCycles counts the consecutive finished cycles that came back with a
	// RED tier: a fully green cycle resets it, and a cycle that judged no RED
	// tier leaves it (gt-9duu8b).
	RedCycles int `json:"red_cycles,omitempty"`
	// ImagesRetries counts the re-runs an images failure at ImagesRetrySHA has
	// already cost. The pair belongs together: the count is read only while
	// ImagesRetrySHA equals LastGreenSHA, and every cycle rewrites the pair
	// (tierSweepImagesRetryRecorded), so a green sweep that moves the tip and a
	// green tip whose images are published both clear it. A tip whose images
	// answer the pair check does not hold keeps the count, so a daemon restart
	// reads back what the loop has already spent instead of lifting the cap
	// (gt-opkfch).
	ImagesRetries int `json:"images_retries,omitempty"`
	// ImagesRetrySHA is the green tip the ImagesRetries count belongs to. An
	// empty value, or one naming another tip, reads as zero retries.
	ImagesRetrySHA string `json:"images_retry_sha,omitempty"`
	// Tiers is the last verdict per tier, each carrying the tip it was taken
	// at.
	Tiers map[string]tierSweepTierResult `json:"tiers"`
	// OwedSince is when this rig was first seen owing a sweep. The zero time
	// means it is caught up, which is why the field carries no omitempty: a
	// zero time.Time is written out whatever its tag says (gt-icmdq).
	OwedSince time.Time `json:"owed_since"`
	// Starved counts the consecutive cycles that stopped before reaching each
	// tier the schedule names: a cut-off stage starves every tier of its own
	// that never began. A cycle that judges the tier drops it from the map,
	// which is what resets the count. collectTierSweepStarved raises an
	// attention item at tierSweepStarvedAlertAfter, so a tier an earlier stage
	// always keeps from running is not silently stale (gt-r2e0h).
	Starved map[string]int `json:"starved_cycles,omitempty"`
}

// tierSweepTierResult is one tier's last verdict.
type tierSweepTierResult struct {
	Verdict     string   `json:"verdict"`
	Passed      int      `json:"passed"`
	Failed      int      `json:"failed"`
	FailedNames []string `json:"failed_names"`
	// Log is the file the stage's whole output was written to.
	Log string `json:"log,omitempty"`
	// LogDir is the directory the rig's script wrote each unit's own log into,
	// from the summary line's "(logs <dir>)" group. The stage log holds only
	// what the script echoed, so a slowcheck finding is reachable only here
	// (gt-j6vlz). Omitted when the sweep that wrote the record reported none,
	// which is also how a record written before the field existed reads.
	LogDir string `json:"log_dir,omitempty"`
	// Command is the command the stage ran for this tier in the rig's checked-out
	// tree: the Go command, or the rig's own script. The sweep bead's check
	// command names it. Empty when no command ran (gt-j0wki).
	Command string `json:"command,omitempty"`
	// SlotWaitSeconds is how long the tier's stage waited for the
	// container-gate slot before holding it, in whole seconds. The stage's run
	// time is separate from it, so a slow tier that was mostly a queue reads
	// as such. Set for the tiers of a stage that held the slot, and omitted
	// when there was no wait (gt-sy14g).
	SlotWaitSeconds int `json:"slot_wait_seconds,omitempty"`
	// SHA is the tip this verdict was taken at: the cycle's own tip for a tier
	// that cycle ran, an earlier one for a tier a later Partial cycle carried
	// forward (gt-euxf1). It, not the record's LastSHA, is what a verdict's
	// failing names belong to.
	SHA string `json:"sha,omitempty"`
	// Cause names the step that stopped a no-result stage, from its output (gt-jie24r).
	Cause string `json:"cause,omitempty"`
	// Empty marks a GREEN verdict that passed, failed and skipped nothing (gt-i61h4b).
	Empty bool `json:"empty,omitempty"`
}

func tierSweepStatePath(townRoot, rig string) string {
	return filepath.Join(constants.TownRuntimePath(townRoot), "tier-sweep", rig+".json")
}

// readTierSweepState reads one rig's record. A rig with no record is an empty
// state, not an error: nothing has swept it yet.
func readTierSweepState(townRoot, rig string) (tierSweepState, error) {
	var st tierSweepState
	data, err := os.ReadFile(tierSweepStatePath(townRoot, rig))
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return tierSweepState{}, err
	}
	if err := json.Unmarshal(data, &st); err != nil {
		return tierSweepState{}, fmt.Errorf("parse %s: %w", tierSweepStatePath(townRoot, rig), err)
	}
	return st, nil
}

func writeTierSweepState(townRoot, rig string, st tierSweepState) error {
	return atomicfile.EnsureDirAndWriteJSON(tierSweepStatePath(townRoot, rig), st)
}

func tierSweepConfig(config *DaemonPatrolConfig) *TierSweepConfig {
	if config == nil || config.Patrols == nil {
		return nil
	}
	return config.Patrols.TierSweep
}

func tierSweepInterval(config *DaemonPatrolConfig) time.Duration {
	if c := tierSweepConfig(config); c != nil && c.IntervalStr != "" {
		if d, err := time.ParseDuration(c.IntervalStr); err == nil && d > 0 {
			return d
		}
	}
	return defaultTierSweepInterval
}

// tierSweepReuseFinishedResult reads the patrol's reuse_finished_result key.
// True lets a finished run's result answer a later cycle on a tip the record
// already judged, which is the old adoption of any finished result; false, the
// default, runs a fresh sweep on an unchanged red tip so a red hold re-sweeps
// instead of stopping (gt-6prkmp). A nil config, or one with no tier_sweep
// block, reads false: no setting was made.
func tierSweepReuseFinishedResult(config *DaemonPatrolConfig) bool {
	if c := tierSweepConfig(config); c != nil {
		return c.ReuseFinishedResult
	}
	return false
}

// tierSweepFreshAfterFor picks the time a finished result must be newer than
// for a cycle at sha to adopt it, from the rig's record. reuse false asks a
// fresh sweep, and only a record that judged this very tip in full and
// finished gives one: LastRun when sha is non-empty, equals state.LastSHA and
// the record is not Partial. Every other case is the zero time, which adopts
// any finished result. A partial record gives zero on purpose: its tiers hold
// verdicts at this tip and earlier ones carried forward, so a retry of the
// deferred cycle still adopts the stages that finished (gt-ntnk8b).
func tierSweepFreshAfterFor(state tierSweepState, sha string, reuse bool) time.Time {
	if reuse || sha == "" || state.Partial || state.LastSHA != sha || state.LastRun.IsZero() {
		return time.Time{}
	}
	return state.LastRun
}

// tierSweepRigs is the rigs a cycle sweeps: the configured ones, else
// ["gastown"] (the one rig the overseer's cron swept), within the known rigs.
func tierSweepRigs(config *DaemonPatrolConfig, known []string) []string {
	want := []string{"gastown"}
	if c := tierSweepConfig(config); c != nil && len(c.Rigs) > 0 {
		want = c.Rigs
	}
	var out []string
	for _, r := range known {
		for _, w := range want {
			if r == w {
				out = append(out, r)
				break
			}
		}
	}
	return out
}

// tierSweepStaleAfter is how old the last sweep may be before a pending upgrade
// restart stops deferring the next one, defaulting to 90m and reading a value
// that does not parse, or is not positive, as unset.
func tierSweepStaleAfter(config *DaemonPatrolConfig) time.Duration {
	if c := tierSweepConfig(config); c != nil && c.RestartStaleAfterStr != "" {
		if d, err := time.ParseDuration(c.RestartStaleAfterStr); err == nil && d > 0 {
			return d
		}
	}
	return defaultTierSweepStaleAfter
}

// tierSweepCoversRig reports whether the tier sweep this daemon runs sweeps
// rig, which is what makes the sweep, not the post-land verdict, the owner of
// the rig's GitHub promotion (gt-fn9e6.38). The patrol being off counts as no
// sweep: a disabled sweep that still held the promotion would leave the rig
// promoting nowhere.
func (d *Daemon) tierSweepCoversRig(rig string) bool {
	return tierSweepCovers(d.patrol(), d.disabledPatrols, d.getKnownRigs(), rig)
}

// tierSweepCovers is the one predicate for "the sweep owns this rig": the
// patrol is on under the town's disabled list, and rig is one the sweep runs.
// A caller outside the daemon (TierSweepCoverageFor, and through it gt promote)
// shares it rather than restating the rule, so the coverage a promotion is
// guarded by cannot drift from the sweep that performs it (gt-qk0pi).
func tierSweepCovers(cfg *DaemonPatrolConfig, disabled map[string]bool, known []string, rig string) bool {
	if disabled["tier_sweep"] || !IsPatrolEnabled(cfg, "tier_sweep") {
		return false
	}
	for _, r := range tierSweepRigs(cfg, known) {
		if r == rig {
			return true
		}
	}
	return false
}

// TierSweepCoverage is what the town's tier sweep owns for one rig, as a
// caller outside the daemon reads it before publishing that rig's commit.
type TierSweepCoverage struct {
	// Covered is true when the town's tier_sweep patrol runs for the rig.
	Covered bool
	// LastGreenSHA is the rig's last fully green sweep, empty until one has
	// run: while the sweep owns the rig, no other commit is promotable
	// (gt-qk0pi).
	LastGreenSHA string
}

// TierSweepCoverageFor reads what the tier sweep configured for townRoot owns
// for rig: coverage from the patrol config and the town's disabled patrols,
// and the last green commit from the rig's record under .runtime/tier-sweep.
// An unparseable patrol config is an error rather than "not covered": the
// caller refuses to publish on this read, so it must not read a broken config
// as a town that promotes freely.
func TierSweepCoverageFor(townRoot, rig string) (TierSweepCoverage, error) {
	cfg, err := ReadPatrolConfig(townRoot)
	if err != nil {
		return TierSweepCoverage{}, fmt.Errorf("reading the daemon patrol config: %w", err)
	}
	if !tierSweepCovers(cfg, loadDisabledPatrolsFromTownSettings(townRoot), knownRigNames(townRoot), rig) {
		return TierSweepCoverage{}, nil
	}
	st, err := readTierSweepState(townRoot, rig)
	if err != nil {
		return TierSweepCoverage{}, err
	}
	return TierSweepCoverage{Covered: true, LastGreenSHA: st.LastGreenSHA}, nil
}

// knownRigNames is the town's rig list, the set tierSweepRigs intersects its
// configured rigs with. A list that cannot be read is empty, which is what the
// daemon's own read gives it: the sweep then covers no rig.
func knownRigNames(townRoot string) []string {
	parsed, err := config.LoadRigsConfig(constants.MayorRigsPath(townRoot))
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(parsed.Rigs))
	for name := range parsed.Rigs {
		names = append(names, name)
	}
	return names
}

// tierSweepPromoterFor resolves rig's promotion owner: a test's seam when it
// set one, else the daemon's own builder over the rig's repository and forgejo
// block. Nil means the daemon does not promote the rig: it names no
// promote_target, or its promote_via leaves GitHub main to gt promote
// (gt-182zb).
func (d *Daemon) tierSweepPromoterFor(rigName, repo string) *promote.Promoter {
	build := d.tierSweepSeams.promote
	if build == nil {
		build = d.tierSweepPromoter
	}
	return build(rigName, repo)
}

// tierSweepPromote advances rig's GitHub main to sha, the fully green sweep's
// commit, through the same promotion owner the post-land verdict uses: one
// push path, one lock, one record (gt-fn9e6.38). A rig with no promote_target,
// or one whose promote_via leaves promotion to gt promote (gt-182zb), has no
// promoter and nothing happens; a failure is recorded in the rig's main state,
// exactly as it is for a green post-land verdict.
func (d *Daemon) tierSweepPromote(rigName, repo, sha string) {
	if p := d.tierSweepPromoterFor(rigName, repo); p != nil {
		d.tierSweepPromoteWith(rigName, p, sha)
	}
}

// tierSweepRetryOwedPromotion retries the promotion a green sweep owed, from
// the cycle that skipped on unchanged main. Such a cycle runs no tier at all,
// so a promotion that failed when the sweep first went green - an unreachable
// target, a rejected push, a lock another promoter held - or that the rig only
// gained afterwards would wait for main to move, indefinitely on a quiet rig.
// The rig's own record names the commit the target holds, so this promotes
// exactly when it trails the sweep's LastGreenSHA; a rig that does not promote
// and a record already at the green commit both do nothing (gt-fn9e6.52).
func (d *Daemon) tierSweepRetryOwedPromotion(rigName, repo, sha string) {
	if sha == "" {
		// No green commit is recorded, so no promotion can be owed. The skip
		// guard already refuses an empty LastGreenSHA; this keeps the retry
		// safe on its own terms.
		return
	}
	state := fileMainState{path: RedMainStatePath(d.config.TownRoot, rigName)}
	st, err := state.Load()
	if err != nil {
		d.logger.Printf("tier_sweep: %s: reading the main state: %v", rigName, err)
		return
	}
	if st.State.LastPromoted == sha {
		return
	}
	p := d.tierSweepPromoterFor(rigName, repo)
	if p == nil {
		return
	}
	d.logger.Printf("tier_sweep: %s: promotion of %s is still owed; retrying it from the unchanged-main skip", rigName, shortSHA(sha))
	d.tierSweepPromoteWith(rigName, p, sha)
}

// tierSweepPromoteWith runs one promotion over an already-resolved promoter
// and records its outcome in the rig's main state. A failure stays recorded,
// exactly as a green post-land verdict's does.
func (d *Daemon) tierSweepPromoteWith(rigName string, p *promote.Promoter, sha string) {
	state := fileMainState{path: RedMainStatePath(d.config.TownRoot, rigName)}
	st, err := state.Load()
	if err != nil {
		d.logger.Printf("tier_sweep: %s: reading the main state: %v", rigName, err)
		return
	}
	promoted := p.Promote(st.State, sha)
	// The push above runs for seconds against the network, and the landing
	// worker writes its verdict into this same record meanwhile: re-read and
	// carry over only the promotion State, so the verdict that landed during
	// the push is kept rather than overwritten with the copy from before it
	// (gt-8iq4h).
	if st, err = state.Load(); err != nil {
		d.logger.Printf("tier_sweep: %s: re-reading the main state: %v", rigName, err)
		return
	}
	st.State = promoted
	if err := state.Save(st); err != nil {
		d.logger.Printf("tier_sweep: %s: saving the promotion state: %v", rigName, err)
	}
}

// tierSweepStage is one script invocation of a cycle: the tiers the script is
// asked for, its budget, and whether it needs the container-gate slot.
type tierSweepStage struct {
	// tiers are the script's argv tiers, e.g. ["shell"] or
	// ["integration", "race"]. The run's verdicts are keyed by these.
	tiers  []string
	budget time.Duration
	// rig names the rig the stage sweeps; its timings and resume files live in
	// the rig's directory under the town's runtime path.
	rig string
	// tested is the commit the cycle checked out for this stage. A Go-command
	// stage hands it to the sweep as TIER_SWEEP_TESTED, the commit its resume
	// record must name; the cycle sets it before the stage runs.
	tested string
	// runner, when set, is the command the stage runs in place of the tier
	// script: the shell stage's Go runner.
	runner string
	// goDir is the directory the stage's Go command needs in the checked-out
	// tree. The Go command runs only where it exists (resolveIn).
	goDir string
	// script is true when resolveIn found the Go command missing and the tree
	// ships scripts/tier-sweep.sh: the stage runs that script with its tiers.
	script bool
	// slot is true when the stage starts containers and so must run under the
	// town's container-gate slot.
	slot bool
	// shell is true for the shell stage. It starts no container, so it leaves
	// the host only when the runner block's Shell asks for it.
	shell bool
	// role is the slot role the stage holds, once, for every tier it runs.
	role string
	// step names the gate step: "test" for a slot stage, because
	// land.WithSlot holds the slot around that name and no other.
	step string
	// freshAfter is the time a finished result must be newer than to be
	// adopted. Zero means any finished result may be adopted; a result
	// finished at or before it is stale (tierSweepResultStale).
	freshAfter time.Time
}

// command is the shell command the stage runs in the checked-out tree.
func (s tierSweepStage) command() string {
	if s.runner != "" {
		return s.runner
	}
	if s.script {
		return "bash " + tierSweepScriptPath + " " + strings.Join(s.tiers, " ")
	}
	return tierSweepTierCommand + " " + strings.Join(s.tiers, " ")
}

// resolveIn picks the command the stage runs in a checked-out tree. has reports
// whether the tree ships a path, and an error when it cannot tell. The stage's
// own Go command runs where its directory is: the shell stage's runner at
// tierSweepShellDir, the tier sweep at tierSweepTierDir. A tree without it runs
// cmd/tier-sweep where it ships that, its runner cleared so the host command is
// "go run ./cmd/tier-sweep" with the stage's own tiers; failing that, it runs
// the rig's script with the same tiers. A tree with none of the three has no
// command (runnable is false), and the stage is RED, never skipped or GREEN. A
// check that errors returns that error, so a tree that cannot be read is not
// taken for one without the command. The returned stage is what the cycle runs
// and reads: a stage that falls back to cmd/tier-sweep or the script has its
// runner field cleared, so its host command is the tier sweep or the script and
// its output is read as that command's. The script flag does not keep the stage
// on the host: a slot stage still leaves it for the configured sweep runner,
// which runs the same script in the container (gt-rhwx1).
func (s tierSweepStage) resolveIn(has func(rel string) (bool, error)) (st tierSweepStage, runnable bool, err error) {
	goOK, err := has(s.goDir)
	if err != nil {
		return s, false, err
	}
	if goOK {
		return s, true, nil
	}
	tierOK, err := has(tierSweepTierDir)
	if err != nil {
		return s, false, err
	}
	if tierOK {
		s.runner = ""
		return s, true, nil
	}
	scriptOK, err := has(tierSweepScriptPath)
	if err != nil {
		return s, false, err
	}
	if scriptOK {
		s.runner, s.script = "", true
		return s, true, nil
	}
	return s, false, nil
}

// tierSweepStageResult is what one stage run produced.
type tierSweepStageResult struct {
	// output is the stage's combined stdout and stderr.
	output string
	// exitCode is the stage command's exit code; -1 when it never ran.
	exitCode int
	// timedOut is true when the stage's own budget killed it.
	timedOut bool
	// ran is false when the stage never started (the slot wait failed, or the
	// gate could not run it): nothing was learned about the tree.
	ran bool
	// err is why a stage that did not run never started.
	err error
	// reason, when set, is the RED reason a tier with no verdict line takes in
	// place of the exit-code reason: a tree with no command to run.
	reason string
	// slotWait is how long the stage's step waited for the container-gate slot
	// before holding it, from the step's SlotWait. Elapsed begins after the
	// hold, so a stage that sat out a queue reads as its own work alone
	// (gt-sy14g).
	slotWait time.Duration
	// timingNote is the start lag, tests and tail split of a runner stage's wall
	// time (tierSweepRunnerTimingNote). It is empty for a host stage, and also
	// when the result's stamps give no split, so the line may carry no split at
	// all (gt-qc72jj).
	timingNote string
	// cacheNote is the over-cap figure the run's cache trim record names, or
	// that the record could not be read (tierSweepCacheNote); empty for a host
	// stage, and for a runner whose output directory has no record yet.
	cacheNote string
	// workStart is the runner result's own start, when its tests began; zero for
	// a host stage and for a result that names none.
	workStart time.Time
}

// tierSweepSeams replace the sweep's outside effects in tests; the zero value
// is production. Each is resolved at use, so a test replaces only the one it
// needs.
type tierSweepSeams struct {
	// mainSHA fetches and reads origin/main in the rig repository.
	mainSHA func(ctx context.Context, repo string) (string, error)
	// localMainSHA reads origin/main from the rig repository as of its last
	// fetch, without fetching: the restart deferral asks it on every heartbeat.
	localMainSHA func(repo string) (string, error)
	// worktree checks sha out detached at dir, returning a cleanup.
	worktree func(ctx context.Context, repo, dir, sha string) (func(), error)
	// run executes one stage in dir.
	run func(ctx context.Context, dir string, st tierSweepStage) tierSweepStageResult
	// launch starts the rendered run of one off-host stage and returns its
	// teardown. The daemon then polls the Spec's output directory for the
	// result, so a test fakes the launch by writing one there. Nil resolves to
	// the daemon's own launcher over the configured backend.
	launch func(ctx context.Context, st tierSweepStage, spec sweeprunner.Spec) tierSweepLaunch
	// mirrorFS is the filesystem the sweep mirror's updating marker and its
	// rebuild use. Nil is the real one.
	mirrorFS *tierSweepMirrorFS
	// pollInterval is how long a launched run's status and result are read
	// between looks. Zero is tierSweepRunnerPollInterval; a test sets it short
	// so a retried read does not wait out real seconds.
	pollInterval time.Duration
	// budgetTimer starts the budget a launched run's wait for its result runs on:
	// its channel receives when the budget passes, and stop ends it. Nil is a
	// time.NewTimer of the wait. A test returns a channel already ready, so a run
	// with no result at its first look is judged RED, or one that never receives,
	// so only the cycle's cancel or a result ends the wait.
	budgetTimer func(wait time.Duration) (budget <-chan time.Time, stop func())
	// imageBudget bounds confirming the runner image in the sweep engine and
	// loading it there. Zero is tierSweepRunnerImageBudget; a test sets it short
	// so a held load lock's wait ends without sitting out the real budget.
	imageBudget time.Duration
	// registry is the client the sweep asks the runner image registry with: a
	// HEAD of the tag's manifest. Nil is the daemon's default client; a test
	// sets one whose transport answers without a listener (gt-gg9hv.26).
	registry *http.Client
	// treeHas reports whether the checked-out tree at dir ships rel, a file or a
	// directory, and an error when the tree cannot be read. Each stage's command
	// is picked from it before the stage runs.
	treeHas func(dir, rel string) (bool, error)
	// beads opens the rig's writable bead store.
	beads func(rig string) tierSweepBeadStore
	// promote builds the rig's GitHub promotion owner, or nil when the rig
	// does not promote. Nil resolves to the daemon's own builder over the
	// rig's repository and forgejo block.
	promote func(rig, repo string) *promote.Promoter
	// makeDir creates a rig's timings and resume directory. Nil resolves to
	// os.MkdirAll at 0700.
	makeDir func(dir string) error
	// runnerImageFile is the file the runner image is read from when it holds a
	// digest reference (see tierSweepRunnerImageFile). Empty is
	// tierSweepPolecatImageFile, the path the pod's Deployment projects.
	runnerImageFile string
	// readImageFile reads the runner image file. Nil is os.ReadFile; a test sets
	// one that holds a digest at the default path, so the default is exercised
	// without a file under /run.
	readImageFile func(path string) ([]byte, error)
	// imagesAnswer reports what the sweep knows about the images run for rig's
	// green commit sha. Nil is the pair check's answer; a test sets one to steer
	// it. A commit the answer's source holds nothing for is
	// tierSweepImagesUnanswered, never a success (gt-ogt6jh, gt-opkfch).
	imagesAnswer func(rig, sha string) tierSweepImagesAnswer
	// writeState writes one rig's sweep record. Nil is writeTierSweepState; a
	// test replaces it to drive a failed write, which the real filesystem will
	// not produce on demand (gt-upeqb5).
	writeState func(townRoot, rig string, st tierSweepState) error
	// readState reads one rig's sweep record. Nil is readTierSweepState; a test
	// replaces it to answer the confirmation with a record another writer
	// changed after the cycle's read (gt-upeqb5).
	readState func(townRoot, rig string) (tierSweepState, error)
	// resetRunDir empties a run's output directory and recreates it, so a stale
	// finished result is replaced. Nil is tierSweepResetRunDir over os.RemoveAll
	// and os.MkdirAll.
	resetRunDir func(dir string) error
	// keepRunDir moves a RED run aside before its reset; nil is os.Rename (gt-frv9qc).
	keepRunDir func(from, to string) error
}

// tierSweepImagesAnswer is what the sweep knows about the images run for a
// green commit: the run failed, the run succeeded and its pair is published, or
// the pair check holds no answer for the commit.
type tierSweepImagesAnswer int

const (
	// tierSweepImagesUnanswered is a commit the pair check holds no answer for:
	// it has not read the commit's pair, or its read did not reach it. It is not
	// a success: the sweep cannot tell a failed build from one it never saw, so a
	// record the answer would clear keeps what it has (gt-opkfch).
	tierSweepImagesUnanswered tierSweepImagesAnswer = iota
	// tierSweepImagesFailed is a commit whose newest images run ended failed or
	// canceled.
	tierSweepImagesFailed
	// tierSweepImagesPublished is a commit whose daemon and polecat images are
	// in the registry at its stamp: its images run succeeded.
	tierSweepImagesPublished
)

// tierSweepImagesAnswerFor answers what the sweep knows about the images run for
// rig's green commit sha: the seam when a test set one, the pair check otherwise.
func (d *Daemon) tierSweepImagesAnswerFor(rig, sha string) tierSweepImagesAnswer {
	if f := d.tierSweepSeams.imagesAnswer; f != nil {
		return f(rig, sha)
	}
	failed, published := d.pairReady.imagesAnswerFor(rig, sha)
	switch {
	case failed:
		return tierSweepImagesFailed
	case published:
		return tierSweepImagesPublished
	}
	return tierSweepImagesUnanswered
}

// tierSweepImagesFailedFor answers whether the images build for rig's green
// commit sha is known to have failed. An answer the sweep does not hold is not
// failed, so it lists no retry (gt-ogt6jh).
func (d *Daemon) tierSweepImagesFailedFor(rig, sha string) bool {
	return d.tierSweepImagesAnswerFor(rig, sha) == tierSweepImagesFailed
}

// tierSweepPolecatImageFile is where a daemon pod finds the polecat image its
// Deployment names: the file the pod template projects from the
// gastown.dev/polecat-image annotation (deploy/k8s/daemon, gt-ldqqvk). A daemon
// outside a pod finds no such file there.
const tierSweepPolecatImageFile = "/run/gt/image/polecat-image"

// tierSweepBeadStore is the bead store the sweep files and closes beads
// through. It declares ForceCloseWithReason, not CloseWithReason, because a
// sweep bead is the daemon's own red-unit record, closed past an open cause
// whether the tier went green or the run produced no result (gt-8km8uo).
type tierSweepBeadStore interface {
	Create(opts beads.CreateOptions) (*beads.Issue, error)
	AddComment(id, text string) error
	List(opts beads.ListOptions) ([]*beads.Issue, error)
	Update(id string, opts beads.UpdateOptions) error
	ForceCloseWithReason(reason string, ids ...string) error
}

// triggerTierSweep runs one tier_sweep cycle on its own goroutine when the job
// is due: a cycle runs the shell tier and then the integration suite, so
// inline it would stall the heartbeat.
func (d *Daemon) triggerTierSweep() {
	// A SIGTERM drain starts no new sweep: the daemon is stopping
	// (shutdown_drain.go).
	if d.draining.Load() {
		return
	}
	now := d.clk().Now()
	// The guard's state is checked before any reason can return: a cycle past
	// its bound holds every later trigger off, and that is the state a silent
	// trigger would hide (gt-gg9hv.37).
	d.logTierSweepStuck(now)
	if reason := d.patrolOffReason("tier_sweep"); reason != "" {
		d.logTierSweepNotStarting("inactive:"+reason, func() string {
			return "patrol inactive (" + reason + ")"
		})
		return
	}
	if !d.upgradeRestartDrains() {
		// No restart pending: the next one logs its skip again.
		d.tierSweepSkipLogged.Store(false)
		d.tierSweepStaleLogged.Store(false)
	}
	// A standby (the town ESTOP or a Waned Ring) starts no cycle and creates
	// no bead; a cycle already running finishes.
	reason := d.standbyReason(now)
	d.logStandby(&d.standbyTierSweep, "tier_sweep", reason)
	if reason != "" {
		d.logTierSweepNotStarting("standby:"+reason, func() string {
			return "standby (" + reason + ")"
		})
		return
	}
	interval := tierSweepInterval(d.patrol())
	dec := evaluatePatrolDue(d.config.TownRoot, "tier_sweep", d.tierSweepRun.last(), now, interval)
	// Inside the interval, a rig whose last cycle was red may still be due early
	// (gt-giai1). The state files pick the candidates; the bead store and
	// origin/main are read on the cycle's goroutine.
	var early []string
	if !dec.due {
		early = d.tierSweepEarlyCandidates(now)
		if len(early) == 0 {
			d.logTierSweepNotStarting("not-due", func() string {
				return "not due (" +
					tierSweepDueDetail(d.config.TownRoot, d.tierSweepRun.last(), interval, dec.note) +
					"); no early re-run candidate"
			})
			return
		}
	}
	if !d.tierSweepRunning.CompareAndSwap(false, true) {
		started := time.Unix(0, d.tierSweepStartedAt.Load())
		d.logTierSweepNotStarting("running:"+strconv.FormatInt(started.UnixNano(), 10), func() string {
			return fmt.Sprintf("a cycle is already running (started %s, %d minutes ago)",
				started.Format(time.RFC3339), int(now.Sub(started)/time.Minute))
		})
		return
	}
	// The reason this trigger was held is over: the next one logs fresh.
	d.logTierSweepNotStarting("", nil)
	// The hold the restart reads starts here, with the cycle, not with the
	// marker: a sweep that begins while the restart has already waited out
	// tierSweepRestartCap gets that much of its own (gt-zvqn8).
	d.tierSweepStartedAt.Store(now.UnixNano())
	d.setTierSweepStep("start")
	if dec.warn != "" {
		d.logger.Printf("tier_sweep: WARNING: %s — %s", dec.warn, dec.note)
	}
	go func() {
		defer d.tierSweepRunning.Store(false)
		// The step dies with the cycle, before the guard opens: a tick between
		// the two must not name a step nothing is in (gt-gg9hv.37).
		defer d.setTierSweepStep("")
		defer d.recoverPatrolPanic("tier_sweep")
		if !dec.due {
			// An early re-run leaves the patrol's hourly clock alone: the rig's
			// own record carries the gap, and a heartbeat that finds main
			// unmoved must not consume the hour.
			d.runTierSweepEarly(early, now)
			return
		}
		if !d.runTierSweep() {
			// Nothing accomplished: leave the gate open so the next heartbeat
			// retries.
			return
		}
		// The cycle's run is recorded before the patrol clock, from the start
		// this trigger stored (now) to the same completion time the patrol
		// record carries: the overdue rule allows a job its own run's duration
		// on top of its cadence, and a failed append must not cost the patrol
		// its record (gt-9g78tq).
		ended := d.clk().Now()
		d.recordTierSweepJobRun(now, ended)
		d.recordPatrolRun(&d.tierSweepRun, "tier_sweep", ended)
	}()
}

// logTierSweepNotStarting logs why the trigger started no cycle, once for each
// reason: on the first heartbeat it holds, and again only when the reason
// changes. The key is the reason's identity, so a message whose wording ages
// (the minutes in "already running") does not re-log; an empty key lifts the
// latch with no line, because the reason is over. message is built only when
// the line prints, so a detail that reads state (the last-run record) is read
// on the heartbeat that logs, not on every heartbeat.
func (d *Daemon) logTierSweepNotStarting(key string, message func() string) {
	if key == "" {
		d.tierSweepNotStarted.Changed("")
		return
	}
	if !d.tierSweepNotStarted.Changed(key) {
		return
	}
	d.logger.Printf("tier_sweep: not starting: %s", message())
}

// tierSweepDueDetail says when the sweep last ran and when it next falls due,
// for the not-due line. A record this read cannot place falls back to the due
// decision's own note rather than inventing a time.
func tierSweepDueDetail(townRoot string, inMemory time.Time, interval time.Duration, note string) string {
	lastRun, found, _, err := latestPatrolLastRun(townRoot, "tier_sweep", inMemory)
	if err != nil || !found {
		return note
	}
	return "last run " + lastRun.Format(time.RFC3339) +
		", next due " + lastRun.Add(interval).Format(time.RFC3339)
}

// setTierSweepStep records the step of the cycle running now, beside
// tierSweepStartedAt, so the stuck line names where the cycle stopped.
func (d *Daemon) setTierSweepStep(step string) {
	d.tierSweepStep.Store(&step)
}

// tierSweepStepName is the step of the cycle running now, or "" when none ran.
func (d *Daemon) tierSweepStepName() string {
	if p := d.tierSweepStep.Load(); p != nil {
		return *p
	}
	return ""
}

// logTierSweepStuck logs a cycle that has run past tierSweepStuckAfter, naming
// its step and how long it has run, at most once per tierSweepStuckLogGap. The
// attention queue raises the item; this line is what a reader of the daemon log
// sees when nobody is watching the queue (gt-gg9hv.37).
func (d *Daemon) logTierSweepStuck(now time.Time) {
	if !d.tierSweepRunning.Load() {
		return
	}
	started := d.tierSweepStartedAt.Load()
	if started == 0 {
		return
	}
	age := now.Sub(time.Unix(0, started))
	if age < tierSweepStuckAfter {
		return
	}
	last := d.tierSweepStuckLoggedAt.Load()
	if last != 0 && now.Sub(time.Unix(0, last)) < tierSweepStuckLogGap {
		return
	}
	if !d.tierSweepStuckLoggedAt.CompareAndSwap(last, now.UnixNano()) {
		return
	}
	step := d.tierSweepStepName()
	if step == "" {
		step = "unknown"
	}
	d.logger.Printf("tier_sweep: cycle running %d minutes, step %s", int(age/time.Minute), step)
}

// tierSweepEarlyDue reports whether st is a red record old enough to re-run
// before the interval: the last cycle was not green, and at least
// tierSweepRetryMinGap has passed since it ran. The fix beads and a moved
// origin/main are the other two conditions, checked by runTierSweepEarly.
func tierSweepEarlyDue(st tierSweepState, now time.Time) bool {
	return st.LastSHA != "" && st.LastSHA != st.LastGreenSHA && now.Sub(st.LastRun) >= tierSweepRetryMinGap
}

// tierSweepImagesRetryDue reports whether st should re-run now because the
// images build at the last green tip failed: the images stage failed, a green
// tip is recorded, fewer than tierSweepImagesRetryMax re-runs are recorded for
// that tip, and tierSweepImagesRetryGap has passed since the last run. A count
// recorded for another tip does not count.
//
// Unlike tierSweepEarlyDue the tip has not moved: the sweep is green in every
// local tier and only the remote images build failed, so the green tip waits
// for the hourly interval unless this rule re-runs it early (gt-bfvhqt).
func tierSweepImagesRetryDue(st tierSweepState, now time.Time, imagesFailed bool) bool {
	return imagesFailed && tierSweepImagesRetryRecordDue(st, now)
}

// tierSweepImagesRetryRecordDue reports whether the record alone still allows
// an images retry: a green tip, fewer than tierSweepImagesRetryMax retries
// recorded for it, and tierSweepImagesRetryGap since the last run. The images
// answer is the other half of tierSweepImagesRetryDue, and a caller asks for it
// only once this holds.
func tierSweepImagesRetryRecordDue(st tierSweepState, now time.Time) bool {
	if st.LastGreenSHA == "" {
		return false
	}
	retries := 0
	if st.ImagesRetrySHA == st.LastGreenSHA {
		retries = st.ImagesRetries
	}
	if retries >= tierSweepImagesRetryMax {
		return false
	}
	return now.Sub(st.LastRun) >= tierSweepImagesRetryGap
}

// tierSweepImagesRetryRecorded returns the images retry pair a cycle leaves in
// the rig's record: the retries a failed images run at the green tip has cost,
// and the tip they belong to (gt-opkfch). prior is the record the cycle read,
// greenSHA the green tip it recorded (empty when it recorded none), early whether
// the cycle is an early re-run, and now when it started.
//
// The pair is cleared by a tip the cycle moved and by a tip whose images are
// published, since neither leaves a failed run for a count to belong to. A tip
// whose images run failed keeps the count recorded for that tip, and an early
// re-run the record still allows a retry on adds one, which is how
// tierSweepImagesRetryMax bounds the loop across a daemon restart. A tip the
// pair check holds no answer for keeps its count: a cycle that cannot see the
// images failure has spent no retry, and an absent answer must not lift the cap.
func (d *Daemon) tierSweepImagesRetryRecorded(rig string, prior tierSweepState, greenSHA string, early bool, now time.Time) (int, string) {
	if greenSHA != prior.LastGreenSHA {
		return 0, ""
	}
	// The count is only the green tip's own: a pair recorded for another sha
	// counts for nothing.
	retries := 0
	if prior.ImagesRetrySHA == greenSHA {
		retries = prior.ImagesRetries
	}
	answer := d.tierSweepImagesAnswerFor(rig, greenSHA)
	if answer == tierSweepImagesPublished {
		return 0, ""
	}
	if answer == tierSweepImagesFailed && early && tierSweepImagesRetryRecordDue(prior, now) {
		return retries + 1, greenSHA
	}
	if retries == 0 {
		// No count left to keep, so the tip it would name is not written either.
		return 0, ""
	}
	return retries, greenSHA
}

// tierSweepEarlyCandidates lists the configured rigs whose record passes
// tierSweepEarlyDue, or whose green commit's images build failed and whose
// origin/main has moved off that tip so the re-run would sweep new work
// (gt-heqwuy).
func (d *Daemon) tierSweepEarlyCandidates(now time.Time) []string {
	var out []string
	for _, rig := range tierSweepRigs(d.patrol(), d.getKnownRigs()) {
		st, err := readTierSweepState(d.config.TownRoot, rig)
		if err != nil {
			continue
		}
		if tierSweepEarlyDue(st, now) || d.tierSweepImagesRetryWanted(rig, st, now) {
			out = append(out, rig)
		}
	}
	return out
}

// tierSweepImagesRetryWanted reports whether rig is listed for an images retry:
// the record's own conditions hold, the images build at its green tip failed,
// and origin/main has moved off that tip. The moved tip is the run's own
// condition, and it is asked here too because a retry at the green tip would
// rebuild the images that just failed, sweeping nothing new (gt-heqwuy).
//
// Only a rig with a failed images build pays for the read: the red reason is
// settled by the record alone. An origin/main this read cannot resolve lists
// the rig, so a transient failure defers the decision to the run's own fresh
// read rather than starving the retry.
func (d *Daemon) tierSweepImagesRetryWanted(rig string, st tierSweepState, now time.Time) bool {
	if !tierSweepImagesRetryRecordDue(st, now) {
		return false
	}
	if !d.tierSweepImagesFailedFor(rig, st.LastGreenSHA) {
		return false
	}
	repo := constants.RigBareRepoPath(filepath.Join(d.config.TownRoot, rig))
	if _, err := os.Stat(repo); err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), git.RemoteQueryTimeout)
	defer cancel()
	sha, err := d.tierSweepMainReader()(ctx, repo)
	if err != nil {
		return true
	}
	return sha != "" && sha != st.LastGreenSHA
}

// tierSweepMainReader is the origin/main read the early candidates and the
// early re-run share: the test seam when one is set, the fetch otherwise.
func (d *Daemon) tierSweepMainReader() func(context.Context, string) (string, error) {
	if f := d.tierSweepSeams.mainSHA; f != nil {
		return f
	}
	return tierSweepMainSHA
}

// tierSweepRedBeadsOpen reports whether rig has a sweep bead whose fix has not
// landed. When idPrefix (the rig's configured beads prefix) is known it decides
// by a bead's id, not its title, which shaping rewrites (gt-67d5ke); that is
// looser for a bead whose id lacks the prefix, intentionally. When idPrefix is
// empty the prefix is not configured, and the title test decides.
func tierSweepRedBeadsOpen(bd tierSweepBeadStore, rig, idPrefix string) (bool, error) {
	titlePrefix := tierSweepRigBeadPrefix(rig)
	for _, status := range tierSweepRedStatuses {
		issues, err := bd.List(beads.ListOptions{Status: status, Label: tierSweepRedLabel, Priority: -1, Limit: 0})
		if err != nil {
			return false, err
		}
		for _, is := range issues {
			if is == nil {
				continue
			}
			if idPrefix != "" {
				if strings.HasPrefix(is.ID, idPrefix+"-") {
					return true, nil
				}
			} else if strings.HasPrefix(is.Title, titlePrefix) {
				return true, nil
			}
		}
	}
	return false, nil
}

// runTierSweepEarly re-runs the candidate rigs whose red beads have all
// closed and whose origin/main has moved since their last cycle. A rig that
// fails either test is left to the normal interval, without a word in the log.
// A rig listed for a failed images build is held to the same two tests, so the
// re-run sweeps a tip a fix could have landed on (gt-heqwuy).
func (d *Daemon) runTierSweepEarly(rigs []string, now time.Time) {
	if d.tierSweepDeferForRestart(now) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), tierSweepRunBudget)
	defer cancel()

	var cycle *dogCycle
	defer func() {
		if cycle != nil {
			cycle.close()
		}
	}()
	for _, rig := range rigs {
		if ctx.Err() != nil {
			return
		}
		state, err := readTierSweepState(d.config.TownRoot, rig)
		if err != nil {
			continue
		}
		// The record is re-read here because the cycle is what re-runs it: a
		// red sweep is due by its own record, and a failed images build is due
		// once its images answer says so. The red-beads and moved-main tests
		// below are the same for both reasons.
		redDue := tierSweepEarlyDue(state, now)
		imagesDue := false
		if !redDue && tierSweepImagesRetryRecordDue(state, now) {
			imagesDue = d.tierSweepImagesFailedFor(rig, state.LastGreenSHA)
		}
		if !redDue && !imagesDue {
			continue
		}
		bd := d.tierSweepBeads(rig)
		if bd == nil {
			continue
		}
		// Only a prefix rigs.json configures for the rig is used; "" keeps the
		// title test rather than GetRigPrefix's default.
		prefix, ok := config.ConfiguredRigPrefix(d.config.TownRoot, rig)
		if !ok {
			prefix = ""
		}
		open, err := tierSweepRedBeadsOpen(bd, rig, prefix)
		if err != nil {
			d.logger.Printf("tier_sweep: %s: listing %s beads: %v", rig, tierSweepRedLabel, err)
			continue
		}
		if open {
			continue
		}
		repo := constants.RigBareRepoPath(filepath.Join(d.config.TownRoot, rig))
		if _, err := os.Stat(repo); err != nil {
			continue
		}
		stepStart := d.clk().Now()
		d.setTierSweepStep("fetch")
		sha, err := d.tierSweepMainReader()(ctx, repo)
		d.logger.Printf("tier_sweep: %s: fetch in %s", rig, d.clk().Now().Sub(stepStart))
		if err != nil {
			d.logger.Printf("tier_sweep: %s: cannot read origin/main (%v); deferring the early re-run", rig, err)
			continue
		}
		// A tip the last cycle covered stands; one it only partly reached does
		// not, which is what Partial records (gt-icmdq).
		if sha == "" || sha == state.LastGreenSHA || tierSweepTipJudged(state, sha) {
			continue
		}
		if redDue {
			d.logger.Printf("tier_sweep: %s: red bead(s) closed and main moved; re-running now", rig)
		} else {
			d.logger.Printf("tier_sweep: %s: images build failed at the green tip and main moved; re-running now", rig)
		}
		if cycle == nil {
			cycle = d.startDogCycle("tier_sweep")
		}
		d.tierSweepRigCycle(ctx, cycle, rig, repo, sha, state, now, tierSweepEarlyRun)
	}
}

// tierSweepDeferForRestart reports whether a pending upgrade restart defers
// the cycle at now, logging the skip once per pending restart, not once per
// heartbeat.
//
// The deferral is bounded by the age of the oldest sweep still owed (gt-zvqn8,
// gt-v8j5x). Every landing that
// changes the binary installs it and leaves a restart pending, so during a run
// of landings the flag is set almost continuously; an unbounded deferral left
// the integration and race tiers — which only a sweep gates — unswept for
// hours. A sweep at or past tierSweepStaleAfter therefore runs anyway, and the
// restart waits for it (upgradeHold, tierSweepRestartCap). A rig with no sweep
// record yet has no age to measure, so that case defers as before.
//
// The age both lines carry is the owed interval (tierSweepAge), and the run
// line has a latch of its own: shared with the skip line's, a restart that had
// already deferred a younger sweep would swallow it (gt-icmdq).
func (d *Daemon) tierSweepDeferForRestart(now time.Time) bool {
	if !d.upgradeRestartDrains() {
		return false
	}
	age, swept, owed := d.tierSweepAge(now)
	// The read above resolved these starts, so the dating write happens here:
	// tierSweepAge only reads (gt-icmdq).
	for _, o := range owed {
		d.tierSweepStampOwed(o.rig, o.since)
	}
	bound := tierSweepStaleAfter(d.patrol())
	switch {
	case swept && age >= bound:
		if d.tierSweepStaleLogged.CompareAndSwap(false, true) {
			d.logger.Printf("tier_sweep: the owed sweep is %s old, past the %s bound; sweeping now rather than waiting out the pending restart",
				age.Round(time.Minute), bound)
		}
		return false
	case swept:
		if d.tierSweepSkipLogged.CompareAndSwap(false, true) {
			d.logger.Printf("tier_sweep: an upgrade restart is pending; skipping this cycle (owed sweep %s old, bound %s)",
				age.Round(time.Minute), bound)
		}
		return true
	default:
		if d.tierSweepSkipLogged.CompareAndSwap(false, true) {
			d.logger.Printf("tier_sweep: an upgrade restart is pending; skipping this cycle (no sweep recorded yet)")
		}
		return true
	}
}

// tierSweepOwed is a rig whose owed interval this read resolved a start for,
// with that start: the caller writes it (tierSweepStampOwed). The read itself
// writes nothing (gt-o3hb4).
type tierSweepOwed struct {
	rig   string
	since time.Time
}

// tierSweepAge is how long the oldest rig that still owes a sweep has owed it,
// and the rigs whose owed interval this read had to date itself.
//
// The interval is dated from OwedSince, which the caller writes. A record with
// no stamp predates the field, and what this read can date it from depends on
// what it can see: the tip that just moved past the record's green sweep, or —
// with no green sweep to compare origin/main against — its own last run. A tip
// this read cannot read dates nothing, and leaves the last run measuring, so
// the next read that can read the tip dates the interval from the move it sees
// then rather than freezing a guess for good (gt-o3hb4).
//
// A rig caught up with origin/main is left out: its LastRun goes stale while the
// patrol runs hourly, and counting it would retire the restart's deferral for
// the busy rigs (gt-v8j5x). A rig whose tip cannot be read counts as not caught
// up, since a sweep that may be starved must not be hidden.
//
// The second result is false when no remaining rig has a readable record yet —
// nothing is known to have been swept, so nothing is starved. A rig with no
// record is skipped rather than counted as infinitely stale: a rig that is
// configured but has no repository is skipped by every cycle and would
// otherwise make every sweep measure as stale.
func (d *Daemon) tierSweepAge(now time.Time) (time.Duration, bool, []tierSweepOwed) {
	var age time.Duration
	var owed []tierSweepOwed
	found := false
	for _, rig := range tierSweepRigs(d.patrol(), d.getKnownRigs()) {
		st, err := readTierSweepState(d.config.TownRoot, rig)
		if err != nil || st.LastRun.IsZero() {
			continue
		}
		since := st.OwedSince
		dated := false
		switch {
		case st.LastGreenSHA == "":
			// No green sweep to compare origin/main against, so no read is
			// asked for: the last run is the only start this record has.
			if since.IsZero() {
				since, dated = st.LastRun, true
			}
		default:
			main, readErr := d.tierSweepLocalMain(rig)
			switch {
			case readErr != nil:
				// The tip cannot be read, so this read cannot tell whether the
				// rig owes a sweep at all, and the record keeps no start: the
				// last run measures the age until a read can read the tip.
				if since.IsZero() {
					since = st.LastRun
				}
			case main == st.LastGreenSHA:
				// Caught up with the green sweep that covered it: nothing is
				// owed.
				continue
			case since.IsZero():
				// The tip moved past the green sweep, so the interval begins
				// at this read.
				since, dated = now, true
			}
		}
		if dated {
			owed = append(owed, tierSweepOwed{rig: rig, since: since})
		}
		rigAge := now.Sub(since)
		if !found || rigAge > age {
			age = rigAge
		}
		found = true
	}
	return age, found, owed
}

// tierSweepLocalMain reads rig's origin/main as the repository last fetched it,
// without fetching.
func (d *Daemon) tierSweepLocalMain(rig string) (string, error) {
	read := d.tierSweepSeams.localMainSHA
	if read == nil {
		read = tierSweepLocalMainSHA
	}
	return read(constants.RigBareRepoPath(filepath.Join(d.config.TownRoot, rig)))
}

// tierSweepStampOwed records when rig's owed interval began, leaving a record
// that already carries a stamp alone. The record is re-read for the write, so a
// stamp never carries a stale copy of the cycle's fields; the read-modify-write
// is safe under the record's one-writer rule (tierSweepState, gt-o3hb4).
func (d *Daemon) tierSweepStampOwed(rig string, since time.Time) {
	st, err := readTierSweepState(d.config.TownRoot, rig)
	if err != nil || !st.OwedSince.IsZero() {
		return
	}
	st.OwedSince = since
	if err := writeTierSweepState(d.config.TownRoot, rig, st); err != nil {
		d.logger.Printf("tier_sweep: %s: recording when the sweep became owed: %v", rig, err)
	}
}

// tierSweepStampConfirmed dates the skip that re-confirmed rig's green tip at
// now. The record is re-read for the write, so the stamp never overwrites a
// field another writer changed after the cycle read it (tierSweepState,
// gt-o3hb4). An undated confirmation leaves the evidence aging, so a failed
// read or write makes the caller defer and the heartbeat retry (gt-upeqb5).
func (d *Daemon) tierSweepStampConfirmed(rig string, now time.Time) bool {
	read := d.tierSweepSeams.readState
	if read == nil {
		read = readTierSweepState
	}
	st, err := read(d.config.TownRoot, rig)
	if err == nil {
		st.LastGreenConfirmedAt = now
		err = d.tierSweepWriteState(rig, st)
	}
	if err != nil {
		d.logger.Printf("tier_sweep: %s: recording the green confirmation: %v", rig, err)
		return false
	}
	return true
}

// tierSweepWriteState writes one rig's sweep record, through the seam a test
// replaces to drive a failed write (tierSweepSeams.writeState).
func (d *Daemon) tierSweepWriteState(rig string, st tierSweepState) error {
	if w := d.tierSweepSeams.writeState; w != nil {
		return w(d.config.TownRoot, rig, st)
	}
	return writeTierSweepState(d.config.TownRoot, rig, st)
}

// recordTierSweepJobRun appends one completed cycle to the town's job ledger.
// It records no next due time: a recorded next due is judged by itself, with no
// run-duration allowance and no grace, so recording one would make the job
// overdue sooner. An append that fails logs one line and returns; the cycle's
// verdict stands.
func (d *Daemon) recordTierSweepJobRun(started, ended time.Time) {
	entry := jobledger.Run{
		Job:       tierSweepLedgerJob,
		StartedAt: started,
		EndedAt:   ended,
		Outcome:   tierSweepOutcomeOK,
		Stats:     map[string]int64{tierSweepStatDurationMS: ended.Sub(started).Milliseconds()},
	}
	if err := d.appendJobRun(entry); err != nil {
		d.logger.Printf("tier_sweep: the job run was not recorded: %v", err)
	}
}

// recordTierSweepCacheTrimRun appends one finished run's cache trim figures to
// the town's job ledger, dated from the line's elapsed_ms. A run that left no
// line (an earlier image) records nothing, an unreadable one logs its error, and
// a refused append logs one line; none changes the sweep's verdict or line (gt-oh2ywo).
func (d *Daemon) recordTierSweepCacheTrimRun(rig, outDir string) {
	stats, ok, err := sweeprunner.ReadCacheTrimStats(filepath.Join(outDir, sweeprunner.LogsDirName))
	if err != nil {
		d.logger.Printf("tier_sweep: %s: the run's cache trim figures were not recorded: %v", rig, err)
	} else if ok {
		ended := d.clk().Now()
		entry := jobledger.Run{
			Job:       tierSweepCacheTrimLedgerJob,
			StartedAt: ended.Add(-time.Duration(stats["elapsed_ms"]) * time.Millisecond),
			EndedAt:   ended,
			Outcome:   tierSweepOutcomeOK,
			Stats:     stats,
		}
		if err := d.appendJobRun(entry); err != nil {
			d.logger.Printf("tier_sweep: %s: the run's cache trim figures were not recorded: %v", rig, err)
		}
	}
}

// runTierSweep is one cycle over every configured rig. It reports whether the
// cycle reached a verdict, as opposed to deferring with nothing accomplished.
// A pending upgrade restart defers the cycle, unless the last sweep is already
// past tierSweepStaleAfter: the job stays due and the next heartbeat retries,
// so the restart does not cost the hour, and a run of landings cannot cost the
// tiers their gate.
func (d *Daemon) runTierSweep() bool {
	pc := d.patrol()
	if d.tierSweepDeferForRestart(d.clk().Now()) {
		return false
	}
	// The cycle's first line. A cycle that never reaches a stage still says
	// what asked it to start, and a reader dating the silence has the
	// due-ness the trigger used (gt-gg9hv.37).
	dec := evaluatePatrolDue(d.config.TownRoot, "tier_sweep", d.tierSweepRun.last(),
		d.clk().Now(), tierSweepInterval(pc))
	d.logger.Printf("tier_sweep: cycle started (due: %s)", dec.note)
	rigs := tierSweepRigs(pc, d.getKnownRigs())
	if len(rigs) == 0 {
		d.logger.Printf("tier_sweep: no rig configured to sweep; nothing to do")
		return true
	}

	ctx, cancel := context.WithTimeout(context.Background(), tierSweepRunBudget)
	defer cancel()

	cycle := d.startDogCycle("tier_sweep")
	defer cycle.close()

	verdict := true
	for _, rig := range rigs {
		if ctx.Err() != nil {
			return false
		}
		if !d.runTierSweepRig(ctx, cycle, rig, d.clk().Now()) {
			verdict = false
		}
	}
	return verdict
}

// runTierSweepRig sweeps one rig. It reports whether the rig reached a verdict;
// a rig whose origin/main or worktree could not be read deferred and is retried
// on the next heartbeat.
func (d *Daemon) runTierSweepRig(ctx context.Context, cycle *dogCycle, rig string, now time.Time) bool {
	seams := d.tierSweepSeams
	repo := constants.RigBareRepoPath(filepath.Join(d.config.TownRoot, rig))
	if _, err := os.Stat(repo); err != nil {
		cycle.skipStep(rig, "no repository at "+repo)
		d.logger.Printf("tier_sweep: %s: no repository at %s; nothing to sweep", rig, repo)
		return true
	}

	mainSHA := seams.mainSHA
	if mainSHA == nil {
		mainSHA = tierSweepMainSHA
	}
	stepStart := d.clk().Now()
	d.setTierSweepStep("fetch")
	sha, err := mainSHA(ctx, repo)
	d.logger.Printf("tier_sweep: %s: fetch in %s", rig, d.clk().Now().Sub(stepStart))
	if err != nil {
		cycle.skipStep(rig, "cannot read origin/main: "+err.Error())
		d.logger.Printf("tier_sweep: %s: cannot read origin/main (%v); deferring", rig, err)
		return false
	}

	state, err := readTierSweepState(d.config.TownRoot, rig)
	if err != nil {
		// A corrupt record is replaced rather than trusted: the write below
		// repairs it, and refusing to sweep would be silent starvation.
		d.logger.Printf("tier_sweep: %s: reading the sweep record: %v; replacing it", rig, err)
		state = tierSweepState{}
	}
	if sha != "" && sha == state.LastGreenSHA {
		// Nothing new to sweep, but the promotion the last green sweep named
		// may still be outstanding: retrying it here is the only place a quiet
		// rig would ever retry it (gt-fn9e6.52).
		d.tierSweepRetryOwedPromotion(rig, repo, state.LastGreenSHA)
		// The green ref is retried here for the same reason: a push that
		// failed, or that a previous process never made, would otherwise wait
		// for main to move before the image build saw the commit
		// (gt-gg9hv.61). The publish lists the ref first, so a ref already at
		// the commit costs no push.
		d.tierSweepPublishGreenRef(rig, state.LastGreenSHA)
		// The tip is still the green one, so this cycle confirms rather than
		// repeats it: LastGreenAt dates the sweep that proved the tip and does
		// not move while main idles, so without this write the evidence of a
		// healthy quiet main only ages (gt-upeqb5).
		if !d.tierSweepStampConfirmed(rig, d.clk().Now()) {
			return false
		}
		cycle.skipStep(rig, "origin/main "+shortSHA(sha)+" unchanged since the last green sweep")
		d.logger.Printf("tier_sweep: %s: origin/main %s unchanged since the last green sweep; skipping", rig, shortSHA(sha))
		return true
	}
	if tierSweepTipJudged(state, sha) && d.tierSweepJudgedByADeferredCycle(state) {
		// This run is the retry of a cycle that deferred, so the tip's verdict
		// is already in the record and re-deriving it costs the rig its whole
		// stage budget. A cadence run still re-sweeps an unchanged tip: that is
		// how a red recovers without waiting for main to move (gt-zq1pb).
		cycle.skipStep(rig, "origin/main "+shortSHA(sha)+" already judged by the last cycle")
		d.logger.Printf("tier_sweep: %s: origin/main %s already judged by the last cycle; skipping the re-run", rig, shortSHA(sha))
		return true
	}
	return d.tierSweepRigCycle(ctx, cycle, rig, repo, sha, state, now, tierSweepTownWideRun)
}

// tierSweepTipJudged reports whether state already carries a verdict for sha:
// the last cycle saw that tip and ran every stage it planned at it, so the
// record holds a verdict for every tier the sweep covers. A tip that cycle only
// partly reached is not judged, because the record leaves tiers of it unjudged
// (gt-icmdq).
func tierSweepTipJudged(state tierSweepState, sha string) bool {
	return sha != "" && sha == state.LastSHA && !state.Partial
}

// tierSweepJudgedByADeferredCycle reports whether the record that judged a
// rig's tip was written by a cycle that never judged every rig. The sweep's own
// last-run clock advances only on a cycle that did, so a rig record newer than
// that clock is an unfinished cycle's work and the run reading it is that
// cycle's retry (gt-zq1pb). A record an early re-run wrote, and one past the
// sweep's staleness bound, are neither: their tips are the cadence run's to
// judge, so a red that recovered is re-read rather than held until main moves
// (gt-1911b).
func (d *Daemon) tierSweepJudgedByADeferredCycle(state tierSweepState) bool {
	if state.EarlyRun {
		return false
	}
	if d.clk().Now().Sub(state.LastRun) >= tierSweepStaleAfter(d.patrol()) {
		return false
	}
	// The clock is read the way the trigger reads it, with the completion this
	// process recorded: after a failed clock save the disk alone is older than
	// the cycle that judged the tip, and reading it would call that cycle's
	// verdict a deferral's (gt-zq1pb).
	lastRun, found, _, err := latestPatrolLastRun(d.config.TownRoot, "tier_sweep", d.tierSweepRun.last())
	if err != nil {
		// An unreadable clock says nothing about a deferral, so the tip keeps
		// the re-run every other cadence run gets.
		return false
	}
	if !found {
		// No cycle has ever completed, so the record came from one that did not.
		return true
	}
	return state.LastRun.After(lastRun)
}

// tierSweepStages is the stages one cycle runs for rig: the shell tier, then
// the integration suite (integration and race). Every cycle runs both, whatever
// the hour, so a green cycle always covers every tier.
func tierSweepStages(rig string) []tierSweepStage {
	return []tierSweepStage{{
		tiers:  []string{"shell"},
		budget: tierSweepShellBudget,
		runner: tierSweepShellCommand,
		goDir:  tierSweepShellDir,
		shell:  true,
		rig:    rig,
		step:   "shell",
	}, {
		tiers:  []string{"integration", "race"},
		budget: tierSweepIntegrationBudget,
		goDir:  tierSweepTierDir,
		slot:   true,
		role:   rig + "/tier-sweep",
		rig:    rig,
		step:   "test",
	}}
}

// tierSweepTreeHas is the production tree check: rel exists under dir. Only a
// path that is not there means the tree does not ship it. Any other stat error
// (a permission failure, or a parent that is a file) is returned, so the stage
// is RED with that error rather than read as a tree without the command.
func tierSweepTreeHas(dir, rel string) (bool, error) {
	_, err := os.Stat(filepath.Join(dir, rel))
	if err == nil {
		return true, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return false, err
}

// tierSweepTierList names the tiers a cycle's stages will run, in the order it
// runs them, for the "sweep started" line: "shell, integration, race".
func tierSweepTierList(stages []tierSweepStage) string {
	var tiers []string
	for _, st := range stages {
		tiers = append(tiers, st.tiers...)
	}
	return strings.Join(tiers, ", ")
}

// tierSweepRunKind names which run writes a record: the hourly town-wide cycle,
// whose records a deferral's retry may read as its own work, or an early re-run,
// whose records it may not (gt-1911b).
type tierSweepRunKind bool

const (
	tierSweepTownWideRun tierSweepRunKind = false
	tierSweepEarlyRun    tierSweepRunKind = true
)

// tierSweepRigCycle runs the stages, writes the record, and files or closes the
// beads the verdicts imply. The record says which run wrote it: kind is
// tierSweepEarlyRun for an early re-run. sha is the tip to sweep unless a mark
// from an interrupted cycle names the commit to resume (gt-vbdeh9).
func (d *Daemon) tierSweepRigCycle(ctx context.Context, cycle *dogCycle, rig, repo, sha string, state tierSweepState, now time.Time, kind tierSweepRunKind) bool {
	seams := d.tierSweepSeams

	// A cycle the daemon was interrupted under leaves a mark naming its commit.
	// Taking it before the checkout makes the tree, run ids, record and
	// promotion all name that commit, instead of a newer tip whose result the
	// interrupted run would lose (gt-vbdeh9).
	sha = d.tierSweepResumeSHA(rig, sha, now)

	stepStart := d.clk().Now()
	d.setTierSweepStep("work dir")
	dir, err := d.tierSweepWorkDir(rig)
	d.logger.Printf("tier_sweep: %s: work dir in %s", rig, d.clk().Now().Sub(stepStart))
	if err != nil {
		cycle.skipStep(rig, "work root: "+err.Error())
		d.logger.Printf("tier_sweep: %s: %v; deferring", rig, err)
		return false
	}
	worktree := seams.worktree
	if worktree == nil {
		worktree = tierSweepCheckout
	}
	stepStart = d.clk().Now()
	d.setTierSweepStep("checkout")
	cleanup, err := worktree(ctx, repo, dir, sha)
	d.logger.Printf("tier_sweep: %s: checkout in %s", rig, d.clk().Now().Sub(stepStart))
	if err != nil {
		cycle.skipStep(rig, "cannot check out "+shortSHA(sha)+": "+err.Error())
		d.logger.Printf("tier_sweep: %s: cannot check out %s: %v; deferring", rig, shortSHA(sha), err)
		return false
	}
	defer cleanup()

	stages := tierSweepStages(rig)
	// The mark names the commit this cycle sweeps before its first stage runs,
	// so a daemon that dies mid-cycle resumes that commit rather than a newer
	// tip whose result it would lose (gt-vbdeh9). One deferred step clears it on
	// every return, whatever the cycle's outcome: a mark left after a failed
	// record write would sweep that commit again on every cycle (gt-nz89cq). A
	// cycle whose context ended keeps it, for the restart drain that reads it.
	markErr := writeTierSweepInFlight(d.config.TownRoot, rig, tierSweepInFlightMark{SHA: sha, Started: now})
	if markErr != nil {
		d.logger.Printf("tier_sweep: %s: writing the mark of the commit under sweep: %v", rig, markErr)
	}
	defer func() {
		if markErr != nil || ctx.Err() != nil {
			return
		}
		if err := clearTierSweepInFlight(d.config.TownRoot, rig); err != nil {
			d.logger.Printf("tier_sweep: %s: clearing the mark of the commit under sweep: %v", rig, err)
		}
	}()
	// The cycle's start, logged before the first stage runs so the dashboard's
	// tiersweep feed section reads a sweep as running from its true beginning,
	// over the stages it will run, instead of inferring it from the shell stage
	// finishing (gt-rntre). Nothing reaches here for a skipped cycle.
	d.logger.Printf("tier_sweep: %s: sweep started %s (%s)", rig, shortSHA(sha), tierSweepTierList(stages))
	run := seams.run
	if run == nil {
		run = d.tierSweepRunStage
	}
	results := map[string]tierSweepTierResult{}
	// notOffered names the tiers the rig's script declined to run, which have
	// no verdict at all (gt-qgrdy).
	notOffered := map[string]bool{}
	// deferred is true when a stage never started or a deadline ended one
	// without a verdict: the cycle is incomplete and the next heartbeat retries
	// it.
	deferred := false
	// starvedTiers names the tiers a stage was cut off before it could print:
	// each has no verdict of this cycle, so the record keeps the one it had and
	// the cycle is Partial (gt-34r68).
	starvedTiers := map[string]bool{}
	treeHas := seams.treeHas
	if treeHas == nil {
		treeHas = tierSweepTreeHas
	}
	// A full red record that judged this very commit hands every stage its
	// LastRun as freshAfter, so the result behind the red is stale and the
	// runner runs fresh: that is how a cured cause clears a red hold with no
	// landing (gt-6prkmp, gt-ntnk8b). reuse_finished_result true hands zero and
	// keeps the old adoption (gt-fmlzbk).
	pc := d.patrol()
	reuse := tierSweepReuseFinishedResult(pc)
	fresh := tierSweepFreshAfterFor(state, sha, reuse)
	freshNote := "none"
	if !fresh.IsZero() {
		freshNote = fresh.Format(time.RFC3339)
	}
	d.logger.Printf("tier_sweep: %s: %s fresh_after=%s reuse_finished_result=%t", rig, sha12(sha), freshNote, reuse)
	var workStarts []time.Time
	for _, planned := range stages {
		// The stage's own start, so `gt tail` shows a slow or hung stage on the
		// line that names it (gt-iqzr0).
		stageStart := d.clk().Now()
		d.setTierSweepStep(planned.step)
		// The command is picked from the tree this cycle checked out, before the
		// stage runs (gt-j0wki). A tree with neither the Go command nor the
		// script runs nothing, and a tree that cannot be read runs nothing
		// either: the stage is RED with the reason, never skipped.
		st, runnable, treeErr := planned.resolveIn(func(rel string) (bool, error) { return treeHas(dir, rel) })
		// freshAfter travels with the stage copy this cycle runs, so the runner
		// branch sees the record's LastRun and discards a finished result at or
		// before it (gt-fmlzbk).
		st.freshAfter = fresh
		res := tierSweepStageResult{exitCode: -1, ran: true, output: tierSweepNoCommandReason + "\n", reason: tierSweepNoCommandReason}
		switch {
		case treeErr != nil:
			res.output, res.reason = treeErr.Error()+"\n", treeErr.Error()
		case runnable:
			st.tested = sha
			res = run(ctx, dir, st)
		}
		stageElapsed := d.clk().Now().Sub(stageStart)
		if !res.ran {
			// The stage never started (a slot the sweep could not take, say):
			// nothing was learned about the tree, so the cycle is incomplete
			// and the next heartbeat retries it.
			d.logger.Printf("tier_sweep: %s: %s stage did not run (%v); deferring", rig, st.tiers[0], res.err)
			deferred = true
			continue
		}
		reported := tierSweepStageReported(st, res)
		if !res.timedOut && ctx.Err() != nil && !tierSweepStageJudged(st, reported) {
			// The cycle's own deadline ended a stage that never reached a
			// verdict. Land's gate marks a step TimedOut only when the step's
			// own timeout killed it, so a stage cut off here arrives as exit -1
			// with no summary line, and reading that as RED files a bead
			// against a stage that never finished. Nothing was learned about
			// the tree, so the cycle defers (gt-zq1pb).
			d.logger.Printf("tier_sweep: %s: %s stage: the cycle's deadline ended it (exit %d, %v); deferring",
				rig, st.tiers[0], res.exitCode, ctx.Err())
			deferred = true
			continue
		}
		declined := tierSweepDeclined(st, res)
		unreached := tierSweepUnreachedAfterDeclined(st.tiers, declined)
		// The tier a cut-off stage's own output shows it ended in, and the tiers
		// it never named, which therefore never started (gt-34r68). A stage
		// whose result carried a reason has no output to read.
		endedIn := ""
		neverStarted := map[string]bool{}
		starvedNote := ""
		if res.reason == "" && tierSweepStageCutOff(st.tiers, res) {
			endedIn, neverStarted = tierSweepStageProgress(st.tiers, res.output)
			starvedNote = "the stage printed nothing"
			if endedIn != "" {
				starvedNote = "the stage ended in " + endedIn
			}
		}
		logPath := d.tierSweepWriteLog(rig, st.tiers[0], res.output)
		for _, tier := range st.tiers {
			ts, ok := reported[tier]
			if !ok {
				if declined[tier] || unreached[tier] {
					// The rig's own script says it has no such tier and exits
					// 2 without a summary line. There is nothing to judge and
					// nothing to fix, so the tier leaves the cycle's results
					// (gt-qgrdy). Only the script's own line says so: a crash
					// or a kill exits without it and stays RED below.
					if !notOffered[tier] {
						d.logger.Printf("tier_sweep: %s: %s not offered by the rig's script", rig, tier)
					}
					notOffered[tier] = true
					continue
				}
				if neverStarted[tier] {
					// The stage was cut off before this tier, so it never began
					// and its silence is not a verdict against it. The record
					// keeps the tier's previous verdict and the cycle is
					// Partial, so the next one re-runs it (gt-34r68).
					d.logger.Printf("tier_sweep: %s: %s did not run: %s", rig, tier, starvedNote)
					starvedTiers[tier] = true
					continue
				}
				// No cut-off excuses this tier, so a missing summary line is
				// RED, never GREEN: the stage was killed while running it,
				// regressed its output, or ended cleanly before printing. The
				// reason stands in for the failing unit the script did not name.
				reason := fmt.Sprintf("no verdict line (exit %d)", res.exitCode)
				if res.reason != "" {
					reason = res.reason
				} else if res.timedOut {
					reason = "timeout"
				} else if res.exitCode == 0 {
					reason = "no verdict line"
				}
				ts = tierSweepTierResult{Verdict: tierSweepRed, Failed: 1, FailedNames: []string{reason}, Cause: tierSweepNoResultCause(res.output)}
				d.logger.Printf("tier_sweep: %s: %s %s: %s%s", rig, tier, tierSweepRed, reason, tierSweepCauseNote(ts.Cause))
			}
			ts.Log = logPath
			if ts.Empty {
				d.logger.Printf("tier_sweep: %s: %s EMPTY: the tier ran no commands (GREEN)", rig, tier)
			}
			// The command that ran for this tier in this rig's tree, which the
			// sweep bead's check command names (gt-j0wki). Empty when none ran.
			if runnable {
				ts.Command = st.command()
			}
			// The stage held the slot, so its wait is the tiers' own: a tier
			// whose wall was mostly the queue says so in the record, apart from
			// the run time (gt-sy14g).
			if st.slot {
				ts.SlotWaitSeconds = int(res.slotWait.Round(time.Second).Seconds())
			}
			results[tier] = ts
		}
		waitNote := ""
		// Only a stage that held the slot has a wait, the gate the record uses
		// too. Under a second reads as no wait, and the line is about the sweep,
		// not a clock tick.
		if st.slot && res.slotWait >= time.Second {
			waitNote = fmt.Sprintf(" (slot wait %s)", res.slotWait.Round(time.Second))
		}
		// The runner's note sits between the elapsed time and any slot wait
		// (gt-qc72jj); the cache note ends the line (gt-fa3pkl).
		d.logger.Printf("tier_sweep: %s: %s finished (exit %d) in %s%s%s%s; last lines:\n%s",
			rig, st.tiers[0], res.exitCode, stageElapsed.Round(time.Second), res.timingNote, waitNote, res.cacheNote, lastLines(res.output))
		workStarts = append(workStarts, res.workStart)
		if !res.workStart.IsZero() && res.workStart.Before(stageStart) {
			d.logger.Printf("tier_sweep: %s: %s: the result is from a run that started %s before this stage; the swept total counts it", rig, st.tiers[0], stageStart.Sub(res.workStart).Round(time.Second))
		}
	}

	if len(results) == 0 {
		// Nothing ran at all: the record would be a lie. When the script
		// declined every tier there is no verdict to record either, so the
		// cycle is not green and the last record stands (gt-qgrdy).
		reason := "no stage ran"
		if len(notOffered) > 0 {
			reason = "no tier offered by the rig's script"
		}
		d.logger.Print(tierSweepAbortedLine(rig, sha, reason))
		return false
	}

	// The record this cycle replaces, read before any field below rebinds it:
	// its LastRun dates the images retry gap the cycle is held to
	// (tierSweepImagesRetryRecorded), and its LastSHA dates the verdicts the
	// cycle carries forward.
	prior := state
	state.LastRun = now
	state.EarlyRun = bool(kind)
	// partial covers both kinds of incomplete cycle: one that deferred, and one
	// whose multi-tier stage was starved before its later tiers could print
	// (gt-34r68). Neither says anything about the tiers it did not judge.
	partial := deferred || len(starvedTiers) > 0
	state.Tiers = tierSweepRecordedTiers(results, prior, stages, sha, partial, notOffered)
	state.LastSHA = sha
	state.Partial = partial
	state.Starved = tierSweepStarvedCycles(prior.Starved, results, starvedTiers, stages)
	// LastGreenSHA advances only on a cycle whose every stage ran green over
	// the tiers the script offers: a partial cycle ran fewer stages or tiers than
	// it planned and says nothing about the rest, and a tier the script does not
	// offer has no verdict to hold the tip back (gt-qgrdy).
	green := !partial && tierSweepAllGreen(results, stages, notOffered)
	state.RedCycles = tierSweepRedCycles(prior.RedCycles, results, green)
	if green {
		state.LastGreenSHA = sha
		// The cycle's finish, read after the stages have run: the green tip is
		// dated by when it was proved, not by when the cycle was due (gt-igrpge).
		state.LastGreenAt = d.clk().Now()
		// Caught up with the tip it covered: nothing is owed.
		state.OwedSince = time.Time{}
	} else if state.OwedSince.IsZero() {
		// This starts the owed clock for a record with no green tip to compare
		// against; the heartbeat dates the rest (tierSweepAge). A cycle must
		// leave an interval that is already running alone, or a rig that fails
		// every hour would hold a fresh age and never reach the bound that
		// retires the restart's deferral (gt-icmdq).
		state.OwedSince = now
	}
	// The retries this cycle spent on a failed images run, written beside the
	// tip they belong to in the same atomic record (gt-opkfch). A cycle that
	// produced a new green sha owns no retry at the old one, and neither does
	// one whose images are published.
	state.ImagesRetries, state.ImagesRetrySHA = d.tierSweepImagesRetryRecorded(rig, prior, state.LastGreenSHA, kind == tierSweepEarlyRun, now)
	if err := writeTierSweepState(d.config.TownRoot, rig, state); err != nil {
		d.logger.Printf("tier_sweep: %s: writing the sweep record: %v", rig, err)
		d.logger.Print(tierSweepAbortedLine(rig, sha, "sweep record not written"))
		return false
	}
	// A cycle that covered every tier green is the verdict that advances the
	// rig's GitHub main (gt-fn9e6.38): it is the only check that saw every
	// tier at this commit. A red or partial cycle promotes nothing.
	if green {
		d.tierSweepPromote(rig, repo, sha)
		// The image build's ref is not part of the promotion: a rig that
		// promotes nowhere still publishes its green commits when
		// tier_sweep.image_rigs names it (gt-gg9hv.61).
		d.tierSweepPublishGreenRef(rig, sha)
	}
	cycle.closeStep(rig)
	d.logger.Print(tierSweepSweptLine(rig, sha, results, stages, tierSweepSweepSpan(now, d.clk().Now(), workStarts)))

	flaked := d.tierSweepNoteFlakes(rig, sha, prior, results)
	d.tierSweepRecordFlakes(rig, sha, flaked)
	d.tierSweepRecordBeads(rig, sha, results)
	return !deferred
}

// tierSweepMarkFlakes returns, sorted, the tiers GREEN in results that were RED
// at sha in the record being replaced (gt-i7ye8m). results is not changed.
func tierSweepMarkFlakes(prior tierSweepState, sha string, results map[string]tierSweepTierResult) []string {
	var flaked []string
	for tier, res := range results {
		was := prior.Tiers[tier]
		if prior.LastSHA == sha && res.Verdict == tierSweepGreen && was.Verdict == tierSweepRed && (was.SHA == "" || was.SHA == sha) {
			flaked = append(flaked, tier)
		}
	}
	slices.Sort(flaked)
	return flaked
}

// tierSweepNoteFlakes logs one line per tier that flaked at sha and returns their names.
func (d *Daemon) tierSweepNoteFlakes(rig, sha string, prior tierSweepState, results map[string]tierSweepTierResult) []string {
	flaked := tierSweepMarkFlakes(prior, sha, results)
	for _, tier := range flaked {
		d.logger.Printf("tier_sweep: %s: %s flaked at %s: RED then GREEN on the same commit", rig, tier, sha12(sha))
	}
	return flaked
}

// tierSweepRecordedTiers is the verdict map one cycle leaves in the record:
// every tier the cycle judged, under this cycle's tip, plus — for a partial
// cycle, one that stopped before running every stage it planned or before a
// stage reached all its tiers — the verdict the previous cycle took for each
// tier the schedule names and this one never judged. A
// tier nothing re-ran has no new verdict, and dropping the old one reads as a
// clear the sweep never took: the red tier's beads stay open while its
// attention item retires (gt-euxf1). A tier the schedule no longer names is
// dropped rather than carried, because no cycle would ever re-run it, and so is
// a tier the rig's script declined this cycle: its earlier verdict was taken
// when the script still offered it, and carrying it would show that verdict as
// current (gt-qgrdy).
func tierSweepRecordedTiers(results map[string]tierSweepTierResult, prior tierSweepState, stages []tierSweepStage, sha string, partial bool, notOffered map[string]bool) map[string]tierSweepTierResult {
	recorded := make(map[string]tierSweepTierResult, len(results))
	for tier, res := range results {
		res.SHA = sha
		recorded[tier] = res
	}
	if !partial {
		// Every stage ran and every tier it names was judged, so this cycle has
		// a verdict of its own for every tier the schedule names; there is
		// nothing to carry.
		return recorded
	}
	for _, st := range stages {
		for _, tier := range st.tiers {
			if _, ran := results[tier]; ran || notOffered[tier] {
				continue
			}
			carried, ok := prior.Tiers[tier]
			if !ok {
				continue
			}
			if carried.SHA == "" {
				// A record written before a verdict carried its own tip dates
				// every tier in it at its LastSHA. Passing that tip on keeps
				// the readers from falling back to this cycle's and dating
				// the verdict to a commit nothing judged it at (gt-euxf1).
				carried.SHA = prior.LastSHA
			}
			recorded[tier] = carried
		}
	}
	return recorded
}

// tierSweepStarvedCycles is the record's consecutive-starvation count for the
// tiers the schedule names. A tier this cycle starved gains one on its prior
// count, a tier it judged drops out (so that is what resets the count), and any
// other tier keeps the count it had: a cycle that deferred ran no stage, which
// says nothing about a tier. A tier the schedule no longer names is dropped
// too, since no cycle would ever judge it again and its count could only grow
// (gt-r2e0h).
func tierSweepStarvedCycles(prior map[string]int, results map[string]tierSweepTierResult, starved map[string]bool, stages []tierSweepStage) map[string]int {
	out := map[string]int{}
	for _, st := range stages {
		for _, tier := range st.tiers {
			if _, judged := results[tier]; judged {
				continue
			}
			n := prior[tier]
			if starved[tier] {
				n++
			}
			if n > 0 {
				out[tier] = n
			}
		}
	}
	return out
}

// tierSweepStageJudged reports whether a stage reported a summary line for
// every tier it covers: only then did the stage reach a verdict of its own,
// rather than being cut off before it could print one.
func tierSweepStageJudged(st tierSweepStage, reported map[string]tierSweepTierResult) bool {
	for _, tier := range st.tiers {
		if _, ok := reported[tier]; !ok {
			return false
		}
	}
	return true
}

// tierSweepAllGreen reports whether every tier of every stage the rig's script
// offers came back GREEN, with no stage left unrun. A cycle in which the script
// offered no tier at all judged nothing, so it is not green.
func tierSweepAllGreen(results map[string]tierSweepTierResult, stages []tierSweepStage, notOffered map[string]bool) bool {
	judged := false
	for _, st := range stages {
		for _, tier := range st.tiers {
			if notOffered[tier] {
				// Not part of this rig's gate, so it has no verdict that could
				// hold the green tip back (gt-qgrdy).
				continue
			}
			if results[tier].Verdict != tierSweepGreen {
				return false
			}
			judged = true
		}
	}
	return judged
}

// tierSweepRedCycles is the record's consecutive-red count after one cycle: a
// fully green cycle resets it, a cycle that judged any tier RED adds one, and a
// cycle that judged no RED tier leaves it, since a partial cycle says nothing
// about the tiers it skipped (gt-9duu8b).
func tierSweepRedCycles(prior int, results map[string]tierSweepTierResult, green bool) int {
	if green {
		return 0
	}
	for _, res := range results {
		if res.Verdict == tierSweepRed {
			return prior + 1
		}
	}
	return prior
}

// tierSweepResultStale reports whether a finished result is too old to adopt
// under a stage's freshAfter. A zero freshAfter adopts any result. Once
// freshAfter is set, a result that names no finish time is never trusted as
// newer, and a result finished at or before freshAfter is stale.
func tierSweepResultStale(finished, freshAfter time.Time) bool {
	if freshAfter.IsZero() {
		return false
	}
	return finished.IsZero() || !finished.After(freshAfter)
}

// tierSweepSweptLine is the log line that closes a cycle. The dashboard reads
// it back (parseTierSweepVerdicts), so it has one writer.
func tierSweepSweptLine(rig, sha string, results map[string]tierSweepTierResult, stages []tierSweepStage, elapsed time.Duration) string {
	return fmt.Sprintf("tier_sweep: %s: swept %s (shell %s%s) in %s", rig, shortSHA(sha),
		results["shell"].Verdict, tierSweepVerdictSummary(results, stages),
		elapsed.Round(time.Second))
}

// tierSweepAbortedLine is the log line that closes a cycle that logged "sweep
// started" and then ended without a swept line. The dashboard reads it back
// (tierSweepAbortedRe), so it has one writer; the reason holds no parenthesis.
func tierSweepAbortedLine(rig, sha, reason string) string {
	return fmt.Sprintf("tier_sweep: %s: sweep aborted %s (%s)", rig, shortSHA(sha), reason)
}

// TierSweepAbortedLine renders the aborted line for the cycle on sha, so a
// reader of the daemon log is tested against the line the daemon writes.
func TierSweepAbortedLine(rig, sha, reason string) string {
	return tierSweepAbortedLine(rig, sha, reason)
}

// TierSweepSweptLine renders the swept line for a cycle that planned the given
// stages, each a list of tiers, given the verdict of each tier that ran. A tier
// absent from verdicts did not run. It lets a reader of the daemon log be tested
// against the line the daemon writes rather than a hand-written copy.
func TierSweepSweptLine(rig, sha string, stages [][]string, verdicts map[string]string, elapsed time.Duration) string {
	results := make(map[string]tierSweepTierResult, len(verdicts))
	for tier, v := range verdicts {
		results[tier] = tierSweepTierResult{Verdict: v}
	}
	planned := make([]tierSweepStage, len(stages))
	for i, tiers := range stages {
		planned[i] = tierSweepStage{tiers: tiers}
	}
	return tierSweepSweptLine(rig, sha, results, planned, elapsed)
}

// tierSweepVerdictSummary renders the non-shell verdicts for the cycle log.
func tierSweepVerdictSummary(results map[string]tierSweepTierResult, stages []tierSweepStage) string {
	var parts []string
	for _, st := range stages {
		for _, tier := range st.tiers {
			if tier == "shell" {
				continue
			}
			parts = append(parts, tier+" "+results[tier].Verdict)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return ", " + strings.Join(parts, ", ")
}

// tierSweepWorkDir is the sweep's one fixed worktree for rig, beside the
// landing worker's throwaway worktrees so it is outside the town root (git
// refuses a worktree there).
func (d *Daemon) tierSweepWorkDir(rig string) (string, error) {
	configured := ""
	if c := landingWorkerConfig(d.patrol()); c != nil {
		configured = c.WorkRoot
	}
	root, err := landingWorkRoot(configured, d.config.TownRoot, rig)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "tier-sweep", "wt"), nil
}

// tierSweepFetchBudget is the bound the origin/main fetch runs under: what is
// left of ctx's deadline, or git.RemoteQueryTimeout when the cycle set none. An
// exhausted budget is an error rather than a zero timeout, which git reads as
// "no timeout" (gt-gg9hv.37).
func tierSweepFetchBudget(ctx context.Context) (time.Duration, error) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return git.RemoteQueryTimeout, nil
	}
	budget := time.Until(deadline)
	if budget <= 0 {
		return 0, context.DeadlineExceeded
	}
	return budget, nil
}

// tierSweepCheckout checks sha out detached at the sweep's one fixed path. The
// worktree from an earlier cycle is moved to the new sha rather than recreated,
// so the checkout is reused; anything else at the path is dropped first, because
// a stale tree there would sweep the wrong commit.
func tierSweepCheckout(ctx context.Context, repo, dir, sha string) (func(), error) {
	return tierSweepCheckoutWith(ctx, tierSweepGit(), repo, dir, sha)
}

// tierSweepGitOps is the git surface tierSweepCheckout drives. It is a value
// rather than direct calls so the unit tier, which runs no git, can drive the
// recovery below (gt-9yfgm).
type tierSweepGitOps struct {
	moveTo func(dir, sha string) error
	clean  func(dir string) error
	remove func(repo, dir string) error
	prune  func(repo string) error
	add    func(repo, dir, sha string) error
}

// tierSweepGit is the production surface: the calls tierSweepCheckout makes
// against the rig repository.
func tierSweepGit() tierSweepGitOps {
	return tierSweepGitOps{
		moveTo: func(dir, sha string) error { return git.NewGit(dir).CheckoutDetachForce(sha) },
		clean:  func(dir string) error { return git.NewGit(dir).CleanForceIgnored() },
		remove: func(repo, dir string) error { return git.NewGit(repo).WorktreeRemove(dir, true) },
		prune:  func(repo string) error { return git.NewGit(repo).WorktreePrune() },
		add:    func(repo, dir, sha string) error { return git.NewGit(repo).WorktreeAddDetached(dir, sha) },
	}
}

func tierSweepCheckoutWith(ctx context.Context, g tierSweepGitOps, repo, dir, sha string) (func(), error) {
	// The calls below take no bound of their own: a checkout or worktree add
	// that waits inside git cannot be ended from here, so a check runs before
	// the calls with somewhere to stop, and a checkout that already spent the
	// cycle's budget starts no further step (gt-gg9hv.37).
	check := func() error { return ctx.Err() }
	if err := check(); err != nil {
		return nil, err
	}
	if _, err := os.Stat(dir); err == nil {
		if err := g.moveTo(dir, sha); err == nil {
			// The worktree is reused, so whatever the last cycle built is still
			// in it: checkout --force restores tracked files only, and an
			// ignored leftover (a stale binary, a build cache) can decide the
			// verdict the sweep is about to take. Clean it before the sweep
			// reads anything, and fail the cycle rather than sweep a tree that
			// could not be cleaned (gt-oyrav).
			if err := check(); err != nil {
				return nil, err
			}
			if err := g.clean(dir); err != nil {
				return nil, err
			}
			return func() {}, nil
		}
		// WorktreeRemove drops only a registered worktree, so a directory left
		// at the path by an unclean shutdown survives it and then wedges every
		// add with "already exists". Remove exactly this path - never its
		// parent or a sibling - and re-add the worktree (gt-9yfgm).
		if err := check(); err != nil {
			return nil, err
		}
		if err := g.remove(repo, dir); err != nil {
			if err := check(); err != nil {
				return nil, err
			}
			if err := os.RemoveAll(dir); err != nil {
				return nil, err
			}
		}
		_ = g.prune(repo)
	}
	if err := check(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return nil, err
	}
	if err := g.add(repo, dir, sha); err != nil {
		return nil, err
	}
	return func() {}, nil
}

// tierSweepLocalMainSHA returns the tip of origin/main as the repository last
// fetched it.
func tierSweepLocalMainSHA(repo string) (string, error) {
	sha, err := git.NewGit(repo).Rev("origin/main")
	if err != nil {
		return "", fmt.Errorf("resolving origin/main: %w", err)
	}
	return strings.TrimSpace(sha), nil
}

// tierSweepMainSHA fetches origin/main and returns its tip.
//
// The fetch is bounded by what is left of the cycle's context:
// git.FetchBranch takes no bound and ignores the context, so a remote that
// accepts the connection and then goes silent would hold the cycle — and the
// guard — for good (gt-gg9hv.37). tierSweepFetchBudget reads that bound.
func tierSweepMainSHA(ctx context.Context, repo string) (string, error) {
	budget, err := tierSweepFetchBudget(ctx)
	if err != nil {
		return "", err
	}
	g := git.NewGit(repo)
	if err := g.FetchBranchWithTimeout("origin", "main", budget); err != nil {
		return "", fmt.Errorf("fetching origin/main: %w", err)
	}
	sha, err := g.Rev("origin/main")
	if err != nil {
		return "", fmt.Errorf("resolving origin/main: %w", err)
	}
	return strings.TrimSpace(sha), nil
}

// tierSweepRunStage runs one stage in dir. A stage the runner config moves off
// the host is rendered as a Spec, launched detached and read back from its
// result.json; every other stage runs in dir as its own step.
//
// A stage the config leaves on the host: the shell stage runs as its own step.
// The integration stage is named "test" so land.WithSlot holds the town's
// container-gate slot around it under the sweep's non-gate role: the script's
// inner `gt slot run` calls inherit that role and ride the one hold
// reentrantly.
func (d *Daemon) tierSweepRunStage(ctx context.Context, dir string, st tierSweepStage) tierSweepStageResult {
	spec, offHost, err := d.tierSweepRunnerSpec(st)
	switch {
	case err != nil:
		// A runner the config names but no backend can render is RED: falling
		// back to the host would answer the sweep for a machine the operator
		// moved it off (gt-z4ppb).
		return tierSweepStageResult{output: err.Error() + "\n", exitCode: -1, ran: true, reason: err.Error()}
	case offHost:
		return d.tierSweepRunRunner(ctx, st, spec)
	}
	var buf bytes.Buffer
	cg := d.tierSweepGate(st)
	cg.Out = &buf
	res := cg.Run(ctx, dir)
	if len(res.Steps) == 0 {
		return tierSweepStageResult{exitCode: -1, err: res.Err}
	}
	step := res.Steps[len(res.Steps)-1]
	return tierSweepStageResult{
		output:   buf.String(),
		exitCode: step.ExitCode,
		timedOut: step.TimedOut,
		ran:      true,
		slotWait: step.SlotWait,
	}
}

// tierSweepRunnerRunID names the run a stage starts: the rig, the commit it
// tests and the tiers it runs, and nothing else. A cycle that defers, or a
// daemon that restarts while a run is going, names the same output directory
// again and adopts the run there instead of starting a second engine beside it
// (gt-z4ppb). Every container, network and volume the run makes carries this
// name, so two stages that ran different tiers never remove each other's
// objects.
func tierSweepRunnerRunID(rig, sha string, tiers []string) string {
	return rig + "-" + shortSHA(sha) + "-" + strings.Join(tiers, "-")
}

// tierSweepRunnerSpec returns the Spec a stage renders off-host, and whether
// the runner takes the stage at all. A stage leaves the host only when the
// config names a runner and either starts containers or is the shell stage the
// runner block's Shell opts in: the shell stage otherwise stays on the host. A
// slot stage whose tree ships the rig's own script instead of the Go sweep
// command leaves it too, because cmd/sweep-run makes the same per-tree choice
// the host sweep does and runs that script in the container (gt-rhwx1).
//
// An error is a runner the config names whose Spec cannot be rendered: the
// stage is then RED, never run on the host instead.
func (d *Daemon) tierSweepRunnerSpec(st tierSweepStage) (sweeprunner.Spec, bool, error) {
	cfg := tierSweepRunnerConfig(d.patrol())
	if cfg == nil || !(st.slot || (st.shell && cfg.Shell)) {
		return sweeprunner.Spec{}, false, nil
	}
	image, err := d.tierSweepRunnerImage(cfg)
	if err != nil {
		return sweeprunner.Spec{}, false, err
	}
	runID := tierSweepRunnerRunID(st.rig, st.tested, st.tiers)
	// The runner block's fields come from sweeprunner.ConfigSpec, the one builder
	// the capacity preflight reads too, so the real sweep and its preflight
	// cannot drift (gt-zo7z6e), the CPU request included: the Job asks for the
	// cores the config names, and for the whole share when it names none
	// (gt-o9gx83). Only the stage's own fields are set below.
	spec := sweeprunner.ConfigSpec(cfg)
	// The rig whose sweep runs, and the commit it tests.
	spec.Rig = st.rig
	spec.SHA = st.tested
	// Image is the runner container, resolved from the installed build when the
	// config names none.
	spec.Image = image
	// Tiers are the stage's own; OutDir is where its result.json and logs land,
	// a directory per rig and run under the configured output root.
	spec.Tiers = append([]string(nil), st.tiers...)
	spec.OutDir = filepath.Join(cfg.OutputRoot, st.rig, runID)
	// RepoDir is the bare repository, mounted read-only, and Snapshot is the
	// mirror the Kubernetes backend copies into its sync pod.
	spec.RepoDir = constants.RigBareRepoPath(filepath.Join(d.config.TownRoot, st.rig))
	spec.Snapshot = filepath.Join(d.config.TownRoot, ".runtime", "sweep-repo", st.rig+".git")
	// RunID names the run from the rig, commit and tiers, so a restarted cycle
	// adopts the same output directory instead of starting a second run.
	spec.RunID = runID
	// In a pod with no kubeconfig naming the context, the kubectl steps use the
	// service account (gt-2by0ke).
	spec.InCluster = d.sweepInCluster(cfg.Context)
	if err := spec.Validate(); err != nil {
		return sweeprunner.Spec{}, false, err
	}
	return spec, true, nil
}

// sweepInCluster decides once per Spec whether the sweep's kubectl steps use the
// pod's service account, and logs the decision once, not per call.
func (d *Daemon) sweepInCluster(context string) bool {
	decide := d.sweepInClusterFn
	if decide == nil {
		decide = sweeprunner.HostInClusterWithoutContext
	}
	if !decide(context) {
		return false
	}
	d.sweepInClusterLog.logf(d.logger.Printf, "sweep-in-cluster", "sweep runner: in-cluster, context %s not used", context)
	return true
}

// tierSweepRunnerConfig returns the runner block the sweep's config names, or
// nil when the tiers run on the host.
func tierSweepRunnerConfig(patrols *DaemonPatrolConfig) *config.TierSweepRunnerConfig {
	if patrols == nil || patrols.Patrols == nil || patrols.Patrols.TierSweep == nil {
		return nil
	}
	return patrols.Patrols.TierSweep.Runner
}

// polecatImageTrimContextEnv names the engine the polecat-image plugin trims
// beside the default one (gt-bxp17).
const polecatImageTrimContextEnv = "POLECAT_IMAGE_TRIM_CONTEXT"

// polecatImageTrimContext is the Docker context the polecat-image plugin trims
// beside the default engine: the sweep runner's context when the sweep runs on
// an engine of its own, so the images the sweep loads are trimmed where they
// land (gt-bxp17). Empty when the tiers run on the host; the caller also
// checks that the sweep is on.
func polecatImageTrimContext(patrols *DaemonPatrolConfig) string {
	runner := tierSweepRunnerConfig(patrols)
	if runner == nil {
		return ""
	}
	switch runner.Backend {
	case config.TierSweepRunnerDocker, config.TierSweepRunnerKubernetes:
		return runner.Context
	}
	return ""
}

// PolecatImageTrimEnv is the environment entry that makes the installer's
// image trim cover the tier sweep's Docker context: one "KEY=context" element,
// or nil when no entry applies (the tier_sweep patrol is not active, or its
// context is empty). A context that is not a valid Docker context name is an
// error naming it and returns a nil slice.
//
// The patrol counts as active here from cfg alone (its block present and
// enabled); a caller holding the daemon's disabled list or container mode
// applies that rule before calling.
//
// The function applies no activity rule itself: disabledPatrols and
// container_off are not read here. TestWithPolecatImageTrimContextHonoursContainerOff
// pins that the caller applies them.
func PolecatImageTrimEnv(cfg *DaemonPatrolConfig) ([]string, error) {
	if !IsPatrolEnabled(cfg, "tier_sweep") {
		return nil, nil
	}
	name := polecatImageTrimContext(cfg)
	if name == "" {
		return nil, nil
	}
	if !polecatimage.ContextName(name) {
		return nil, fmt.Errorf("tier_sweep runner context %q is not one Docker context name; the polecat-image plugin will not trim it", name)
	}
	return []string{polecatImageTrimContextEnv + "=" + name}, nil
}

// withPolecatImageTrimContext names the engine the polecat-image plugin trims
// beside the default engine in the installer's environment, and nowhere else:
// the installer passes its environment to the plugin, so the value reaches
// that run without every session the daemon spawns inheriting it (gt-bxp17).
// A refused context keeps every tag rather than reaching docker's argv, and is
// named in the log.
func (d *Daemon) withPolecatImageTrimContext(env []string) []string {
	if !d.isPatrolActive("tier_sweep") {
		return env
	}
	entry, err := PolecatImageTrimEnv(d.patrol())
	if err != nil {
		d.logger.Printf("%v", err)
		return env
	}
	if entry == nil {
		return env
	}
	env = slices.DeleteFunc(env, func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return k == polecatImageTrimContextEnv
	})
	return append(env, entry...)
}

// tierSweepRunnerImage is the image a run's containers use. A valid runner image
// file wins: its digest reference is used as named, over the pin and over
// image_registry. Otherwise it is the pin the config names, or, when it names
// none or asks for the installed build, the polecat image make polecat-image
// publishes at the installed gt's build revision. With image_registry set, that
// installed image is named inside the registry, and a pin is always used as
// named, never inside the registry (gt-gg9hv.26). An installed build the binary
// records no usable revision for cannot name an image, and an unnameable image
// is an error: guessing one would run a tree no build produced (gt-c3sue).
func (d *Daemon) tierSweepRunnerImage(cfg *config.TierSweepRunnerConfig) (string, error) {
	if image, follows := d.tierSweepResolveRunnerImage(cfg); !follows {
		return image, nil
	}
	rev := strings.TrimSpace(d.buildCommit())
	switch {
	case rev == "" || rev == "unknown":
		return "", errors.New("runner.image follows the installed build, but the installed gt records no build commit; rebuild gt with make build")
	case len(rev) >= tierSweepFullCommitLen:
		return "", fmt.Errorf("runner.image follows the installed build, but the installed gt records a full-length build commit (%d characters) that make polecat-image never tagged; install gt with make install", len(rev))
	}
	// The recorded revision is the tag verbatim: make embeds the stamp in the
	// installed gt (COMMIT) and names the image with the same stamp (POLE_TAG),
	// both the first buildstamp.Len characters of the full sha, so the length is
	// already fixed in both and does not depend on git's object count (gt-ian66).
	if registry := cfg.ImageRegistry; registry != "" {
		return registry + "/" + tierSweepPolecatImage + ":" + rev, nil
	}
	return tierSweepPolecatImage + ":" + rev, nil
}

// tierSweepRunnerImageFollowsInstalled reports whether image asks the sweep to
// follow the installed gt's build rather than pin one: empty is what a config
// that never named an image carries, and installed is the word that asks for
// it (gt-c3sue).
func tierSweepRunnerImageFollowsInstalled(image string) bool {
	return image == "" || image == config.TierSweepRunnerInstalledImage
}

// tierSweepResolveRunnerImage is the one answer to what a run's image is and
// whether it follows the installed build: tierSweepRunnerImage and
// tierSweepEnsureRunnerImage both ask it, so they cannot disagree. A valid
// runner image file is a pin, used as named, so it does not follow the
// installed build. Otherwise the answer is the configured image's own.
func (d *Daemon) tierSweepResolveRunnerImage(cfg *config.TierSweepRunnerConfig) (image string, followsInstalled bool) {
	if image, ok := d.tierSweepRunnerImageFile(); ok {
		return image, false
	}
	return cfg.Image, tierSweepRunnerImageFollowsInstalled(cfg.Image)
}

// tierSweepRunnerImageFile reads the runner image file and returns the digest
// reference it holds. A missing file is silent. A file that cannot be read, is
// empty, or does not hold a digest reference is not used, and the run falls back
// to the settings. The reason is logged once per path, until the file is valid
// or gone again (gt-6u0k8x).
func (d *Daemon) tierSweepRunnerImageFile() (string, bool) {
	path := d.tierSweepSeams.runnerImageFile
	if path == "" {
		path = tierSweepPolecatImageFile
	}
	read := d.tierSweepSeams.readImageFile
	if read == nil {
		read = os.ReadFile
	}
	data, err := read(path)
	if errors.Is(err, fs.ErrNotExist) {
		d.tierSweepImageFileLast.Delete(path)
		return "", false
	}
	image := strings.TrimSpace(string(data))
	var reason string
	switch {
	case err != nil:
		reason = fmt.Sprintf("cannot be read: %v", err)
	case image == "":
		reason = "is empty"
	case !tierSweepIsDigestRef(image):
		reason = "does not hold a digest reference (repo@sha256:<64 hex>)"
	}
	if reason == "" {
		d.tierSweepImageFileLast.Delete(path)
		return image, true
	}
	if last, _ := d.tierSweepImageFileLast.Swap(path, reason); last != reason {
		d.logger.Printf("tier_sweep: runner image file %s %s; using runner.image instead", path, reason)
	}
	return "", false
}

// tierSweepImageRepoRE is the repository shape a digest reference may name. It
// starts with a letter or digit, so the reference cannot read as a docker flag
// where it reaches the docker argv.
var tierSweepImageRepoRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._:/-]*$`)

// tierSweepIsDigestRef reports whether ref is a registry reference pinned by
// digest: a repository, then @sha256: and 64 lowercase hex.
func tierSweepIsDigestRef(ref string) bool {
	at := strings.LastIndex(ref, "@")
	return at > 0 && tierSweepImageRepoRE.MatchString(ref[:at]) && imagevalues.ValidDigest(ref[at+1:])
}

// tierSweepEnsureRunnerImage makes sure a run's image is in the sweep engine
// before the run starts. Only an image that follows the installed build is
// ensured: an explicit pin is the operator's and is used as it always was.
// A missing image is loaded from the default engine, where make polecat-image
// publishes it, because the sweep engine is another Docker engine that no
// build writes to (gt-c3sue).
//
// The engine is the one the run's context names, on both backends: a
// Kubernetes cluster on the Docker runtime runs its pods from that engine's
// images, so it gets the same presence check and the same save-and-load the
// Docker backend does (gt-uv611).
//
// With an image_registry set, the installed image is checked in the registry
// instead (see tierSweepRunnerImage). A valid runner image file is a pin, so
// the image it names is neither checked nor loaded (gt-6u0k8x).
//
// It returns the commands' combined output for the stage log, and an error
// when the image could not be confirmed or loaded. An image the daemon cannot
// confirm is never assumed present, and a load that fails is never answered
// with an older image.
func (d *Daemon) tierSweepEnsureRunnerImage(ctx context.Context, spec sweeprunner.Spec) (string, error) {
	cfg := tierSweepRunnerConfig(d.patrol())
	if cfg == nil {
		return "", nil
	}
	if _, follows := d.tierSweepResolveRunnerImage(cfg); !follows {
		return "", nil
	}
	budget := d.tierSweepSeams.imageBudget
	if budget == 0 {
		budget = tierSweepRunnerImageBudget
	}
	ensureCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()

	// The registry is asked instead of the engine (gt-gg9hv.26).
	if cfg.ImageRegistry != "" {
		return "", d.tierSweepRegistryImageCheck(ensureCtx, cfg.ImageRegistry, spec.Image)
	}

	present, out, err := d.tierSweepRunnerImagePresent(ensureCtx, spec)
	if err != nil || present {
		return out, err
	}
	// Only the load is serialized: a second sweep, or the daemon an install
	// restarted, waits here instead of starting a second save|load beside the
	// one already going (gt-c3sue).
	release, err := d.tierSweepRunnerImageLock(ensureCtx)
	if err != nil {
		return out, err
	}
	defer release()
	// The image may have arrived while this call waited for the lock.
	present, out, err = d.tierSweepRunnerImagePresent(ensureCtx, spec)
	if err != nil || present {
		if err == nil {
			d.logger.Printf("tier_sweep: %s: %s was loaded into the %s engine while this sweep waited", spec.Rig, spec.Image, spec.Context)
		}
		return out, err
	}
	d.logger.Printf("tier_sweep: %s: loading %s from the default engine into the %s engine", spec.Rig, spec.Image, spec.Context)
	return d.tierSweepLoadRunnerImage(ensureCtx, spec)
}

// tierSweepRunnerImagePresent reports whether image is in the sweep engine, and
// returns the failing command's output when the engine cannot be asked. An
// engine that cannot be read is an error, never "missing" or "present": both
// answers would start a run on a guess (gt-c3sue).
func (d *Daemon) tierSweepRunnerImagePresent(ctx context.Context, spec sweeprunner.Spec) (bool, string, error) {
	cmd := exec.CommandContext(ctx, "docker", "--context", spec.Context, "image", "ls", "--quiet", spec.Image) //nolint:gosec // G204: fixed program, argv built from a validated Spec, run directly and never through a shell
	stdout, stderr, err := d.runCmd(cmd)
	if err != nil {
		return false, string(stderr), fmt.Errorf("looking for %s in the %s engine: %w", spec.Image, spec.Context, err)
	}
	return strings.TrimSpace(string(stdout)) != "", "", nil
}

// tierSweepManifestAccept asks for every manifest type the registry may hold
// for a tag, so the tag is found whichever type the build pushed it as.
const tierSweepManifestAccept = "application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json"

// tierSweepRegistryRepoRE and tierSweepRegistryTagRE are the repository and tag
// shapes the OCI distribution spec allows. The tag and repository reach the
// request path, so they are checked before they are spliced into it.
var (
	tierSweepRegistryRepoRE = regexp.MustCompile(`^[a-z0-9]+(?:[._-][a-z0-9]+)*(?:/[a-z0-9]+(?:[._-][a-z0-9]+)*)*$`)
	tierSweepRegistryTagRE  = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
)

// tierSweepRegistryImageCheck asks the runner image registry whether image's
// tag is there, with a HEAD of its manifest. image is named inside registry, as
// tierSweepRunnerImage names it. 200 is present and 404 is missing, which is an
// error: the sweep cannot publish a tag, so the error names the image and the
// publish step. Any other answer, and a call that fails, are errors too, never
// present or missing (gt-gg9hv.26).
func (d *Daemon) tierSweepRegistryImageCheck(ctx context.Context, registry, image string) error {
	repo, tag, ok := tierSweepSplitRegistryImage(registry, image)
	if !ok {
		return fmt.Errorf("runner image %s is not named inside the image registry %s", image, registry)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, config.ImageRegistryBase(registry)+"/v2/"+repo+"/manifests/"+tag, nil)
	if err != nil {
		return fmt.Errorf("asking the image registry %s for %s: %w", registry, image, err)
	}
	req.Header.Set("Accept", tierSweepManifestAccept)
	client := d.tierSweepSeams.registry
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("asking the image registry %s for %s: %w", registry, image, err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusNotFound:
		return fmt.Errorf("runner image %s is not in the image registry %s: run make polecat-image, then push it to the registry at the daemon's commit; the sweep cannot publish it", image, registry)
	default:
		return fmt.Errorf("asking the image registry %s for %s: HTTP %d, want 200 or 404", registry, image, resp.StatusCode)
	}
}

// tierSweepSplitRegistryImage returns the repository and tag of image when it is
// named inside registry as "<registry>/<repo>:<tag>", and false when it is not
// or when either part is not a shape the registry accepts.
func tierSweepSplitRegistryImage(registry, image string) (repo, tag string, ok bool) {
	rest, found := strings.CutPrefix(image, registry+"/")
	if !found {
		return "", "", false
	}
	repo, tag, found = strings.Cut(rest, ":")
	if !found || !tierSweepRegistryRepoRE.MatchString(repo) || !tierSweepRegistryTagRE.MatchString(tag) {
		return "", "", false
	}
	return repo, tag, true
}

// tierSweepRunnerImageLockPath is the town's lock for loading the runner image
// into the sweep engine: one file, so a daemon restart and the daemon that was
// already loading meet here rather than in two docker saves at once.
func tierSweepRunnerImageLockPath(townRoot string) string {
	return filepath.Join(constants.TownRuntimePath(townRoot), "tier-sweep", "runner-image.lock")
}

// tierSweepRunnerImageLock takes the town's runner-image lock, waiting for a
// load already going to finish. It returns the release, which the caller runs
// once the image is in the engine.
func (d *Daemon) tierSweepRunnerImageLock(ctx context.Context) (func(), error) {
	path := tierSweepRunnerImageLockPath(d.config.TownRoot)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("creating the runner image lock directory: %w", err)
	}
	lock := flock.New(path)
	// TryLockContext answers with the context's error when the wait ends
	// without the lock, so a load still going is a wait that ran out.
	if _, err := lock.TryLockContext(ctx, 250*time.Millisecond); err != nil {
		return nil, fmt.Errorf("another sweep's runner image load did not finish: %w", err)
	}
	return func() { _ = lock.Unlock() }, nil
}

// tierSweepRunnerImageStream is the write half docker save writes into. It
// closes started on the first write, so the load half starts only once save
// has output to hand it, and the two commands are ordered without a shell.
type tierSweepRunnerImageStream struct {
	w       io.Writer
	once    sync.Once
	started chan struct{}
}

// Write hands the bytes to the pipe and closes started on the first one, which
// is what lets the load start only once save has output to give it.
func (s *tierSweepRunnerImageStream) Write(p []byte) (int, error) {
	s.once.Do(func() { close(s.started) })
	return s.w.Write(p)
}

// tierSweepLoadRunnerImage copies image from the default engine into the sweep
// engine: docker save streams it on stdout and docker load reads it on stdin,
// both through the daemon's command runner. The pipe is closed from whichever
// step ends first, so a load that dies cannot leave save blocked on a writer
// nobody reads. It returns the two commands' output; the error names the step,
// never its captured output.
func (d *Daemon) tierSweepLoadRunnerImage(ctx context.Context, spec sweeprunner.Spec) (string, error) {
	pr, pw := io.Pipe()
	stream := &tierSweepRunnerImageStream{w: pw, started: make(chan struct{})}
	type saveResult struct {
		stderr []byte
		err    error
	}
	saveDone := make(chan saveResult, 1)
	go func() {
		completed := false
		defer d.recoverPatrolPanic("tier_sweep")
		defer func() {
			// A panic in runCmd or the stream write skips the answer the caller
			// waits for: answer it, and close the pipe so the load does not block.
			if !completed {
				_ = pw.Close()
				saveDone <- saveResult{err: errors.New("docker save did not finish")}
			}
		}()
		cmd := exec.CommandContext(ctx, "docker", "save", spec.Image) //nolint:gosec // G204: fixed program, argv built from a validated Spec, run directly and never through a shell
		cmd.Stdout = stream
		_, stderr, err := d.runCmd(cmd)
		// The stream ends on EOF, not with the save's error: a save that failed
		// still handed over the bytes it wrote, and the load reads them and
		// judges its own input. The save's error is judged here unless the load
		// failed too, whose error then came from that truncated input.
		_ = pw.Close()
		saveDone <- saveResult{stderr: stderr, err: err}
		completed = true
	}()

	var out strings.Builder
	var save saveResult
	saved := false
	select {
	case <-stream.started:
	case save = <-saveDone:
		saved = true
		out.Write(save.stderr)
	}
	if saved && save.err != nil {
		// The image was never streamed, so there is nothing to load: the save
		// step's failure is the stage's, named with the engine that gave it.
		return out.String(), fmt.Errorf("saving %s from the default engine: %w", spec.Image, save.err)
	}

	loadCmd := exec.CommandContext(ctx, "docker", "--context", spec.Context, "load") //nolint:gosec // G204: fixed program, argv built from a validated Spec, run directly and never through a shell
	loadCmd.Stdin = pr
	loadOut, loadStderr, loadErr := d.runCmd(loadCmd)
	// A load that ended early stops reading, which unblocks a save still
	// writing into the pipe.
	_ = pr.CloseWithError(loadErr)
	if !saved {
		save = <-saveDone
		out.Write(save.stderr)
	}
	out.Write(loadOut)
	out.Write(loadStderr)

	switch {
	case loadErr != nil:
		// The load's verdict comes first: closing the read half is what ends a
		// save still writing, so its error there is that close, not the cause.
		return out.String(), fmt.Errorf("loading %s into the %s engine: %w", spec.Image, spec.Context, loadErr)
	case save.err != nil:
		return out.String(), fmt.Errorf("saving %s from the default engine: %w", spec.Image, save.err)
	}
	return out.String(), nil
}

// tierSweepRunnerRecordName is the launch record's name in the run's output
// directory, beside result.json. A launch writes it once the run is going, and
// its teardown removes it; the next cycle reads it to tell a run that is still
// going from a directory nothing is writing (gt-z4ppb).
const tierSweepRunnerRecordName = "launch.json"

// tierSweepRunnerRecord is what a launch leaves in the run's output directory:
// the run it started and when. The start is the origin its budget is measured
// from, so a cycle that adopts an adopted run's own wait is never restarted.
type tierSweepRunnerRecord struct {
	RunID   string    `json:"run_id"`
	Started time.Time `json:"started"`
}

// tierSweepWriteRunnerRecord records a started run in dir. It is written whole
// by rename, so a reader sees a record or none (gt-z4ppb).
func tierSweepWriteRunnerRecord(dir string, rec tierSweepRunnerRecord) error {
	if rec.RunID == "" || rec.Started.IsZero() {
		return errors.New("the launch record names no run")
	}
	path := filepath.Join(dir, tierSweepRunnerRecordName)
	if err := atomicfile.WriteJSON(path, rec); err != nil {
		return fmt.Errorf("writing %s: %w", path, err)
	}
	return nil
}

// tierSweepReadRunnerRecord reads dir's launch record. A missing one is
// fs.ErrNotExist, which the stage reads as "nothing was launched here"; one it
// cannot decode is an error, because an unreadable record must not read as "no
// run": that would start a second engine beside a live one (gt-z4ppb).
func tierSweepReadRunnerRecord(dir string) (tierSweepRunnerRecord, error) {
	path := filepath.Join(dir, tierSweepRunnerRecordName)
	data, err := os.ReadFile(path) //nolint:gosec // G304: the daemon's own run output directory
	if err != nil {
		return tierSweepRunnerRecord{}, err
	}
	var rec tierSweepRunnerRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return tierSweepRunnerRecord{}, fmt.Errorf("reading %s: %w", path, err)
	}
	if rec.RunID == "" || rec.Started.IsZero() {
		return tierSweepRunnerRecord{}, fmt.Errorf("reading %s: the record names no run", path)
	}
	return rec, nil
}

// tierSweepLaunch is what starting one rendered run reported: the start steps'
// combined output and the status of the step that failed, the function that
// takes the run down (nil when nothing was made), and the error that stopped
// it starting at all.
type tierSweepLaunch struct {
	output   string
	exitCode int
	stop     func()
	err      error
	// declined is true for a launch the capacity preflight refused: nothing was
	// created and the launcher has logged why, so the stage does not run and the
	// cycle defers rather than judging the tree RED (gt-gg9hv.38).
	declined bool
}

// tierSweepRunRunner runs one stage through the runner: it starts the rendered
// run detached, polls the run's output directory for result.json until the
// stage's budget passes, and folds the tiers the result names into the stage's
// output in the shape the cycle already reads. The record, the log and the
// attention items then come from the same code a host stage's do.
//
// A backend whose result stays on its engine is asked, on each poll, whether the
// run has ended; once it has, the poll copies result.json out to the same
// directory before it reads it (tierSweepRunnerCollect).
//
// The run outlives a cycle that ends its wait, and a cycle that finds a run in
// its directory adopts it rather than starting a second engine beside it. The
// directory is named after what the run tests (tierSweepRunnerRunID), so a
// deferral or a daemon restart arrives at the same one: a result there is
// folded without a launch, a launch record younger than the stage budget is
// waited on, and one older than it is a run that died with its daemon, removed
// and replaced (gt-z4ppb).
//
// A launch that failed, a budget that passed with no result, and a result the
// daemon cannot read are all RED with tierSweepRunnerNoResult, never GREEN. An
// adopted run whose ended Job leaves no result is dropped and launched once
// more, so a restart does not record RED for a run nothing tested (gt-23heja).
// The run starts its own engine, so the stage takes no container-gate slot:
// this path builds no gate and no step, and the stage handed to it has its slot
// flag cleared.
func (d *Daemon) tierSweepRunRunner(ctx context.Context, st tierSweepStage, spec sweeprunner.Spec) tierSweepStageResult {
	st.slot = false
	// The stage budget is measured from here: the image load and the first
	// launch spend part of it before a foreign Job's wait begins (gt-pihhr4).
	stageStart := d.clk().Now()
	// A stage that asked for no tier can fold nothing, and a run started for
	// it would write a result refusing to convert: RED before anything runs
	// (gt-z4ppb).
	if len(st.tiers) == 0 {
		return tierSweepRunnerNoResultStage(tierSweepLaunch{exitCode: -1}, errors.New("no tiers asked for"), false)
	}
	// The run writes its result and logs here, and the container mounts the
	// directory: it has to exist before the run starts.
	if err := os.MkdirAll(spec.OutDir, 0o700); err != nil {
		return tierSweepRunnerNoResultStage(tierSweepLaunch{exitCode: -1}, fmt.Errorf("creating the run's output directory: %w", err), false)
	}
	// stop takes the run down once this stage has a verdict about it, and only
	// then: a cycle that ends the wait early leaves the run going in its
	// containers, which is what the next cycle adopts (gt-z4ppb).
	stop := func() { d.tierSweepRunnerStop(ctx, spec) }
	var started tierSweepLaunch

	// A result already in the run's directory answers this stage with no
	// launch, unless it finished at or before the stage's freshAfter: then the
	// run that left it is taken down, its directory is reset, and this stage
	// launches a fresh run (gt-fmlzbk).
	if res, err := sweeprunner.Read(spec.OutDir, spec.Rig, spec.SHA); err == nil {
		if !tierSweepResultStale(res.Finished, st.freshAfter) {
			stop()
			return d.tierSweepRunnerStageResult(st, spec, res, started, stageStart)
		}
		stop()
		d.tierSweepKeepRedRun(spec, res, d.tierSweepKeepMove())
		if err := d.tierSweepResetRun(spec.OutDir); err != nil {
			return tierSweepRunnerNoResultStage(started, err, false)
		}
		d.logger.Printf("tier_sweep: %s: discarding the stale result for %s; launching a fresh run", spec.Rig, shortSHA(spec.SHA))
	} else if !errors.Is(err, fs.ErrNotExist) {
		// The file is there and is not a result this run can use, and results
		// are published by rename: nothing will rewrite it, so the verdict is
		// this one, taken now rather than at the budget.
		stop()
		return tierSweepRunnerNoResultStage(started, err, false)
	}

	// A launch record for this same run means a cycle already started it, and
	// the start its budget is measured from is the record's, not this cycle's.
	var wait time.Duration
	rec, err := tierSweepReadRunnerRecord(spec.OutDir)
	switch {
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		// A record the daemon cannot read must not read as "no run": that
		// would start a second engine beside one that may be going.
		stop()
		return tierSweepRunnerNoResultStage(started, err, false)
	case err == nil && rec.RunID == spec.RunID:
		if remaining := rec.Started.Add(st.budget).Sub(d.clk().Now()); remaining > 0 {
			wait = min(remaining, st.budget)
		} else {
			// The run outlived its own budget with no result to show: it is
			// dead with the daemon that started it, so this stage removes what
			// it left and starts its own.
			d.logger.Printf("tier_sweep: %s: run %s outlived its %s budget with no result; removing it", spec.Rig, spec.RunID, st.budget)
			stop()
		}
	}

	// A wait above zero came from the run's launch record, so this cycle
	// adopted a run another started (gt-23heja).
	adopted := wait > 0
	if wait == 0 {
		// An image that follows the installed build is put in the sweep engine
		// before anything starts: a run whose image is not there fails in its
		// first seconds, and a load that fails is the stage's verdict, never a
		// run against an older image (gt-c3sue).
		if out, err := d.tierSweepEnsureRunnerImage(ctx, spec); err != nil {
			if ctx.Err() != nil {
				return tierSweepStageResult{exitCode: -1, err: ctx.Err()}
			}
			return tierSweepRunnerNoResultStage(tierSweepLaunch{exitCode: -1, output: out}, err, false)
		}
		launch := d.tierSweepSeams.launch
		if launch == nil {
			launch = d.tierSweepLaunchRunner
		}
		started = launch(ctx, st, spec)
		if started.stop != nil {
			stop = started.stop
		}
		// The wait for a foreign Job ends at the stage budget measured from
		// stageStart, so what the image load and the first launch spent is not
		// granted again (gt-pihhr4).
		started = d.tierSweepWaitForActiveJob(ctx, st, spec, launch, started, st.budget-d.clk().Now().Sub(stageStart))
		// A running Job of the rig that outlived the stage budget is not this
		// run's to take down, and nothing was applied: the stage defers with no
		// verdict, so the cycle is retried rather than recorded RED (gt-pihhr4).
		// A cycle canceled while it waited defers the same way. A launch that
		// went ahead is not judged here, so its record is still written below.
		var busy *sweeprunner.ActiveJob
		if errors.As(started.err, &busy) {
			if ctx.Err() != nil {
				return tierSweepStageResult{exitCode: -1, err: ctx.Err()}
			}
			d.tierSweepBusyEscalate(spec.Rig, busy.Name, st.budget)
			d.logger.Printf("tier_sweep: %s: sweep job %s is still running after %s; deferring the cycle, the next run is due %s (no verdict recorded)",
				spec.Rig, busy.Name, st.budget, d.clk().Now().Add(tierSweepInterval(d.patrol())).Format(time.RFC3339))
			return tierSweepStageResult{exitCode: -1, err: busy}
		}
		// The launch got past the foreign Job, so the escalation raised for one
		// that held the rig before is closed (gt-pihhr4).
		d.tierSweepBusyClear(spec.Rig)
		// A guard whose read failed answered nothing: no decline stands, no
		// verdict is taken, and nothing was applied, so there is nothing to
		// take down. The cycle defers, one line an hour while the reason
		// stands, and the rig's attention item stands with it (gt-gg9hv.56).
		var unreadable *sweeprunner.GuardUnreadable
		if errors.As(started.err, &unreadable) {
			d.tierSweepGuardReads.set(spec.Rig, unreadable)
			d.tierSweepPriorityLog.Clear()
			if d.tierSweepGuardLog.Report(d.clk().Now(), unreadable.Line()) {
				d.logger.Printf("%s", unreadable.Line())
			}
			return tierSweepStageResult{exitCode: -1, err: unreadable}
		}
		if started.declined {
			// Nothing was created and nothing was learned about the tree, so
			// the cycle defers instead of recording a RED verdict and a bead.
			// The launcher logged the figures; this line stays short so they
			// are one an hour, not one a heartbeat (gt-gg9hv.38).
			return tierSweepStageResult{exitCode: -1, err: errors.New("the capacity preflight declined the launch")}
		}
		if started.err != nil {
			stop()
			// A preflight that declined the launch learned nothing about the
			// tree and attempted nothing: the cycle defers and retries, and the
			// line naming the cause is logged at most once an hour while it
			// stands (gt-gg9hv.39).
			var decline *sweeprunner.PriorityDecline
			if errors.As(started.err, &decline) {
				if d.tierSweepPriorityLog.Report(d.clk().Now(), decline.Line()) {
					d.logger.Printf("%s", decline.Line())
				}
				return tierSweepStageResult{exitCode: -1, err: decline}
			}
			// Anything else was refused after the preflight passed, so no
			// decline stands: a decline that comes back logs at once.
			d.tierSweepPriorityLog.Clear()
			return tierSweepRunnerNoResultStage(started, started.err, false)
		}
		// The launch got past the preflight: the next decline is a new one.
		d.tierSweepPriorityLog.Clear()
		// The record is what the next cycle reads to adopt this run: the run id,
		// and the start its budget is measured from.
		if err := tierSweepWriteRunnerRecord(spec.OutDir, tierSweepRunnerRecord{RunID: spec.RunID, Started: d.clk().Now()}); err != nil {
			// Without it the next cycle starts a second engine beside this one,
			// so the run is taken down rather than left unrecorded.
			stop()
			return tierSweepRunnerNoResultStage(started, fmt.Errorf("writing the run's launch record: %w", err), false)
		}
		wait = st.budget
	}

	// The stage's own budget bounds the wait for the result, apart from the
	// cycle's: the two end the wait differently. A budget that passes with no
	// result judged nothing, so it is RED; a cycle that ends the wait learned
	// nothing about the tree, so the cycle defers and retries.
	newBudget := d.tierSweepSeams.budgetTimer
	if newBudget == nil {
		newBudget = func(wait time.Duration) (<-chan time.Time, func()) {
			timer := time.NewTimer(wait)
			return timer.C, func() { timer.Stop() }
		}
	}
	budget, stopBudget := newBudget(wait)
	defer stopBudget()
	interval := d.tierSweepSeams.pollInterval
	if interval == 0 {
		interval = tierSweepRunnerPollInterval
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	// statusErr is the status read that failed on the last look, nil once a look
	// reads the status: the budget names it when it judges a run that never ended.
	var statusErr error
	// progressLogged is set once a failed progress copy is logged, so a run that
	// keeps failing it says so once rather than on every poll.
	var progressLogged bool
	// progressFailures counts consecutive failed progress copies: a good copy
	// resets it to zero, and a poll that does not call the copy leaves it as it is.
	var progressFailures int
	// sidecarLogged is set once a failed sidecar read is logged, so a run that
	// keeps failing it says so once rather than on every poll.
	var sidecarLogged bool
	for {
		res, err := sweeprunner.Read(spec.OutDir, spec.Rig, spec.SHA)
		if err == nil {
			stop()
			return d.tierSweepRunnerStageResult(st, spec, res, started, stageStart)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			stop()
			return tierSweepRunnerNoResultStage(started, err, false)
		}
		// The engine may have ended the run with its result still on the engine:
		// bring it to the host before the next look.
		copied, err := d.tierSweepRunnerCollect(ctx, spec)
		statusErr = nil
		if err != nil {
			if ctx.Err() != nil {
				return tierSweepStageResult{exitCode: -1, err: ctx.Err()}
			}
			// A status read that fails says nothing about a run that may be going
			// well, so the wait goes on and the next look asks again. The budget
			// judges a run that never shows a result.
			if !errors.Is(err, errTierSweepStatusUnread) {
				stop()
				return tierSweepRunnerNoResultStage(started, err, false)
			}
			statusErr = err
		}
		if copied {
			// The copy is on the host now, so it is read without waiting for the
			// next tick.
			res, err := sweeprunner.Read(spec.OutDir, spec.Rig, spec.SHA)
			if err == nil {
				stop()
				return d.tierSweepRunnerStageResult(st, spec, res, started, stageStart)
			}
			// An adopted run whose ended Job leaves no result was lost with the
			// daemon that started it: drop it and launch it once more (gt-23heja).
			if tierSweepRunLost(adopted, err) {
				if derr := d.tierSweepDropLostRun(spec, stop); derr != nil {
					return tierSweepRunnerNoResultStage(started, derr, false)
				}
				return d.tierSweepRunRunner(ctx, st, spec)
			}
			// The copy wrote nothing for a run this stage launched: that is RED,
			// not another copy.
			stop()
			return tierSweepRunnerNoResultStage(started, err, false)
		}
		// A run still going (its status read succeeded and nothing was copied) has
		// its progress record copied out on each poll, and its dind sidecar's
		// cgroup read. Two failed progress copies in a row are logged once for the
		// run; a single one logs nothing. Either changes nothing: the wait's
		// outcome is still the result's.
		if err == nil {
			if perr := d.tierSweepRunnerProgress(ctx, spec); perr != nil {
				progressFailures++
				if progressFailures >= 2 && !progressLogged {
					progressLogged = true
					d.logger.Printf("tier_sweep: %s: reading run %s's progress failed: %v", spec.Rig, spec.RunID, perr)
				}
			} else {
				progressFailures = 0
			}
			if serr := d.tierSweepRunnerSidecar(ctx, spec); serr != nil && !sidecarLogged {
				sidecarLogged = true
				d.logger.Printf("tier_sweep: %s: reading run %s's dind cgroup failed: %v", spec.Rig, spec.RunID, serr)
			}
		}
		select {
		case <-budget:
			stop()
			why := fmt.Errorf("no result in %s after %s", spec.OutDir, st.budget)
			if statusErr != nil {
				why = fmt.Errorf("%w; the last status read failed: %w", why, statusErr)
			}
			return tierSweepRunnerNoResultStage(started, why, true)
		case <-ctx.Done():
			// The cycle's own deadline ended the wait. The run keeps going in
			// its containers, so nothing was learned about the tree: the stage
			// did not run, and the cycle defers it. Its teardown is not run.
			return tierSweepStageResult{exitCode: -1, err: ctx.Err()}
		case <-tick.C:
		}
	}
}

// tierSweepWaitForActiveJob holds a launch that a running sweep Job of the rig
// refused, for the wait it is given: the rest of the stage budget, measured from
// stage start. The Job reads the repo claim this run would rewrite, so nothing is
// applied while it runs; the launch is asked again on each poll tick, which
// applies the run once the Job has ended. A launch that is refused for another
// reason, or that the budget or the cycle's context ends, is returned as it
// stands for the caller to judge.
func (d *Daemon) tierSweepWaitForActiveJob(ctx context.Context, st tierSweepStage, spec sweeprunner.Spec, launch func(context.Context, tierSweepStage, sweeprunner.Spec) tierSweepLaunch, started tierSweepLaunch, wait time.Duration) tierSweepLaunch {
	var busy *sweeprunner.ActiveJob
	if !errors.As(started.err, &busy) {
		return started
	}
	newBudget := d.tierSweepSeams.budgetTimer
	if newBudget == nil {
		newBudget = func(wait time.Duration) (<-chan time.Time, func()) {
			timer := time.NewTimer(wait)
			return timer.C, func() { timer.Stop() }
		}
	}
	budget, stopBudget := newBudget(wait)
	defer stopBudget()
	interval := d.tierSweepSeams.pollInterval
	if interval == 0 {
		interval = tierSweepRunnerPollInterval
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-budget:
			return started
		case <-ctx.Done():
			return started
		case <-tick.C:
		}
		started = launch(ctx, st, spec)
		if !errors.As(started.err, &busy) {
			return started
		}
	}
}

// tierSweepBusyAlerts is the escalation open for a foreign sweep Job per rig: the
// Job it was raised for. A rig's cycles defer behind one Job at a time, so the
// record holds one name per rig. Cycles of different rigs may run at once, so it
// is locked.
type tierSweepBusyAlerts struct {
	mu    sync.Mutex
	byRig map[string]string
	// swept holds the rigs whose first launch since this daemon started has
	// sent a clear: a previous daemon's open escalation has no record here, so
	// that first launch closes it once (gt-pihhr4).
	swept map[string]bool
}

// firstClearDue reports whether rig's first clear since the daemon started is
// still owed, and marks it sent. A clear that fails calls firstClearRetry so
// the next launch sends it again.
func (a *tierSweepBusyAlerts) firstClearDue(rig string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.swept[rig] {
		return false
	}
	if a.swept == nil {
		a.swept = map[string]bool{}
	}
	a.swept[rig] = true
	return true
}

// firstClearRetry makes rig's first clear owed again after one that failed.
func (a *tierSweepBusyAlerts) firstClearRetry(rig string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.swept, rig)
}

// openFor returns the Job whose escalation is open for rig, and whether one is.
func (a *tierSweepBusyAlerts) openFor(rig string) (string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	job, ok := a.byRig[rig]
	return job, ok
}

// set records job as the one whose escalation is open for rig.
func (a *tierSweepBusyAlerts) set(rig, job string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.byRig == nil {
		a.byRig = map[string]string{}
	}
	a.byRig[rig] = job
}

// forget removes rig's record once its escalation is closed.
func (a *tierSweepBusyAlerts) forget(rig string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.byRig, rig)
}

// tierSweepBusyAlertKey is the alert key of the escalation for the foreign Job
// holding a rig's sweep. The key names the rig and the message names the Job: a
// Job that replaces the one the rig waited on is a clear and a new escalation
// under the same key, and a daemon that starts with no record can still close
// the escalation its predecessor left open for the rig (gt-pihhr4).
func tierSweepBusyAlertKey(rig string) string {
	return "tier_sweep:busy:" + rig
}

// tierSweepBusyEscalate raises the escalation for a foreign sweep Job that held a
// rig's cycle past the stage budget. The cycle asks on every heartbeat, so the
// same Job raises it once: a repeat with the record already open is no change.
// A Job that replaces the one open for the rig closes that escalation first. A
// failed delivery leaves no record, so the next cycle raises it again (gt-pihhr4).
func (d *Daemon) tierSweepBusyEscalate(rig, job string, budget time.Duration) {
	prev, open := d.tierSweepBusy.openFor(rig)
	if open && prev == job {
		return
	}
	if open {
		d.tierSweepBusyClear(rig)
		if _, still := d.tierSweepBusy.openFor(rig); still {
			return
		}
	}
	message := fmt.Sprintf("tier sweep on %s: sweep job %s is still running after its %s stage budget; the cycle defers with no verdict and retries on its next run. The job is not deleted; this escalation closes when it ends.",
		rig, job, budget)
	if err := d.escalateAlertErr(tierSweepBusyAlertKey(rig), "tier_sweep", message); err != nil {
		d.logger.Printf("tier_sweep: %s: the escalation for sweep job %s was not delivered: %v", rig, job, err)
		return
	}
	d.tierSweepBusy.set(rig, job)
}

// tierSweepBusyClear closes the escalation open for rig, once the Job it names has
// ended or has been replaced. A clear that fails keeps the record, so the next
// cycle clears it again.
func (d *Daemon) tierSweepBusyClear(rig string) {
	job, open := d.tierSweepBusy.openFor(rig)
	if !open {
		// No record: either nothing was raised, or a previous daemon raised it
		// and the record died with it. The first launch since this daemon
		// started closes the rig's key once, so an escalation left open by a
		// restart does not stand forever; a clear that fails is owed again.
		if !d.tierSweepBusy.firstClearDue(rig) {
			return
		}
		reason := "a sweep of " + rig + " launched; no foreign sweep job holds the rig"
		if err := d.clearAlertsErr(reason, tierSweepBusyAlertKey(rig)); err != nil {
			d.logger.Printf("tier_sweep: %s: the escalation a previous daemon may have left for a foreign sweep job was not cleared: %v", rig, err)
			d.tierSweepBusy.firstClearRetry(rig)
		}
		return
	}
	reason := "sweep job " + job + " is no longer holding the rig's sweep"
	if err := d.clearAlertsErr(reason, tierSweepBusyAlertKey(rig)); err != nil {
		d.logger.Printf("tier_sweep: %s: the escalation for sweep job %s was not cleared: %v", rig, job, err)
		return
	}
	d.tierSweepBusy.forget(rig)
	d.tierSweepBusy.firstClearDue(rig)
}

// errTierSweepStatusUnread is the error tierSweepRunnerCollect returns when it
// cannot read a run's status. The poll keeps waiting on it, where a copy that
// fails is judged RED at once.
var errTierSweepStatusUnread = errors.New("the run's status cannot be read")

// tierSweepRunnerCollect brings a run's result onto the host once the run has
// ended, for a backend whose result stays on the engine. It reports whether it
// copied the result this call. A backend whose run writes result.json into the
// output directory itself has no Poll and nothing to collect. A run still going
// reports false with no error, so the wait goes on. A status the daemon cannot
// read reports errTierSweepStatusUnread; any other error, a failed copy or a
// config the daemon cannot render, is one the caller judges RED.
func (d *Daemon) tierSweepRunnerCollect(ctx context.Context, spec sweeprunner.Spec) (bool, error) {
	cfg := tierSweepRunnerConfig(d.patrol())
	if cfg == nil {
		return false, errors.New("no runner is configured")
	}
	backend, err := tierSweepRunnerBackend(cfg.Backend)
	if err != nil {
		return false, err
	}
	plan, err := backend.Render(spec)
	if err != nil {
		return false, err
	}
	if plan.Poll == nil {
		return false, nil
	}
	status := plan.Poll.Status
	statusCtx, cancelStatus := tierSweepRunnerStepContext(ctx, tierSweepRunnerStatusBudget)
	stdout, stderr, err := d.runCmd(exec.CommandContext(statusCtx, status.Argv[0], status.Argv[1:]...)) //nolint:gosec // G204: the argv a Backend rendered from a validated Spec, run directly and never through a shell
	cancelStatus()
	if err != nil {
		d.logger.Printf("tier_sweep: %s: reading run %s's status; last lines:\n%s",
			spec.Rig, spec.RunID, lastLines(string(stderr)))
		return false, fmt.Errorf("%w (%w)", errTierSweepStatusUnread, err)
	}
	if !plan.Poll.Ended(stdout) && !d.tierSweepRunnerExited(ctx, spec, plan.Poll) {
		return false, nil
	}
	collectCtx, cancelCollect := tierSweepRunnerStepContext(ctx, tierSweepRunnerCollectBudget)
	defer cancelCollect()
	out, code := tierSweepRunSteps(collectCtx, d, plan.Poll.Collect)
	if code != 0 {
		d.logger.Printf("tier_sweep: %s: copying run %s's result and logs out (exit %d); last lines:\n%s",
			spec.Rig, spec.RunID, code, lastLines(out))
		return false, fmt.Errorf("copying the run's result and logs out of its output claim (exit %d)", code)
	}
	return true, nil
}

// tierSweepRunnerNoResultStage is the stage result of a run whose result the
// daemon never read: the tiers take tierSweepRunnerNoResult as their reason and
// the output says why, so the log the daemon writes explains the RED. The exit
// code is -1 because no tier exit produced it, and a timedOut marks a budget
// the stage's own deadline ended rather than the cycle's.
func tierSweepRunnerNoResultStage(started tierSweepLaunch, why error, timedOut bool) tierSweepStageResult {
	var b strings.Builder
	b.WriteString("sweep-run: " + why.Error() + "\n")
	if started.output != "" {
		b.WriteString(started.output)
		if !strings.HasSuffix(started.output, "\n") {
			b.WriteString("\n")
		}
	}
	return tierSweepStageResult{
		output:   b.String(),
		exitCode: -1,
		timedOut: timedOut,
		ran:      true,
		reason:   tierSweepRunnerNoResult,
	}
}

// tierSweepRunnerStageResult folds one read result into the stage result the
// cycle judges: the summary line of each tier the stage asked for, in the
// stage's order, and an exit code that says whether any of them was RED. A
// result that names a tier the stage did not ask for, or names none of them, is
// refused as a whole: a partial fold would record a wrong verdict, not a
// smaller one (gt-z4ppb).
//
// stageStart is when tierSweepRunRunner began the stage; the fold splits its
// wall time from there with the result's own stamps (gt-qc72jj).
func (d *Daemon) tierSweepRunnerStageResult(st tierSweepStage, spec sweeprunner.Spec, res sweeprunner.Result, started tierSweepLaunch, stageStart time.Time) tierSweepStageResult {
	// A stage that asked for no tier folds nothing, and an empty fold reads to
	// the cycle as a clean sweep of nothing: it is RED (gt-z4ppb).
	if len(st.tiers) == 0 {
		return tierSweepRunnerNoResultStage(started, errors.New("no tiers asked for"), false)
	}
	converted, err := sweeprunner.ToTierResults(res)
	if err != nil {
		return tierSweepRunnerNoResultStage(started, fmt.Errorf("reading %s: %w", spec.OutDir, err), false)
	}
	want := make(map[string]bool, len(st.tiers))
	for _, tier := range st.tiers {
		want[tier] = true
	}
	summaries := make(map[string]string, len(res.Tiers))
	for _, tier := range res.Tiers {
		summaries[tier.Tier] = tierSweepRunnerHostSummary(tier.Summary, spec.OutDir)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "sweep-run: %s@%s in %s finished at %s\n", spec.Rig, shortSHA(spec.SHA), spec.Image, res.Finished.Format(time.RFC3339))
	anyRed := false
	for _, tier := range st.tiers {
		ts, ok := converted[tier]
		if !ok {
			return tierSweepRunnerNoResultStage(started, fmt.Errorf("the result in %s names no %s tier", spec.OutDir, tier), false)
		}
		if ts.Verdict == tierSweepRed {
			anyRed = true
		}
		b.WriteString(summaries[tier])
		if !strings.HasSuffix(summaries[tier], "\n") {
			b.WriteString("\n")
		}
	}
	for tier := range converted {
		if !want[tier] {
			return tierSweepRunnerNoResultStage(started, fmt.Errorf("the result in %s names %s, which this stage did not ask for", spec.OutDir, tier), false)
		}
	}
	exitCode := 0
	if anyRed {
		// The sweep's own RED exit, so a RED line beside a GREEN one stands:
		// tierSweepExitStands reads the pair exactly as it reads the host
		// command's (gt-z4ppb).
		exitCode = tierSweepRedExit
	}
	d.tierSweepCacheAttention(spec.Rig, spec.OutDir)
	d.recordTierSweepCacheFigures(spec.Rig, spec.OutDir)
	d.tierSweepLogSlowestPackages(spec)
	return tierSweepStageResult{output: tierSweepRunnerOutput(&b, res), exitCode: exitCode, ran: true,
		timingNote: tierSweepRunnerTimingNote(stageStart, res.Started, res.Finished, d.clk().Now()),
		workStart:  res.Started,
		cacheNote:  tierSweepCacheNote(spec.OutDir)}
}

// tierSweepRunnerHostSummary returns a tier's summary line with its "(logs
// <dir>)" group naming the run's host directory. The run prints the engine's
// OutputDir, while the same tree lives on the host at Spec.OutDir: the Docker
// backend mounts it there, and the Kubernetes backend copies it out before the
// teardown removes the output claim, so a path left as printed names nothing
// once the run is taken down (gt-4lj2q). A line with no group, one naming a
// directory outside OutputDir, or one whose path walks up out of it with a ".."
// element, is returned as printed: the daemon has no host path for it.
func tierSweepRunnerHostSummary(summary, outDir string) string {
	m := tierSweepSummaryRE.FindStringSubmatch(strings.TrimRight(summary, "\r"))
	if m == nil {
		return summary
	}
	rel, ok := strings.CutPrefix(m[7], sweeprunner.OutputDir+"/")
	if !ok || rel == "" || tierSweepRunnerRelEscapes(rel) {
		return summary
	}
	return strings.Replace(summary, "(logs "+m[7]+")", "(logs "+filepath.Join(outDir, rel)+")", 1)
}

// tierSweepRunnerRelEscapes reports whether a logs path relative to the engine's
// OutputDir walks up out of it. The engine prints a slash path from the
// container, so the elements are split on "/"; a ".." element would put the host
// path outside the run directory the daemon copied home (gt-s7idr).
func tierSweepRunnerRelEscapes(rel string) bool {
	for _, elem := range strings.Split(rel, "/") {
		if elem == ".." {
			return true
		}
	}
	return false
}

// tierSweepRunnerBackend builds the backend the config names. A backend the
// daemon cannot launch is refused rather than replaced: running the tiers on
// the host instead would answer for a machine the operator took the sweep off
// (gt-z4ppb).
func tierSweepRunnerBackend(name string) (sweeprunner.Backend, error) {
	switch name {
	case sweeprunner.Docker{}.Name():
		return sweeprunner.Docker{}, nil
	case sweeprunner.Kubernetes{}.Name():
		return sweeprunner.Kubernetes{}, nil
	}
	return nil, fmt.Errorf("runner backend %q: want %q or %q", name, sweeprunner.Docker{}.Name(), sweeprunner.Kubernetes{}.Name())
}

// tierSweepRunnerExited reports whether the run's runner container has
// terminated even though the Job still reads running, which a native sidecar
// left alive after the runner exits can do, so the caller collects the result
// instead of waiting on the Job. Any exit code ends the run: renderJob sets the
// Job's backoffLimit to 0 and the pod's restartPolicy to Never, so a terminated
// runner never restarts. A read that fails leaves this false, since the Job's
// own read is the authority (gt-hz5et9).
func (d *Daemon) tierSweepRunnerExited(ctx context.Context, spec sweeprunner.Spec, poll *sweeprunner.Poll) bool {
	if poll.RunnerStatus == nil || poll.RunnerEnded == nil {
		return false
	}
	readCtx, cancel := tierSweepRunnerStepContext(ctx, tierSweepRunnerStatusBudget)
	defer cancel()
	stdout, stderr, err := d.runCmd(exec.CommandContext(readCtx, poll.RunnerStatus.Argv[0], poll.RunnerStatus.Argv[1:]...)) //nolint:gosec // G204: the argv a Backend rendered from a validated Spec, run directly and never through a shell
	if err != nil {
		d.logger.Printf("tier_sweep: %s: reading run %s's runner container; last lines:\n%s",
			spec.Rig, spec.RunID, lastLines(string(stderr)))
		return false
	}
	ended := poll.RunnerEnded(stdout)
	if ended {
		d.logger.Printf("tier_sweep: %s: run %s's runner container has exited but its Job is still running; collecting its result",
			spec.Rig, spec.RunID)
	}
	return ended
}

// tierSweepLaunchRunner renders spec through the configured backend and starts
// it detached: the plan's guards run first and refuse the run while an object it
// shares is in use, then its start steps run in order and stop at the first
// failure. The plan's teardown comes back for the caller to run once it has read
// the result. A start that failed still returns the teardown, so a network,
// volume or sidecar an earlier step made is removed.
func (d *Daemon) tierSweepLaunchRunner(ctx context.Context, st tierSweepStage, spec sweeprunner.Spec) tierSweepLaunch {
	cfg := tierSweepRunnerConfig(d.patrol())
	if cfg == nil {
		return tierSweepLaunch{exitCode: -1, err: errors.New("no runner is configured")}
	}
	backend, err := tierSweepRunnerBackend(cfg.Backend)
	if err != nil {
		return tierSweepLaunch{exitCode: -1, err: err}
	}
	plan, err := backend.Render(spec)
	if err != nil {
		return tierSweepLaunch{exitCode: -1, err: err}
	}
	launch := tierSweepLaunch{}
	launch.stop = func() { d.tierSweepRunnerStop(ctx, spec) }
	// The guards run before anything is applied, and a refusal leaves nothing
	// to apply: the run would share an engine object with a run still using it.
	guardOut, code, guardErr := d.tierSweepRunnerGuards(ctx, plan.Guards)
	// Guards that answered, as a pass or a refusal, end any read failure
	// standing for the rig; only a read that failed keeps it (gt-gg9hv.56).
	var unreadable *sweeprunner.GuardUnreadable
	if !errors.As(guardErr, &unreadable) {
		d.tierSweepGuardReads.clear(spec.Rig)
		d.tierSweepGuardLog.Clear()
	}
	var active *sweeprunner.ActiveJob
	if errors.As(guardErr, &active) && active.Name == sweeprunner.JobName(spec) {
		// The running Job is this run: same sha and same tiers, so its repo
		// claim is the one this run would fill and its output claim is the one
		// this run reads. Nothing is applied; the caller waits on it.
		d.logger.Printf("tier_sweep: %s: adopting run %s: sweep job %s is already running it", spec.Rig, spec.RunID, active.Name)
		return launch
	}
	if guardErr != nil {
		launch.output, launch.exitCode, launch.err = guardOut, code, guardErr
		return launch
	}
	// The capacity preflight runs after the guards and before anything is
	// applied; both only read. A Job the node
	// cannot hold beside the control plane's pods is never created, a preflight
	// that cannot answer declines, and a Kubernetes plan that carries no
	// preflight at all is refused rather than launched blind (gt-gg9hv.38).
	if d.tierSweepPreflightDeclines(ctx, cfg.Backend, spec.Context, plan) {
		return tierSweepLaunch{exitCode: -1, declined: true}
	}
	// The plan's apply steps create the run's objects (a Kubernetes repo claim,
	// a sync pod that fills it, then the output claim and the Job) and run
	// before its start steps. Only those run here: the teardown steps in the
	// same plan run once the caller has read the result, and running them at
	// launch would take the run down the moment it started (gt-z4ppb).
	start := make([]sweeprunner.Step, 0, len(plan.Apply)+len(plan.Steps))
	start = append(start, plan.Apply...)
	for _, step := range plan.Steps {
		if !step.Teardown {
			start = append(start, step)
		}
	}
	// Logged here, once the guards and the preflight have let the launch
	// through: a launch the claim guard holds is retried each poll, and a line
	// per retry would read as a run started each time.
	d.logger.Printf("tier_sweep: %s: launching %s on %s (run %s)", spec.Rig, strings.Join(st.tiers, ", "), cfg.Backend, spec.RunID)
	marker, err := d.tierSweepMirrorPrepare(spec)
	if err != nil {
		launch.output, launch.exitCode, launch.err = "sweep-run: "+err.Error()+"\n", -1, err
		return launch
	}
	out, code := tierSweepRunSteps(ctx, d, start)
	launch.output, launch.exitCode = out, code
	if code != 0 {
		launch.err = fmt.Errorf("the run did not start (exit %d)", code)
	} else if marker != "" {
		// The mirror steps and the copy succeeded: the update is finished. A marker
		// that cannot be removed fails the launch loud: the next launch then sees it
		// and rebuilds the mirror, which is the safe direction.
		if err := d.mirrorFS().remove(marker); err != nil {
			launch.exitCode, launch.err = -1, fmt.Errorf("the mirror's updating marker %s could not be removed: %w; the next launch rebuilds the mirror", marker, err)
			launch.output += "sweep-run: " + launch.err.Error() + "\n"
		}
	}
	return launch
}

// tierSweepMirrorFS is the filesystem the sweep mirror's marker and rebuild touch.
type tierSweepMirrorFS struct {
	lstat     func(path string) (fs.FileInfo, error)
	removeAll func(path string) error
	mkdirAll  func(path string) error
	create    func(path string) error
	remove    func(path string) error
}

func (d *Daemon) mirrorFS() *tierSweepMirrorFS {
	if d.tierSweepSeams.mirrorFS != nil {
		return d.tierSweepSeams.mirrorFS
	}
	return &tierSweepMirrorFS{
		lstat:     os.Lstat,
		removeAll: os.RemoveAll,
		mkdirAll:  func(path string) error { return os.MkdirAll(path, 0o700) },
		create:    func(path string) error { return os.WriteFile(path, nil, 0o600) },
		remove:    func(path string) error { return os.Remove(path) },
	}
}

// tierSweepMirrorPath is the rig's persistent mirror, <town>/.runtime/sweep-repo/<rig>.git,
// built from a rig name that is one path segment: a name with a separator, a dot
// segment or nothing is refused, so no removal can reach another path.
func tierSweepMirrorPath(town, rig string) (string, error) {
	if town == "" || rig == "" || rig == "." || rig == ".." || strings.ContainsAny(rig, "/\\\x00") {
		return "", fmt.Errorf("the sweep mirror of rig %q has no safe path under %q", rig, town)
	}
	return filepath.Join(town, ".runtime", "sweep-repo", rig+".git"), nil
}

// tierSweepMirrorPrepare marks the mirror as being updated before the plan's steps
// run, so a crash, roll or OOM from the clone's start on leaves the marker, and a
// launch that finds the marker removes the mirror and the marker first and lets the
// plan's clone build it again: no repair in place and no retry. It returns the marker
// to remove once the steps succeed, "" when the spec carries no mirror (the Docker
// backend), and an error, with nothing removed, for a rig name or a Snapshot that is
// not the built path (gt-kx3plk).
func (d *Daemon) tierSweepMirrorPrepare(spec sweeprunner.Spec) (string, error) {
	if spec.Snapshot == "" {
		return "", nil
	}
	mirror, err := tierSweepMirrorPath(d.config.TownRoot, spec.Rig)
	if err != nil {
		return "", err
	}
	if spec.Snapshot != mirror {
		return "", fmt.Errorf("the spec's mirror %q is not the rig's built path %q; nothing was removed", spec.Snapshot, mirror)
	}
	fsys := d.mirrorFS()
	// The rebuild is a recursive delete, and RemoveAll follows a symlink in any
	// ancestor of the path: with sweep-repo a link to another directory it would
	// delete that directory's mirror. Each ancestor the daemon owns must be a real
	// directory or missing (it is created below); the town root may be a link, as
	// /var is on a Mac (gt-6bv58o). The check assumes no concurrent writer replaces
	// an ancestor between it and the removal: the daemon owns .runtime, and launches
	// run one at a time.
	for _, dir := range []string{filepath.Join(d.config.TownRoot, ".runtime"), filepath.Dir(mirror)} {
		info, err := fsys.lstat(dir)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return "", fmt.Errorf("reading %s: %w; nothing was removed", dir, err)
		case !info.IsDir():
			return "", fmt.Errorf("%s is not a real directory (%s); nothing was removed", dir, info.Mode().Type())
		}
	}
	marker := mirror + ".updating"
	// The marker's type and its Lstat error are read before anything is removed:
	// an Lstat that fails for any reason but absence must not read as "no marker"
	// (a mirror an interrupted update broke would skip its rebuild), and a marker
	// that is not a regular file (a directory) would fail its own removal after the
	// mirror was already gone, wedging every later launch (gt-art4s6).
	info, err := fsys.lstat(marker)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return "", fmt.Errorf("reading the marker %s: %w; nothing was removed", marker, err)
	case !info.Mode().IsRegular():
		return "", fmt.Errorf("the marker %s is not a regular file (%s); remove it by hand; the mirror was left as it is", marker, info.Mode().Type())
	}
	if err == nil {
		d.logger.Printf("tier_sweep: %s: the last update of the mirror did not finish; removing %s and cloning it again", spec.Rig, mirror)
		if err := fsys.removeAll(mirror); err != nil {
			return "", fmt.Errorf("removing the unfinished mirror %s: %w", mirror, err)
		}
		if err := fsys.remove(marker); err != nil {
			return "", fmt.Errorf("removing the marker %s: %w", marker, err)
		}
	}
	if err := fsys.mkdirAll(filepath.Dir(mirror)); err != nil {
		return "", fmt.Errorf("creating %s: %w", filepath.Dir(mirror), err)
	}
	if err := fsys.create(marker); err != nil {
		return "", fmt.Errorf("writing the marker %s: %w", marker, err)
	}
	return marker, nil
}

// errSweepPreflightUnwired is the reason a Kubernetes plan with no capacity
// check declines: that backend's nodes are shared with the control plane, so a
// launch whose capacity nobody read is not one the daemon may start
// (gt-gg9hv.38).
var errSweepPreflightUnwired = errors.New("no capacity preflight is wired for the kubernetes backend")

// tierSweepPreflightDeclines runs the plan's capacity preflight and reports
// whether the launch is declined, logging the reason. A Kubernetes plan always
// carries a preflight: one without it is refused and logged, never skipped. A
// backend whose engine is the run's own (Docker) renders no preflight, and its
// launch is not declined for it (gt-gg9hv.38).
func (d *Daemon) tierSweepPreflightDeclines(ctx context.Context, backend, engineContext string, plan sweeprunner.Plan) bool {
	if plan.Preflight == nil {
		if backend != (sweeprunner.Kubernetes{}).Name() {
			return false
		}
		d.tierSweepLogUnwiredPreflight()
		return true
	}
	report, err := d.tierSweepRunnerPreflight(ctx, plan.Preflight)
	if err != nil {
		d.tierSweepLogPreflightDecline(engineContext, err)
		return true
	}
	// The reason stopped standing, so the next decline is news again.
	d.tierSweepDeclineKey, d.tierSweepDeclineAt = "", time.Time{}
	d.logger.Printf("tier_sweep: preflight on %s: %s", engineContext, report)
	return false
}

// tierSweepLogUnwiredPreflight logs that a Kubernetes plan carried no capacity
// preflight, at most once an hour while the plan stays broken: the cycle
// retries every heartbeat, and a line per retry would bury every other
// tier_sweep line.
func (d *Daemon) tierSweepLogUnwiredPreflight() {
	const key = "kubernetes: no capacity preflight"
	now := d.clk().Now()
	if key == d.tierSweepDeclineKey && now.Sub(d.tierSweepDeclineAt) < tierSweepPreflightDeclineInterval {
		return
	}
	d.logger.Printf("tier_sweep: not launching: %v", errSweepPreflightUnwired)
	d.tierSweepDeclineKey, d.tierSweepDeclineAt = key, now
}

// tierSweepRunnerPreflight runs a plan's capacity preflight and returns what it
// read. Every failure is the preflight's decline: a command that did not run or
// an answer that cannot be read says nothing about the node's free capacity
// (gt-gg9hv.38).
func (d *Daemon) tierSweepRunnerPreflight(ctx context.Context, preflight *sweeprunner.Preflight) (sweeprunner.CapacityReport, error) {
	step := preflight.Step
	// A preflight that was not rendered has not passed: an unset command or
	// reader is a plan the daemon cannot trust, not one it may skip.
	if len(step.Argv) == 0 {
		return sweeprunner.CapacityReport{}, errors.New("the run's capacity preflight has no command to run")
	}
	if preflight.Read == nil {
		return sweeprunner.CapacityReport{}, errors.New("the run's capacity preflight has no reader")
	}
	cmd := exec.CommandContext(ctx, step.Argv[0], step.Argv[1:]...) //nolint:gosec // G204: the argv a Backend rendered from a validated Spec, run directly and never through a shell
	if step.Stdin != nil {
		cmd.Stdin = bytes.NewReader(step.Stdin)
	}
	stdout, _, err := d.runCmd(cmd)
	if err != nil {
		// The error names the command; its captured output is never quoted,
		// since it can carry a credential (gt-tpg0p.35).
		return sweeprunner.CapacityReport{}, fmt.Errorf("cannot read the node's capacity: %w", err)
	}
	return preflight.Read(stdout)
}

// tierSweepLogPreflightDecline logs why a launch was declined, at most once an
// hour while the same reason stands: the cycle retries every heartbeat, and a
// line per retry would bury every other tier_sweep line. The key is the context
// and whether the node was short or unreadable, not the figures, which move as
// the node's pods come and go; a reason of another kind is its own line at once.
func (d *Daemon) tierSweepLogPreflightDecline(context string, reason error) {
	key := context + ": could not be read"
	var noRoom *sweeprunner.NoRoomError
	if errors.As(reason, &noRoom) {
		key = context + ": no room"
	}
	now := d.clk().Now()
	if key == d.tierSweepDeclineKey && now.Sub(d.tierSweepDeclineAt) < tierSweepPreflightDeclineInterval {
		return
	}
	d.logger.Printf("tier_sweep: not launching on %s: %v", context, reason)
	d.tierSweepDeclineKey, d.tierSweepDeclineAt = key, now
}

// tierSweepRunnerGuards runs a plan's guards in order and stops at the first
// that refuses. It returns the combined output of the steps it ran and the
// refusal as an error; the caller then applies nothing. A guard command that
// cannot run, or exits non-zero, returns a *sweeprunner.GuardUnreadable: a
// check that did not answer is not a pass, and the caller defers the cycle
// rather than recording a verdict (gt-gg9hv.56).
func (d *Daemon) tierSweepRunnerGuards(ctx context.Context, guards []sweeprunner.Guard) (string, int, error) {
	var b strings.Builder
	for _, guard := range guards {
		step := guard.Step
		// A guard that was not rendered has not passed: an unset command or
		// refusal is a plan the daemon cannot trust, not one it may skip.
		if len(step.Argv) == 0 {
			err := errors.New("the run's guard has no command to run")
			fmt.Fprintf(&b, "sweep-run: %v\n", err)
			return b.String(), -1, err
		}
		if guard.Refuse == nil {
			err := errors.New("the run's guard has no refusal to run")
			fmt.Fprintf(&b, "sweep-run: %v\n", err)
			return b.String(), -1, err
		}
		cmd := exec.CommandContext(ctx, step.Argv[0], step.Argv[1:]...) //nolint:gosec // G204: the argv a Backend rendered from a validated Spec, run directly and never through a shell
		if step.Stdin != nil {
			cmd.Stdin = bytes.NewReader(step.Stdin)
		}
		stdout, stderr, err := d.runCmd(cmd)
		b.Write(stdout)
		b.Write(stderr)
		if err != nil {
			code := -1
			var coded interface{ ExitCode() int }
			if errors.As(err, &coded) {
				code = coded.ExitCode()
			}
			fmt.Fprintf(&b, "sweep-run: %s failed (exit %d): %v\n", strings.Join(step.Argv, " "), code, err)
			// A read that did not answer is not a refusal and not a pass: the
			// cycle defers rather than going RED (gt-gg9hv.56).
			return b.String(), code, sweeprunner.NewGuardUnreadable(step.Argv, code, stderr)
		}
		if err := guard.Refuse(stdout); err != nil {
			fmt.Fprintf(&b, "sweep-run: %v\n", err)
			return b.String(), -1, err
		}
	}
	return b.String(), 0, nil
}

// tierSweepGuardReads is the guard read that failed for each rig, the state the
// attention tick raises one item per rig from (gt-gg9hv.56). The cycle writes
// it and the tick reads it from another goroutine, so it is locked.
type tierSweepGuardReads struct {
	mu    sync.Mutex
	byRig map[string]*sweeprunner.GuardUnreadable
}

// set records the failed read for rig; it replaces an earlier one.
func (r *tierSweepGuardReads) set(rig string, unreadable *sweeprunner.GuardUnreadable) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.byRig == nil {
		r.byRig = map[string]*sweeprunner.GuardUnreadable{}
	}
	r.byRig[rig] = unreadable
}

// clear removes rig's failed read: a cycle whose guards answered ended it.
func (r *tierSweepGuardReads) clear(rig string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.byRig, rig)
}

// get returns rig's failed read, nil when none stands.
func (r *tierSweepGuardReads) get(rig string) *sweeprunner.GuardUnreadable {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.byRig[rig]
}

// tierSweepProgressStderrBytes is how much of a failed progress read's stderr
// the error carries: its last bytes, so the daemon log names what failed
// without dumping a long kubectl line.
const tierSweepProgressStderrBytes = 200

// tierSweepProgressMissing reports whether a failed progress read is the record
// not written yet. The read runs while the Job is up, so the first poll of a
// run reaches it before sweep-run writes progress.json and cat reports the
// absence. A line must name the record as well as the phrase, so a missing
// kubeconfig, or any other absent file, is still the read's failure
// (gt-u1gd0r).
func tierSweepProgressMissing(stderr []byte) bool {
	const phrase = "no such file or directory"
	for _, line := range strings.Split(strings.ToLower(string(stderr)), "\n") {
		if strings.Contains(line, phrase) && strings.Contains(line, runProgressName) {
			return true
		}
	}
	return false
}

// tierSweepRunnerProgress stores the progress record a running run keeps. It
// renders the Spec through the configured backend again, runs the plan's
// Progress step, and writes that step's stdout as progress.json in spec.OutDir.
// A plan with no Progress step, which is every plan the Docker backend renders,
// has nothing to copy: it returns nil and writes nothing. So does a step that
// failed because the run has not written progress.json yet (gt-u1gd0r), because
// its pod is not yet scheduled onto a host (gt-oqdxd5), because its runner
// container is not started yet (gt-pxiy82) or has stopped since (gt-tujo6s): the
// next poll reads it. So does a step that failed because its pod already
// completed successfully (gt-95haa0): the status read that follows takes the
// verdict. A failed
// step for any other reason, or stdout that is not a JSON object, is returned
// wrapped and leaves the record the last poll stored as it was. A failed step's
// error carries the last lines of the stderr it printed, so the caller's log
// names what failed.
func (d *Daemon) tierSweepRunnerProgress(ctx context.Context, spec sweeprunner.Spec) error {
	cfg := tierSweepRunnerConfig(d.patrol())
	if cfg == nil {
		return errors.New("no runner is configured")
	}
	backend, err := tierSweepRunnerBackend(cfg.Backend)
	if err != nil {
		return err
	}
	plan, err := backend.Render(spec)
	if err != nil {
		return err
	}
	if plan.Poll == nil || plan.Poll.Progress == nil {
		return nil
	}
	step := plan.Poll.Progress
	stepCtx, cancel := tierSweepRunnerStepContext(ctx, tierSweepRunnerProgressBudget)
	defer cancel()
	stdout, stderr, err := d.runCmd(exec.CommandContext(stepCtx, step.Argv[0], step.Argv[1:]...)) //nolint:gosec // G204: the argv a Backend rendered from a validated Spec, run directly and never through a shell
	if err != nil {
		// A run that has not written its first progress record yet is early,
		// not failed: nothing is stored and the next poll reads it (gt-u1gd0r).
		if tierSweepProgressMissing(stderr) {
			return nil
		}
		// A pod the engine has not scheduled onto a host yet cannot answer the
		// exec, which is also early: nothing is stored and the next poll reads
		// it (gt-oqdxd5).
		if tierSweepProgressUnscheduled(stderr) {
			return nil
		}
		// A pod whose runner container has not started yet refuses the exec the
		// same way: nothing is stored and the next poll reads it (gt-pxiy82).
		if tierSweepProgressNoContainer(stderr) {
			return nil
		}
		// A run whose runner container has stopped since it finished refuses the
		// exec the same way: nothing is stored and the next poll reads it
		// (gt-tujo6s).
		if tierSweepProgressContainerStopped(stderr) {
			return nil
		}
		// A short run can succeed between the status read and this one, leaving
		// a pod that is done and answers no exec: nothing is stored and the
		// status read that follows takes the verdict (gt-95haa0).
		if tierSweepProgressPodSucceeded(stderr) {
			return nil
		}
		// The error names the read's own failure, so the caller's log does not
		// stop at the exit status. The stderr is cut to its last
		// tierSweepProgressStderrBytes bytes at a character boundary, then
		// quoted the way the status read and the teardown log it.
		tail := string(stderr)
		if len(tail) > tierSweepProgressStderrBytes {
			tail = strings.ToValidUTF8(tail[len(tail)-tierSweepProgressStderrBytes:], "")
		}
		if tail = lastLines(tail); tail != "" {
			err = fmt.Errorf("%w (stderr: %s)", err, tail)
		}
		return fmt.Errorf("reading run %s's progress: %w", spec.RunID, err)
	}
	if err := writeRunProgress(spec.OutDir, stdout); err != nil {
		return fmt.Errorf("storing run %s's progress: %w", spec.RunID, err)
	}
	return nil
}

// tierSweepProgressUnscheduled reports whether a failed progress read's stderr
// says the pod it reads is not scheduled onto a host yet. One stderr line must
// hold both phrases, compared without regard to case, so an upgrade that failed
// for another reason is still the read's failure (gt-oqdxd5).
func tierSweepProgressUnscheduled(stderr []byte) bool {
	const (
		upgrade     = "unable to upgrade connection"
		unscheduled = "does not have a host assigned"
	)
	for _, line := range strings.Split(strings.ToLower(string(stderr)), "\n") {
		if strings.Contains(line, upgrade) && strings.Contains(line, unscheduled) {
			return true
		}
	}
	return false
}

// tierSweepProgressNoContainer reports whether a failed progress read's stderr
// says the runner container of the pod it reads is not started yet. One stderr
// line must hold both the upgrade phrase and the runner's container name,
// compared without regard to case, so a missing container of another name is
// still the read's failure (gt-pxiy82).
func tierSweepProgressNoContainer(stderr []byte) bool {
	const (
		upgrade   = "unable to upgrade connection"
		container = `container not found ("runner")`
	)
	for _, line := range strings.Split(strings.ToLower(string(stderr)), "\n") {
		if strings.Contains(line, upgrade) && strings.Contains(line, container) {
			return true
		}
	}
	return false
}

// tierSweepProgressContainerStopped reports whether a failed progress read's
// stderr says the runner container of the pod it reads has stopped. One stderr
// line must hold both the upgrade phrase and the stopped-container phrase,
// compared without regard to case, so an upgrade that failed for another reason
// is still the read's failure (gt-tujo6s).
func tierSweepProgressContainerStopped(stderr []byte) bool {
	const (
		upgrade = "unable to upgrade connection"
		stopped = "container not running"
	)
	for _, line := range strings.Split(strings.ToLower(string(stderr)), "\n") {
		if strings.Contains(line, upgrade) && strings.Contains(line, stopped) {
			return true
		}
	}
	return false
}

// tierSweepProgressPodSucceeded reports whether a failed progress read's stderr
// says the pod it reads has already completed successfully. One stderr line must
// hold both the completed-pod phrase and the succeeded phase, compared without
// regard to case, so a pod that completed in another phase is still the read's
// failure (gt-95haa0).
func tierSweepProgressPodSucceeded(stderr []byte) bool {
	const (
		completed = "cannot exec into a container in a completed pod"
		succeeded = "current phase is succeeded"
	)
	for _, line := range strings.Split(strings.ToLower(string(stderr)), "\n") {
		if strings.Contains(line, completed) && strings.Contains(line, succeeded) {
			return true
		}
	}
	return false
}

// tierSweepRunnerStop takes the run in spec.OutDir down: it renders the Spec
// through the configured backend again and runs the plan's teardown, then
// removes the launch record so no later cycle adopts a run that is gone. It
// reports nothing: the verdict it is called for is already taken, so a
// teardown that fails is logged with its last lines and retried by the next
// cycle, which still finds the record (gt-z4ppb).
func (d *Daemon) tierSweepRunnerStop(ctx context.Context, spec sweeprunner.Spec) {
	cfg := tierSweepRunnerConfig(d.patrol())
	if cfg == nil {
		return
	}
	backend, err := tierSweepRunnerBackend(cfg.Backend)
	if err != nil {
		d.logger.Printf("tier_sweep: %s: taking run %s down: %v", spec.Rig, spec.RunID, err)
		return
	}
	plan, err := backend.Render(spec)
	if err != nil {
		d.logger.Printf("tier_sweep: %s: taking run %s down: %v", spec.Rig, spec.RunID, err)
		return
	}
	d.tierSweepRunnerTeardown(ctx, spec, plan.Teardown())
}

// tierSweepRunnerTeardown runs a run's teardown steps on a context of its own,
// so a stage budget that expired, or a cycle that was canceled, does not leave
// the containers behind for an operator to remove by hand. Only a teardown that
// finished removes the launch record: while anything is left, the record is the
// truth that the run is still there.
func (d *Daemon) tierSweepRunnerTeardown(ctx context.Context, spec sweeprunner.Spec, steps []sweeprunner.Step) {
	if len(steps) > 0 {
		tdCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), tierSweepRunnerTeardownBudget)
		defer cancel()
		if tdOut, tdCode := tierSweepRunSteps(tdCtx, d, steps); tdCode != 0 {
			d.logger.Printf("tier_sweep: %s: removing the run's objects (exit %d); last lines:\n%s",
				spec.Rig, tdCode, lastLines(tdOut))
			return
		}
	}
	path := filepath.Join(spec.OutDir, tierSweepRunnerRecordName)
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		d.logger.Printf("tier_sweep: %s: removing run %s's launch record: %v", spec.Rig, spec.RunID, err)
	}
}

// tierSweepRunSteps runs a plan's steps in order through the daemon's command
// seam, stopping at the first that fails, and returns their combined output and
// that step's status. A step that could not be started at all reports -1: it
// never ran, which is a different thing to investigate than a command that ran
// and failed. The step loop, its retry and its failure message are
// sweeprunner.RunSteps's (gt-d6hfcc).
func tierSweepRunSteps(ctx context.Context, d *Daemon, steps []sweeprunner.Step) (string, int) {
	return sweeprunner.RunSteps(ctx, d.clk(), d.timedMirrorCmd, steps)
}

// timedMirrorCmd is runCmd, and for the sweep mirror's clone and fetch it logs one
// line each naming the rig and the seconds the command took, so the cost of a
// delta fetch is read from the daemon log (gt-4dx0su). A clone of an existing
// mirror, which the clone step skips rather than fails, logs the skip, so a
// real failure stays visible (gt-te7hd1).
func (d *Daemon) timedMirrorCmd(cmd *exec.Cmd) ([]byte, []byte, error) {
	kind, mirror := tierSweepMirrorStep(cmd.Args)
	if kind == "" {
		return d.runCmd(cmd)
	}
	start := d.clk().Now()
	stdout, stderr, err := d.runCmd(cmd)
	outcome := "ok"
	switch {
	case err != nil && kind == "clone" && mirrorCloneSkipped(stderr):
		outcome = "skipped: the mirror exists"
	case err != nil:
		outcome = "failed"
	}
	d.logger.Printf("tier_sweep: %s: mirror %s took %s (%s)", strings.TrimSuffix(filepath.Base(mirror), ".git"), kind, d.clk().Now().Sub(start).Round(100*time.Millisecond), outcome)
	return stdout, stderr, err
}

// mirrorCloneSkipped reports whether a failed clone's stderr holds the text the
// clone step's SkipWhen declares is an existing mirror. It asks the step itself,
// so the log line and the step's skip decision share one comparison (gt-te7hd1).
func mirrorCloneSkipped(stderr []byte) bool {
	return sweeprunner.Step{SkipWhen: sweeprunner.MirrorCloneSkipText}.SkippedFailure(stderr)
}

// tierSweepMirrorStep names a mirror command, "clone" or "fetch", and the mirror
// directory it works on, from its argv; an empty kind is any other command.
func tierSweepMirrorStep(argv []string) (kind, mirror string) {
	switch {
	case len(argv) >= 3 && argv[0] == "git" && argv[1] == "clone" && slices.Contains(argv, "--mirror"):
		return "clone", argv[len(argv)-1]
	case len(argv) >= 4 && argv[0] == "git" && argv[1] == "--git-dir" && slices.Contains(argv, "fetch"):
		return "fetch", argv[2]
	}
	return "", ""
}

// tierSweepResumeEnableEnv is the daemon environment switch that lets a
// Go-command stage resume a sweep cut by a restart. Resume carries a
// correctness claim, so it stays off until the overseer has checked one live
// sweep with timings; any value but "1" leaves it off.
const tierSweepResumeEnableEnv = "TIER_SWEEP_RESUME_ENABLE"

// tierSweepGate is the gate one stage runs: its one step with the stage's
// budget and environment, held under the container-gate slot when the stage
// starts containers.
func (d *Daemon) tierSweepGate(st tierSweepStage) land.CommandGate {
	cg := land.CommandGate{
		Steps: []land.Step{{Name: st.step, Command: st.command(), Env: d.tierSweepStageEnv(st), Timeout: st.budget}},
	}
	if st.slot {
		cg = land.WithSlot(cg, d.config.TownRoot, st.role)
	}
	return cg
}

// tierSweepStageEnv is the environment a stage's step runs with. A Go-command
// stage gets TIER_SWEEP_TIMINGS, the rig's timings file, always. It also gets
// TIER_SWEEP_TESTED, the commit under test, and TIER_SWEEP_RESUME, the rig's
// resume file, only when the daemon's own environment sets
// TIER_SWEEP_RESUME_ENABLE=1: the sweep reads a resume record only when it has
// a commit to match it against. The rig's script stage gets none of these. A
// rig whose name is not one path segment, or whose directory cannot be made,
// gets none, and the refusal is logged: the sweep then runs as it did before
// the files existed.
func (d *Daemon) tierSweepStageEnv(st tierSweepStage) []string {
	if st.script {
		return nil
	}
	dir, err := d.tierSweepRigStateDir(st.rig)
	if err != nil {
		d.logger.Printf("tier_sweep: %s: refusing the timings and resume paths: %v", st.rig, err)
		return nil
	}
	makeDir := d.tierSweepSeams.makeDir
	if makeDir == nil {
		makeDir = func(dir string) error { return os.MkdirAll(dir, 0o700) }
	}
	if err := makeDir(dir); err != nil {
		d.logger.Printf("tier_sweep: %s: creating %s: %v; running without the timings and resume paths", st.rig, dir, err)
		return nil
	}
	env := []string{"TIER_SWEEP_TIMINGS=" + filepath.Join(dir, "timings.jsonl")}
	if d.env(tierSweepResumeEnableEnv) == "1" {
		env = append(env, "TIER_SWEEP_TESTED="+st.tested, "TIER_SWEEP_RESUME="+filepath.Join(dir, "resume.jsonl"))
	}
	return env
}

// tierSweepResetRunDir empties a run's output directory and recreates it empty
// at 0700. It stops at the first error, so a failed removal never reaches the
// recreation.
func tierSweepResetRunDir(dir string, remove func(string) error, mkdir func(string, os.FileMode) error) error {
	if err := remove(dir); err != nil {
		return fmt.Errorf("removing the stale run directory %s: %w", dir, err)
	}
	if err := mkdir(dir, 0o700); err != nil {
		return fmt.Errorf("recreating the run directory %s: %w", dir, err)
	}
	return nil
}

// tierSweepResetRun empties a run's output directory through the resetRunDir
// seam when a test sets it, and through the real os.RemoveAll and os.MkdirAll
// when it is nil.
func (d *Daemon) tierSweepResetRun(dir string) error {
	if reset := d.tierSweepSeams.resetRunDir; reset != nil {
		return reset(dir)
	}
	return tierSweepResetRunDir(dir, os.RemoveAll, os.MkdirAll)
}

// tierSweepKeepMove returns the keepRunDir seam, or os.Rename when it is nil.
func (d *Daemon) tierSweepKeepMove() func(from, to string) error {
	if move := d.tierSweepSeams.keepRunDir; move != nil {
		return move
	}
	return os.Rename
}

// tierSweepRigStateDir is the directory a rig's timings and resume files live
// in: <town>/.runtime/tier-sweep/<rig>. The rig name must be one path segment,
// so the join cannot climb out of tier-sweep/ by its text. That check is
// lexical: a rig directory that is a symlink is followed. The town's runtime
// tree is the operator's, and the sweep's resume reader refuses a resume file
// that sits in a link (tiersweep.OpenResume), so no check is repeated here.
func (d *Daemon) tierSweepRigStateDir(rig string) (string, error) {
	if rig == "" || rig == "." || strings.Contains(rig, "..") || strings.ContainsAny(rig, `/\`) {
		return "", fmt.Errorf("rig name %q is not one path segment", rig)
	}
	return filepath.Join(constants.TownRuntimePath(d.config.TownRoot), "tier-sweep", rig), nil
}

// tierSweepWriteLog writes one stage's whole output to a fixed path per rig and
// tier, returning it for the record. A write that fails is logged and the
// sweep continues: the verdict is the exit code, not the log.
func (d *Daemon) tierSweepWriteLog(rig, tier, output string) string {
	path := filepath.Join(constants.TownRuntimePath(d.config.TownRoot), "tier-sweep", "logs", rig, tier+".log")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		d.logger.Printf("tier_sweep: %s: creating the log directory: %v", rig, err)
		return ""
	}
	if err := os.WriteFile(path, []byte(output), 0o600); err != nil {
		d.logger.Printf("tier_sweep: %s: writing %s: %v", rig, path, err)
		return ""
	}
	return path
}

// tierSweepSummaryRE matches the sweep's one summary line per tier
// (cmd/tier-sweep), whose elapsed time trails the log marker:
//
//	tier-sweep: shell RED passed=5 failed=1 skipped=0 failed: scripts/x.sh (logs /tmp/tier-sweep.aB12) in 2m14s
//
// The elapsed group is optional so a line from an older sweep, with no
// duration, still parses.
var tierSweepSummaryRE = regexp.MustCompile(`^tier-sweep: (\S+) (GREEN|RED) passed=(\d+) failed=(\d+) skipped=(\d+)(?: failed:(.*?))?(?: \(logs ([^)]*)\))?(?: in (\S+))?\s*$`)

// tierSweepUnknownTierRE matches the line cmd/tier-sweep prints for a
// tier it does not offer, before exiting 2 without a summary for it (gt-qgrdy).
var tierSweepUnknownTierRE = regexp.MustCompile(`^tier-sweep: unknown tier (\S+)`)

// tierSweepDeclineExit is the exit status cmd/tier-sweep returns for a tier it
// does not offer, after printing the unknown-tier line.
const tierSweepDeclineExit = 2

// parseTierSweepUnknownTiers reads the tiers a stage's output names as tiers
// the rig's script does not offer.
func parseTierSweepUnknownTiers(output string) map[string]bool {
	out := map[string]bool{}
	for _, line := range strings.Split(output, "\n") {
		if m := tierSweepUnknownTierRE.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			out[m[1]] = true
		}
	}
	return out
}

// tierSweepDeclined names the tiers a stage declined to run. Only the rig's
// script declines, and only by exiting tierSweepDeclineExit at a tier it does
// not offer. The Go command offers every tier the stage asks for, so a Go
// stage's output never excuses a tier, whatever it prints.
//
// A script stage the sweep runner took never takes this shape: the run's result
// holds a summary line for every tier it was asked for, and the fold exits 0 or
// the RED exit, so neither the script's own unknown-tier line nor its exit
// status reaches here (gt-rhwx1). A tier the script declined is then RED with
// the runner's reason, which is the runner's contract for every off-host stage.
func tierSweepDeclined(st tierSweepStage, res tierSweepStageResult) map[string]bool {
	if !st.script || res.exitCode != tierSweepDeclineExit {
		return map[string]bool{}
	}
	return parseTierSweepUnknownTiers(res.output)
}

// tierSweepUnreachedAfterDeclined names the stage's tiers a declined tier left
// unrun. The script runs its tiers one at a time and exits 2 at a tier it does
// not offer, so a decline ends the stage: any other tier with no summary line
// was never judged, whichever order the rig's script runs its list in, and it
// leaves the cycle's results as the declined tier does (gt-bdva9). The caller
// reads this only for a tier with no line, so a tier that did report a verdict
// keeps it. A stage with no declined tier of its own reaches nothing (gt-zlcl6).
func tierSweepUnreachedAfterDeclined(tiers []string, declined map[string]bool) map[string]bool {
	out := map[string]bool{}
	ended := false
	for _, tier := range tiers {
		if declined[tier] {
			ended = true
			break
		}
	}
	if !ended {
		return out
	}
	for _, tier := range tiers {
		if !declined[tier] {
			out[tier] = true
		}
	}
	return out
}

// tierSweepStageCutOff reports whether a stage ended before it could run its
// remaining tiers: its own budget killed it, a signal ended it, or it stopped at
// a tier that came back RED. A stage that exits 0, or exits at a tier it does
// not offer, ran to its own end, so a tier it never reached is a contract
// failure to judge RED rather than a starvation (gt-34r68).
//
// A RED exit is cut-off evidence only while the output names a tier. Exit 1 is
// the contract for a tier that came back RED and printed its line, so a stage
// of more than one tier that exits 1 naming none of them has broken that
// contract: the stage itself failed, and each tier it was to run takes the RED
// the missing summary line earns, not a starvation (gt-9qpxa). A timeout or a
// signal still cut the stage off, and a single tier has nowhere else to be.
func tierSweepStageCutOff(tiers []string, res tierSweepStageResult) bool {
	switch {
	case res.timedOut || res.exitCode < 0:
		return true
	case res.exitCode != tierSweepRedExit:
		return false
	case len(tiers) < 2:
		return true
	}
	return tierSweepOutputNamesTier(tiers, res.output)
}

// tierSweepOutputNamesTier reports whether any output line shows the stage
// reached one of tiers, by the same test tierSweepStageProgress uses to place
// the tier it ended in (tierSweepLineNamesTier).
func tierSweepOutputNamesTier(tiers []string, output string) bool {
	for _, line := range strings.Split(output, "\n") {
		for _, tier := range tiers {
			if tierSweepLineNamesTier(line, tier) {
				return true
			}
		}
	}
	return false
}

// tierSweepStageProgress reads a cut-off stage's output and returns the tier the
// stage ended in and the tiers of the stage it never named. The ended tier is
// the last one a line names, in the order printed: the rig's script runs its
// tiers in an order of its own, so the stage's list cannot place them
// (gt-zlcl6). In a stage of two or more tiers a RED exit that named no tier is
// not a cut-off and never reaches here (tierSweepStageCutOff); a stage of one
// tier has nowhere else to be, so its exit 1 is a cut-off whatever it printed,
// and a cut-off that printed nothing still ended in that tier. Any other tier
// no line names never started, so its silence is starvation rather than a
// verdict (gt-34r68).
func tierSweepStageProgress(tiers []string, output string) (ended string, never map[string]bool) {
	named := map[string]bool{}
	for _, line := range strings.Split(output, "\n") {
		for _, tier := range tiers {
			if tierSweepLineNamesTier(line, tier) {
				named[tier] = true
				ended = tier
			}
		}
	}
	if ended == "" && len(tiers) == 1 {
		ended = tiers[0]
	}
	never = map[string]bool{}
	for _, tier := range tiers {
		if !named[tier] && tier != ended {
			never[tier] = true
		}
	}
	return ended, never
}

// tierSweepLineNamesTier reports whether one output line shows the stage reached
// tier: the tier's summary line, the stage's line saying it does not offer the
// tier, or a progress marker opening one of the tier's units. The integration
// tier's container list opens its units under the docker marker, so the marker
// tiers of tier count as its own (tierSweepLogMarkerTiers).
func tierSweepLineNamesTier(line, tier string) bool {
	line = strings.TrimSpace(line)
	if m := tierSweepSummaryRE.FindStringSubmatch(line); m != nil && m[1] == tier {
		return true
	}
	if m := tierSweepUnknownTierRE.FindStringSubmatch(line); m != nil && m[1] == tier {
		return true
	}
	if marker, _, ok := tierSweepLogMarker(line); ok {
		for _, mt := range tierSweepLogMarkerTiers(tier) {
			if mt == marker {
				return true
			}
		}
	}
	return false
}

// parseTierSweepSummaries reads the verdicts a stage's output reported, keyed
// by tier. The summary's "(logs <dir>)" group is the script's log directory,
// kept in LogDir as well as Log: the caller replaces Log with the path of the
// stage log it writes, and the unit logs are only findable through the
// directory (gt-j6vlz).
//
// The failed group is a space-separated list of units, or a runner-written
// reason such as "no summary line in the log". When its first word is not a
// unit (tierSweepBeadUnit refuses it), the reason is kept whole as one name
// rather than one name per word (gt-q07xgn); the same reading tierSweepBeadNames
// files by (gt-d6zc1s).
func parseTierSweepSummaries(output string) map[string]tierSweepTierResult {
	out := map[string]tierSweepTierResult{}
	for _, line := range strings.Split(output, "\n") {
		m := tierSweepSummaryRE.FindStringSubmatch(strings.TrimRight(line, "\r"))
		if m == nil {
			continue
		}
		passed, _ := strconv.Atoi(m[3])
		failed, _ := strconv.Atoi(m[4])
		skipped, _ := strconv.Atoi(m[5])
		out[m[1]] = tierSweepTierResult{
			Verdict:     m[2],
			Passed:      passed,
			Failed:      failed,
			FailedNames: tierSweepFailedNames(m[6]),
			Log:         m[7],
			LogDir:      m[7],
			Empty:       m[2] == tierSweepGreen && passed+failed+skipped == 0,
		}
	}
	return out
}

// tierSweepFailedNames reads a summary line's failed group. Units are split on
// spaces as the summary writes them; a group whose first word is not a unit is
// one runner-written reason, its words rejoined by single spaces and kept
// unclipped so the record holds the sentence the runner wrote. An empty group
// has no names.
func tierSweepFailedNames(group string) []string {
	words := strings.Fields(group)
	if len(words) == 0 {
		return nil
	}
	if _, ok := tierSweepBeadUnit(words[0]); !ok {
		return []string{strings.Join(words, " ")}
	}
	return words
}

// tierSweepStageReported reads the verdicts one stage's output reported. The
// shell stage's output is the runner's, so it is read through
// tiersweep.ShellVerdict, the same rule the sweep's own shell tier applies. A
// non-zero exit overrules a GREEN summary line (the runner's exit 2 is a usage
// or log-dir failure). That GREEN line is withheld, so the tier is unreported,
// and the caller records a tier with no verdict as RED, unless the stage was cut
// off before reaching it (tierSweepStageProgress).
//
// The integration and race stage is read the same way, with two exceptions.
// The RED exit (tierSweepRedExit) beside a RED line stands: the command exits 1
// when any tier it ran was RED, so that RED is what the exit reports and the
// GREEN line beside it is the other tier's verdict (gt-xyigz). And the rig's
// script exits 2 at a tier it does not offer, after the tiers before it have
// printed their verdicts, and those verdicts stand (gt-qgrdy). Any other exit
// withholds GREEN, and so does an unknown-tier line under exit 0
// (tierSweepExitStands).
func tierSweepStageReported(st tierSweepStage, res tierSweepStageResult) map[string]tierSweepTierResult {
	if st.runner == "" {
		reported := parseTierSweepSummaries(res.output)
		if !tierSweepExitStands(st, res, reported) {
			withholdTierSweepGreen(reported)
		}
		return reported
	}
	summary, _, _, red := tiersweep.ShellVerdict(res.output, res.exitCode)
	reported := parseTierSweepSummaries(summary)
	if red {
		withholdTierSweepGreen(reported)
	}
	return reported
}

// tierSweepRedExit is the one exit status cmd/tier-sweep reports for a tier that
// came back RED. The contract, as the command's package doc and tiersweep.Run
// state it: each tier's summary line is written as the tier ends, the run exits
// 0 when every tier was GREEN and 1 when any was RED, and refuses with
// tiersweep.UsageExit (2) for a command line, log directory or tier it cannot
// handle, which it reaches only after the tiers before it have printed. The
// rig's own script follows the same two codes: the RED exit for a tier that
// failed, UsageExit for a tier it does not offer. Any other status, a signal's
// -1 included, is not a tier's verdict.
const tierSweepRedExit = 1

// tierSweepExitStands reports whether a non-shell stage's exit leaves its GREEN
// verdicts standing. A declined stage stands (tierSweepDeclined), and so does
// the RED exit when the output accounts for it with a RED line: the stage is one
// command for two tiers, so tierSweepRedExit over a RED integration says nothing
// about the race tier that reported GREEN beside it (gt-xyigz). Only that status
// counts as the RED exit; 2 and a signal's -1 withhold GREEN whatever the output
// printed. With no RED line to account for it, only exit 0 stands, and only when
// the output names no unknown tier: the script declines by exiting 2, so a
// script that prints the decline line and exits 0 is not the decline shape, and
// its GREEN verdicts are withheld.
func tierSweepExitStands(st tierSweepStage, res tierSweepStageResult, reported map[string]tierSweepTierResult) bool {
	if len(tierSweepDeclined(st, res)) > 0 {
		return true
	}
	if res.exitCode == tierSweepRedExit && tierSweepAnyRed(reported) {
		return true
	}
	return res.exitCode == 0 && len(parseTierSweepUnknownTiers(res.output)) == 0
}

// tierSweepAnyRed reports whether a tier's own line came back RED.
func tierSweepAnyRed(reported map[string]tierSweepTierResult) bool {
	for _, ts := range reported {
		if ts.Verdict == tierSweepRed {
			return true
		}
	}
	return false
}

// withholdTierSweepGreen drops every GREEN verdict from reported, so the tiers
// they named are unreported and the caller records them RED if the stage reached
// them.
func withholdTierSweepGreen(reported map[string]tierSweepTierResult) {
	for tier, ts := range reported {
		if ts.Verdict == tierSweepGreen {
			delete(reported, tier)
		}
	}
}

// tierSweepBeadPrefix keys an open sweep bead for one rig and tier.
func tierSweepBeadPrefix(rig, tier string) string {
	return tierSweepRigBeadPrefix(rig) + tier + ": "
}

// tierSweepRigBeadPrefix is the title prefix every sweep bead for rig shares.
func tierSweepRigBeadPrefix(rig string) string {
	return fmt.Sprintf("tier sweep (%s): ", rig)
}

// tierSweepBeads opens the rig's writable bead store, or nil when none opens.
func (d *Daemon) tierSweepBeads(rig string) tierSweepBeadStore {
	if open := d.tierSweepSeams.beads; open != nil {
		return open(rig)
	}
	rigPath := filepath.Join(d.config.TownRoot, rig)
	return beads.NewPinned(beads.ResolveBeadsDir(rigPath), beads.WithBin(d.bdPathOrDefault()))
}

// tierSweepRecordBeads files one bead per failing unit of a RED tier, and
// closes a GREEN tier's open beads, never one a polecat has claimed. A
// bead-store error is logged and the sweep continues: the verdict is already
// recorded. A tier whose open beads cannot be listed is left alone, since
// filing without knowing which units already have a bead would open a
// duplicate P1 for each of them.
func (d *Daemon) tierSweepRecordBeads(rig, sha string, results map[string]tierSweepTierResult) {
	bd := d.tierSweepBeads(rig)
	if bd == nil {
		return
	}
	for tier, ts := range results {
		existing, err := tierSweepOpenBeads(bd, rig, tier)
		if err != nil {
			d.logger.Printf("tier_sweep: %s: listing %s beads for the %s tier, leaving it unrecorded: %v", rig, tierSweepRedLabel, tier, err)
			continue
		}
		if ts.Verdict != tierSweepRed {
			tierSweepCloseGreen(d, bd, rig, tier, sha, existing)
			continue
		}
		if tierSweepNoRunResult(ts) {
			// No run reported on this tier, so there is no failing unit for a
			// polecat to fix. The record keeps the tier RED and raises its
			// attention item; the next sweep re-runs the tip and files a bead
			// only if a run actually fails (gt-856oaq).
			tierSweepCloseNoRunBead(d, bd, rig, tier, sha, existing)
			d.logger.Printf("tier_sweep: %s: %s %s: no run result, no bead filed; the attention item stands until the next sweep%s", rig, tier, tierSweepRed, tierSweepCauseNote(ts.Cause))
			continue
		}
		for _, name := range tierSweepBeadNames(ts.FailedNames) {
			open, _ := tierSweepUnitFor(existing, rig, tier, name)
			tierSweepFileRed(d, bd, rig, tier, name, sha, ts, open)
		}
	}
}

// tierSweepNoRunResult reports whether a RED tier's only failure is that its
// run never produced a result (tierSweepRunnerNoResult): the run never started,
// was cut off, or wrote a result the daemon could not read. No unit failed, so
// there is nothing to file a bead for. A list naming anything else is a real
// failure and files as before.
func tierSweepNoRunResult(ts tierSweepTierResult) bool {
	return len(ts.FailedNames) == 1 && ts.FailedNames[0] == tierSweepRunnerNoResult
}

// tierSweepNoResultCause names the step that stopped a no-result stage, without the runner's prefix (gt-jie24r).
// With no failed step in the output it falls back to the stage's own error, the first sweep-run line, so a
// no-result stage never names no cause. Every caller takes the cause from here, scrubbed, so a credential a step
// printed reaches neither the stage record, the RED item nor the log (gt-v90ftl).
func tierSweepNoResultCause(output string) string {
	lines := strings.Split(strings.TrimRight(output, "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if line, ok := strings.CutPrefix(lines[i], "sweep-run: "); ok && strings.Contains(line, " failed") {
			if i+1 == len(lines) {
				return tierSweepScrubCause(line)
			}
			return tierSweepScrubCause(line + "; " + strings.TrimSpace(lines[i+1]))
		}
	}
	for _, line := range lines {
		if why, ok := strings.CutPrefix(line, "sweep-run: "); ok {
			return tierSweepScrubCause(why)
		}
	}
	return ""
}

// tierSweepCauseLimit bounds a no-result cause: a step's failed line and the line after it, not a whole log.
const tierSweepCauseLimit = 240

// tierSweepScrubCause removes the cause's credentials, then cuts it to tierSweepCauseLimit runes with a trailing
// "...": a '://' word loses its userinfo to util.RedactURL (config.LooksLikeSecret refuses any value holding
// "://", so the content scrub alone misses it), then land.ScrubText takes a bare token. The cut is last because
// cutting first could slice a token past the detector (gt-v90ftl).
func tierSweepScrubCause(cause string) string {
	cause = land.ScrubText(tierSweepRedactURLs(cause))
	if r := []rune(cause); len(r) > tierSweepCauseLimit {
		cause = string(r[:tierSweepCauseLimit]) + "..."
	}
	return cause
}

// tierSweepRedactURLs strips the userinfo from each whitespace-separated word of s that holds '://'.
func tierSweepRedactURLs(s string) string {
	words := strings.Fields(s)
	for i, w := range words {
		if strings.Contains(w, "://") {
			words[i] = util.RedactURL(w)
		}
	}
	return strings.Join(words, " ")
}

func tierSweepCauseNote(cause string) string {
	if cause == "" {
		return ""
	}
	return ": " + cause
}

// tierSweepCloseNoRunBead closes the open bead an earlier sweep filed under the
// runner's no-result reason, before tierSweepNoRunResult stopped filing one. That
// bead names no failing unit, so it would send a polecat after nothing. A bead a
// polecat has claimed is left to its owner, as tierSweepCloseGreen leaves it.
func tierSweepCloseNoRunBead(d *Daemon, bd tierSweepBeadStore, rig, tier, sha string, byUnit map[string]tierSweepUnitBead) {
	b, ok := tierSweepUnitFor(byUnit, rig, tier, tierSweepRunnerNoResult)
	if !ok || b.claimed {
		return
	}
	reason := fmt.Sprintf("%s run produced no result at %s, so no unit failed (tier sweep)", tier, shortSHA(sha))
	if err := bd.ForceCloseWithReason(reason, b.id); err != nil {
		d.logger.Printf("tier_sweep: %s: closing %s (%s %s): %v", rig, b.id, tier, tierSweepRunnerNoResult, err)
	}
}

// tierSweepUnitBead is the sweep bead standing for one failing unit.
type tierSweepUnitBead struct {
	id string
	// claimed is true when a polecat holds the bead (in progress or hooked).
	claimed bool
	// issue is the bead as the list read it, so a red run can tell whether
	// its text is in shape.
	issue *beads.Issue
}

// tierSweepOpenBeads maps the failing unit each unlanded sweep bead for rig and
// tier was filed for to its bead, by unit label first, else by its title (gt-8aqws8).
// A bead a polecat has claimed is in progress
// or hooked, not open, and still stands for the same failure
// (tierSweepRedBeadsOpen counts the same five statuses). When one unit has
// beads under several statuses the open one wins. A status list that fails
// fails the whole lookup: with one status unread the sweep cannot tell which
// units already have a bead.
func tierSweepOpenBeads(bd tierSweepBeadStore, rig, tier string) (map[string]tierSweepUnitBead, error) {
	prefix := tierSweepBeadPrefix(rig, tier)
	unitPrefix := tierSweepUnitLabelPrefix + tier + ":"
	out := map[string]tierSweepUnitBead{}
	for _, status := range tierSweepRedStatuses {
		issues, err := bd.List(beads.ListOptions{Status: status, Label: tierSweepRedLabel, Priority: -1, Limit: 0})
		if err != nil {
			return nil, err
		}
		for _, is := range issues {
			if is == nil {
				continue
			}
			key := ""
			for _, label := range is.Labels {
				if strings.HasPrefix(label, unitPrefix) {
					key = label
				}
			}
			if name, ok := strings.CutPrefix(is.Title, prefix); key == "" && ok {
				key = name
			}
			if key == "" {
				continue
			}
			if _, seen := out[key]; !seen {
				out[key] = tierSweepUnitBead{id: is.ID, claimed: status != "open", issue: is}
			}
		}
	}
	return out, nil
}

// tierSweepFileRed comments on the open bead for name, else files one. The
// pattern is the red-main owner's fileOrComment (internal/landworker/redmain.go).
func tierSweepFileRed(d *Daemon, bd tierSweepBeadStore, rig, tier, name, sha string, ts tierSweepTierResult, open tierSweepUnitBead) {
	detail := tierSweepRedDetail(tier, sha, ts)
	if open.id != "" {
		if err := bd.AddComment(open.id, "still red: "+detail); err != nil {
			d.logger.Printf("tier_sweep: %s: commenting on %s: %v", rig, open.id, err)
		}
		if !open.claimed {
			d.tierSweepReshapeOpen(bd, rig, tier, name, sha, ts, open)
		}
		return
	}
	description, acceptance := tierSweepBeadShape(tier, name, sha, ts, d.tierSweepTemplate())
	if _, err := bd.Create(beads.CreateOptions{
		Title:       tierSweepBeadPrefix(rig, tier) + name,
		Labels:      []string{tierSweepRedLabel, tierSweepUnitLabel(rig, tier, name)},
		Priority:    1,
		Description: description,
		Acceptance:  acceptance,
	}); err != nil {
		// bd puts the refusal after the command line, so only the tail is
		// carried; cutting on a rune boundary keeps it valid UTF-8 (gt-i5026t).
		tail := err.Error()
		if len(tail) > tierSweepErrorTailLimit {
			tail = tail[len(tail)-tierSweepErrorTailLimit:]
			for len(tail) > 0 && !utf8.RuneStart(tail[0]) {
				tail = tail[1:]
			}
		}
		d.logger.Printf("tier_sweep: %s: filing a bead for %s %s at %s: no task is open for this red unit; create refused: %s",
			rig, tier, name, shortSHA(sha), tail)
		d.escalateAlert(fmt.Sprintf("tier-sweep-red-unfiled:%s:%s:%s", rig, tier, name), "tier_sweep",
			fmt.Sprintf("tier sweep (%s): the %s unit %s at %s has no bead\nno task is open for this red unit: the bead create was refused\ntier log: %s\ncreate refused: %s",
				rig, tier, name, shortSHA(sha), ts.Log, tail))
	}
}

// tierSweepErrorTailLimit bounds the error text a refused filing carries, since
// bd writes the refusal last, after the command line (gt-i5026t).
const tierSweepErrorTailLimit = 500

// tierSweepCloseGreen closes the open beads a GREEN tier no longer needs. A
// bead a polecat has claimed is left to its owner: closing it would pull the
// bead out from under the polecat working it.
func tierSweepCloseGreen(d *Daemon, bd tierSweepBeadStore, rig, tier, sha string, byUnit map[string]tierSweepUnitBead) {
	for name, b := range byUnit {
		if b.claimed {
			continue
		}
		reason := fmt.Sprintf("%s tier green on main at %s (tier sweep)", tier, shortSHA(sha))
		if err := bd.ForceCloseWithReason(reason, b.id); err != nil {
			d.logger.Printf("tier_sweep: %s: closing %s (%s %s): %v", rig, b.id, tier, name, err)
		}
	}
}

// lastLines is out's final tierSweepLogTailLines lines; a shorter output is
// returned whole.
func lastLines(out string) string {
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) > tierSweepLogTailLines {
		lines = lines[len(lines)-tierSweepLogTailLines:]
	}
	return strings.Join(lines, "\n")
}

// tierSweepRunnerTimingNote splits an off-host stage's wall time where the
// result stamps it: the lag before the run started, its tests, and the tail
// from its finish to the stage reading the result. A line that shows only the
// stage's elapsed time cannot say which part went long.
//
// started and finished come from the pod's clock and stageStart and now from
// the daemon's, so a skew can make the lag or the tail negative: that is
// written as 0s. A result with no start or no finish, or one that finished
// before it started, has no split to show and gets the empty string.
func tierSweepRunnerTimingNote(stageStart, started, finished, now time.Time) string {
	if started.IsZero() || finished.IsZero() || finished.Before(started) {
		return ""
	}
	lag := started.Sub(stageStart)
	if lag < 0 {
		lag = 0
	}
	tail := now.Sub(finished)
	if tail < 0 {
		tail = 0
	}
	return fmt.Sprintf(" (start lag %s, tests %s, tail %s)",
		lag.Round(time.Second), finished.Sub(started).Round(time.Second), tail.Round(time.Second))
}

// tierSweepSweepSpan is the span a swept line's total covers: from the earliest
// of cycleStart and the non-zero workStarts before it, to end. A stage that
// adopts a finished result ran its tests before the cycle began, so its start
// widens the span. A zero start is no start; one at or after cycleStart does not.
func tierSweepSweepSpan(cycleStart, end time.Time, workStarts []time.Time) time.Duration {
	from := cycleStart
	for _, start := range workStarts {
		if !start.IsZero() && start.Before(from) {
			from = start
		}
	}
	return end.Sub(from)
}

// tierSweepCacheNote is the finished line's note for the cache trim record the
// run left beside its result (gt-fa3pkl): how far the sweep cache ended over
// its cap, and the cap itself, so a trim that could not reach the cap says so
// on the sweep's own line. A run with no record, or one that ended within its
// cap, gets the empty note; a record the daemon cannot read gets a note saying
// so, never the clean case.
//
// sweep-run writes cache-trim.json after result.json on purpose, since the trim
// is slow and must not delay the verdict. A backend whose result is written
// into the output directory can therefore have its result folded while the
// trim still runs: no record then is the empty note, not an error, and the
// sweep does not wait for it.
func tierSweepCacheNote(dir string) string {
	rec, ok, err := sweeprunner.ReadCacheTrim(dir)
	if err != nil {
		return " cache-trim record unreadable"
	}
	if !ok || rec.OverBytes <= 0 {
		return ""
	}
	return fmt.Sprintf(" cache over cap by %s (cap %s)",
		polecatimage.Human(rec.OverBytes), polecatimage.Human(rec.CapBytes))
}

// tierSweepCacheAttention raises the low attention item for a finished sweep
// run whose cache claim ended over its cap after every removal the rules allow
// (gt-ym0o68), so the reading reaches the operator beyond the sweep's own line.
// It is keyed by rig, so a repeat fold of the same run, or a later run over the
// cap, replaces the item rather than adding one. A zero or missing record clears
// it (gt-gi6o1j). sweep-run writes the record after the result, so a run folded
// in that window clears an earlier item until its own record lands. A record the
// daemon cannot read raises an item that says the figure is unknown, never the
// clean case.
func (d *Daemon) tierSweepCacheAttention(rig, dir string) {
	rec, ok, err := sweeprunner.ReadCacheTrim(dir)
	if err != nil {
		d.cacheTrimNoOp.raise(attention.Item{
			Key:      "cache-trim-sweep-" + rig,
			Kind:     attention.KindCacheTrimNoOp,
			Severity: attention.SeverityLow,
			Summary: fmt.Sprintf("the tier sweep's cache-trim record for %s is unreadable, so whether its cache claim ended over the cap is unknown",
				rig),
		})
		return
	}
	if !ok || rec.OverBytes <= 0 {
		// A missing record clears as well as a zero one. On a backend with no
		// Poll the run writes its result into dir itself, so sweep-run may not
		// have written cache-trim.json yet when the daemon reads; the clear is
		// then early. The next over-cap run raises the item again. Accepted
		// risk (gt-gi6o1j, overseer): the item is low severity.
		d.cacheTrimNoOp.clear("cache-trim-sweep-" + rig)
		return
	}
	d.cacheTrimNoOp.raise(attention.Item{
		Key:      "cache-trim-sweep-" + rig,
		Kind:     attention.KindCacheTrimNoOp,
		Severity: attention.SeverityLow,
		Summary: fmt.Sprintf("the tier sweep's cache claim for %s ended %s over its %s cap after every removal the rules allow",
			rig, polecatimage.Human(rec.OverBytes), polecatimage.Human(rec.CapBytes)),
	})
}

// tierSweepRunnerOutput returns the stage output with each tier's note written as its own line (gt-nl4xwr).
func tierSweepRunnerOutput(b *strings.Builder, res sweeprunner.Result) string {
	for _, tier := range res.Tiers {
		if tier.Note != "" {
			fmt.Fprintf(b, "sweep-run: %s: %s\n", tier.Tier, tier.Note)
		}
	}
	return b.String()
}
