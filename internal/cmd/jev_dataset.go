package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/steveyegge/gastown/internal/daemon"
	"github.com/steveyegge/gastown/internal/jev/dataset"
	"github.com/steveyegge/gastown/internal/jev/health"
	"github.com/steveyegge/gastown/internal/jev/scorecard"
	"github.com/steveyegge/gastown/internal/workspace"
)

// jevDatasetDeps is what the dataset subcommand takes from the host: the town
// whose batteries it reads and the environment lookup that decides whether the
// session is in the daemon pod. A test supplies both, so no unit test needs a
// working directory inside a town or a set KUBERNETES_SERVICE_HOST.
type jevDatasetDeps struct {
	findTownRoot func() (string, error)
	getenv       func(string) string
}

// realJevDatasetDeps is jevDatasetDeps on this host.
func realJevDatasetDeps() jevDatasetDeps {
	return jevDatasetDeps{findTownRoot: workspace.FindFromCwdOrError, getenv: os.Getenv}
}

// jevDatasetFlags is one dataset command's flags; a command owns its own so a
// later run never inherits an earlier run's values.
type jevDatasetFlags struct {
	battery  string
	question string
	since    string
	out      string
	all      bool
}

// newJevDatasetCmd builds `gt jev dataset`.
func newJevDatasetCmd(d jevDatasetDeps) *cobra.Command {
	var f jevDatasetFlags
	cmd := &cobra.Command{
		Use:   "dataset",
		Short: "Export a battery question's labeled answers as a flat CSV",
		Long: `Read a battery's log through its registered adapter and write one row per
labeled item that answered --question, for the mango analysis to mine: where
Jev disagrees with the label and what distinguishes its failures. The file
holds ids and features only. Prompt text, passages, titles, transcripts and
log samples never enter it, and a question whose name could carry them is an
error rather than a silently dropped column.

The columns are the opaque row id, the day, hour and weekday of the answer,
the model, the answer (a noul probability, a score or the choice name), the
answer's calibration band or score level, the choice's confidence, the label as
true or false with its rule and source, a ref_ column for each ref the adapter
put on the item (rig, agent, attempt and target only), and an ans_ column for
each other question the same item answered. Rows are written in hash order,
not time order, so any leading hundred rows are a sample of the file. A
categorical column with more than fifteen distinct values is dropped and named
in the dict. An empty cell is a missing value.

The dict beside the file names each column, the type mango will infer for it,
what it means, the row count, the rows' date range and the dropped columns.
--out defaults to <town>/.runtime/jev-dataset, and the files are named
<battery>.<question>.csv and <battery>.<question>.dict.md.

--all exports every question of every battery the town enables, the set the
hourly town-metrics run refreshes, in place of --battery and --question. A battery or
question that fails is named on its own error line and the rest still export;
the command exits 1 when any failed.
` + jevPodHelp + `

Examples:
  gt jev dataset --battery progress --question looping --since 30d
  gt jev dataset --battery dispatch --question fits_twenty_minutes --out ./scratch
  gt jev dataset --all`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := jevRequirePod(d.getenv, cmd); err != nil {
				return err
			}
			if f.all {
				return runJevDatasetAll(cmd.Context(), cmd.OutOrStdout(), d, f, time.Now())
			}
			if f.battery == "" || f.question == "" {
				return fmt.Errorf("--battery and --question are required unless --all is given")
			}
			return runJevDataset(cmd.Context(), cmd.OutOrStdout(), d, f, time.Now())
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&f.battery, "battery", "", "Battery to export (required unless --all)")
	fl.StringVar(&f.question, "question", "", "Question whose labeled answers become the rows (required unless --all)")
	fl.StringVar(&f.since, "since", "", "Export only lines from this window ending now: Nd or a Go duration (default: all time)")
	fl.StringVar(&f.out, "out", "", "Directory for the CSV and the dict (default: <town>/.runtime/jev-dataset)")
	fl.BoolVar(&f.all, "all", false, "Export every question of every enabled battery, instead of one --battery and --question")
	return cmd
}

func init() {
	jevCmd.AddCommand(newJevDatasetCmd(realJevDatasetDeps()))
}

// runJevDataset finds the town and exports the question out of it.
func runJevDataset(ctx context.Context, w io.Writer, d jevDatasetDeps, f jevDatasetFlags, now time.Time) error {
	townRoot, err := d.findTownRoot()
	if err != nil {
		return fmt.Errorf("finding the town root: %w", err)
	}
	return jevDatasetWithFlags(ctx, w, townRoot, f.battery, f.question, f.since, f.out, now)
}

// jevDatasetWithFlags reads the battery, exports the question and names the
// files it wrote.
func jevDatasetWithFlags(ctx context.Context, w io.Writer, townRoot, battery, question, since, out string, now time.Time) error {
	from, err := parseSince(since, now)
	if err != nil {
		return err
	}
	a, err := scorecard.Open(battery, townRoot)
	if err != nil {
		return err
	}
	read, err := scorecard.Read(ctx, a, from)
	if err != nil {
		return err
	}
	if out == "" {
		out = dataset.Dir(townRoot)
	}
	csvPath, dictPath, rows, err := dataset.Export(read, battery, scorecard.QuestionID(question), out)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "wrote %s and %s (%d rows)\n", csvPath, dictPath, rows)
	return err
}

// runJevDatasetAll exports every question of every enabled battery and returns
// the failures joined, so the command exits 1 when any pair did not export.
func runJevDatasetAll(ctx context.Context, w io.Writer, d jevDatasetDeps, f jevDatasetFlags, now time.Time) error {
	if f.battery != "" || f.question != "" {
		return fmt.Errorf("--all exports every battery and question; drop --battery and --question")
	}
	townRoot, err := d.findTownRoot()
	if err != nil {
		return fmt.Errorf("finding the town root: %w", err)
	}
	from, err := parseSince(f.since, now)
	if err != nil {
		return err
	}
	cfg, err := daemon.ReadPatrolConfig(townRoot)
	if err != nil {
		return fmt.Errorf("reading the patrol config: %w", err)
	}
	out := f.out
	if out == "" {
		out = dataset.Dir(townRoot)
	}
	written, failures := exportAllJevDatasets(ctx, townRoot, out, enabledJevBatteries(cfg), from)
	if _, err := fmt.Fprintf(w, "wrote %d dataset(s) to %s\n", written, out); err != nil {
		return err
	}
	return errors.Join(failures...)
}

// jevDatasetHour is the hour's dataset refresh: every question of every enabled
// battery into the default dataset directory, over the window the last all-time
// export picks. It returns how many were written and the failures for the hour
// to log, one line each.
func jevDatasetHour(ctx context.Context, townRoot string) (int, []error) {
	cfg, err := daemon.ReadPatrolConfig(townRoot)
	if err != nil {
		return 0, []error{fmt.Errorf("reading the patrol config: %w", err)}
	}
	return jevDatasetHourFor(ctx, townRoot, enabledJevBatteries(cfg), time.Now)
}

// jevDatasetHourFor is jevDatasetHour over the batteries named, on the clock now,
// so a test fixes both: the clock decides whether the hour reads the last 30
// days or all time. The window follows the time of the last all-time export
// read from the dataset directory. A marker that cannot be read or parsed is
// the zero time, so the hour exports all time and the marker error is one of the
// failures: a broken marker costs a full export and a line, never a silent skip.
// A clean all-time export, one with no failures, records its time as the marker,
// so the next hours read the 30-day window until the marker is a week old.
func jevDatasetHourFor(ctx context.Context, townRoot string, batteries []string, now func() time.Time) (int, []error) {
	out := dataset.Dir(townRoot)
	lastAllTime, markerErr := readJevAllTimeMarker(out)
	at := now()
	window := jevDatasetFrom(at, lastAllTime)
	written, failures := exportAllJevDatasets(ctx, townRoot, out, batteries, window)
	if window.IsZero() && len(failures) == 0 {
		if err := writeJevAllTimeMarker(out, at); err != nil {
			failures = append(failures, err)
		}
	}
	if markerErr != nil {
		failures = append(failures, markerErr)
	}
	return written, failures
}

// enabledJevBatteries names the batteries the town turned on, in health's table
// order: the same patrol keys `gt jev health` reads, so the two agree on what
// is running.
func enabledJevBatteries(cfg *daemon.DaemonPatrolConfig) []string {
	enabled := jevHealthConfig(cfg).Enabled
	var names []string
	for _, b := range health.Batteries {
		if enabled[b.ConfigKey] {
			names = append(names, b.Name)
		}
	}
	return names
}

// exportAllJevDatasets writes one dataset per question each named battery's log
// answers, into out, over the window from. It goes past a battery or question
// that fails, so one pair cannot hold back the rest, and returns the number
// written and each failure as its own error naming the pair. When the context
// carries a timing, each battery's read and export times print to its writer,
// and so does the read detail of an adapter that reports one.
func exportAllJevDatasets(ctx context.Context, townRoot, out string, batteries []string, from time.Time) (int, []error) {
	var failures []error
	written := 0
	timing, timed := datasetTimingFrom(ctx)
	// stamp reads the carried clock, or returns the zero time without a timing.
	stamp := func() time.Time {
		if !timed {
			return time.Time{}
		}
		return timing.now()
	}
	// printTimedLine writes one line for the battery when a timing is carried.
	// A line that does not print is one more failure for the battery, named by
	// what.
	printTimedLine := func(name, what, line string) {
		if !timed {
			return
		}
		if _, err := io.WriteString(timing.out, line); err != nil {
			failures = append(failures, fmt.Errorf("battery %q: printing its %s: %w", name, what, err))
		}
	}
	// note prints one phase's duration for the battery.
	note := func(name, phase string, start time.Time) {
		printTimedLine(name, phase+" time", fmt.Sprintf("[town-metrics] jev dataset %s %s took %s\n", name, phase, stamp().Sub(start).Round(time.Millisecond)))
	}
	for _, name := range batteries {
		a, err := scorecard.Open(name, townRoot)
		if err != nil {
			failures = append(failures, fmt.Errorf("battery %q: %w", name, err))
			continue
		}
		readStart := stamp()
		read, err := scorecard.Read(ctx, a, from)
		note(name, "read", readStart)
		if d, ok := a.(scorecard.ReadDetailer); ok {
			if detail := d.ReadDetail(); detail != "" {
				printTimedLine(name, "read detail", fmt.Sprintf("[town-metrics] jev dataset %s read detail: %s\n", name, detail))
			}
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("battery %q: reading its log: %w", name, err))
			continue
		}
		// A missing log has no questions, so it would export nothing and read as
		// a clean battery; it is named as the failure it is.
		if read.LogMissing {
			failures = append(failures, fmt.Errorf("battery %q: its log is missing, so there is nothing to export", name))
			continue
		}
		exportStart := stamp()
		for _, q := range scorecard.Questions(read) {
			if _, _, _, err := dataset.Export(read, name, q, out); err != nil {
				failures = append(failures, fmt.Errorf("%s.%s: %w", name, q, err))
				continue
			}
			written++
		}
		note(name, "export", exportStart)
	}
	return written, failures
}
