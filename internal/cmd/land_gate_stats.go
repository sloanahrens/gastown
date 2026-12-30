package cmd

import (
	"fmt"
	"io"
	"sort"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/workspace"
)

// landGateStatsNotRecorded is the failed check printed for a failed run that names none.
const landGateStatsNotRecorded = "not recorded"

var landGateStatsSince string

var landGateStatsCmd = &cobra.Command{
	Use:   "gate-stats",
	Short: "Count failed gate runs by rig and failed check",
	Long: `Count the failed gate runs by rig and failed check.

Reads only the current gate-runs file (.runtime/metrics/gate-runs.jsonl), not
rotated ones, and prints the oldest and newest timestamp of the runs it counted,
so the counts cover no more than that span. A failed run that names no
failed_check counts under "not recorded"; a passed run counts in no check.

--since keeps only the runs at or after an RFC 3339 time. An unparseable
--since or a failed read is an error, never an empty table.

Examples:
  gt land gate-stats
  gt land gate-stats --since 2026-12-23T00:00:00Z`,
	Args: cobra.NoArgs,
	RunE: runLandGateStats,
}

func init() {
	landGateStatsCmd.Flags().StringVar(&landGateStatsSince, "since", "", "count only runs at or after this RFC 3339 time")
	landCmd.AddCommand(landGateStatsCmd)
}

func runLandGateStats(cmd *cobra.Command, _ []string) error {
	var since *string
	if cmd.Flags().Changed("since") {
		since = &landGateStatsSince
	}
	return landGateStatsRun(workspace.FindFromCwdOrError, cmd.OutOrStdout(), since)
}

// landGateStatsKey is one row's rig and failed check.
type landGateStatsKey struct{ rig, check string }

// landGateStatsRun is the command body over explicitly named inputs, so a test
// supplies the town without swapping the shared flag variable.
func landGateStatsRun(findTown func() (string, error), w io.Writer, since *string) error {
	var sinceAt *time.Time
	if since != nil {
		at, err := time.Parse(time.RFC3339, *since)
		if err != nil {
			return fmt.Errorf("--since %q: want an RFC 3339 time, for example 2026-12-23T22:43:00-06:00", *since)
		}
		sinceAt = &at
	}
	town, err := findTown()
	if err != nil {
		return fmt.Errorf("resolving the town: %w", err)
	}
	runs, unparsed, err := land.ReadGateRuns(town)
	if err != nil {
		return err
	}
	counts := map[landGateStatsKey]int{}
	total, failed := 0, 0
	var oldest, newest time.Time
	for _, r := range runs {
		if sinceAt != nil && r.TS.Before(*sinceAt) {
			continue
		}
		if total == 0 || r.TS.Before(oldest) {
			oldest = r.TS
		}
		if total == 0 || r.TS.After(newest) {
			newest = r.TS
		}
		total++
		if r.Passed {
			continue
		}
		failed++
		check := r.FailedCheck
		if check == "" {
			check = landGateStatsNotRecorded
		}
		counts[landGateStatsKey{r.Rig, check}]++
	}
	keys := make([]landGateStatsKey, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].rig != keys[j].rig {
			return keys[i].rig < keys[j].rig
		}
		return keys[i].check < keys[j].check
	})
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	if total == 0 {
		fmt.Fprintln(tw, "gate stats: no runs counted")
	} else {
		fmt.Fprintf(tw, "gate stats: %s to %s (current gate-runs file only)\n", oldest.Format(time.RFC3339Nano), newest.Format(time.RFC3339Nano))
	}
	fmt.Fprintf(tw, "Runs: %d, Failed: %d\nUnreadable lines skipped: %d\n", total, failed, unparsed)
	fmt.Fprintln(tw, "Rig\tFailed check\tCount")
	for _, k := range keys {
		fmt.Fprintf(tw, "%s\t%s\t%d\n", k.rig, k.check, counts[k])
	}
	return tw.Flush()
}
