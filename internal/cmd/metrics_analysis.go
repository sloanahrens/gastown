package cmd

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
	"github.com/steveyegge/gastown/internal/metrics"
	"github.com/steveyegge/gastown/internal/workspace"
)

// The analyse command's flags: --box-search turns the search on, rebuilding
// mango and running the mango stage; --within-era and --under-minutes narrow
// what that search's split reads.
const (
	analyseBoxSearchFlag    = "box-search"
	analyseWithinEraFlag    = "within-era"
	analyseUnderMinutesFlag = "under-minutes"
)

func init() {
	metricsCmd.AddCommand(newMetricsAnalyseCmd(workspace.FindFromCwdOrError, runMetricsAnalyseOnHost))
}

// metricsAnalyseRun runs the analysis over a town with its options and prints
// the receipt.
type metricsAnalyseRun func(ctx context.Context, out io.Writer, town string, opts metrics.AnalysisOptions) error

// newMetricsAnalyseCmd builds the analyse command. find resolves the town and
// run analyses it: the production pair is workspace.FindFromCwdOrError and
// runMetricsAnalyseOnHost, and a test passes fakes so the flags are driven
// through the command the binary registers.
func newMetricsAnalyseCmd(find func() (string, error), run metricsAnalyseRun) *cobra.Command {
	var flags analyseFlags
	cmd := &cobra.Command{
		Use:   "analyse",
		Short: "Rebuild the town-metrics panel when the last analysis is a day old",
		Long: `Runs the daily analysis when its stamp in <town>/.runtime/metrics/latest is
older than a day: rebuilding the mango binary if its origin/main moved, running
the extract, joining the landings to the snapshots and the sandbox peaks, and
running the mango stage over the three targets. The panel, the joined landings
and the stamp are published into <town>/.runtime/metrics/latest.

--box-search does the mango work parked as a quarterly offline re-run:
it rebuilds mango from its origin/main and runs the mango stage over the targets.
Without it the search is off, no mango command runs, and the panel's targets is
an empty list; the extract, the join and the stamp publish as usual.

--within-era cuts the search's split to the last runtime era, so its train and
holdout both come from that era rather than the whole last era against earlier
ones. --under-minutes hands the split only the landings whose sp_minutes is
below the bound, which is refused when negative and off at zero. Both narrow
what the search reads, so giving either without --box-search is refused; the
joined table and the panel's other figures keep every landing in every case.

A run that is not due does nothing and exits 0, so the hourly plugin can call it
beside the snapshot. A step that fails leaves the old panel and the old stamp in
place.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			flags.underMinutesSet = cmd.Flags().Changed(analyseUnderMinutesFlag)
			return runMetricsAnalyseCmd(cmd, find, run, flags)
		},
	}
	cmd.Flags().BoolVar(&flags.boxSearch, analyseBoxSearchFlag, false, "Rebuild mango from its origin/main and run the mango stage over the targets; without it the search is off and the panel has no target rows")
	cmd.Flags().BoolVar(&flags.withinEra, analyseWithinEraFlag, false, "Cut the search's split to the last runtime era, so train and holdout both come from it; needs --box-search")
	cmd.Flags().Float64Var(&flags.underMinutes, analyseUnderMinutesFlag, 0, "Hand the search's split only the landings under this sp_minutes bound, which must not be negative; needs --box-search")
	return cmd
}

// analyseFlags are the analyse command's flags. underMinutesSet records that
// --under-minutes was given, since zero is the option's off value and the flag
// still needs the search it narrows.
type analyseFlags struct {
	boxSearch       bool
	withinEra       bool
	underMinutes    float64
	underMinutesSet bool
}

// runMetricsAnalyseCmd reads the town with find and hands run the town's
// options with the flags applied. A negative bound, or either narrowing option
// without the search it narrows, is refused before the town is read.
func runMetricsAnalyseCmd(cmd *cobra.Command, find func() (string, error), run metricsAnalyseRun, flags analyseFlags) error {
	if flags.underMinutes < 0 {
		return fmt.Errorf("--%s must not be negative, got %g", analyseUnderMinutesFlag, flags.underMinutes)
	}
	if !flags.boxSearch && (flags.withinEra || flags.underMinutesSet) {
		return fmt.Errorf("--%s and --%s need --%s: both narrow the search's split", analyseWithinEraFlag, analyseUnderMinutesFlag, analyseBoxSearchFlag)
	}
	town, err := find()
	if err != nil {
		return err
	}
	opts := analysisOptions(town)
	opts.BoxSearch = flags.boxSearch
	opts.WithinLastEra = flags.withinEra
	opts.UnderMinutes = flags.underMinutes
	return run(cmd.Context(), cmd.OutOrStdout(), town, opts)
}

// runMetricsAnalyseOnHost is the analyse command's production analysis: the
// host's environment over the town the command resolved.
func runMetricsAnalyseOnHost(ctx context.Context, out io.Writer, town string, opts metrics.AnalysisOptions) error {
	return runMetricsAnalyse(ctx, out, metrics.OSEnv(town), opts)
}

// analysisOptions is the town's own mango repository, the binary built from it
// for this platform, and the history archive the bead-change table reads, for
// the two callers that wire the real environment.
func analysisOptions(town string) metrics.AnalysisOptions {
	return metrics.AnalysisOptions{
		MangoGitDir: filepath.Join(town, "mango", ".repo.git"),
		MangoBin:    metrics.PlatformMangoBin(town),
		ArchiveDir:  func() (string, error) { return metrics.MetricsArchiveDir(town) },
		BdGateway:   hostBdGateway(),
	}
}

// runMetricsAnalyse runs the analysis in env and prints one receipt line: what
// it published, or that the last run is still current. It is the analyse
// command's run, which has no use for the result the hour reads.
//
// Nothing here needs the gt source checkout: the extract runs in process inside
// the town (gt-fsoh3), so a town whose gastown/ holds no cmd/gt/main.go still
// analyses. The env is a parameter because the lookup that failed such a town
// lived in this function, and the regression test drives it with a fake
// (gt-w4brv).
func runMetricsAnalyse(ctx context.Context, out io.Writer, env metrics.Env, opts metrics.AnalysisOptions) error {
	_, err := runMetricsAnalyseResult(ctx, out, env, opts)
	return err
}

// runMetricsAnalyseResult is runMetricsAnalyse also returning the result, whose
// DayDir the hour reads the footer from after the receipt is written (gt-t9ll9c).
func runMetricsAnalyseResult(ctx context.Context, out io.Writer, env metrics.Env, opts metrics.AnalysisOptions) (metrics.AnalysisResult, error) {
	res, err := metrics.RunAnalysis(ctx, env, opts)
	if err != nil {
		return res, err
	}
	if !res.Ran {
		_, err := fmt.Fprintf(out, "analyse: not due, the last analysis is under %s old\n", metrics.DailyEvery)
		return res, err
	}
	_, err = fmt.Fprintf(out, "analyse %s: %d landings, %d targets -> %s\n",
		res.Panel.GeneratedAt, res.Landings, len(res.Panel.Targets), filepath.Join(res.Dir, "panel.json"))
	if err == nil && res.SnapshotsSkipped > 0 {
		_, err = fmt.Fprintf(out, "analyse: %d snapshot(s) skipped, their ts does not parse\n", res.SnapshotsSkipped)
	}
	if err != nil || len(res.PeaksSkipped) == 0 {
		return res, err
	}
	_, err = fmt.Fprintf(out, "analyse: %d peak file(s) skipped, their rows are not joined: %s\n",
		len(res.PeaksSkipped), strings.Join(res.PeaksSkipped, ", "))
	return res, err
}
