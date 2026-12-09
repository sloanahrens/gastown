package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/metrics"
	"github.com/steveyegge/gastown/internal/update"
	"github.com/steveyegge/gastown/internal/workspace"
)

func init() {
	metricsCmd.AddCommand(newMetricsRunCmd(workspace.FindFromCwdOrError, runMetricsHour))
}

// metricsHourOptions are the hour's inputs that come from the run command's
// flags, so a run names its census file without the hour reading the command.
type metricsHourOptions struct {
	// CensusPath is where the run's bd census rows belong; the empty string names
	// no file.
	CensusPath string
}

// writeCensus writes the run's bd census rows to path, the per-run file the
// daemon folds into its census line. It is a variable so a test sees the rows
// the command hands over without a file; production is beads.WriteCensusSink
// (gt-unau01).
var writeCensus = beads.WriteCensusSink

// newMetricsRunCmd builds `gt metrics run` over the town lookup and the hour it
// starts. A test supplies both, so it reads the options the flags become and runs
// no hour.
func newMetricsRunCmd(findTown func() (string, error), runHour func(context.Context, io.Writer, string, metricsHourOptions) error) *cobra.Command {
	var censusPath string
	cmd := &cobra.Command{
		Use:   "run",
		Short: "Run one town-metrics hour: snapshot, install regime events, Jev dataset refresh, then analyse, and the weekly story-point retrain, under the single-flight lock",
		Long: `Takes <town>/.runtime/town-metrics.lock, then runs the snapshot, records the
install receipts the regime log does not hold, the Jev dataset refresh once in
each period the analysis is due, and the analysis, passing the receipts through.
It then retrains the story-point weights and adopts the proposal when a week has
passed since the last decision. A run that finds the lock held by another run
prints a skipped line and exits 0, so the daemon records the hour as skipped
rather than as a failure. Every step runs whichever one fails, and the command
fails with the first failing step's error. A dataset failure is logged one line
each and does not fail the command. An hour whose analysis extracted also fails
when the extract left gaps in its footer, after the day's tables and the
receipt are written. The weekly retrain writes one line naming its outcome; a
retrain or adoption that fails, a last-run stamp it cannot read, or a town it
cannot wire, fails the command too.

This is the one entry point the daemon's town-metrics plugin calls.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			town, err := findTown()
			if err != nil {
				return err
			}
			hourErr := runHour(cmd.Context(), cmd.OutOrStdout(), town, metricsHourOptions{CensusPath: censusPath})
			// A run without the flag writes nothing (gt-zqtpir): the live
			// daemon calls the command that way until its wrapper passes a
			// path, and WriteCensusSink on an empty path would first open its
			// temp file in the working directory, then fail the rename.
			if censusPath == "" {
				return hourErr
			}
			// The census lands whatever the hour returned (gt-vy6709): the rows
			// are the hour's own bd calls, and a failed hour's calls belong to
			// the daemon's census as much as a good hour's. After a good hour a
			// failed write fails the run (gt-ojdn7c). After a failed hour the
			// hour's error is the one reported, as it is when several steps
			// fail, so the write's failure is not carried beside it.
			writeErr := writeCensus(censusPath, beads.CensusSnapshotAndReset())
			if hourErr != nil {
				return hourErr
			}
			return writeErr
		},
	}
	cmd.Flags().StringVar(&censusPath, "census-path", "", "Path for the run's bd census rows")
	return cmd
}

// townMetricsActor is who the hour records the install regime events under. It
// is the process, not a session: the hour runs in the pod with no operator and
// no session actor to name.
const townMetricsActor = "town-metrics"

// datasetStampName is the file beside the analysis stamp that names the due
// period the Jev datasets are current for.
const datasetStampName = "datasets.stamp"

// metricsHourSteps are the hour's jobs after the lock. Production passes the
// functions below; a test passes fakes, so the hour's order and its error
// precedence are driven without the snapshot's probes or the analysis's commands.
type metricsHourSteps struct {
	// opts are the hour's inputs from the run command's flags.
	opts     metricsHourOptions
	snapshot func(context.Context, io.Writer, string) error
	regime   func(io.Writer, string) error
	// analyse runs the daily analysis. beforeRun is called once, before the
	// analysis's first step, with the due period, on an hour the analysis runs
	// and not otherwise. Its result names the day's extract directory, empty on
	// an hour that ran no extract, which the gap check reads the footer from.
	analyse func(ctx context.Context, out io.Writer, town string, beforeRun func(context.Context, string)) (metrics.AnalysisResult, error)
	// dataset refreshes every enabled battery's Jev dataset and returns how many
	// it wrote and each failure.
	dataset func(ctx context.Context, town string) (int, []error)
	// weekly runs the story-points retrain when a week has passed, and then its
	// adoption when story_points.auto_adopt is on. It runs after the analysis, so a
	// day the analysis extracts has the landings table the retrain reads.
	weekly func(ctx context.Context, out io.Writer, town string) error
	// now is the clock each step's timing line is read on. Nil means time.Now.
	now func() time.Time
}

// hostMetricsHourSteps are the hour's jobs over the town it runs in.
func hostMetricsHourSteps() metricsHourSteps {
	return hourlyStepsOver(analysisOptions, metrics.OSEnv, runMetricsAnalyseResult)
}

// hourlyStepsOver is hostMetricsHourSteps over the analysis parts a test swaps:
// the town's analysis options, the environment they run in, and the analysis
// itself. Production passes analysisOptions, metrics.OSEnv and
// runMetricsAnalyseResult; a test passes the real options builder and a fake
// run, so it reads the options the hourly run builds without an analysis or a
// host environment (gt-ltx5e9).
func hourlyStepsOver(
	optsFor func(string) metrics.AnalysisOptions,
	envFor func(string) metrics.Env,
	run func(context.Context, io.Writer, metrics.Env, metrics.AnalysisOptions) (metrics.AnalysisResult, error),
) metricsHourSteps {
	return metricsHourSteps{
		snapshot: runMetricsSnapshot,
		regime: func(out io.Writer, town string) error {
			env := envFor(town)
			err := recordInstallRegimeEvents(out, env, townMetricsActor)
			if herr := recordAppliedRunRegimeEvents(out, env, town, townMetricsActor); err == nil {
				err = herr
			}
			return err
		},
		analyse: func(ctx context.Context, out io.Writer, town string, beforeRun func(context.Context, string)) (metrics.AnalysisResult, error) {
			opts := optsFor(town)
			opts.BeforeRun = beforeRun
			return run(ctx, out, envFor(town), opts)
		},
		dataset: jevDatasetHour,
		weekly: func(ctx context.Context, out io.Writer, town string) error {
			// The key is read when the week is due, by the reader the metrics package
			// calls after its week guard: a patrol block that does not parse fails that
			// due run, and an hour whose week is not due never reads it.
			return hostWeeklyCommands(town, out).RunStoryPointsWeekly(ctx)
		},
	}
}

// hostWeeklyCommands is the weekly story-points step the host runs for town: the commands the
// closure of hostMetricsHourSteps runs, so a test can change a seam (the clock, the wiring)
// and still run what the host runs.
func hostWeeklyCommands(town string, out io.Writer) metrics.Commands {
	return metrics.Commands{
		Today:           time.Now().Format(time.DateOnly),
		Town:            town,
		Out:             out,
		BdGateway:       hostBdGateway(),
		AutoAdoptReader: weeklyAutoAdoptReader(town),
	}
}

// weeklyAutoAdoptReader reads story_points.auto_adopt from the town's patrol config when called:
// an absent block or key is off, and a block that does not parse is an error, so the setting is
// never read as off or on from a config nobody could read.
func weeklyAutoAdoptReader(town string) func() (bool, error) {
	return func() (bool, error) {
		sd, err := readSpecDispatchConfig(town)
		if err != nil {
			return false, err
		}
		return sd.StoryPointsAutoAdopt(), nil
	}
}

// runMetricsHour is one hour of the plugin: the lock, then the steps in order.
// The snapshot's failure is the one reported when several fail, because the
// hour's record is the snapshot.
func runMetricsHour(ctx context.Context, out io.Writer, town string, opts metricsHourOptions) error {
	steps := hostMetricsHourSteps()
	steps.opts = opts
	return runMetricsHourWith(ctx, out, town, steps)
}

// runMetricsHourWith is runMetricsHour over steps. The dataset refresh is the
// analysis's beforeRun, so it runs only when the analysis is due, decided by the
// analysis's own stamp check, and before the analysis's first step. It writes a
// stamp naming the due period, so the other hours of that period skip it while a
// failing analysis retries. A dataset failure is logged one line each and never
// stops the analysis or fails the hour. The weekly story-points job runs last, so
// an hour that analyses has today's extract in place for it, and it runs whatever
// the analysis decided. An hour whose analysis extracted is also refused when
// its footer carries a gap, after the analysis wrote the day's tables and its
// receipt (gt-t9ll9c). Each step prints one timing line after it runs, failed or
// not, so the plugin log shows how long each finished step took. A step the
// plugin's time cap kills prints no line, so the gap after the last line names
// it. A run that finds the lock held runs no step and prints none.
func runMetricsHourWith(ctx context.Context, out io.Writer, town string, steps metricsHourSteps) error {
	if steps.weekly == nil {
		return errors.New("metrics hour: the steps have no weekly job, so the story-point weights would never be retrained")
	}
	lockPath := filepath.Join(town, ".runtime", "town-metrics.lock")
	lock, err := metrics.AcquireTownLock(lockPath)
	if errors.Is(err, metrics.ErrLockHeld) {
		fmt.Fprintf(out, "[town-metrics] another run holds %s; the next cooldown retries\n", lockPath)
		fmt.Fprintln(out, "[plugin-result skipped]")
		return nil
	}
	if err != nil {
		return err
	}
	defer func() {
		if err := lock.Release(); err != nil {
			fmt.Fprintf(out, "[town-metrics] releasing %s: %v\n", lockPath, err)
		}
	}()

	now := steps.now
	if now == nil {
		now = time.Now
	}
	step := func(name string, run func() error) error {
		start := now()
		err := run()
		fmt.Fprintf(out, "[town-metrics] %s took %s\n", name, now().Sub(start).Round(time.Millisecond))
		return err
	}
	refresh := func(ctx context.Context, period string) {
		refreshDatasets(ctx, out, town, period, steps.dataset, now)
	}
	snapshotErr := step("snapshot", func() error { return steps.snapshot(ctx, out, town) })
	regimeErr := step("regime", func() error { return steps.regime(out, town) })
	var analysis metrics.AnalysisResult
	analyseErr := step("analyse", func() (err error) {
		analysis, err = steps.analyse(ctx, out, town, refresh)
		return err
	})
	var gapsErr error
	if analyseErr == nil {
		gapsErr = extractGaps(town, analysis.DayDir)
	}
	weeklyErr := step("weekly", func() error { return steps.weekly(ctx, out, town) })
	if snapshotErr != nil {
		return snapshotErr
	}
	if regimeErr != nil {
		return regimeErr
	}
	if analyseErr != nil {
		return analyseErr
	}
	if gapsErr != nil {
		return gapsErr
	}
	return weeklyErr
}

// extractGaps refuses a day whose extract footer carries a gap, so an hour that
// could not read its sources is recorded as failed rather than as a clean run
// that published figures it did not have (gt-t9ll9c). dayDir is empty on an hour
// whose analysis was not due: no extract ran, so there is no new footer to
// judge. A footer the hour cannot read is an error too, never a day without
// gaps.
func extractGaps(town, dayDir string) error {
	if dayDir == "" {
		return nil
	}
	result, err := metrics.LoadResult(metrics.OSEnv(town), dayDir)
	if err != nil {
		return fmt.Errorf("extract footer: %w", err)
	}
	gaps := result.Footer.Gaps
	if len(gaps) == 0 {
		return nil
	}
	gapWord := "gaps"
	if len(gaps) == 1 {
		gapWord = "gap"
	}
	if len(gaps[0]) != 2 {
		return fmt.Errorf("extract left %d %s, and the first is not a source and a reason: %v", len(gaps), gapWord, gaps[0])
	}
	return fmt.Errorf("extract left %d %s, first: %s: %s", len(gaps), gapWord, gaps[0][0], gaps[0][1])
}

// refreshDatasets refreshes the Jev datasets for period unless the stamp beside
// the analysis stamp names that same period, so a period whose analysis failed
// after the refresh does not export them again on its next hour. The stamp is
// written only when every battery and question exported, so a refresh that lost
// a pair is retried by the period's next hour. Nothing here fails the hour: a
// stamp that cannot be read or written is logged one line, and an unreadable
// stamp refreshes anyway rather than leaving the datasets stale on a guess, then prints its duration.
func refreshDatasets(ctx context.Context, out io.Writer, town, period string, dataset func(context.Context, string) (int, []error), now func() time.Time) {
	stampPath := filepath.Join(metrics.AnalysisDir(town), datasetStampName)
	current, err := datasetsCurrentFor(stampPath, period)
	if err != nil {
		fmt.Fprintf(out, "[town-metrics] jev dataset: %v; refreshing anyway\n", err)
	}
	if current {
		return
	}
	start := now()
	written, failures := dataset(withDatasetTiming(ctx, out, now), town)
	fmt.Fprintf(out, "[town-metrics] jev dataset: %d written\n", written)
	fmt.Fprintf(out, "[town-metrics] jev dataset refresh took %s\n", now().Sub(start).Round(time.Millisecond))
	for _, f := range failures {
		fmt.Fprintf(out, "[town-metrics] jev dataset: %v\n", f)
	}
	if len(failures) > 0 {
		return
	}
	if err := writeDatasetStamp(stampPath, period); err != nil {
		fmt.Fprintf(out, "[town-metrics] jev dataset: %v\n", err)
	}
}

// datasetsCurrentFor reports whether the dataset stamp names period. A missing
// stamp is not current; one that cannot be read is an error, which the hour
// logs before refreshing anyway.
func datasetsCurrentFor(stampPath, period string) (bool, error) {
	data, err := os.ReadFile(stampPath)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading the dataset stamp %s: %w", stampPath, err)
	}
	return strings.TrimSpace(string(data)) == datasetStampLine(period), nil
}

// writeDatasetStamp records that the datasets are current for period. A write
// need not be atomic: a stamp torn by a crash does not name the period, which
// reads as not current, so the next hour refreshes again.
func writeDatasetStamp(stampPath, period string) error {
	if err := os.MkdirAll(filepath.Dir(stampPath), 0o755); err != nil {
		return fmt.Errorf("jev dataset stamp %s: %w", stampPath, err)
	}
	if err := os.WriteFile(stampPath, []byte(datasetStampLine(period)+"\n"), 0o644); err != nil {
		return fmt.Errorf("jev dataset stamp %s: %w", stampPath, err)
	}
	return nil
}

// datasetStampLine is the dataset stamp's one line; the read and the write share
// it, so the two cannot disagree on the format.
func datasetStampLine(period string) string {
	return "datasets refreshed for due period " + period
}

// recordInstallRegimeEvents appends one install regime event for every applied
// receipt the town's regime log does not hold, so an install is in the log the
// hour it lands without a person typing it. A receipt line the run cannot use
// prints one line and the other receipts still record. A receipts file the run
// cannot read fails the step, and the hour with it, after the other receipts are
// recorded. A record the log cannot take also fails the step, and it stops the
// step there.
func recordInstallRegimeEvents(out io.Writer, env metrics.Env, actor string) error {
	res, err := metrics.RecordInstallReceipts(env, actor, func(line string) {
		fmt.Fprintln(out, "[town-metrics] "+line)
	})
	if res.Recorded > 0 {
		fmt.Fprintf(out, "[town-metrics] recorded %d install regime events (%d already recorded)\n", res.Recorded, res.Skipped)
	}
	if err != nil {
		return fmt.Errorf("install regime events: %w", err)
	}
	return nil
}

// recordAppliedRunRegimeEvents appends one install regime event for every
// applied run the town's update history holds, so a cluster update reaches the
// change log without a receipt. A history it cannot read fails the hour.
func recordAppliedRunRegimeEvents(out io.Writer, env metrics.Env, town, actor string) error {
	lines, err := update.ReadHistory(update.Dir(town), math.MaxInt) // every run, so the first hour backfills
	if err != nil {
		return fmt.Errorf("applied run regime events: %w", err)
	}
	res, err := metrics.RecordAppliedRuns(env, actor, appliedRuns(lines), func(line string) {
		fmt.Fprintln(out, "[town-metrics] "+line)
	})
	// A town with no history prints nothing new.
	if res.Recorded > 0 || res.Skipped > 0 {
		fmt.Fprintf(out, "[town-metrics] recorded %d applied update regime events (%d already recorded)\n", res.Recorded, res.Skipped)
	}
	if err != nil {
		return fmt.Errorf("applied run regime events: %w", err)
	}
	return nil
}
