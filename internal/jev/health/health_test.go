package health_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/steveyegge/gastown/internal/jev/health"
)

// sampleBatteries is the made-up battery these fixtures judge: a quarter-hour
// battery that keeps a cursor. health.ReportFor judges it, so no row of the
// production table is needed to test the rules.
var sampleBatteries = []health.Battery{
	{Name: "sample", ConfigKey: "jev_sample", Cadence: health.QuarterHour, Caller: "jev-sample"},
}

// logLine renders one fixture log line: a stamp and the answers field as
// written, "null" for a line whose call came back empty.
func logLine(ts time.Time, answers string) string {
	return fmt.Sprintf(`{"ts":%q,"answers":%s}`, ts.UTC().Format(time.RFC3339), answers)
}

// answered builds a line inside the last day that carries an answer.
func answered(now time.Time, ago time.Duration) string {
	return logLine(now.Add(-ago), `{"q":"a"}`)
}

// sectionLine renders one log line whose answers are nested per section rather
// than written in a top-level answers field: a stamp and the sections array as
// written.
func sectionLine(ts time.Time, sections string) string {
	return fmt.Sprintf(`{"ts":%q,"sections":%s}`, ts.UTC().Format(time.RFC3339), sections)
}

// dayLines builds n answered lines in the day-th 24-hour bucket before now
// (day 1 is the bucket ending a full window ago, so the lines fall inside the
// baseline the median reads), one minute apart.
func dayLines(now time.Time, day, n int) []string {
	var lines []string
	for i := 1; i <= n; i++ {
		lines = append(lines, logLine(now.Add(-time.Duration(day)*health.Window-time.Duration(i)*time.Minute), `{"q":"a"}`))
	}
	return lines
}

// baselineLines builds perDay answered lines for each of the seven baseline
// days.
func baselineLines(now time.Time, perDay int) []string {
	var lines []string
	for day := 1; day <= health.BaselineDays; day++ {
		lines = append(lines, dayLines(now, day, perDay)...)
	}
	return lines
}

// parseLines reads fixture log text into the lines a row is judged on and how
// many of them did not parse.
func parseLines(lines []string) ([]health.Line, int) {
	return health.ParseLog([]byte(strings.Join(lines, "\n")))
}

// cursorInput is one battery's input with a cursor written age ago and a log
// file the fixture wrote.
func cursorInput(now time.Time, age time.Duration, lines ...string) health.Input {
	in := logInput(lines...)
	in.Cursor, in.HasCursor = now.Add(-age), true
	return in
}

// logInput is one battery's input for a battery that keeps no cursor, with the
// log file present.
func logInput(lines ...string) health.Input {
	parsed, unparsed := parseLines(lines)
	return health.Input{Log: parsed, Unparsed: unparsed, LogPresent: true}
}

func enabled(keys ...string) map[string]bool {
	out := make(map[string]bool, len(keys))
	for _, key := range keys {
		out[key] = true
	}
	return out
}

// answeredLines builds n answered lines inside the last day.
func answeredLines(now time.Time, n int) []string {
	lines := make([]string, 0, n)
	for i := 0; i < n; i++ {
		lines = append(lines, answered(now, time.Duration(i+1)*time.Minute))
	}
	return lines
}

// TestHealthStatuses drives each status rule from a fixture: the status the
// row reports and whether that status fails the command. The sample cases judge
// the made-up battery through ReportFor; the progress cases judge the real table.
func TestHealthStatuses(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name      string
		batteries []health.Battery
		enabled   []string
		inputs    map[string]health.Input
		want      map[string]health.Status
		fails     bool
	}{
		{
			name:      "ok",
			batteries: sampleBatteries,
			enabled:   []string{"jev_sample"},
			inputs:    map[string]health.Input{"sample": cursorInput(now, 5*time.Minute)},
			want:      map[string]health.Status{"sample": health.OK},
		},
		{
			name:      "ok at the stale bound",
			batteries: sampleBatteries,
			enabled:   []string{"jev_sample"},
			inputs:    map[string]health.Input{"sample": cursorInput(now, health.StaleAfter)},
			want:      map[string]health.Status{"sample": health.OK},
		},
		{
			name:      "stale",
			batteries: sampleBatteries,
			enabled:   []string{"jev_sample"},
			inputs:    map[string]health.Input{"sample": cursorInput(now, health.StaleAfter+time.Second)},
			want:      map[string]health.Status{"sample": health.Stale},
			fails:     true,
		},
		{
			name:      "no pass recorded",
			batteries: sampleBatteries,
			enabled:   []string{"jev_sample"},
			want:      map[string]health.Status{"sample": health.Stale},
			fails:     true,
		},
		{
			name:      "stale wins over low",
			batteries: sampleBatteries,
			enabled:   []string{"jev_sample"},
			inputs: map[string]health.Input{
				"sample": cursorInput(now, 2*time.Hour, baselineLines(now, 100)...),
			},
			want:  map[string]health.Status{"sample": health.Stale},
			fails: true,
		},
		{
			name:      "low",
			batteries: sampleBatteries,
			enabled:   []string{"jev_sample"},
			inputs: map[string]health.Input{"sample": cursorInput(now, 5*time.Minute,
				append(baselineLines(now, 100), answered(now, time.Hour))...)},
			want:  map[string]health.Status{"sample": health.Low},
			fails: true,
		},
		{
			name:      "ok at a quarter of the median",
			batteries: sampleBatteries,
			enabled:   []string{"jev_sample"},
			inputs: map[string]health.Input{
				"sample": cursorInput(now, 5*time.Minute,
					append(baselineLines(now, 100), answeredLines(now, 25)...)...),
			},
			want: map[string]health.Status{"sample": health.OK},
		},
		{
			name:      "unparseable when no log line parses",
			batteries: sampleBatteries,
			enabled:   []string{"jev_sample"},
			inputs:    map[string]health.Input{"sample": cursorInput(now, 5*time.Minute, `{"ts":`, `{"answers":{"q":"a"}}`)},
			want:      map[string]health.Status{"sample": health.Unparseable},
			fails:     true,
		},
		{
			name:      "unanswered",
			batteries: sampleBatteries,
			enabled:   []string{"jev_sample"},
			inputs: map[string]health.Input{"sample": cursorInput(now, 5*time.Minute,
				answered(now, time.Hour), logLine(now.Add(-2*time.Hour), "null"),
				logLine(now.Add(-3*time.Hour), `{}`))},
			want:  map[string]health.Status{"sample": health.Unanswered},
			fails: true,
		},
		{
			name:      "ok at half unanswered",
			batteries: sampleBatteries,
			enabled:   []string{"jev_sample"},
			inputs: map[string]health.Input{"sample": cursorInput(now, 5*time.Minute,
				answered(now, time.Hour), answered(now, 2*time.Hour),
				logLine(now.Add(-3*time.Hour), "null"), logLine(now.Add(-4*time.Hour), "null"))},
			want: map[string]health.Status{"sample": health.OK},
		},
		{
			name: "disabled",
			want: map[string]health.Status{"progress": health.Disabled},
		},
		{
			name:    "idle by design, progress",
			enabled: []string{"jev_progress"},
			want:    map[string]health.Status{"progress": health.Idle},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := health.Config{Enabled: enabled(tc.enabled...)}
			var rows []health.Row
			if tc.batteries != nil {
				rows = health.ReportFor(tc.batteries, cfg, tc.inputs, nil, now)
			} else {
				rows = health.Report(cfg, tc.inputs, nil, now)
			}

			byName := make(map[string]health.Row, len(rows))
			for _, r := range rows {
				byName[r.Name] = r
			}
			for name, want := range tc.want {
				assert.Equal(t, want, byName[name].Status, "%s: status (reason %q)", name, byName[name].Reason)
			}
			assert.Equal(t, tc.fails, health.ExitFails(rows), "exit decision")
		})
	}
}

// TestReportHasNoTargetsRow: the targets battery is deleted, so a report over an
// empty config has no row named targets.
func TestReportHasNoTargetsRow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	rows := health.Report(health.Config{}, nil, nil, now)
	for _, r := range rows {
		assert.NotEqual(t, "targets", r.Name, "a row named targets came back (status %s)", r.Status)
	}
}

// TestReportHasNoDispatchRow: the dispatch battery is deleted, so a report over
// an empty config has no row named dispatch.
func TestReportHasNoDispatchRow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	rows := health.Report(health.Config{}, nil, nil, now)
	for _, r := range rows {
		assert.NotEqual(t, "dispatch", r.Name, "a row named dispatch came back (status %s)", r.Status)
	}
}

// TestReportHasNoConflictRow: the conflict battery's patrol is deleted, so a
// report over an empty config has no row named conflict.
func TestReportHasNoConflictRow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	rows := health.Report(health.Config{}, nil, nil, now)
	for _, r := range rows {
		assert.NotEqual(t, "conflict", r.Name, "a row named conflict came back (status %s)", r.Status)
	}
}

// TestReportHasNoSubmissionRow: the submission battery's health row is deleted,
// so a report over an empty config has no row named submission.
func TestReportHasNoSubmissionRow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	rows := health.Report(health.Config{}, nil, nil, now)
	for _, r := range rows {
		assert.NotEqual(t, "submission", r.Name, "a row named submission came back (status %s)", r.Status)
	}
}

// TestHealthRowCounts checks the counts a row's verdict rests on, including
// the 24-hour window's edges.
func TestHealthRowCounts(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)

	lines := []string{
		answered(now, time.Hour),
		logLine(now.Add(-2*time.Hour), "null"),
		answered(now, 23*time.Hour),
		// Just inside the window: at now-24h+1s.
		answered(now, health.Window-time.Second),
		// Just outside the window: at now-24h-1s, and inside the first
		// baseline day.
		logLine(now.Add(-health.Window-time.Second), "null"),
		// Neither names a pass a window can count.
		`{"ts":`,
		`{"answers":{"q":"a"}}`,
	}
	lines = append(lines, dayLines(now, 1, 3)...) // day 1 then holds 4 lines with the outside one
	lines = append(lines, dayLines(now, 2, 2)...)
	lines = append(lines, dayLines(now, 3, 5)...)
	lines = append(lines, dayLines(now, 4, 4)...)
	lines = append(lines, dayLines(now, 5, 6)...)
	lines = append(lines, dayLines(now, 6, 7)...)
	lines = append(lines, dayLines(now, 7, 8)...)

	inputs := map[string]health.Input{"sample": cursorInput(now, 5*time.Minute, lines...)}
	ledger := map[string]int{"jev-sample": 2, "jev-thrash": 1}

	rows := health.ReportFor(sampleBatteries, health.Config{Enabled: enabled("jev_sample")}, inputs, ledger, now)

	var sample health.Row
	for _, r := range rows {
		if r.Name == "sample" {
			sample = r
		}
	}

	assert.Equal(t, 4, sample.Lines24, "the four lines in the window count, the line just outside does not")
	assert.Equal(t, 5, sample.Median7, "the median of [2 4 4 5 6 7 8] lines a day")
	assert.Equal(t, 2, sample.LedgerCalls, "only the battery's own caller's calls count")
	assert.InDelta(t, 0.25, sample.NoAnswerShare, 1e-9, "one of the four window lines carries no answers")
	assert.Equal(t, health.OK, sample.Status, "reason %q", sample.Reason)
}

// TestParseLogCountsAnsweredLines checks what makes a line answered: a
// top-level answers field, or an answer nested on one of the sections the line
// asked about.
func TestParseLogCountsAnsweredLines(t *testing.T) {
	t.Parallel()
	stamp := time.Date(2026, 10, 30, 11, 0, 0, 0, time.UTC)

	cases := []struct {
		name string
		line string
		want bool
	}{
		{
			name: "top-level answers",
			line: logLine(stamp, `{"q":"a"}`),
			want: true,
		},
		{
			name: "top-level null answers",
			line: logLine(stamp, "null"),
			want: false,
		},
		{
			name: "top-level empty answers",
			line: logLine(stamp, "{}"),
			want: false,
		},
		{
			name: "a section with answers",
			line: sectionLine(stamp, `[{"doc":"docs/a.md","heading":"A","answers":{"q":{"noul":0.5}}}]`),
			want: true,
		},
		{
			name: "sections all null or empty",
			line: sectionLine(stamp, `[{"doc":"docs/a.md","heading":"A","answers":null},{"doc":"docs/b.md","heading":"B","answers":{}}]`),
			want: false,
		},
		{
			name: "one answered section among empty ones",
			line: sectionLine(stamp, `[{"answers":null},{"answers":{"q":{"noul":0.5}}}]`),
			want: true,
		},
		{
			name: "an empty sections list",
			line: sectionLine(stamp, `[]`),
			want: false,
		},
		{
			name: "no answers anywhere",
			line: fmt.Sprintf(`{"ts":%q,"bead":"gt-1"}`, stamp.UTC().Format(time.RFC3339)),
			want: false,
		},
		{
			name: "a sections field that is not a list",
			line: sectionLine(stamp, `"oops"`),
			want: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lines, unparsed := health.ParseLog([]byte(tc.line))
			require.Zero(t, unparsed, "the line parses")
			require.Len(t, lines, 1)
			assert.Equal(t, tc.want, lines[0].HasAnswers)
		})
	}

	t.Run("a blank line names no line", func(t *testing.T) {
		t.Parallel()
		lines, unparsed := health.ParseLog([]byte("\n \n"))
		assert.Empty(t, lines)
		assert.Zero(t, unparsed)
	})
}

// TestSectionsAnswerForEveryBattery checks that any battery whose lines answer
// only through sections[].answers shows no unanswered share and judges ok,
// while the same battery's lines with empty sections read unanswered.
func TestSectionsAnswerForEveryBattery(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)

	// sectionRow judges the sample battery over the given log lines.
	sectionRow := func(t *testing.T, lines ...string) health.Row {
		t.Helper()
		rows := health.ReportFor(sampleBatteries, health.Config{Enabled: enabled("jev_sample")}, map[string]health.Input{
			"sample": cursorInput(now, 5*time.Minute, lines...),
		}, nil, now)
		for _, r := range rows {
			if r.Name == "sample" {
				return r
			}
		}
		t.Fatal("no sample row")
		return health.Row{}
	}

	const answeredSections = `[{"doc":"docs/a.md","heading":"A","answers":{"q":{"noul":0.5}}}]`
	const emptySections = `[{"doc":"docs/a.md","heading":"A","answers":null}]`

	t.Run("sections answered", func(t *testing.T) {
		t.Parallel()
		row := sectionRow(t,
			sectionLine(now.Add(-time.Hour), answeredSections),
			sectionLine(now.Add(-2*time.Hour), answeredSections),
		)
		assert.Equal(t, 2, row.Lines24)
		assert.Zero(t, row.NoAnswerShare, "every line answers through its sections")
		assert.Equal(t, health.OK, row.Status, "reason %q", row.Reason)
	})

	t.Run("mixed", func(t *testing.T) {
		t.Parallel()
		row := sectionRow(t,
			sectionLine(now.Add(-time.Hour), answeredSections),
			sectionLine(now.Add(-2*time.Hour), emptySections),
		)
		assert.InDelta(t, 0.5, row.NoAnswerShare, 1e-9, "one of the two lines answers")
		assert.Equal(t, health.OK, row.Status, "exactly half unanswered is not over the share; reason %q", row.Reason)
	})

	t.Run("sections unanswered", func(t *testing.T) {
		t.Parallel()
		row := sectionRow(t,
			sectionLine(now.Add(-time.Hour), emptySections),
			sectionLine(now.Add(-2*time.Hour), emptySections),
		)
		assert.InDelta(t, 1.0, row.NoAnswerShare, 1e-9)
		assert.Equal(t, health.Unanswered, row.Status, "reason %q", row.Reason)
	})
}

// TestUnparsedLinesAreReported checks that a log line the reader cannot parse is
// counted and named in its row instead of reading as a quiet battery.
func TestUnparsedLinesAreReported(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)

	data := strings.Join([]string{
		answered(now, time.Hour),
		`{"ts":`,
		`{"answers":{"q":"a"}}`,
	}, "\n")
	lines, unparsed := health.ParseLog([]byte(data))
	assert.Len(t, lines, 1, "the one readable line")
	assert.Equal(t, 2, unparsed, "the truncated line and the one with no stamp")

	rows := health.ReportFor(sampleBatteries, health.Config{Enabled: enabled("jev_sample")}, map[string]health.Input{
		"sample": {
			Cursor: now.Add(-5 * time.Minute), HasCursor: true,
			Log: lines, Unparsed: unparsed, LogPresent: true,
		},
	}, nil, now)

	var sample health.Row
	for _, r := range rows {
		if r.Name == "sample" {
			sample = r
		}
	}
	assert.Equal(t, 2, sample.Unparsed, "the count reaches the row")
	assert.Contains(t, sample.Reason, "2 of 3 log lines did not parse", "a drifting log is named, not read as quiet")
	assert.NotEqual(t, health.Unparseable, sample.Status, "a log with a readable line is still judged")
	assert.Equal(t, health.Drifted, sample.Status, "two thirds of the log unreadable is a drift, not ok")
	assert.True(t, sample.Status.Fails(), "a drifted battery fails the command's exit status")
}

// TestDriftShareSeparatesStrayLinesFromADrift checks the line DriftShare draws:
// a stray unreadable line among many readable ones keeps the battery ok and is
// named in its reason, and the same count over a mostly unreadable log is a
// drift, so a partly broken log never reads as ok.
func TestDriftShareSeparatesStrayLinesFromADrift(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)

	build := func(readable, unreadable int) health.Row {
		var lines []health.Line
		for i := 0; i < readable; i++ {
			parsed, _ := health.ParseLog([]byte(answered(now, time.Duration(i+1)*time.Minute)))
			lines = append(lines, parsed...)
		}
		rows := health.ReportFor(sampleBatteries, health.Config{Enabled: enabled("jev_sample")}, map[string]health.Input{
			"sample": {
				Cursor: now.Add(-5 * time.Minute), HasCursor: true,
				Log: lines, Unparsed: unreadable, LogPresent: true,
			},
		}, nil, now)
		for _, r := range rows {
			if r.Name == "sample" {
				return r
			}
		}
		t.Fatal("no sample row")
		return health.Row{}
	}

	stray := build(30, 1)
	assert.Equal(t, health.OK, stray.Status, "one stray line in 31 is under DriftShare")
	assert.Contains(t, stray.Reason, "1 log lines did not parse", "the stray line is still named")

	atShare := build(9, 1)
	assert.Equal(t, health.OK, atShare.Status, "exactly DriftShare is not over it")

	drift := build(8, 2)
	assert.Equal(t, health.Drifted, drift.Status, "two in ten is over DriftShare")
	assert.Contains(t, drift.Reason, "2 of 10 log lines did not parse")
}

// TestFutureLinesNameNoPass checks that a line stamped after now is left out of
// the last pass as it is left out of the window: a clock-skewed line must not
// make a silent battery look freshly run.
func TestFutureLinesNameNoPass(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)

	// sampleRow judges the sample battery, which keeps no cursor here, over the
	// given log lines.
	sampleRow := func(t *testing.T, lines ...string) health.Row {
		t.Helper()
		rows := health.ReportFor(sampleBatteries, health.Config{Enabled: enabled("jev_sample")}, map[string]health.Input{
			"sample": logInput(lines...),
		}, nil, now)
		for _, r := range rows {
			if r.Name == "sample" {
				return r
			}
		}
		t.Fatal("no sample row")
		return health.Row{}
	}

	t.Run("a future line alone names no pass", func(t *testing.T) {
		t.Parallel()
		row := sampleRow(t,
			logLine(now.Add(time.Hour), `{"q":"a"}`),
			logLine(now.Add(2*time.Hour), `{"q":"a"}`),
		)
		assert.Nil(t, row.LastPass, "no line exists before now to name a pass")
		assert.Equal(t, health.Stale, row.Status, "reason %q", row.Reason)
		assert.Equal(t, "no pass recorded", row.Reason)
	})

	t.Run("a future line does not shadow a past one", func(t *testing.T) {
		t.Parallel()
		row := sampleRow(t,
			logLine(now.Add(-9*health.Window), `{"q":"a"}`),
			logLine(now.Add(time.Hour), `{"q":"a"}`),
		)
		require.NotNil(t, row.LastPass)
		assert.WithinDuration(t, now.Add(-9*health.Window), *row.LastPass, time.Second)
		assert.Equal(t, health.Stale, row.Status, "reason %q", row.Reason)
		assert.Equal(t, "last pass 9d ago", row.Reason)
	})
}

// patrolInput is a continuous battery whose cursor was written cursorAge ago
// and whose daemon last-run record says its patrol last ran patrolAge ago.
func patrolInput(now time.Time, cursorAge, patrolAge time.Duration) health.Input {
	in := cursorInput(now, cursorAge)
	in.PatrolRun, in.HasPatrolRun = now.Add(-patrolAge), true
	return in
}

// withRecordErr sets the reason the daemon's last-run record could not be read.
func withRecordErr(in health.Input, err error) health.Input {
	in.PatrolRunErr = err
	return in
}

// judgeRow judges the sample battery over its input and returns its row.
func judgeRow(t *testing.T, now time.Time, in health.Input) health.Row {
	t.Helper()
	rows := health.ReportFor(sampleBatteries, health.Config{Enabled: enabled("jev_sample")}, map[string]health.Input{"sample": in}, nil, now)
	for _, r := range rows {
		if r.Name == "sample" {
			return r
		}
	}
	t.Fatal("no sample row")
	return health.Row{}
}

// TestJudgeLastRun judges a continuous battery by its patrol's recorded last
// run: an idle pass moves no cursor, so a nine-hour-old cursor with a fresh
// patrol run is ok, and a stale patrol run is stale whatever the cursor says.
func TestJudgeLastRun(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name       string
		in         health.Input
		want       health.Status
		reason     string
		lastPassAt time.Time
	}{
		{
			name:       "a quiet pass with an old cursor is ok, and the reason names both times",
			in:         patrolInput(now, 9*time.Hour, 3*time.Minute),
			want:       health.OK,
			reason:     "no events since 03:00Z; last pass 3m ago",
			lastPassAt: now.Add(-3 * time.Minute),
		},
		{
			name:       "a patrol run two hours old is stale with a fresh cursor",
			in:         patrolInput(now, 5*time.Minute, 2*time.Hour),
			want:       health.Stale,
			reason:     "no events since 11:55Z; last pass 2h ago",
			lastPassAt: now.Add(-2 * time.Hour),
		},
		{
			name:       "a patrol run two hours old is stale with an old cursor too",
			in:         patrolInput(now, 9*time.Hour, 2*time.Hour),
			want:       health.Stale,
			reason:     "no events since 03:00Z; last pass 2h ago",
			lastPassAt: now.Add(-2 * time.Hour),
		},
		{
			name:       "a patrol run at the stale bound is ok",
			in:         patrolInput(now, 9*time.Hour, health.StaleAfter),
			want:       health.OK,
			reason:     "no events since 03:00Z; last pass 45m ago",
			lastPassAt: now.Add(-health.StaleAfter),
		},
		{
			name:       "a patrol run just past the stale bound is stale",
			in:         patrolInput(now, 5*time.Minute, health.StaleAfter+time.Second),
			want:       health.Stale,
			reason:     "no events since 11:55Z; last pass 45m ago",
			lastPassAt: now.Add(-health.StaleAfter - time.Second),
		},
		{
			name:       "no entry for the patrol falls back to a fresh cursor",
			in:         cursorInput(now, 5*time.Minute),
			want:       health.OK,
			lastPassAt: now.Add(-5 * time.Minute),
		},
		{
			name:       "no entry for the patrol falls back to an old cursor and is stale",
			in:         cursorInput(now, 2*time.Hour),
			want:       health.Stale,
			reason:     "last pass 2h ago",
			lastPassAt: now.Add(-2 * time.Hour),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			row := judgeRow(t, now, tc.in)
			assert.Equal(t, tc.want, row.Status, "reason %q", row.Reason)
			if tc.reason != "" {
				assert.Equal(t, tc.reason, row.Reason)
			}
			require.NotNil(t, row.LastPass)
			assert.WithinDuration(t, tc.lastPassAt, *row.LastPass, time.Second, "the last pass the row shows")
		})
	}
}

// TestJudgeLastRunUnreadable covers a missing or corrupt last-run record: the
// continuous battery falls back to its cursor, says the record was unreadable,
// and never reads as ok. A battery whose rule does not read the record is
// judged as before.
func TestJudgeLastRunUnreadable(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	missing := errors.New("patrol_last_run.json is missing")
	corrupt := errors.New("patrol_last_run.json is not valid JSON")

	cases := []struct {
		name       string
		in         health.Input
		want       health.Status
		reason     string
		lastPassAt time.Time
	}{
		{
			name:       "a missing record with a fresh cursor is unknown, not ok",
			in:         withRecordErr(cursorInput(now, 5*time.Minute), missing),
			want:       health.Unknown,
			reason:     "last pass 5m ago; last-run file unreadable: patrol_last_run.json is missing",
			lastPassAt: now.Add(-5 * time.Minute),
		},
		{
			name:       "a corrupt record with a stale cursor is stale and names the record",
			in:         withRecordErr(cursorInput(now, 2*time.Hour), corrupt),
			want:       health.Stale,
			reason:     "last pass 2h ago; last-run file unreadable: patrol_last_run.json is not valid JSON",
			lastPassAt: now.Add(-2 * time.Hour),
		},
		{
			name:   "a corrupt record with no cursor and no lines is stale",
			in:     withRecordErr(logInput(), corrupt),
			want:   health.Stale,
			reason: "no pass recorded; last-run file unreadable: patrol_last_run.json is not valid JSON",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			row := judgeRow(t, now, tc.in)
			assert.Equal(t, tc.want, row.Status, "reason %q", row.Reason)
			if tc.reason != "" {
				assert.Equal(t, tc.reason, row.Reason)
			}
			if !tc.lastPassAt.IsZero() {
				require.NotNil(t, row.LastPass)
				assert.WithinDuration(t, tc.lastPassAt, *row.LastPass, time.Second)
			}
		})
	}
}

// TestReportHasNoLogtriageRow: a report over an empty config judges every
// battery in the table, and none of its rows is the logtriage battery.
func TestReportHasNoLogtriageRow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	for _, r := range health.Report(health.Config{}, nil, nil, now) {
		if r.Name == "logtriage" {
			t.Fatalf("Report row %+v: the logtriage battery has no health row", r)
		}
	}
}

// TestReportHasNoTestselRow: a report over an empty config judges every
// battery in the table, and none of its rows is the testsel battery.
func TestReportHasNoTestselRow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	for _, r := range health.Report(health.Config{}, nil, nil, now) {
		if r.Name == "testsel" {
			t.Fatalf("Report row %+v: the testsel battery has no health row", r)
		}
	}
}

// TestReportHasNoFailcauseRow: a report over an empty config judges every
// battery in the table, and none of its rows is the failcause battery.
func TestReportHasNoFailcauseRow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	for _, r := range health.Report(health.Config{}, nil, nil, now) {
		if r.Name == "failcause" {
			t.Fatalf("Report row %+v: the failcause battery has no health row", r)
		}
	}
}

// TestReportHasNoOMClassRow: a report over an empty config judges every
// battery in the table, and none of its rows is the omclass battery.
func TestReportHasNoOMClassRow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	for _, r := range health.Report(health.Config{}, nil, nil, now) {
		if r.Name == "omclass" {
			t.Fatalf("Report row %+v: the omclass battery has no health row", r)
		}
	}
}

// TestReportHasNoDedupeRow: a report over an empty config judges every battery
// in the table, and none of its rows is the dedupe battery.
func TestReportHasNoDedupeRow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	for _, r := range health.Report(health.Config{}, nil, nil, now) {
		if r.Name == "dedupe" {
			t.Fatalf("Report row %+v: the dedupe battery has no health row", r)
		}
	}
}

// TestReportHasNoThrashRow: a report over an empty config judges every battery
// in the table, and none of its rows is the thrash battery.
func TestReportHasNoThrashRow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	for _, r := range health.Report(health.Config{}, nil, nil, now) {
		if r.Name == "thrash" {
			t.Fatalf("Report row %+v: the thrash battery has no health row", r)
		}
	}
}

// TestReportHasNoReworkRow: a report over an empty config judges every battery
// in the table, and none of its rows is the rework battery.
func TestReportHasNoReworkRow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	for _, r := range health.Report(health.Config{}, nil, nil, now) {
		if r.Name == "rework" {
			t.Fatalf("Report row %+v: the rework battery has no health row", r)
		}
	}
}

// TestReportHasNoRulesRow: a report over an empty config judges every battery
// in the table, and none of its rows is the rules battery.
func TestReportHasNoRulesRow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	for _, r := range health.Report(health.Config{}, nil, nil, now) {
		if r.Name == "rules" {
			t.Fatalf("Report row %+v: the rules battery has no health row", r)
		}
	}
}

// TestReportHasNoNotesRow: a report over an empty config judges every battery
// in the table, and none of its rows is the notes battery.
func TestReportHasNoNotesRow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	for _, r := range health.Report(health.Config{}, nil, nil, now) {
		if r.Name == "notes" {
			t.Fatalf("Report row %+v: the notes battery has no health row", r)
		}
	}
}

// TestReportHasNoDriftRow: a report over an empty config judges every battery
// in the table, and none of its rows is the drift battery.
func TestReportHasNoDriftRow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	for _, r := range health.Report(health.Config{}, nil, nil, now) {
		if r.Name == "drift" {
			t.Fatalf("Report row %+v: the drift battery has no health row", r)
		}
	}
}

// TestReportHasNoLandingRow: a report over an empty config judges every battery
// in the table, and none of its rows is the landing battery.
func TestReportHasNoLandingRow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	for _, r := range health.Report(health.Config{}, nil, nil, now) {
		if r.Name == "landing" {
			t.Fatalf("Report row %+v: the landing battery has no health row", r)
		}
	}
}

// TestReportHasNoAttentionRow: a report over an empty config judges every
// battery in the table, and none of its rows is the attention battery.
func TestReportHasNoAttentionRow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	for _, r := range health.Report(health.Config{}, nil, nil, now) {
		if r.Name == "attention" {
			t.Fatalf("Report row %+v: the attention battery has no health row", r)
		}
	}
}

// TestReportHasNoStaleRow: the stale-bead battery's patrol is deleted, so a
// report over every enabled key has no row named stale.
func TestReportHasNoStaleRow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	rows := health.Report(health.Config{Enabled: enabled("jev_stale")}, nil, nil, now)
	for _, r := range rows {
		assert.NotEqual(t, "stale", r.Name, "a row named stale came back (status %s)", r.Status)
	}
}

// weeklySampleBatteries is the made-up battery the weekly cases judge: the daemon
// runs it weekly, so it is late past LateAfter, not stale past StaleAfter.
var weeklySampleBatteries = []health.Battery{
	{Name: "sample", ConfigKey: "jev_sample", Cadence: health.Weekly, Caller: "jev-sample"},
}

// judgeWeeklyRow judges the weekly sample battery over its input and returns its
// row.
func judgeWeeklyRow(t *testing.T, now time.Time, in health.Input) health.Row {
	t.Helper()
	rows := health.ReportFor(weeklySampleBatteries, health.Config{Enabled: enabled("jev_sample")}, map[string]health.Input{"sample": in}, nil, now)
	for _, r := range rows {
		if r.Name == "sample" {
			return r
		}
	}
	t.Fatal("no sample row")
	return health.Row{}
}

// TestJudgeWeeklyLastRun judges a weekly battery by its patrol's recorded last
// run: a patrol run past the late bound is late whatever the cursor says.
func TestJudgeWeeklyLastRun(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name       string
		in         health.Input
		want       health.Status
		reason     string
		lastPassAt time.Time
	}{
		{
			name:       "a quiet pass with an old cursor is ok, and the reason names both times",
			in:         patrolInput(now, 9*time.Hour, 3*time.Minute),
			want:       health.OK,
			reason:     "no events since 03:00Z; last pass 3m ago",
			lastPassAt: now.Add(-3 * time.Minute),
		},
		{
			name:       "a patrol run nine days old is late with a fresh cursor",
			in:         patrolInput(now, 5*time.Minute, 9*24*time.Hour),
			want:       health.Late,
			reason:     "no events since 11:55Z; last pass 9d ago",
			lastPassAt: now.Add(-9 * 24 * time.Hour),
		},
		{
			name:       "a patrol run nine days old is late with an old cursor too",
			in:         patrolInput(now, 9*time.Hour, 9*24*time.Hour),
			want:       health.Late,
			reason:     "no events since 03:00Z; last pass 9d ago",
			lastPassAt: now.Add(-9 * 24 * time.Hour),
		},
		{
			name:       "a patrol run at the late bound is ok",
			in:         patrolInput(now, 9*time.Hour, health.LateAfter),
			want:       health.OK,
			reason:     "no events since 03:00Z; last pass 8d ago",
			lastPassAt: now.Add(-health.LateAfter),
		},
		{
			name:       "a patrol run just past the late bound is late",
			in:         patrolInput(now, 5*time.Minute, health.LateAfter+time.Second),
			want:       health.Late,
			reason:     "no events since 11:55Z; last pass 8d ago",
			lastPassAt: now.Add(-health.LateAfter - time.Second),
		},
		{
			name:       "no entry for the patrol falls back to a fresh cursor",
			in:         cursorInput(now, 5*time.Minute),
			want:       health.OK,
			lastPassAt: now.Add(-5 * time.Minute),
		},
		{
			name:       "no entry for the patrol falls back to an old cursor and is late",
			in:         cursorInput(now, 9*24*time.Hour),
			want:       health.Late,
			reason:     "last pass 9d ago",
			lastPassAt: now.Add(-9 * 24 * time.Hour),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			row := judgeWeeklyRow(t, now, tc.in)
			assert.Equal(t, tc.want, row.Status, "reason %q", row.Reason)
			if tc.reason != "" {
				assert.Equal(t, tc.reason, row.Reason)
			}
			require.NotNil(t, row.LastPass)
			assert.WithinDuration(t, tc.lastPassAt, *row.LastPass, time.Second, "the last pass the row shows")
		})
	}
}

// TestJudgeWeeklyLastRunUnreadable covers a missing or corrupt last-run record
// for a weekly battery: it falls back to the cursor, names the record, and is never ok.
func TestJudgeWeeklyLastRunUnreadable(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	missing := errors.New("patrol_last_run.json is missing")
	corrupt := errors.New("patrol_last_run.json is not valid JSON")

	cases := []struct {
		name       string
		in         health.Input
		want       health.Status
		reason     string
		lastPassAt time.Time
	}{
		{
			name:       "a missing record with a fresh cursor is unknown, not ok",
			in:         withRecordErr(cursorInput(now, 5*time.Minute), missing),
			want:       health.Unknown,
			reason:     "last pass 5m ago; last-run file unreadable: patrol_last_run.json is missing",
			lastPassAt: now.Add(-5 * time.Minute),
		},
		{
			name:       "a corrupt record with an old cursor is late and names the record",
			in:         withRecordErr(cursorInput(now, 9*24*time.Hour), corrupt),
			want:       health.Late,
			reason:     "last pass 9d ago; last-run file unreadable: patrol_last_run.json is not valid JSON",
			lastPassAt: now.Add(-9 * 24 * time.Hour),
		},
		{
			name:   "a corrupt record with no cursor and no lines is late",
			in:     withRecordErr(logInput(), corrupt),
			want:   health.Late,
			reason: "no pass recorded; last-run file unreadable: patrol_last_run.json is not valid JSON",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			row := judgeWeeklyRow(t, now, tc.in)
			assert.Equal(t, tc.want, row.Status, "reason %q", row.Reason)
			if tc.reason != "" {
				assert.Equal(t, tc.reason, row.Reason)
			}
			if !tc.lastPassAt.IsZero() {
				require.NotNil(t, row.LastPass)
				assert.WithinDuration(t, tc.lastPassAt, *row.LastPass, time.Second)
			}
		})
	}
}
