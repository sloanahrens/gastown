package health_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/steveyegge/gastown/internal/jev/health"
)

// logLine renders one fixture log line: a stamp and the answers field as
// written, "null" for a line whose call came back empty.
func logLine(ts time.Time, answers string) string {
	return fmt.Sprintf(`{"ts":%q,"answers":%s}`, ts.UTC().Format(time.RFC3339), answers)
}

// sectionLine renders one log line whose answers are nested per section rather
// than written in a top-level answers field: a stamp and the sections array as
// written.
func sectionLine(ts time.Time, sections string) string {
	return fmt.Sprintf(`{"ts":%q,"sections":%s}`, ts.UTC().Format(time.RFC3339), sections)
}

func enabled(keys ...string) map[string]bool {
	out := make(map[string]bool, len(keys))
	for _, key := range keys {
		out[key] = true
	}
	return out
}

// TestHealthStatuses drives the statuses the progress battery can take: disabled
// when its patrol is off, idle by design when it is on, and whether either fails
// the command.
func TestHealthStatuses(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name    string
		enabled []string
		inputs  map[string]health.Input
		want    map[string]health.Status
		fails   bool
	}{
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
			rows := health.Report(health.Config{
				Enabled: enabled(tc.enabled...),
			}, tc.inputs, nil, now)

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
