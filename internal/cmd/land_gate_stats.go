package cmd

import (
	"cmp"
	"encoding/json"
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
var landGateStatsJSON bool

var landGateStatsCmd = &cobra.Command{
	Use:   "gate-stats",
	Short: "Count failed gate runs by rig and failed check",
	Long: `Count the failed gate runs by rig and failed check.

Reads only the current gate-runs file (.runtime/metrics/gate-runs.jsonl), not
rotated ones, and prints the oldest and newest timestamp of the runs it counted,
so the counts cover no more than that span. A failed run that names no
failed_check counts under "not recorded"; a passed run counts in no check.
The table also prints the failed-test read counts and, when a failed run names
a test, the tests with their runs.

--since keeps only the runs at or after an RFC 3339 time. An unparseable
--since or a failed read is an error, never an empty table.

--json prints the same counts, totals and record window as one JSON document,
plus tests_read (failed runs by FailedTestsRead: named, none_named, log_unreadable, else not_recorded),
tests_dropped (sum of FailedTestsDropped), and tests (per rig, pkg, test: runs; on_base_unchanged,
runs with on_base "yes" and file_changed "no", which does not prove a flake).

Examples:
  gt land gate-stats
  gt land gate-stats --since 2026-12-23T00:00:00Z`,
	Args: cobra.NoArgs,
	RunE: runLandGateStats,
}

func init() {
	landGateStatsCmd.Flags().StringVar(&landGateStatsSince, "since", "", "count only runs at or after this RFC 3339 time")
	landGateStatsCmd.Flags().BoolVar(&landGateStatsJSON, "json", false, "print the report as JSON")
	landCmd.AddCommand(landGateStatsCmd)
}

func runLandGateStats(cmd *cobra.Command, _ []string) error {
	var since *string
	if cmd.Flags().Changed("since") {
		since = &landGateStatsSince
	}
	return landGateStatsRun(workspace.FindFromCwdOrError, cmd.OutOrStdout(), since, landGateStatsJSON)
}

// landGateStatsKey is one row's rig and failed check.
type landGateStatsKey struct{ rig, check string }

// landGateStatsRow is one rig and failed check count, as the JSON document prints it.
type landGateStatsRow struct {
	Rig         string `json:"rig"`
	FailedCheck string `json:"failed_check"`
	Count       int    `json:"count"`
}

// landGateStatsTest is one test a failed run named; OnBaseUnchanged is not a flake verdict.
type landGateStatsTest struct {
	Rig             string `json:"rig"`
	Pkg             string `json:"pkg"`
	Test            string `json:"test"`
	Runs            int    `json:"runs"`
	OnBaseUnchanged int    `json:"on_base_unchanged"`
}

// landGateStatsReport is the --json document: the counts, totals and record window.
type landGateStatsReport struct {
	Counts       []landGateStatsRow  `json:"counts"`
	Runs         int                 `json:"runs"`
	Failed       int                 `json:"failed"`
	Unreadable   int                 `json:"unreadable_lines"`
	Oldest       string              `json:"oldest,omitempty"`
	Newest       string              `json:"newest,omitempty"`
	TestsRead    map[string]int      `json:"tests_read"`
	TestsDropped int                 `json:"tests_dropped"`
	Tests        []landGateStatsTest `json:"tests"`
}

// landGateStatsRun is the command body over explicitly named inputs, so a test
// supplies the town without swapping the shared flag variable; asJSON selects
// the JSON document in place of the table.
func landGateStatsRun(findTown func() (string, error), w io.Writer, since *string, asJSON bool) error {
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
	type testKey struct{ rig, pkg, test string }
	testsRead, testsDropped := map[string]int{land.FailedTestsNamed: 0, land.FailedTestsNoneNamed: 0, land.FailedTestsLogUnreadable: 0, "not_recorded": 0}, 0
	testCounts := map[testKey][2]int{} // runs, on_base_unchanged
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
		testsDropped += r.FailedTestsDropped
		read := r.FailedTestsRead
		if _, ok := testsRead[read]; !ok {
			read = "not_recorded"
		}
		testsRead[read]++
		seen := map[testKey]bool{}
		for _, ft := range r.FailedTests {
			k := testKey{r.Rig, ft.Pkg, ft.Test}
			if seen[k] {
				continue
			}
			seen[k] = true
			c := testCounts[k]
			c[0]++
			if ft.OnBase == "yes" && ft.FileChanged == "no" {
				c[1]++
			}
			testCounts[k] = c
		}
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
	rows := make([]landGateStatsRow, 0, len(keys))
	for _, k := range keys {
		rows = append(rows, landGateStatsRow{Rig: k.rig, FailedCheck: k.check, Count: counts[k]})
	}
	tests := make([]landGateStatsTest, 0, len(testCounts))
	for k, c := range testCounts {
		tests = append(tests, landGateStatsTest{Rig: k.rig, Pkg: k.pkg, Test: k.test, Runs: c[0], OnBaseUnchanged: c[1]})
	}
	sort.Slice(tests, func(i, j int) bool {
		a, b := tests[i], tests[j]
		if a.Runs != b.Runs {
			return a.Runs > b.Runs
		}
		return cmp.Or(cmp.Compare(a.Rig, b.Rig), cmp.Compare(a.Pkg, b.Pkg), cmp.Compare(a.Test, b.Test)) < 0
	})
	if asJSON {
		report := landGateStatsReport{Counts: rows, Runs: total, Failed: failed, Unreadable: unparsed,
			TestsRead: testsRead, TestsDropped: testsDropped, Tests: tests}
		if total > 0 {
			report.Oldest = oldest.Format(time.RFC3339Nano)
			report.Newest = newest.Format(time.RFC3339Nano)
		}
		return writeLandGateStatsJSON(w, report)
	}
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
	fmt.Fprintf(tw, "Failed tests read: named %d, none_named %d, log_unreadable %d, not recorded %d; tests dropped %d\n",
		testsRead[land.FailedTestsNamed], testsRead[land.FailedTestsNoneNamed], testsRead[land.FailedTestsLogUnreadable], testsRead["not_recorded"], testsDropped)
	if len(tests) > 0 {
		fmt.Fprintln(tw, "Rig\tPackage\tTest\tRuns\tOn base, file unchanged")
		for _, ft := range tests {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%d\n", ft.Rig, ft.Pkg, ft.Test, ft.Runs, ft.OnBaseUnchanged)
		}
	}
	return tw.Flush()
}

// writeLandGateStatsJSON prints the report as one JSON document, the numbers
// the table renders.
func writeLandGateStatsJSON(w io.Writer, report landGateStatsReport) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(report); err != nil {
		return fmt.Errorf("writing the gate stats report: %w", err)
	}
	return nil
}
