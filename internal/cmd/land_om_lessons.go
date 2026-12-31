package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/omlessons"
	"github.com/steveyegge/gastown/internal/workspace"
)

var (
	landOmLessonsSince      string
	landOmLessonsDays       int
	landOmLessonsRecords    string
	landOmLessonsJSON       bool
	landOmLessonsPropose    bool
	landOmLessonsDirectives string
)

// landOmLessonsCmd counts the rejection classes the weekly lessons pass works
// from. It reads the review log om-stats reads, and writes nothing.
var landOmLessonsCmd = &cobra.Command{
	Use:   "om-lessons",
	Short: "Cluster om's findings into rejection classes, by window",
	Long: `Cluster om's findings into the rejection classes the lessons pass counts.

Reads the town's review records (.runtime/landings/reviews.jsonl) and prints, per
class of the class table, the findings, the findings per review, the beads they
were found on and the landing rounds burned — the attempts past the first on a
bead where the class carried a major or critical finding — in the window and in
the window before it, so a class that grew or shrank reads at a glance. The
classes carrying a major or critical finding in either window are listed again
under a Major findings heading.

A window is --days calendar days (7 by default). Without --since it ends today,
so each run counts the week just gone; --since pins its first day.

A finding that matches no keyword of the class table, or whose om class is not
one a matching row can carry, is counted under om's own class when it carries
one of the six: the report appends a row per such class after the table's rows,
named "om class <class>, no row's words", whichever window the finding falls in.
A finding with no om class, or one that is none of the six, is unclassified,
and the report lists its title: that list is how a class the table is missing
shows itself.

A path given with --records must exist, so a typo is an error. The town's default
may be absent, and a town that has not landed yet is an empty report. A record
written before the log kept finding text carries none; those are counted apart
and fail nothing.

With --propose, the command prints instead one shaped directive-edit bead draft
for each class with at least 5 findings in the window: the counts, three example
bead ids, the rule that covers the class or the word gap, and the landing rounds
it burned. A class under 5 findings is listed as too few to say. A class with
enough findings that no seat can act on is listed in one line and gets no
draft, as the daemon files none; a row for findings no table row took is listed
the same way. The rules come from the directive files named
by --directives, and a directive with no numbered rules is an error. The drafts
go to stdout; the command files nothing.

The command reads only: it writes no file.

Examples:
  gt land om-lessons
  gt land om-lessons --since 2026-10-01 --days 14
  gt land om-lessons --json --records scratch/reviews.jsonl
  gt land om-lessons --propose --directives directives`,
	Args: cobra.NoArgs,
	RunE: runLandOmLessons,
}

func init() {
	landOmLessonsCmd.Flags().StringVar(&landOmLessonsSince, "since", "", "first day of the window, as YYYY-MM-DD (default: a window ending today)")
	landOmLessonsCmd.Flags().IntVar(&landOmLessonsDays, "days", omlessons.DefaultDays, "window length in days; the prior window is the days before it")
	landOmLessonsCmd.Flags().StringVar(&landOmLessonsRecords, "records", "", "review records file (default: <town>/.runtime/landings/reviews.jsonl)")
	landOmLessonsCmd.Flags().BoolVar(&landOmLessonsJSON, "json", false, "print the report as JSON")
	landOmLessonsCmd.Flags().BoolVar(&landOmLessonsPropose, "propose", false, "print a directive-edit bead draft for each class with enough findings, instead of the table")
	landOmLessonsCmd.Flags().StringVar(&landOmLessonsDirectives, "directives", "directives", "directory holding polecat.md and _common.md, read for the rule coverage of --propose")
	landCmd.AddCommand(landOmLessonsCmd)
}

func runLandOmLessons(cmd *cobra.Command, _ []string) error {
	if landOmLessonsPropose {
		if landOmLessonsJSON {
			return errors.New("--propose prints drafts as text: drop --json")
		}
		return landOmLessonsProposeFrom(workspace.FindFromCwdOrError, cmd.OutOrStdout(), time.Now(), landOmLessonsSince, landOmLessonsDays, landOmLessonsRecords, landOmLessonsDirectives)
	}
	return landOmLessonsReport(cmd.OutOrStdout(), time.Now(), landOmLessonsSince, landOmLessonsDays, landOmLessonsRecords, landOmLessonsJSON)
}

// landOmLessonsReport is the command body with the clock named, so a test
// drives both windows without a flag.
func landOmLessonsReport(out io.Writer, now time.Time, sinceValue string, days int, recordsFlag string, asJSON bool) error {
	return landOmLessonsReportFrom(workspace.FindFromCwdOrError, out, now, sinceValue, days, recordsFlag, asJSON)
}

// landOmLessonsReportFrom is the command body over explicitly named inputs, so
// a test supplies the town, the clock and the records without swapping the
// shared flag variables.
func landOmLessonsReportFrom(findTown func() (string, error), out io.Writer, now time.Time, sinceValue string, days int, recordsFlag string, asJSON bool) error {
	report, err := landOmLessonsCluster(findTown, now, sinceValue, days, recordsFlag)
	if err != nil {
		return err
	}
	if asJSON {
		return writeLandOmLessonsJSON(out, report)
	}
	return writeLandOmLessonsTable(out, report)
}

// landOmLessonsCluster reads the review log and clusters its verdicts over the
// two windows the flags name. The report and the proposals both come from it.
func landOmLessonsCluster(findTown func() (string, error), now time.Time, sinceValue string, days int, recordsFlag string) (omlessons.Report, error) {
	since, err := parseLandOmStatsSince(sinceValue)
	if err != nil {
		return omlessons.Report{}, err
	}
	span, err := omlessons.Windows(now, since, days)
	if err != nil {
		return omlessons.Report{}, err
	}
	path, named, err := landOmLessonsRecordsPath(recordsFlag, findTown)
	if err != nil {
		return omlessons.Report{}, err
	}
	records, err := readLandOmLessonsRecords(path, named, span.Prior.Start)
	if err != nil {
		return omlessons.Report{}, err
	}
	return omlessons.Cluster(records, span), nil
}

// landOmLessonsProposeFrom prints the directive-edit drafts for the classes
// with enough findings in the window. The coverage of each class is read from
// the directive files in directivesDir; a directive that cannot be read is an
// error, so a missing file never reads as a list of gaps.
func landOmLessonsProposeFrom(findTown func() (string, error), out io.Writer, now time.Time, sinceValue string, days int, recordsFlag, directivesDir string) error {
	report, err := landOmLessonsCluster(findTown, now, sinceValue, days, recordsFlag)
	if err != nil {
		return err
	}
	rules, err := readLandOmLessonsRules(directivesDir)
	if err != nil {
		return err
	}
	return writeLandOmLessonsProposals(out, report, rules, directivesDir)
}

// landOmLessonsRuleHeading matches a numbered rule's heading in a directive,
// such as "## 1. Failure is not success (fail-open)". Rule numbers run 1 to 99.
var landOmLessonsRuleHeading = regexp.MustCompile(`^## ([1-9][0-9]?)\. `)

// landOmLessonsDirectiveFiles are the directive files whose numbered rules
// count as coverage: the polecat rules and the shared rules.
var landOmLessonsDirectiveFiles = []string{"polecat.md", "_common.md"}

// readLandOmLessonsRules returns the set of rule numbers the directive files in
// dir carry, as their decimal text. A file that cannot be read is an error; so
// is a directive set with no numbered rule at all, since that would read every
// class as a gap.
func readLandOmLessonsRules(dir string) (map[string]bool, error) {
	rules := map[string]bool{}
	for _, name := range landOmLessonsDirectiveFiles {
		path := filepath.Join(dir, name)
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("reading the directive: %w", err)
		}
		for _, line := range strings.Split(string(data), "\n") {
			if m := landOmLessonsRuleHeading.FindStringSubmatch(line); m != nil {
				rules[m[1]] = true
			}
		}
	}
	if len(rules) == 0 {
		return nil, fmt.Errorf("%s holds no numbered rules: every class would read as a gap", dir)
	}
	return rules, nil
}

// writeLandOmLessonsProposals prints a draft for each class with enough
// findings, and a too-few line for each class without. A class with enough
// findings that no seat can act on prints one line and no draft, because the
// daemon files none; so does a row for findings no table row took, which says
// no row's words matched. Under the findings floor either is too few to say
// like any other class. The drafts are text for the overseer, who writes the
// edit itself.
func writeLandOmLessonsProposals(w io.Writer, report omlessons.Report, rules map[string]bool, directivesDir string) error {
	var b strings.Builder
	fmt.Fprintf(&b, "om lessons proposals: %s (%d days), against %s\n",
		landOmLessonsRange(report.Window), report.Days, landOmLessonsRange(report.Prior))
	fmt.Fprintf(&b, "rules read from %s; a class needs %d findings in the window to get a draft\n",
		directivesDir, omlessons.ProposeMinFindings)
	for _, p := range omlessons.Proposals(report, rules) {
		if p.TooFew {
			fmt.Fprintf(&b, "\ntoo few to say: %s (%d finding(s) in the window)\n", p.Name, p.Current.Findings)
			continue
		}
		if p.NoRow {
			fmt.Fprintf(&b, "\nno draft, no row's words matched: %s (%d finding(s) in the window)\n", p.Name, p.Current.Findings)
			continue
		}
		if p.NoSeatAction {
			fmt.Fprintf(&b, "\nno seat can act: %s (%d finding(s) in the window)\n", p.Name, p.Current.Findings)
			continue
		}
		fmt.Fprintf(&b, "\n--- %s (%s)\n", p.Name, p.ID)
		b.WriteString(omlessons.ProposalDraft(p, directivesDir))
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// landOmLessonsRecordsPath fills an empty --records with the town's review
// log, and reports whether the operator named the path.
func landOmLessonsRecordsPath(recordsFlag string, findTown func() (string, error)) (path string, named bool, err error) {
	if path = strings.TrimSpace(recordsFlag); path != "" {
		return path, true, nil
	}
	townRoot, err := findTown()
	if err != nil {
		return "", false, fmt.Errorf("resolving the town: %w", err)
	}
	return land.TownReviewsFile(townRoot).Path, false, nil
}

// readLandOmLessonsRecords reads the verdicts at or after since through the
// review log's own reader. The reader reads an absent log as no records,
// because a town that has not landed yet has none; a path the operator named
// must exist, so a typo cannot read as that same empty report.
func readLandOmLessonsRecords(path string, named bool, since time.Time) ([]land.ReviewRecord, error) {
	if named {
		if _, err := os.Stat(path); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil, fmt.Errorf("%s does not exist: %w", path, err)
			}
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	records, err := (&land.ReviewsFile{Path: path}).Since(since)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return records, nil
}

// writeLandOmLessonsJSON prints the report as the struct the table renders, so
// a reader can take every figure without scraping the columns.
func writeLandOmLessonsJSON(w io.Writer, report omlessons.Report) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(report); err != nil {
		return fmt.Errorf("writing the report: %w", err)
	}
	return nil
}

// writeLandOmLessonsTable prints a row per class with the current window first
// and the prior one beside it, then the classes carrying a major or critical
// finding in either window, then the titles no class matched. The table is
// built in a strings.Builder, which cannot fail, and written to w once, so a
// refused write to w is the run's error.
func writeLandOmLessonsTable(w io.Writer, report omlessons.Report) error {
	var b strings.Builder
	fmt.Fprintf(&b, "om lessons: %s (%d days), against %s\n",
		landOmLessonsRange(report.Window), report.Days, landOmLessonsRange(report.Prior))
	tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "Class\tRule\tFindings\tPer review\tBeads\tRounds\tPrior findings\tPrior per review\tPrior beads\tPrior rounds")
	curReviews := report.Window.ReviewsWithText()
	priReviews := report.Prior.ReviewsWithText()
	for _, c := range report.Classes {
		fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%d\t%d\t%d\t%s\t%d\t%d\n", c.Name, landOmLessonsRule(c.Rule),
			c.Current.Findings, omlessons.ReviewRate(c.Current.Findings, curReviews), c.Current.Beads, c.Current.Rounds,
			c.Prior.Findings, omlessons.ReviewRate(c.Prior.Findings, priReviews), c.Prior.Beads, c.Prior.Rounds)
	}
	_ = tw.Flush()

	var majorRows []omlessons.ClassRow
	for _, c := range report.Classes {
		if c.Current.Majors > 0 || c.Prior.Majors > 0 {
			majorRows = append(majorRows, c)
		}
	}
	if len(majorRows) > 0 {
		fmt.Fprintln(&b, "\nMajor findings")
		tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "Now\tPrior\tClass")
		for _, c := range majorRows {
			fmt.Fprintf(tw, "%d\t%d\t%s\n", c.Current.Majors, c.Prior.Majors, c.Name)
		}
		_ = tw.Flush()
	}

	if len(report.Unclassified) > 0 {
		fmt.Fprintln(&b, "\nUnclassified")
		tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "Findings\tPrior\tTitle")
		for _, u := range report.Unclassified {
			title := "(no title)"
			if u.Title != "" {
				title = terminalSafe(u.Title)
			}
			fmt.Fprintf(tw, "%d\t%d\t%s\n", u.Current, u.Prior, title)
		}
		_ = tw.Flush()
	}

	fmt.Fprintf(&b, "\n%d verdict(s) in the window, %d in the prior; %d and %d carry no finding text\n",
		report.Window.Verdicts, report.Prior.Verdicts, report.Window.NoFindingText, report.Prior.NoFindingText)
	_, err := io.WriteString(w, b.String())
	return err
}

func landOmLessonsRange(window omlessons.Window) string {
	return window.First + " to " + window.Last
}

func landOmLessonsRule(rule int) string {
	if rule == 0 {
		return "-"
	}
	return fmt.Sprintf("#%d", rule)
}
