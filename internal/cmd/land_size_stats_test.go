package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/landings"
	"github.com/steveyegge/gastown/internal/metrics"
	"github.com/steveyegge/gastown/internal/reworkstats"
)

// landSizeStatsNow is the instant every case runs at: a Friday in the week
// starting 2026-11-09, so a four-week window is 10-19 to 11-09.
var landSizeStatsNow = time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC)

// landSizeStatsWant is one bucket row as a case states it: the figures the
// table prints, so a case compares numbers rather than column spacing.
type landSizeStatsWant struct {
	label  string
	beads  string
	median string
	multi  string
	over30 string
}

// landSizeStatsLabels are the six buckets in report order.
var landSizeStatsLabels = []string{"under 50", "50 to 149", "150 to 299", "300 to 599", "600 to 999", "1000 or more"}

// landSizeStatsFixture writes a town whose landings cover all six buckets: the
// records SizeStats leaves out, a landing outside the window, a record with no
// landed_at, and a line that is not a record. The records sit in four weeks and
// two rigs, so a case can show the window cutting by week and the read
// covering every ledger.
func landSizeStatsFixture(t *testing.T) string {
	t.Helper()
	town := t.TempDir()
	dir := landReworkStatsTownDir(t, town)

	at := func(week time.Time, i int) time.Time {
		return week.Add(time.Duration(i) * time.Hour)
	}
	rec := func(bead string, added int, secs float64, seats int, landed time.Time) landings.Record {
		r := landings.Record{Bead: bead, Rig: "gastown", AddedLines: added, PolecatSecs: secs, LandedAt: landed}
		for i := 0; i < seats; i++ {
			r.PolecatAttempts = append(r.PolecatAttempts, land.PolecatAttempt{Seat: fmt.Sprintf("%s-seat-%d", bead, i)})
		}
		return r
	}
	w1 := time.Date(2026, 10, 19, 0, 0, 0, 0, time.UTC)
	w2 := time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC)
	w3 := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	w4 := time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC)

	gastown := []landings.Record{
		// under 50: 10, 20 and 40 minutes; the 20-minute one took two seats, the
		// 40-minute one recorded no seat, so it counts as a single attempt.
		rec("gt-a1", 10, 600, 1, at(w1, 0)),
		rec("gt-a2", 49, 1200, 2, at(w2, 0)),
		rec("gt-a3", 25, 2400, 0, at(w3, 0)),
		// 50 to 149: 5 and 7 minutes.
		rec("gt-b1", 50, 300, 1, at(w1, 1)),
		rec("gt-b2", 149, 420, 1, at(w3, 1)),
		// 150 to 299: exactly 30 minutes is not over 30; 50 minutes is.
		rec("gt-c1", 150, 1800, 1, at(w3, 2)),
		rec("gt-c2", 299, 3000, 2, at(w1, 2)),
		// 300 to 599: 60 minutes.
		rec("gt-d1", 300, 3600, 1, at(w2, 1)),
		// 600 to 999: 15 minutes on two seats.
		rec("gt-e1", 600, 900, 2, at(w2, 2)),
		// 1000 or more: 90 minutes and three seats.
		rec("gt-f1", 1000, 5400, 3, at(w3, 3)),
		// The records no bucket can take, and the ones the window cannot place.
		rec("gt-notime", 100, 0, 1, at(w4, 0)),
		rec("gt-nolines", 0, 600, 1, at(w4, 1)),
		{
			Bead: "gt-bound", Rig: "gastown", AddedLines: 30, PolecatSecs: 3600,
			PolecatUpperBound: true, LandedAt: at(w4, 2),
		},
		rec("gt-old", 100, 600, 1, time.Date(2026, 10, 5, 10, 0, 0, 0, time.UTC)),
		{Bead: "gt-nodate", Rig: "gastown", AddedLines: 100, PolecatSecs: 600},
	}
	longeye := []landings.Record{
		rec("gt-d2", 599, 60, 1, at(w4, 3)),
		rec("gt-e2", 999, 1200, 1, at(w4, 4)),
	}
	writeLandReworkStatsLedger(t, filepath.Join(dir, "gastown.jsonl"), gastown, "this line is not a landing record")
	writeLandReworkStatsLedger(t, filepath.Join(dir, "longeye.jsonl"), longeye)
	return town
}

// landSizeStatsTable runs the table form and returns it.
func landSizeStatsTable(t *testing.T, town string, weeks int) string {
	t.Helper()
	var out bytes.Buffer
	if err := landSizeStatsReportFrom(landReworkStatsTown(town), &out, landSizeStatsNow, weeks, nil, false); err != nil {
		t.Fatalf("the report failed: %v", err)
	}
	return out.String()
}

// landSizeStatsReportOf runs the JSON form and decodes it.
func landSizeStatsReportOf(t *testing.T, town string, weeks int) landSizeStatsReport {
	t.Helper()
	var out bytes.Buffer
	if err := landSizeStatsReportFrom(landReworkStatsTown(town), &out, landSizeStatsNow, weeks, nil, true); err != nil {
		t.Fatalf("the report failed: %v", err)
	}
	var report landSizeStatsReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatalf("decoding the report: %v\n%s", err, out.String())
	}
	return report
}

// landSizeStatsRow returns the table's cells for one bucket, in the order the
// header names them.
func landSizeStatsRow(t *testing.T, table, label string) []string {
	t.Helper()
	for _, line := range strings.Split(table, "\n") {
		if !strings.HasPrefix(line, label+" ") {
			continue
		}
		cells := strings.Fields(strings.TrimPrefix(line, label))
		if len(cells) != 4 {
			t.Fatalf("row for %q has %d cells, want 4: %q", label, len(cells), line)
		}
		return cells
	}
	t.Fatalf("the table has no row for %q:\n%s", label, table)
	return nil
}

// checkLandSizeStatsRows compares every bucket row the table printed with the
// figures a case states.
func checkLandSizeStatsRows(t *testing.T, table string, want []landSizeStatsWant) {
	t.Helper()
	last := -1
	for _, w := range want {
		cells := landSizeStatsRow(t, table, w.label)
		got := []string{cells[0], cells[1], cells[2], cells[3]}
		expect := []string{w.beads, w.median, w.multi, w.over30}
		for i := range expect {
			if got[i] != expect[i] {
				t.Errorf("%s: cell %d = %q, want %q (row %v)", w.label, i, got[i], expect[i], got)
			}
		}
		if pos := strings.Index(table, w.label); pos < last {
			t.Errorf("%s: bucket rows are out of report order:\n%s", w.label, table)
		} else {
			last = pos
		}
	}
}

// TestRunawayBeadSizeStatsTable: the table prints every bucket's beads, median
// minutes and both shares, and the counts the rows leave out, so a short table
// is distinguishable from a complete one.
func TestRunawayBeadSizeStatsTable(t *testing.T) {
	t.Parallel()
	table := landSizeStatsTable(t, landSizeStatsFixture(t), 4)
	if !strings.Contains(table, "size stats: 2026-10-19 to 2026-11-09") {
		t.Errorf("the table does not name the window:\n%s", table)
	}
	checkLandSizeStatsRows(t, table, []landSizeStatsWant{
		{"under 50", "3", "20.0", "33.3%", "33.3%"},
		{"50 to 149", "2", "6.0", "0.0%", "0.0%"},
		{"150 to 299", "2", "40.0", "50.0%", "50.0%"},
		{"300 to 599", "2", "30.5", "0.0%", "50.0%"},
		{"600 to 999", "2", "17.5", "50.0%", "0.0%"},
		{"1000 or more", "1", "90.0", "100.0%", "100.0%"},
	})
	for _, note := range []string{
		"3 record(s) left out of every bucket",
		"1 landing(s) outside the window",
		"1 record(s) with no landed_at",
		"1 unreadable record line(s)",
	} {
		if !strings.Contains(table, note) {
			t.Errorf("the table does not print %q:\n%s", note, table)
		}
	}
}

// TestRunawayBeadSizeStatsWeeksLeaveOutOlder: --weeks narrows the window, and a
// landing in an older week is left out of every bucket and counted, not folded
// in. The two-week window holds one record per bucket, one of them from the
// second rig's ledger.
func TestRunawayBeadSizeStatsWeeksLeaveOutOlder(t *testing.T) {
	t.Parallel()
	table := landSizeStatsTable(t, landSizeStatsFixture(t), 2)
	if !strings.Contains(table, "size stats: 2026-11-02 to 2026-11-09") {
		t.Errorf("the table does not name the two-week window:\n%s", table)
	}
	checkLandSizeStatsRows(t, table, []landSizeStatsWant{
		{"under 50", "1", "40.0", "0.0%", "100.0%"},
		{"50 to 149", "1", "7.0", "0.0%", "0.0%"},
		{"150 to 299", "1", "30.0", "0.0%", "0.0%"},
		{"300 to 599", "1", "1.0", "0.0%", "0.0%"},
		{"600 to 999", "1", "20.0", "0.0%", "0.0%"},
		{"1000 or more", "1", "90.0", "100.0%", "100.0%"},
	})
	if !strings.Contains(table, "7 landing(s) outside the window") {
		t.Errorf("the table does not count the landings the window left out:\n%s", table)
	}
}

// TestRunawayBeadSizeStatsJSONMatchesTable: --json prints the same numbers the
// table renders, and the same counts beneath them.
func TestRunawayBeadSizeStatsJSONMatchesTable(t *testing.T) {
	t.Parallel()
	town := landSizeStatsFixture(t)
	want := []landSizeStatsWant{
		{"under 50", "3", "20.0", "33.3%", "33.3%"},
		{"50 to 149", "2", "6.0", "0.0%", "0.0%"},
		{"150 to 299", "2", "40.0", "50.0%", "50.0%"},
		{"300 to 599", "2", "30.5", "0.0%", "50.0%"},
		{"600 to 999", "2", "17.5", "50.0%", "0.0%"},
		{"1000 or more", "1", "90.0", "100.0%", "100.0%"},
	}
	table := landSizeStatsTable(t, town, 4)
	report := landSizeStatsReportOf(t, town, 4)

	if report.FirstWeek != "2026-10-19" || report.LastWeek != "2026-11-09" {
		t.Errorf("window = %s to %s, want 2026-10-19 to 2026-11-09", report.FirstWeek, report.LastWeek)
	}
	if len(report.Buckets) != len(want) {
		t.Fatalf("buckets = %d, want %d", len(report.Buckets), len(want))
	}
	for i, w := range want {
		row := report.Buckets[i]
		if row.Label != w.label {
			t.Errorf("bucket %d label = %q, want %q", i, row.Label, w.label)
		}
		if row.MedianMinutes == nil || row.MultiAttemptShare == nil || row.Over30Share == nil {
			t.Fatalf("%s: an empty figure in a bucket with records: %+v", w.label, row)
		}
		cells := landSizeStatsRow(t, table, w.label)
		got := []string{
			fmt.Sprint(row.Beads),
			fmt.Sprintf("%.1f", *row.MedianMinutes),
			fmt.Sprintf("%.1f%%", *row.MultiAttemptShare*100),
			fmt.Sprintf("%.1f%%", *row.Over30Share*100),
		}
		expect := []string{w.beads, w.median, w.multi, w.over30}
		for j := range expect {
			if got[j] != expect[j] || cells[j] != expect[j] {
				t.Errorf("%s: cell %d = table %q, json %q, want %q", w.label, j, cells[j], got[j], expect[j])
			}
		}
	}
	if report.Skipped != 3 || report.Outside != 1 || report.NoLandingTime != 1 || report.Unreadable != 1 {
		t.Errorf("skipped/outside/no_landing_time/unreadable = %d/%d/%d/%d, want 3/1/1/1",
			report.Skipped, report.Outside, report.NoLandingTime, report.Unreadable)
	}
}

// TestRunawayBeadSizeStatsEmptyTown: a town that has not landed yet prints the
// six buckets with zero beads and no figure at all, in both forms, rather than
// failing or printing zero minutes.
func TestRunawayBeadSizeStatsEmptyTown(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	table := landSizeStatsTable(t, town, 2)
	if !strings.Contains(table, "size stats: 2026-11-02 to 2026-11-09") {
		t.Errorf("the table does not name the window:\n%s", table)
	}
	for _, label := range landSizeStatsLabels {
		cells := landSizeStatsRow(t, table, label)
		want := []string{"0", "-", "-", "-"}
		for i := range want {
			if cells[i] != want[i] {
				t.Errorf("%s: cell %d = %q, want %q", label, i, cells[i], want[i])
			}
		}
	}

	report := landSizeStatsReportOf(t, town, 2)
	if len(report.Buckets) != len(landSizeStatsLabels) {
		t.Fatalf("buckets = %d, want %d", len(report.Buckets), len(landSizeStatsLabels))
	}
	for i, label := range landSizeStatsLabels {
		row := report.Buckets[i]
		if row.Label != label || row.Beads != 0 {
			t.Errorf("bucket %d = %q with %d beads, want empty %q", i, row.Label, row.Beads, label)
		}
		if row.MedianMinutes != nil || row.MultiAttemptShare != nil || row.Over30Share != nil {
			t.Errorf("%s: an empty bucket carries a figure: %+v", label, row)
		}
	}
}

// TestRunawayBeadSizeStatsRefusals drives every branch that must fail the run
// rather than report an empty or clean one.
func TestRunawayBeadSizeStatsRefusals(t *testing.T) {
	t.Parallel()
	fileTown := func(t *testing.T) string {
		t.Helper()
		town := t.TempDir()
		path := filepath.Join(town, ".runtime", "landings")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("not a directory"), 0o600); err != nil {
			t.Fatal(err)
		}
		return town
	}
	unreadableLedgerTown := func(t *testing.T) string {
		t.Helper()
		town := t.TempDir()
		dir := landReworkStatsTownDir(t, town)
		// A path the reader opens but cannot read: a directory named like a
		// ledger, so the walk does not skip it as a directory entry.
		target := filepath.Join(t.TempDir(), "target")
		if err := os.MkdirAll(target, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(dir, "gastown.jsonl")); err != nil {
			t.Fatalf("making the unreadable ledger: %v", err)
		}
		return town
	}

	cases := []struct {
		name    string
		find    func(t *testing.T) func() (string, error)
		weeks   int
		wantErr string
	}{
		{
			name:    "weeks below one",
			find:    func(t *testing.T) func() (string, error) { return landReworkStatsTown(t.TempDir()) },
			weeks:   0,
			wantErr: "want at least 1",
		},
		{
			name: "a town that cannot be resolved",
			find: func(*testing.T) func() (string, error) {
				return func() (string, error) { return "", fmt.Errorf("not in a town") }
			},
			weeks:   1,
			wantErr: "resolving the town",
		},
		{
			name:    "a landings path that is a file",
			find:    func(t *testing.T) func() (string, error) { return landReworkStatsTown(fileTown(t)) },
			weeks:   1,
			wantErr: "reading the landings directory",
		},
		{
			name:    "a ledger that will not read",
			find:    func(t *testing.T) func() (string, error) { return landReworkStatsTown(unreadableLedgerTown(t)) },
			weeks:   1,
			wantErr: "gastown.jsonl",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			err := landSizeStatsReportFrom(tc.find(t), &out, landSizeStatsNow, tc.weeks, nil, false)
			if err == nil {
				t.Fatalf("no error; output:\n%s", out.String())
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error = %v, want it to name %q", err, tc.wantErr)
			}
		})
	}
}

// TestRunawayBeadSizeStatsWeeksRefusedBeforeTheTown: a window below one week is
// refused before the command resolves the town or reads a ledger, so a bad
// --weeks fails on the flag, not on the town.
func TestRunawayBeadSizeStatsWeeksRefusedBeforeTheTown(t *testing.T) {
	t.Parallel()
	resolve := func() (string, error) {
		t.Error("--weeks 0 resolved the town")
		return "", errors.New("not in a town")
	}
	var out bytes.Buffer
	err := landSizeStatsReportFrom(resolve, &out, landSizeStatsNow, 0, nil, false)
	if err == nil || !strings.Contains(err.Error(), "want at least 1") {
		t.Fatalf("error = %v, want the --weeks refusal", err)
	}
}

// TestRunawayBeadSizeStatsWeekRefusals: a week the report cannot name stops it,
// whichever week it is, so a partial table never reads as a complete one.
func TestRunawayBeadSizeStatsWeekRefusals(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	dir := landReworkStatsTownDir(t, town)
	writeLandReworkStatsLedger(t, filepath.Join(dir, "gastown.jsonl"), []landings.Record{
		{Bead: "gt-a", Rig: "gastown", LandedAt: landSizeStatsNow, AddedLines: 10, PolecatSecs: 600},
	})
	writeLandReworkStatsReviews(t, filepath.Join(dir, land.ReviewsFileName), []land.ReviewRecord{
		{BeadID: "gt-a", Agent: "sbx-flash", Verdict: land.VerdictApprove, At: landSizeStatsNow},
	})
	writeLandRejectionLedger(t, town, []land.RejectionRecord{
		{BeadID: "gt-r", Rig: "gastown", Kind: "gate", Agent: "sbx-flash", Head: "h1", At: landSizeStatsNow},
	})
	sinceNoon := "2026-11-12T12:00:00Z"
	cases := []struct {
		name    string
		since   *string
		weekOf  func(string) (string, error)
		bySeat  bool
		wantErr string
	}{
		{name: "the current week", weekOf: weekOfOnCall(1, "", errors.New("no clock")), wantErr: "the week of"},
		{name: "the window's first day", weekOf: weekOfOnCall(2, "", errors.New("no clock")), wantErr: "the window's first day"},
		{name: "a landing's week", weekOf: weekOfOnCall(3, "", errors.New("no ledger date")), wantErr: "the week of gt-a's landing"},
		{name: "a review's week", weekOf: weekOfOnCall(4, "", errors.New("no review date")), bySeat: true, wantErr: "the week of gt-a's review"},
		{name: "a rejection's week", weekOf: weekOfOnCall(5, "", errors.New("no rejection date")), bySeat: true, wantErr: "the week of gt-r's rejection"},
		{name: "the since week", since: &sinceNoon, weekOf: weekOfOnCall(2, "", errors.New("no since date")), wantErr: "the week of --since"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := landSizeStatsFromTownFor(landReworkStatsTown(town), landSizeStatsNow, 4, tc.since, tc.weekOf, tc.bySeat)
			if err == nil {
				t.Fatal("no error: the report named a week it could not read")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error = %v, want it to name %q", err, tc.wantErr)
			}
		})
	}
}

// TestRunawayBeadSizeStatsUnwritableOutput: a report the output cannot take is
// an error in both forms, not a silent success.
func TestRunawayBeadSizeStatsUnwritableOutput(t *testing.T) {
	t.Parallel()
	errDiskFull := errors.New("disk full")
	for _, asJSON := range []bool{false, true} {
		t.Run(fmt.Sprintf("json=%t", asJSON), func(t *testing.T) {
			t.Parallel()
			err := landSizeStatsReportFrom(landReworkStatsTown(t.TempDir()), refusingWriter{err: errDiskFull}, landSizeStatsNow, 1, nil, asJSON)
			if !errors.Is(err, errDiskFull) {
				t.Fatalf("error = %v, want the write's error", err)
			}
		})
	}
}

// TestRunawayBeadSeatStatsTable: the table prints one line per seat row with
// its landings, one-round share and median minutes, "-" for a missing record.
func TestRunawayBeadSeatStatsTable(t *testing.T) {
	t.Parallel()
	median := 12.5
	rows := []reworkstats.SeatRow{
		{Agent: "alice", Landings: 4, Reviewed: 3, OneRound: 2, Timed: 2, MedianPolecatMinutes: &median, Verdicts: 7, Rejected: 2, GateRejected: 1},
		{Agent: "bob", Landings: 2, Timed: 1, MedianPolecatMinutes: &median},
		{Agent: "carol", Landings: 3, Reviewed: 2, OneRound: 1, Verdicts: 3, Rejected: 3, GateRejected: 2, ConflictRejected: 1},
	}
	var out bytes.Buffer
	if err := writeLandSeatStatsTable(&out, rows); err != nil {
		t.Fatalf("writing the table: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != len(rows)+1 {
		t.Fatalf("table has %d lines, want %d:\n%s", len(lines), len(rows)+1, out.String())
	}
	if got, want := strings.Fields(lines[0]), []string{"Agent", "Landings", "One-round", "Median", "min", "Verdicts", "Rejected", "Gate", "Conflict"}; !slices.Equal(got, want) {
		t.Errorf("header = %v, want %v", got, want)
	}
	want := [][]string{
		{"alice", "4", "66.7%", "12.5", "7", "2", "1", "0"},
		{"bob", "2", "-", "12.5", "0", "0", "0", "0"},
		{"carol", "3", "50.0%", "-", "3", "3", "2", "1"},
	}
	for i, w := range want {
		if got := strings.Fields(lines[i+1]); !slices.Equal(got, w) {
			t.Errorf("row %d = %v, want %v", i, got, w)
		}
	}
}

// TestRunawayBeadSeatStatsUnwritableOutput: a refused write is returned as the
// run's error, not a silent success.
func TestRunawayBeadSeatStatsUnwritableOutput(t *testing.T) {
	t.Parallel()
	errDiskFull := errors.New("disk full")
	rows := []reworkstats.SeatRow{{Agent: "alice", Landings: 1}}
	if err := writeLandSeatStatsTable(refusingWriter{err: errDiskFull}, rows); !errors.Is(err, errDiskFull) {
		t.Fatalf("error = %v, want the write's error", err)
	}
}

// TestRunawayBeadSeatStatsByFlag: --by-seat prints the seat table over the
// window's landings in place of the buckets, with the counts the rows leave out.
func TestRunawayBeadSeatStatsByFlag(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	if err := landSizeStatsRun(landReworkStatsTown(landSizeStatsFixture(t)), &out, landSizeStatsNow, 4, nil, false, true); err != nil {
		t.Fatalf("the report failed: %v", err)
	}
	table := out.String()
	if !strings.HasPrefix(table, "seat stats: 2026-10-19 to 2026-11-09\n") || strings.Contains(table, "Bucket") {
		t.Errorf("--by-seat does not print the seat table:\n%s", table)
	}
	// The window's 15 landings carry no agent: one "(none)" row, 13 of them
	// timed, with a median of 20 minutes.
	row := ""
	for _, line := range strings.Split(table, "\n") {
		if strings.HasPrefix(line, "(none) ") {
			row = line
		}
	}
	if got := strings.Fields(row); !slices.Equal(got, []string{"(none)", "15", "-", "20.0", "0", "0", "0", "0"}) {
		t.Errorf("seat row = %v:\n%s", got, table)
	}
	for _, note := range []string{"1 landing(s) outside the window", "1 record(s) with no landed_at", "1 unreadable record line(s) skipped"} {
		if !strings.Contains(table, note) {
			t.Errorf("the table does not print %q:\n%s", note, table)
		}
	}
}

// TestRunawayBeadSeatStatsCountsUnreadableReviewLines: with --by-seat an
// unparsable and an over-long review line count in the table note and
// unreadable_lines; without --by-seat the review log is not read.
func TestRunawayBeadSeatStatsCountsUnreadableReviewLines(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	dir := landReworkStatsTownDir(t, town)
	writeLandReworkStatsLedger(t, filepath.Join(dir, "gastown.jsonl"), []landings.Record{
		{Bead: "gt-a", Rig: "gastown", Agent: "alice", PolecatSecs: 600, LandedAt: landSizeStatsNow},
	})
	writeLandReworkStatsReviews(t, filepath.Join(dir, land.ReviewsFileName), []land.ReviewRecord{
		{BeadID: "gt-a", Agent: "alice", Verdict: land.VerdictApprove, At: landSizeStatsNow},
	}, "not a review record", strings.Repeat("x", (1<<20)+1))
	for _, tc := range []struct {
		bySeat bool
		want   int
	}{{true, 2}, {false, 0}} {
		var table, js bytes.Buffer
		if err := landSizeStatsRun(landReworkStatsTown(town), &table, landSizeStatsNow, 4, nil, false, tc.bySeat); err != nil {
			t.Fatalf("table bySeat=%t: %v", tc.bySeat, err)
		}
		note := fmt.Sprintf("%d unreadable record line(s) skipped", tc.want)
		hasNote := strings.Contains(table.String(), note)
		if tc.want > 0 && !hasNote || tc.want == 0 && strings.Contains(table.String(), "unreadable") {
			t.Errorf("bySeat=%t: table notes unreadable lines = %t, want %d:\n%s", tc.bySeat, hasNote, tc.want, table.String())
		}
		if err := landSizeStatsRun(landReworkStatsTown(town), &js, landSizeStatsNow, 4, nil, true, tc.bySeat); err != nil {
			t.Fatalf("json bySeat=%t: %v", tc.bySeat, err)
		}
		var doc struct {
			Unreadable int `json:"unreadable_lines"`
		}
		if err := json.Unmarshal(js.Bytes(), &doc); err != nil {
			t.Fatalf("bySeat=%t decoding: %v\n%s", tc.bySeat, err, js.String())
		}
		if doc.Unreadable != tc.want {
			t.Errorf("bySeat=%t: unreadable_lines = %d, want %d", tc.bySeat, doc.Unreadable, tc.want)
		}
	}
}

// TestRunawayBeadSeatStatsByFlagUnwritableOutput: a refused write in the
// --by-seat form, table or JSON, is the run's error, not a silent success.
func TestRunawayBeadSeatStatsByFlagUnwritableOutput(t *testing.T) {
	t.Parallel()
	errDiskFull := errors.New("disk full")
	for _, asJSON := range []bool{false, true} {
		err := landSizeStatsRun(landReworkStatsTown(t.TempDir()), refusingWriter{err: errDiskFull}, landSizeStatsNow, 1, nil, asJSON, true)
		if !errors.Is(err, errDiskFull) {
			t.Fatalf("json=%t: error = %v, want the write's error", asJSON, err)
		}
	}
}

// TestRunawayBeadSeatStatsTownRefused: a town the --by-seat form cannot resolve
// is the run's error, with no table printed.
func TestRunawayBeadSeatStatsTownRefused(t *testing.T) {
	t.Parallel()
	town := func() (string, error) { return "", errors.New("not in a town") }
	var out bytes.Buffer
	err := landSizeStatsRun(town, &out, landSizeStatsNow, 4, nil, false, true)
	if err == nil || !strings.Contains(err.Error(), "resolving the town: not in a town") || out.Len() != 0 {
		t.Fatalf("error = %v, output %q: want a resolving-the-town error and no output", err, out.String())
	}
}

// landSeatJSONFixture writes alice's timed landings and bob's untimed one, plus
// a landing outside the window, a record with no landed_at and a raw line.
func landSeatJSONFixture(t *testing.T) string {
	t.Helper()
	town := t.TempDir()
	writeLandReworkStatsLedger(t, filepath.Join(landReworkStatsTownDir(t, town), "gastown.jsonl"), []landings.Record{
		{Bead: "gt-s1", Rig: "gastown", Agent: "alice", PolecatSecs: 600, OMRounds: 1, LandedAt: landSizeStatsNow},
		{Bead: "gt-s2", Rig: "gastown", Agent: "alice", PolecatSecs: 1200, OMRounds: 2, LandedAt: landSizeStatsNow},
		{Bead: "gt-s3", Rig: "gastown", Agent: "bob", LandedAt: landSizeStatsNow},
		{Bead: "gt-old", Rig: "gastown", Agent: "alice", LandedAt: time.Date(2026, 10, 5, 10, 0, 0, 0, time.UTC)},
		{Bead: "gt-nodate", Rig: "gastown", Agent: "bob"},
	}, "this line is not a landing record")
	return town
}

// TestRunawayBeadSeatStatsJSONMatchesTable: --by-seat --json carries the window,
// the rows the table prints, the counts it notes, and a null median for a row
// with no timed record.
func TestRunawayBeadSeatStatsJSONMatchesTable(t *testing.T) {
	t.Parallel()
	town := landSeatJSONFixture(t)
	var table, js bytes.Buffer
	if err := landSizeStatsRun(landReworkStatsTown(town), &table, landSizeStatsNow, 4, nil, false, true); err != nil {
		t.Fatalf("the table failed: %v", err)
	}
	if err := landSizeStatsRun(landReworkStatsTown(town), &js, landSizeStatsNow, 4, nil, true, true); err != nil {
		t.Fatalf("the JSON failed: %v", err)
	}
	var doc landSeatStatsReport
	if err := json.Unmarshal(js.Bytes(), &doc); err != nil {
		t.Fatalf("decoding the report: %v\n%s", err, js.String())
	}
	// The table's rows are rendered from the JSON's rows: same agents, same numbers.
	var rows bytes.Buffer
	if err := writeLandSeatStatsTable(&rows, doc.Seats); err != nil {
		t.Fatalf("rendering the JSON rows: %v", err)
	}
	if !strings.Contains(table.String(), rows.String()) || len(doc.Seats) != 2 {
		t.Errorf("the JSON rows %d, rendered as %q; the table is:\n%s", len(doc.Seats), rows.String(), table.String())
	}
	if doc.FirstWeek != "2026-10-19" || doc.LastWeek != "2026-11-09" || doc.Outside != 1 || doc.NoLandingTime != 1 || doc.Unreadable != 1 {
		t.Errorf("window %s to %s, outside/no_landing_time/unreadable %d/%d/%d", doc.FirstWeek, doc.LastWeek, doc.Outside, doc.NoLandingTime, doc.Unreadable)
	}
	for _, row := range doc.Seats {
		if row.Timed == 0 && row.MedianPolecatMinutes != nil {
			t.Errorf("%s has no timed record but median %v, want null", row.Agent, *row.MedianPolecatMinutes)
		}
	}
}

// TestRunawayBeadSeatStatsWithoutFlagUnchanged: without --by-seat the command
// prints the size report byte for byte, the same as the size report function.
func TestRunawayBeadSeatStatsWithoutFlagUnchanged(t *testing.T) {
	t.Parallel()
	town := landSizeStatsFixture(t)
	var out bytes.Buffer
	if err := landSizeStatsRun(landReworkStatsTown(town), &out, landSizeStatsNow, 4, nil, false, false); err != nil {
		t.Fatalf("the report failed: %v", err)
	}
	if want := landSizeStatsTable(t, town, 4); out.String() != want {
		t.Errorf("without --by-seat the output changed:\n%s\nwant\n%s", out.String(), want)
	}
}

// TestRunawayBeadSeatStatsMixedAgents: reviews under two seat types count a bead
// in "(mixed)", reviews under one keep it there, no review log leaves rows
// unchanged, and an unreadable review log returns the read error.
func TestRunawayBeadSeatStatsMixedAgents(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	dir := landReworkStatsTownDir(t, town)
	writeLandReworkStatsLedger(t, filepath.Join(dir, "gastown.jsonl"), []landings.Record{
		{Bead: "gt-mix", Rig: "gastown", Agent: "sbx-flash", PolecatSecs: 600, OMRounds: 2, LandedAt: landSizeStatsNow},
		{Bead: "gt-same", Rig: "gastown", Agent: "sbx-haiku", PolecatSecs: 1200, OMRounds: 2, LandedAt: landSizeStatsNow},
	})
	reviews := filepath.Join(dir, land.ReviewsFileName)
	report := func(asJSON bool) string {
		var out bytes.Buffer
		if err := landSizeStatsRun(landReworkStatsTown(town), &out, landSizeStatsNow, 4, nil, asJSON, true); err != nil {
			t.Fatalf("the report failed: %v", err)
		}
		return out.String()
	}
	// seatRow returns an error unless the agent's row in table matches want; with
	// no want the agent's row must be absent.
	seatRow := func(table, agent string, want ...string) error {
		for _, line := range strings.Split(table, "\n") {
			c := strings.Fields(line)
			if len(c) == 0 || c[0] != agent {
				continue
			}
			if want == nil {
				return fmt.Errorf("%s has a row %v, want none:\n%s", agent, c[1:], table)
			}
			if !slices.Equal(c[1:], want) {
				return fmt.Errorf("%s row = %v, want %v:\n%s", agent, c[1:], want, table)
			}
			return nil
		}
		if want == nil {
			return nil
		}
		return fmt.Errorf("%s has no row, want %v:\n%s", agent, want, table)
	}
	noLog := report(false)
	if err := seatRow(noLog, "sbx-flash", "1", "0.0%", "10.0", "0", "0", "0", "0"); err != nil {
		t.Error(err)
	}
	if err := seatRow(noLog, "sbx-haiku", "1", "0.0%", "20.0", "0", "0", "0", "0"); err != nil {
		t.Error(err)
	}
	if err := seatRow(noLog, "(mixed)"); err != nil {
		t.Error(err)
	}
	writeLandReworkStatsReviews(t, reviews, []land.ReviewRecord{
		{BeadID: "gt-mix", Attempt: 1, Agent: "sbx-haiku", Verdict: land.VerdictApprove, At: landSizeStatsNow},
		{BeadID: "gt-mix", Attempt: 2, Agent: "sbx-flash", Verdict: land.VerdictApprove, Rejected: true, At: landSizeStatsNow},
		{BeadID: "gt-same", Attempt: 1, Agent: "sbx-haiku", Verdict: land.VerdictApprove, At: landSizeStatsNow},
		{BeadID: "gt-same", Attempt: 2, Agent: "sbx-haiku", Verdict: land.VerdictRequestChanges, At: landSizeStatsNow},
		{BeadID: "gt-same", Attempt: 3, Verdict: land.VerdictRequestChanges, At: landSizeStatsNow},
		{BeadID: "gt-old", Attempt: 1, Agent: "sbx-haiku", Verdict: land.VerdictRequestChanges, At: time.Date(2026, 10, 5, 10, 0, 0, 0, time.UTC)},
	})
	reviewed := report(false)
	if err := seatRow(reviewed, "(mixed)", "1", "0.0%", "10.0", "0", "0", "0", "0"); err != nil {
		t.Error(err)
	}
	if err := seatRow(reviewed, "sbx-haiku", "1", "0.0%", "20.0", "3", "1", "0", "0"); err != nil {
		t.Error(err)
	}
	if err := seatRow(reviewed, "sbx-flash", "0", "-", "-", "1", "1", "0", "0"); err != nil {
		t.Error(err)
	}
	// The helper must fail on each mismatch it is meant to catch.
	if seatRow(reviewed, "sbx-flash", "1", "0.0%", "10.0", "1", "1", "0", "0") == nil {
		t.Error("seatRow accepted sbx-flash with the wrong landings")
	}
	if seatRow(reviewed, "(mixed)") == nil {
		t.Error("seatRow accepted a (mixed) row when it wanted none")
	}
	if seatRow(reviewed, "sbx-haiku", "1", "0.0%", "20.0", "2", "1", "0", "0") == nil {
		t.Error("seatRow accepted sbx-haiku with the wrong verdict count")
	}
	var doc landSeatStatsReport
	if err := json.Unmarshal([]byte(report(true)), &doc); err != nil {
		t.Fatalf("decoding the JSON report: %v", err)
	}
	if len(doc.Seats) != 3 {
		t.Fatalf("JSON has %d seat rows, want (mixed), sbx-flash and sbx-haiku", len(doc.Seats))
	}
	for i, want := range []struct {
		agent                                       string
		landings, reviewed, oneRound, verdicts, rej int
		median                                      string
	}{{"(mixed)", 1, 1, 0, 0, 0, "10.0"}, {"sbx-flash", 0, 0, 0, 1, 1, "-"}, {"sbx-haiku", 1, 1, 0, 3, 1, "20.0"}} {
		got := doc.Seats[i]
		if got.Agent != want.agent || got.Landings != want.landings || got.Reviewed != want.reviewed || got.OneRound != want.oneRound || got.Verdicts != want.verdicts || got.Rejected != want.rej || landSizeStatsMinutesCell(got.MedianPolecatMinutes) != want.median {
			t.Errorf("JSON row %d = %+v, want %+v", i, got, want)
		}
		if err := seatRow(reviewed, got.Agent, fmt.Sprint(got.Landings), landSeatStatsShareCell(got.OneRound, got.Reviewed), landSizeStatsMinutesCell(got.MedianPolecatMinutes), fmt.Sprint(got.Verdicts), fmt.Sprint(got.Rejected), fmt.Sprint(got.GateRejected), fmt.Sprint(got.ConflictRejected)); err != nil {
			t.Errorf("JSON and table disagree: %v", err)
		}
	}
	badTown := t.TempDir()
	if err := os.MkdirAll(filepath.Join(landReworkStatsTownDir(t, badTown), land.ReviewsFileName), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := landSizeStatsRun(landReworkStatsTown(badTown), new(bytes.Buffer), landSizeStatsNow, 4, nil, false, true); err == nil || !strings.Contains(err.Error(), "reading the review records") {
		t.Fatalf("error = %v, want the review read error", err)
	}
}

// landSizeStatsSinceTown writes three landings on 2026-11-12 and four reviews of
// them. gt-edge lands at the boundary the cases use and has one review before
// it, so the (mixed) rule has to read every review.
func landSizeStatsSinceTown(t *testing.T) string {
	t.Helper()
	town := t.TempDir()
	dir := landReworkStatsTownDir(t, town)
	at := func(h, m int) time.Time { return time.Date(2026, 11, 12, h, m, 0, 0, time.UTC) }
	writeLandReworkStatsLedger(t, filepath.Join(dir, "gastown.jsonl"), []landings.Record{
		{Bead: "gt-early", Rig: "gastown", Agent: "sbx-flash", AddedLines: 10, PolecatSecs: 600, LandedAt: at(8, 0)},
		{Bead: "gt-edge", Rig: "gastown", Agent: "sbx-haiku", AddedLines: 60, PolecatSecs: 300, LandedAt: at(9, 0)},
		{Bead: "gt-late", Rig: "gastown", Agent: "sbx-haiku", AddedLines: 200, PolecatSecs: 1800, LandedAt: at(10, 0)},
	})
	writeLandReworkStatsReviews(t, filepath.Join(dir, land.ReviewsFileName), []land.ReviewRecord{
		{BeadID: "gt-early", Agent: "sbx-flash", Verdict: land.VerdictApprove, At: at(8, 0)},
		{BeadID: "gt-edge", Agent: "sbx-flash", Verdict: land.VerdictApprove, At: at(8, 30)},
		{BeadID: "gt-edge", Agent: "sbx-haiku", Verdict: land.VerdictApprove, At: at(9, 0)},
		{BeadID: "gt-late", Agent: "sbx-haiku", Verdict: land.VerdictApprove, At: at(10, 0)},
	})
	return town
}

// TestRunawayBeadSizeStatsSince: --since keeps the landings at or after the time,
// the boundary included, and with --by-seat the reviews at or after it; the
// earlier landings count in outside_window.
func TestRunawayBeadSizeStatsSince(t *testing.T) {
	t.Parallel()
	town := landSizeStatsSinceTown(t)
	cases := []struct {
		name    string
		since   string
		outside int
		beads   map[string]int
		seats   map[string][2]int // landings and verdicts per seat row
	}{
		{name: "the boundary is kept", since: "2026-11-12T09:00:00Z", outside: 1,
			beads: map[string]int{"50 to 149": 1, "150 to 299": 1}, seats: map[string][2]int{"(mixed)": {1, 0}, "sbx-haiku": {1, 2}}},
		{name: "a time after the boundary drops it", since: "2026-11-12T09:00:01Z", outside: 2,
			beads: map[string]int{"150 to 299": 1}, seats: map[string][2]int{"sbx-haiku": {1, 1}}},
		{name: "a time before every landing keeps all", since: "2026-11-12T07:00:00Z", outside: 0,
			beads: map[string]int{"under 50": 1, "50 to 149": 1, "150 to 299": 1}, seats: map[string][2]int{"(mixed)": {1, 0}, "sbx-flash": {1, 2}, "sbx-haiku": {1, 2}}},
		{name: "a time equal to now is accepted and keeps none", since: "2026-11-13T09:00:00Z", outside: 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			report, err := landSizeStatsFromTownFor(landReworkStatsTown(town), landSizeStatsNow, 4, &tc.since, metrics.WeekOf, false)
			if err != nil {
				t.Fatalf("the report failed: %v", err)
			}
			if report.Outside != tc.outside {
				t.Errorf("outside_window = %d, want %d", report.Outside, tc.outside)
			}
			for _, b := range report.Buckets {
				if b.Beads != tc.beads[b.Label] {
					t.Errorf("%s: beads = %d, want %d", b.Label, b.Beads, tc.beads[b.Label])
				}
			}
			seats, err := landSizeStatsFromTownFor(landReworkStatsTown(town), landSizeStatsNow, 4, &tc.since, metrics.WeekOf, true)
			if err != nil {
				t.Fatalf("the seat report failed: %v", err)
			}
			got := map[string][2]int{}
			for _, row := range seats.Seats {
				got[row.Agent] = [2]int{row.Landings, row.Verdicts}
			}
			if !maps.Equal(got, tc.seats) {
				t.Errorf("seat rows = %v, want %v", got, tc.seats)
			}
		})
	}
}

// TestRunawayBeadSizeStatsSinceRefusedBeforeTheTown: a --since that is not an
// RFC 3339 time is refused before the town is resolved, naming the value.
func TestRunawayBeadSizeStatsSinceRefusedBeforeTheTown(t *testing.T) {
	t.Parallel()
	resolve := func() (string, error) {
		t.Error("a bad --since resolved the town")
		return "", errors.New("not in a town")
	}
	bad := "2026-12-23 22:43"
	err := landSizeStatsRun(resolve, new(bytes.Buffer), landSizeStatsNow, 4, &bad, false, false)
	if err == nil || !strings.Contains(err.Error(), `"2026-12-23 22:43"`) {
		t.Fatalf("error = %v, want the --since refusal naming the value", err)
	}
}

// TestRunawayBeadSizeStatsSinceAfterNowRefused: a --since after now is refused
// before the town is resolved, naming the value.
func TestRunawayBeadSizeStatsSinceAfterNowRefused(t *testing.T) {
	t.Parallel()
	resolve := func() (string, error) {
		t.Error("a --since after now resolved the town")
		return "", errors.New("not in a town")
	}
	future := "2026-11-13T09:00:01Z"
	err := landSizeStatsRun(resolve, new(bytes.Buffer), landSizeStatsNow, 4, &future, false, false)
	if err == nil || !strings.Contains(err.Error(), `"2026-11-13T09:00:01Z": is after now`) {
		t.Fatalf("error = %v, want the refusal naming the value", err)
	}
}

// TestRunawayBeadSizeStatsSinceWithWeeksRefused: --since and --weeks together are
// refused by the flag group the command registers. The flags are bound to this
// test's own variables on a command of its own, so no shared state is written.
func TestRunawayBeadSizeStatsSinceWithWeeksRefused(t *testing.T) {
	t.Parallel()
	var weeks int
	var since string
	var asJSON, bySeat bool
	c := &cobra.Command{}
	landSizeStatsBindFlags(c, &weeks, &since, &asJSON, &bySeat)
	if err := c.Flags().Set("weeks", "2"); err != nil {
		t.Fatal(err)
	}
	if err := c.Flags().Set("since", "2026-11-12T09:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if err := c.ValidateFlagGroups(); err == nil || !strings.Contains(err.Error(), "none of the others can be") {
		t.Fatalf("error = %v, want --weeks and --since refused together", err)
	}
}

// TestRunawayBeadSizeStatsSinceJSON: the JSON form carries since, and the week it
// falls in as first_week, with the flag and leaves since out without it.
func TestRunawayBeadSizeStatsSinceJSON(t *testing.T) {
	t.Parallel()
	town := landSizeStatsSinceTown(t)
	noon := "2026-11-12T09:00:00Z"
	for _, bySeat := range []bool{false, true} {
		for _, since := range []*string{nil, &noon} {
			var out bytes.Buffer
			if err := landSizeStatsRun(landReworkStatsTown(town), &out, landSizeStatsNow, 4, since, true, bySeat); err != nil {
				t.Fatalf("the report failed: %v", err)
			}
			var doc map[string]any
			if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
				t.Fatalf("decoding the report: %v\n%s", err, out.String())
			}
			got, has := doc["since"]
			if has != (since != nil) || (has && got != noon) {
				t.Errorf("bySeat=%t: since = %v (present %t)", bySeat, got, has)
			}
			if since != nil && doc["first_week"] != "2026-11-09" {
				t.Errorf("bySeat=%t: first_week = %v, want the week of since, 2026-11-09", bySeat, doc["first_week"])
			}
		}
	}
}

// writeLandRejectionLedger writes the town's rejection ledger: the records as
// the landing worker appends them, then any extra raw lines.
func writeLandRejectionLedger(t *testing.T, town string, recs []land.RejectionRecord, extra ...string) {
	t.Helper()
	path := land.TownRejectionsFile(town).Path
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, rec := range recs {
		line, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(append(line, '\n'))
	}
	for _, s := range extra {
		b.WriteString(s + "\n")
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

// landSeatTableRow returns the cells of the table's row for agent; "Agent"
// names the header. It returns nil when there is no such row.
func landSeatTableRow(table, agent string) []string {
	for _, line := range strings.Split(table, "\n") {
		if cells := strings.Fields(line); len(cells) > 0 && cells[0] == agent {
			return cells
		}
	}
	return nil
}

// TestRunawayBeadSeatStatsRejectionColumns: --by-seat prints Gate and Conflict
// after Rejected, and the JSON carries gate_rejected and conflict_rejected; both
// count the ledger's rejections inside the window (by --weeks or --since) and none
// before it, and an unreadable ledger line is counted.
func TestRunawayBeadSeatStatsRejectionColumns(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	writeLandReworkStatsLedger(t, filepath.Join(landReworkStatsTownDir(t, town), "gastown.jsonl"), []landings.Record{
		{Bead: "gt-a", Rig: "gastown", Agent: "sbx-flash", PolecatSecs: 600, OMRounds: 1, LandedAt: landSizeStatsNow},
	})
	at := func(m time.Month, d int) time.Time { return time.Date(2026, m, d, 12, 0, 0, 0, time.UTC) }
	rej := func(bead, kind string, when time.Time) land.RejectionRecord {
		return land.RejectionRecord{BeadID: bead, Rig: "gastown", Kind: kind, Agent: "sbx-flash", Head: bead, At: when}
	}
	writeLandRejectionLedger(t, town, []land.RejectionRecord{
		rej("gt-old1", "gate", at(time.October, 5)), rej("gt-old2", "conflict", at(time.October, 5)),
		rej("gt-b", "gate", at(time.November, 2)), rej("gt-c", "conflict", at(time.November, 3)), rej("gt-d", "gate", at(time.November, 9)),
	}, "not a rejection record")
	since := "2026-11-03T00:00:00Z"
	cases := []struct {
		name           string
		weeks          int
		since          *string
		gate, conflict int
	}{
		{"the weeks window", 4, nil, 2, 1},
		{"the current week alone", 1, nil, 1, 0},
		{"since keeps those at or after it", 4, &since, 1, 1},
	}
	header := []string{"Agent", "Landings", "One-round", "Median", "min", "Verdicts", "Rejected", "Gate", "Conflict"}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var table, js bytes.Buffer
			if err := landSizeStatsRun(landReworkStatsTown(town), &table, landSizeStatsNow, tc.weeks, tc.since, false, true); err != nil {
				t.Fatalf("the table failed: %v", err)
			}
			if err := landSizeStatsRun(landReworkStatsTown(town), &js, landSizeStatsNow, tc.weeks, tc.since, true, true); err != nil {
				t.Fatalf("the JSON failed: %v", err)
			}
			if got := landSeatTableRow(table.String(), "Agent"); !slices.Equal(got, header) {
				t.Errorf("header = %v, want %v", got, header)
			}
			want := []string{"sbx-flash", "1", "100.0%", "10.0", "0", "0", fmt.Sprint(tc.gate), fmt.Sprint(tc.conflict)}
			if got := landSeatTableRow(table.String(), "sbx-flash"); !slices.Equal(got, want) {
				t.Errorf("row = %v, want %v:\n%s", got, want, table.String())
			}
			var doc struct {
				Seats      []map[string]any `json:"seats"`
				Unreadable int              `json:"unreadable_lines"`
			}
			if err := json.Unmarshal(js.Bytes(), &doc); err != nil {
				t.Fatalf("decoding the report: %v\n%s", err, js.String())
			}
			if len(doc.Seats) != 1 || doc.Seats[0]["gate_rejected"] != float64(tc.gate) || doc.Seats[0]["conflict_rejected"] != float64(tc.conflict) || doc.Unreadable != 1 {
				t.Errorf("seats = %v, unreadable_lines = %d; want gate_rejected %d, conflict_rejected %d, 1 unreadable", doc.Seats, doc.Unreadable, tc.gate, tc.conflict)
			}
		})
	}
}

// TestRunawayBeadSeatStatsRejectionLedgerUnreadable: a rejection ledger that cannot
// be read fails the --by-seat run in both forms with no output; the size report,
// which does not read the ledger, still runs.
func TestRunawayBeadSeatStatsRejectionLedgerUnreadable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		block func(ledger string) error
	}{
		{"a file where the ledger's directory is", func(ledger string) error {
			return os.WriteFile(filepath.Dir(ledger), []byte("not a directory\n"), 0o600)
		}},
		{"a directory where the ledger is", func(ledger string) error { return os.MkdirAll(ledger, 0o700) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			ledger := land.TownRejectionsFile(town).Path
			if err := os.MkdirAll(filepath.Dir(filepath.Dir(ledger)), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := tc.block(ledger); err != nil {
				t.Fatal(err)
			}
			for _, asJSON := range []bool{false, true} {
				var out bytes.Buffer
				err := landSizeStatsRun(landReworkStatsTown(town), &out, landSizeStatsNow, 4, nil, asJSON, true)
				if err == nil || !strings.Contains(err.Error(), "rejection records") || out.Len() != 0 {
					t.Errorf("json=%t: error = %v, output %q: want the rejection-ledger read error and no output", asJSON, err, out.String())
				}
			}
			if err := landSizeStatsRun(landReworkStatsTown(town), new(bytes.Buffer), landSizeStatsNow, 4, nil, false, false); err != nil {
				t.Errorf("the size report failed: %v", err)
			}
		})
	}
}

// TestRunawayBeadSeatStatsHelpNamesTheLedger: the Long text and the --by-seat flag
// name the rejection ledger as the source of Gate and Conflict, and no longer say
// gate and conflict rejections are left out.
func TestRunawayBeadSeatStatsHelpNamesTheLedger(t *testing.T) {
	t.Parallel()
	for name, text := range map[string]string{"the Long text": landSizeStatsCmd.Long, "the --by-seat flag": landSizeStatsCmd.Flags().Lookup("by-seat").Usage} {
		if !strings.Contains(text, "rejection ledger") || strings.Contains(text, "not in them") {
			t.Errorf("%s = %q, want it to name the rejection ledger and not to leave gate and conflict rejections out", name, text)
		}
	}
}
