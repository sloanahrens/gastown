package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/landings"
	"github.com/steveyegge/gastown/internal/metrics"
	"github.com/steveyegge/gastown/internal/reworkstats"
	"github.com/steveyegge/gastown/internal/workspace"
)

var (
	landSizeStatsWeeks  int
	landSizeStatsSince  string
	landSizeStatsJSON   bool
	landSizeStatsBySeat bool
)

// landSizeStatsDefaultWeeks is the window a run reports without --weeks.
const landSizeStatsDefaultWeeks = 4

// landSizeStatsMixedAgent is the seat row for a bead reviewed under more than one seat type.
const landSizeStatsMixedAgent = "(mixed)"

var landSizeStatsCmd = &cobra.Command{
	Use:   "size-stats",
	Short: "Report landings by added lines, with their time and attempt shares",
	Long: `Report the landed work by the size of the change it landed.

Each landing is bucketed by the lines its change added, and each bucket prints
the beads in it, the median polecat minutes they took, the share that needed
two or more polecat attempts and the share that took more than thirty minutes.

A record that carries no added lines, no polecat time or a time flagged as a
bound takes no bucket, because a bucket that folded any of them in would read
a short sample as a complete one. The count left out is printed under the
table, along with the landings outside the window and the record lines that
would not read, so a reader can tell a thin table from a complete one.

--by-seat prints one row per agent, with a (mixed) row for beads reviewed under more than one seat type, in place of the buckets. Verdicts and Rejected count om verdicts; Gate and Conflict count the landing rejections in the town's rejection ledger (.runtime/landings/rejections/rejections.jsonl) by kind. The ledger starts with the roll that added it, so a rejection before that roll is not counted.

Reads the rig landing ledgers the other gt land commands read, keeping the
landings in the last --weeks weeks ending with the current one, and writes no
file. --json prints the same numbers.

--since <time>, an RFC 3339 time no later than now, keeps the landings, and with
--by-seat the reviews and rejections, at or after it in place of --weeks; the
boundary is kept.

Examples:
  gt land size-stats
  gt land size-stats --weeks 8
  gt land size-stats --since 2026-12-23T22:43:00-06:00
  gt land size-stats --json`,
	Args: cobra.NoArgs,
	RunE: runLandSizeStats,
}

func init() {
	landSizeStatsBindFlags(landSizeStatsCmd, &landSizeStatsWeeks, &landSizeStatsSince, &landSizeStatsJSON, &landSizeStatsBySeat)
	landCmd.AddCommand(landSizeStatsCmd)
}

// landSizeStatsBindFlags registers the size-stats flags on cmd, bound to the
// given variables, and marks --weeks and --since mutually exclusive. A test
// binds them to its own variables, so no package-level flag state is shared.
func landSizeStatsBindFlags(cmd *cobra.Command, weeks *int, since *string, asJSON, bySeat *bool) {
	cmd.Flags().IntVar(weeks, "weeks", landSizeStatsDefaultWeeks, "weeks of landings to report, ending with the current one")
	cmd.Flags().StringVar(since, "since", "", "report from this RFC 3339 time, in place of --weeks: the landings at or after it, and with --by-seat the reviews and rejections at or after it")
	cmd.Flags().BoolVar(asJSON, "json", false, "print the report as JSON")
	cmd.Flags().BoolVar(bySeat, "by-seat", false, "print the seat table in place of the size buckets; a bead reviewed under two or more seat types counts in (mixed), and a seat switch that left no review (a seat that ended before om saw its work) is not detected; Verdicts and Rejected are om verdicts, and Gate and Conflict count the town's rejection ledger, which starts with the roll that added it")
	cmd.MarkFlagsMutuallyExclusive("weeks", "since")
}

func runLandSizeStats(cmd *cobra.Command, _ []string) error {
	var since *string
	if cmd.Flags().Changed("since") {
		since = &landSizeStatsSince
	}
	return landSizeStatsRun(workspace.FindFromCwdOrError, cmd.OutOrStdout(), time.Now(), landSizeStatsWeeks, since, landSizeStatsJSON, landSizeStatsBySeat)
}

// landSizeStatsRun picks the form the flags name.
func landSizeStatsRun(findTown func() (string, error), out io.Writer, now time.Time, weeks int, since *string, asJSON, bySeat bool) error {
	if bySeat {
		return landSeatStatsReportFrom(findTown, out, now, weeks, since, asJSON)
	}
	return landSizeStatsReportFrom(findTown, out, now, weeks, since, asJSON)
}

// landSizeStatsReport is the document both forms print: the buckets in report
// order, the count no bucket could take, and the counts the window left out,
// so a reader knows what the rows do not cover. Since is left out without --since.
type landSizeStatsReport struct {
	FirstWeek string                `json:"first_week"`
	LastWeek  string                `json:"last_week"`
	Since     string                `json:"since,omitempty"`
	Buckets   []landSizeStatsBucket `json:"buckets"`
	// Skipped counts the records no bucket could take: no added lines, no
	// polecat time, or a time flagged as a bound.
	Skipped int `json:"skipped"`
	// Outside counts the landings whose week is outside the window.
	Outside int `json:"outside_window"`
	// NoLandingTime counts the records with no landed_at: a week is read from
	// that field, so such a record folds into no week.
	NoLandingTime int `json:"no_landing_time"`
	// Unreadable counts the ledger lines that are not records, and with --by-seat
	// the review log lines the reader could not use.
	Unreadable int `json:"unreadable_lines"`
	// Seats is the --by-seat table; the JSON form leaves it out.
	Seats []reworkstats.SeatRow `json:"-"`
}

// landSizeStatsBucket is one added-lines bucket as both forms print it. A
// bucket with no record carries no figure, as a nil does in reworkstats.Week,
// so an empty bucket never reads as a fast one.
type landSizeStatsBucket struct {
	Label             string   `json:"label"`
	Beads             int      `json:"beads"`
	MedianMinutes     *float64 `json:"median_minutes"`
	MultiAttemptShare *float64 `json:"multi_attempt_share"`
	Over30Share       *float64 `json:"over_30_share"`
}

// landSizeStatsReportFrom is the command body over explicitly named inputs, so
// a test supplies the town and the clock without swapping the shared flag
// variables.
func landSizeStatsReportFrom(findTown func() (string, error), out io.Writer, now time.Time, weeks int, since *string, asJSON bool) error {
	report, err := landSizeStatsFromTown(findTown, now, weeks, since, metrics.WeekOf)
	if err != nil {
		return err
	}
	if asJSON {
		return writeLandSizeStatsJSON(out, report)
	}
	return writeLandSizeStatsTable(out, report)
}

// landSizeStatsFromTown reads the town's landing ledgers and buckets the
// records landed in the window. weekOf names a timestamp's week; the command
// passes metrics.WeekOf, and a test passes one that fails, to drive the refusal.
func landSizeStatsFromTown(findTown func() (string, error), now time.Time, weeks int, since *string, weekOf func(string) (string, error)) (landSizeStatsReport, error) {
	return landSizeStatsFromTownFor(findTown, now, weeks, since, weekOf, false)
}

// landSizeStatsFromTownFor is landSizeStatsFromTown; with bySeat it reads the
// review log and the rejection ledger and moves a bead reviewed under more than
// one seat type to (mixed).
// A non-nil since replaces the weeks window with the instant it names.
func landSizeStatsFromTownFor(findTown func() (string, error), now time.Time, weeks int, since *string, weekOf func(string) (string, error), bySeat bool) (landSizeStatsReport, error) {
	// The flags are refused before the town is resolved and its ledgers read, so
	// a bad --since or --weeks fails on the flag rather than on a town.
	var sinceAt *time.Time
	if since != nil {
		at, err := time.Parse(time.RFC3339, *since)
		if err != nil {
			return landSizeStatsReport{}, fmt.Errorf("--since %q: want an RFC 3339 time, for example 2026-12-23T22:43:00-06:00", *since)
		}
		if at.After(now) {
			return landSizeStatsReport{}, fmt.Errorf("--since %q: is after now (%s)", *since, now.Format(time.RFC3339))
		}
		sinceAt = &at
	} else if weeks < 1 {
		return landSizeStatsReport{}, fmt.Errorf("--weeks %d: want at least 1", weeks)
	}
	town, err := findTown()
	if err != nil {
		return landSizeStatsReport{}, fmt.Errorf("resolving the town: %w", err)
	}
	recs, unreadable, err := reworkstats.ReadLandings(landReworkStatsLandingsDir(town))
	if err != nil {
		return landSizeStatsReport{}, err
	}
	firstWeek, lastWeek, err := landSizeStatsWindow(now, weeks, sinceAt, weekOf)
	if err != nil {
		return landSizeStatsReport{}, err
	}
	kept, outside, noTime, err := landSizeStatsInWindow(recs, firstWeek, lastWeek, sinceAt, weekOf)
	if err != nil {
		return landSizeStatsReport{}, err
	}
	var seatReviews []land.ReviewRecord
	var seatRejections []land.RejectionRecord
	if bySeat {
		// A missing review log reads as no reviews; a read error stops the run.
		reviews, bad, err := reworkstats.ReadReviews(land.TownReviewsFile(town).Path)
		if err != nil {
			return landSizeStatsReport{}, err
		}
		unreadable += bad
		agents := map[string]map[string]bool{}
		for _, r := range reviews {
			if r.BeadID != "" && r.Agent != "" {
				if agents[r.BeadID] == nil {
					agents[r.BeadID] = map[string]bool{}
				}
				agents[r.BeadID][r.Agent] = true
			}
			in, err := landSeatInWindow(r.At, firstWeek, lastWeek, sinceAt, weekOf)
			if err != nil {
				return landSizeStatsReport{}, fmt.Errorf("the week of %s's review: %w", r.BeadID, err)
			}
			if in {
				seatReviews = append(seatReviews, r)
			}
		}
		// A missing rejection ledger reads as no rejections; a read error stops the run.
		rejections, badRejections, err := reworkstats.ReadRejections(land.TownRejectionsFile(town).Path)
		if err != nil {
			return landSizeStatsReport{}, err
		}
		unreadable += badRejections
		for _, r := range rejections {
			in, err := landSeatInWindow(r.At, firstWeek, lastWeek, sinceAt, weekOf)
			if err != nil {
				return landSizeStatsReport{}, fmt.Errorf("the week of %s's rejection: %w", r.BeadID, err)
			}
			if in {
				seatRejections = append(seatRejections, r)
			}
		}
		for i := range kept {
			if len(agents[kept[i].Bead]) > 1 {
				kept[i].Agent = landSizeStatsMixedAgent
			}
		}
	}
	buckets, skipped := reworkstats.SizeStats(kept)
	report := landSizeStatsReport{
		FirstWeek:     firstWeek,
		LastWeek:      lastWeek,
		Buckets:       landSizeStatsBuckets(buckets),
		Skipped:       skipped,
		Outside:       outside,
		NoLandingTime: noTime,
		Unreadable:    unreadable,
		Seats:         reworkstats.SeatStats(kept, seatReviews, seatRejections),
	}
	if sinceAt != nil {
		report.Since = sinceAt.Format(time.RFC3339Nano)
	}
	return report, nil
}

// landSizeStatsWindow is the weeks the report covers: the week now falls in and
// the weeks-1 before it, oldest first, or with since the week it falls in on.
func landSizeStatsWindow(now time.Time, weeks int, since *time.Time, weekOf func(string) (string, error)) (string, string, error) {
	last, err := weekOf(now.Format(time.RFC3339Nano))
	if err != nil {
		return "", "", fmt.Errorf("the week of %s: %w", now.Format(time.RFC3339), err)
	}
	if since != nil {
		first, err := weekOf(since.Format(time.RFC3339Nano))
		if err != nil {
			return "", "", fmt.Errorf("the week of --since %s: %w", since.Format(time.RFC3339), err)
		}
		return first, last, nil
	}
	// Subtracting whole weeks keeps the weekday, so its week is the one weeks-1
	// before the last.
	first, err := weekOf(now.AddDate(0, 0, -7*(weeks-1)).Format(time.RFC3339Nano))
	if err != nil {
		return "", "", fmt.Errorf("the week of the window's first day: %w", err)
	}
	return first, last, nil
}

// landSeatInWindow reports whether a review or rejection at the instant at falls
// in the window: its week between first and last, and at or after since when
// --since names one.
func landSeatInWindow(at time.Time, first, last string, since *time.Time, weekOf func(string) (string, error)) (bool, error) {
	week, err := weekOf(at.Format(time.RFC3339Nano))
	if err != nil {
		return false, err
	}
	return week >= first && week <= last && (since == nil || !at.Before(*since)), nil
}

// landSizeStatsInWindow keeps the records landed in weeks first to last, both
// included, and at or after since; it counts the ones it leaves out: a landing
// outside the window, and a record with no landed_at, counted rather than read.
func landSizeStatsInWindow(recs []landings.Record, first, last string, since *time.Time, weekOf func(string) (string, error)) ([]landings.Record, int, int, error) {
	var kept []landings.Record
	outside, noLandingTime := 0, 0
	for _, rec := range recs {
		if rec.LandedAt.IsZero() {
			noLandingTime++
			continue
		}
		week, err := weekOf(rec.LandedAt.Format(time.RFC3339Nano))
		if err != nil {
			return nil, 0, 0, fmt.Errorf("the week of %s's landing: %w", rec.Bead, err)
		}
		// The names carry one format, so they sort as the days they name. The
		// since cut is by instant: a landing in its week but before it is outside.
		if week < first || week > last || (since != nil && rec.LandedAt.Before(*since)) {
			outside++
			continue
		}
		kept = append(kept, rec)
	}
	return kept, outside, noLandingTime, nil
}

// landSizeStatsBuckets renders SizeStats's buckets: one with a record carries
// its figures, an empty one carries none.
func landSizeStatsBuckets(from []reworkstats.SizeBucket) []landSizeStatsBucket {
	buckets := make([]landSizeStatsBucket, 0, len(from))
	for _, b := range from {
		row := landSizeStatsBucket{Label: b.Label, Beads: b.Beads}
		if b.Beads > 0 {
			// SizeStats gives every figure of a bucket that holds a record.
			median, multi, over30 := b.MedianMinutes, b.MultiAttemptShare, b.Over30Share
			row.MedianMinutes, row.MultiAttemptShare, row.Over30Share = &median, &multi, &over30
		}
		buckets = append(buckets, row)
	}
	return buckets
}

// writeLandSizeStatsJSON prints the report as one JSON document, the numbers
// the table renders.
func writeLandSizeStatsJSON(w io.Writer, report landSizeStatsReport) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(report); err != nil {
		return fmt.Errorf("writing the report: %w", err)
	}
	return nil
}

// writeLandSizeStatsTable prints one row per bucket, in report order, then the
// counts the rows leave out. The table is built in a strings.Builder, which
// cannot fail, and written to w once, so a refused write to w is the run's
// error.
func writeLandSizeStatsTable(w io.Writer, report landSizeStatsReport) error {
	var b strings.Builder
	fmt.Fprint(&b, landSizeStatsHeader("size stats", report))
	tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "Bucket\tBeads\tMedian min\t2+ attempts\tOver 30 min")
	for _, row := range report.Buckets {
		fmt.Fprintf(tw, "%s\t%d\t%s\t%s\t%s\n", row.Label, row.Beads,
			landSizeStatsMinutesCell(row.MedianMinutes),
			landSizeStatsShareCell(row.MultiAttemptShare),
			landSizeStatsShareCell(row.Over30Share))
	}
	_ = tw.Flush()

	var notes []string
	if report.Skipped > 0 {
		notes = append(notes, fmt.Sprintf("%d record(s) left out of every bucket: no added lines or no polecat time", report.Skipped))
	}
	notes = append(notes, landSizeStatsCountNotes(report)...)
	if len(notes) > 0 {
		fmt.Fprintf(&b, "\n%s\n", strings.Join(notes, "\n"))
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// landSizeStatsHeader names the window a table covers, by --since when set.
func landSizeStatsHeader(name string, report landSizeStatsReport) string {
	if report.Since != "" {
		return fmt.Sprintf("%s: since %s (weeks %s to %s)\n", name, report.Since, report.FirstWeek, report.LastWeek)
	}
	return fmt.Sprintf("%s: %s to %s\n", name, report.FirstWeek, report.LastWeek)
}

// landSizeStatsCountNotes names the counts the window and the reader left out.
func landSizeStatsCountNotes(report landSizeStatsReport) []string {
	var notes []string
	if report.Outside > 0 {
		notes = append(notes, fmt.Sprintf("%d landing(s) outside the window", report.Outside))
	}
	if report.NoLandingTime > 0 {
		notes = append(notes, fmt.Sprintf("%d record(s) with no landed_at, in no week", report.NoLandingTime))
	}
	if report.Unreadable > 0 {
		notes = append(notes, fmt.Sprintf("%d unreadable record line(s) skipped", report.Unreadable))
	}
	return notes
}

// landSeatStatsReport is the --by-seat --json document: the window, the seat rows
// and the counts the table notes.
type landSeatStatsReport struct {
	FirstWeek     string                `json:"first_week"`
	LastWeek      string                `json:"last_week"`
	Since         string                `json:"since,omitempty"`
	Seats         []reworkstats.SeatRow `json:"seats"`
	Outside       int                   `json:"outside_window"`
	NoLandingTime int                   `json:"no_landing_time"`
	Unreadable    int                   `json:"unreadable_lines"`
}

// landSeatStatsReportFrom is the --by-seat form: the seat table, or with asJSON
// the same numbers as one document, over the same town, ledgers and window.
func landSeatStatsReportFrom(findTown func() (string, error), out io.Writer, now time.Time, weeks int, since *string, asJSON bool) error {
	report, err := landSizeStatsFromTownFor(findTown, now, weeks, since, metrics.WeekOf, true)
	if err != nil {
		return err
	}
	if asJSON {
		return writeLandSeatStatsJSON(out, report)
	}
	var b strings.Builder
	fmt.Fprint(&b, landSizeStatsHeader("seat stats", report))
	_ = writeLandSeatStatsTable(&b, report.Seats) // a strings.Builder write never fails
	if notes := landSizeStatsCountNotes(report); len(notes) > 0 {
		fmt.Fprintf(&b, "\n%s\n", strings.Join(notes, "\n"))
	}
	_, err = io.WriteString(out, b.String())
	return err
}

// writeLandSeatStatsJSON prints the seat rows and the counts the table notes.
func writeLandSeatStatsJSON(w io.Writer, report landSizeStatsReport) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(landSeatStatsReport{report.FirstWeek, report.LastWeek, report.Since, report.Seats, report.Outside, report.NoLandingTime, report.Unreadable}); err != nil {
		return fmt.Errorf("writing the seat report: %w", err)
	}
	return nil
}

// landSizeStatsMinutesCell renders a bucket's median minutes, or "-" for a
// bucket no record reached.
func landSizeStatsMinutesCell(minutes *float64) string {
	if minutes == nil {
		return "-"
	}
	return fmt.Sprintf("%.1f", *minutes)
}

// landSizeStatsShareCell renders a share, or "-" for a bucket no record
// reached.
func landSizeStatsShareCell(share *float64) string {
	if share == nil {
		return "-"
	}
	return fmt.Sprintf("%.1f%%", *share*100)
}

// writeLandSeatStatsTable prints one row per seat, in the order given, with its
// landings, one-round share and median polecat minutes; a missing reviewed or
// timed record prints "-"; Verdicts and Rejected are om verdict counts, and Gate
// and Conflict are the rejection ledger's counts.
func writeLandSeatStatsTable(w io.Writer, rows []reworkstats.SeatRow) error {
	var b strings.Builder
	tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "Agent\tLandings\tOne-round\tMedian min\tVerdicts\tRejected\tGate\tConflict")
	for _, row := range rows {
		fmt.Fprintf(tw, "%s\t%d\t%s\t%s\t%d\t%d\t%d\t%d\n", row.Agent, row.Landings,
			landSeatStatsShareCell(row.OneRound, row.Reviewed),
			landSizeStatsMinutesCell(row.MedianPolecatMinutes),
			row.Verdicts, row.Rejected, row.GateRejected, row.ConflictRejected)
	}
	_ = tw.Flush()
	_, err := io.WriteString(w, b.String())
	return err
}

// landSeatStatsShareCell renders the one-round share of reviewed landings, or "-".
func landSeatStatsShareCell(oneRound, reviewed int) string {
	if reviewed == 0 {
		return "-"
	}
	share := float64(oneRound) / float64(reviewed)
	return landSizeStatsShareCell(&share)
}
