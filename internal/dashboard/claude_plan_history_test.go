package dashboard

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// planHistoryRows decodes the history at path as the reader decodes it. A path
// with no file has no rows.
func planHistoryRows(t *testing.T, path string) []ClaudePlanWeek {
	t.Helper()
	weeks, err := readClaudePlanWeeks(path)
	if err != nil {
		t.Fatalf("reading the weekly history at %s: %v", path, err)
	}
	return weeks
}

// appendClaudePlanWeeks seeds a history file for the tests that read one (gt-3a3ave).
func appendClaudePlanWeeks(path string, weeks []ClaudePlanWeek) error {
	var buf bytes.Buffer
	for _, week := range weeks {
		line, err := json.Marshal(week)
		if err != nil {
			return err
		}
		buf.Write(append(line, '\n'))
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(buf.Bytes()); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// The history path names a second history file read beside the series' own.
func TestClaudePlanHistoryPath(t *testing.T) {
	t.Parallel()

	closed := planDate(2026, time.October, 12)
	closedLine := planLine(planDate(2026, time.October, 11), 5, 44, closed.Unix())
	openLine := planLine(claudePlanNow, 4, 14, planDate(2026, time.October, 19).Unix())
	closedWeek := ClaudePlanWeek{
		StartAt:  closed.Add(-claudePlanWeekDays * 24 * time.Hour).Unix(),
		ResetsAt: closed.Unix(),
		FinalPct: 44,
	}

	t.Run("a week in the given history counts in the month", func(t *testing.T) {
		t.Parallel()
		path := claudePlanFile(t, openLine)
		history := filepath.Join(t.TempDir(), "weeks.jsonl")
		if err := appendClaudePlanWeeks(history, []ClaudePlanWeek{closedWeek}); err != nil {
			t.Fatal(err)
		}

		p := NewClaudePlanReader(path, 200).WithHistoryPath(history).Read(claudePlanNow)

		if p.WeeksCounted != 2 {
			t.Errorf("month_weeks = %d, want the given history's closeout and the open week", p.WeeksCounted)
		}
	})

	t.Run("a week only beside the series still counts in the month", func(t *testing.T) {
		t.Parallel()
		path := claudePlanFile(t, openLine)
		if err := appendClaudePlanWeeks(claudePlanWeeksPath(path), []ClaudePlanWeek{closedWeek}); err != nil {
			t.Fatal(err)
		}
		history := filepath.Join(t.TempDir(), "weeks.jsonl")

		p := NewClaudePlanReader(path, 200).WithHistoryPath(history).Read(claudePlanNow)

		if p.WeeksCounted != 2 {
			t.Errorf("month_weeks = %d, want the series-side closeout and the open week", p.WeeksCounted)
		}
	})

	t.Run("a week both files hold counts once", func(t *testing.T) {
		t.Parallel()
		path := claudePlanFile(t, openLine)
		if err := appendClaudePlanWeeks(claudePlanWeeksPath(path), []ClaudePlanWeek{closedWeek}); err != nil {
			t.Fatal(err)
		}
		history := filepath.Join(t.TempDir(), "weeks.jsonl")
		if err := appendClaudePlanWeeks(history, []ClaudePlanWeek{closedWeek}); err != nil {
			t.Fatal(err)
		}

		p := NewClaudePlanReader(path, 200).WithHistoryPath(history).Read(claudePlanNow)

		if p.WeeksCounted != 2 {
			t.Errorf("month_weeks = %d, want the closeout once and the open week", p.WeeksCounted)
		}
	})

	t.Run("an unreadable history path is reported and the month still counts", func(t *testing.T) {
		t.Parallel()
		path := claudePlanFile(t, closedLine, openLine)
		// A directory cannot be read as a history file.
		history := t.TempDir()

		p := NewClaudePlanReader(path, 200).WithHistoryPath(history).Read(claudePlanNow)

		if !strings.Contains(p.StateError, "weekly history") {
			t.Errorf("state_error = %q, want it to name the weekly history", p.StateError)
		}
		if p.WeeksCounted != 2 {
			t.Errorf("month_weeks = %d, want the closeout from the samples and the open week", p.WeeksCounted)
		}
		if entries, err := os.ReadDir(history); err != nil || len(entries) != 0 {
			t.Errorf("the unreadable history gained entries: %v (err %v)", entries, err)
		}
		if _, err := os.Stat(claudePlanWeeksPath(path)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("a closeout was written beside the series: stat err = %v", err)
		}
	})
}

// A read writes neither the series nor the history; the daemon records the weeks (gt-3a3ave).
func TestClaudePlanReaderWritesNothing(t *testing.T) {
	t.Parallel()

	closed := planDate(2026, time.October, 12)
	open := planDate(2026, time.October, 19)
	// Past the retention a trim enforced, so a read that still trimmed rewrites it.
	old := planLine(planDate(2026, time.June, 1), 5, 10, planDate(2026, time.June, 2).Unix())
	closedLine := planLine(planDate(2026, time.October, 11), 5, 44, closed.Unix())
	openLine := planLine(claudePlanNow, 4, 14, open.Unix())

	rows := []struct {
		name        string
		seed        []ClaudePlanWeek
		wantCounted int
	}{
		{
			name:        "the closed week counts without being written",
			wantCounted: 2,
		},
		{
			name:        "a recorded week counts beside the closed one",
			seed:        []ClaudePlanWeek{planWeek(planDate(2026, time.October, 5), 66)},
			wantCounted: 3,
		},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()

			path := claudePlanFile(t, old, closedLine, openLine)
			history := claudePlanWeeksPath(path)
			if len(row.seed) > 0 {
				if err := appendClaudePlanWeeks(history, row.seed); err != nil {
					t.Fatal(err)
				}
			}
			seriesBefore, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			historyBefore, historyErr := os.ReadFile(history)
			if len(row.seed) > 0 && historyErr != nil {
				t.Fatal(historyErr)
			}

			p := NewClaudePlanReader(path, 200).Read(claudePlanNow)

			if p.StateError != "" {
				t.Fatalf("state_error = %q, want none", p.StateError)
			}
			if p.WeeksCounted != row.wantCounted {
				t.Errorf("month_weeks = %d, want %d", p.WeeksCounted, row.wantCounted)
			}
			seriesAfter, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(seriesAfter) != string(seriesBefore) {
				t.Errorf("the read rewrote the series:\nbefore %q\nafter  %q", seriesBefore, seriesAfter)
			}
			historyAfter, err := os.ReadFile(history)
			if len(row.seed) > 0 {
				if err != nil {
					t.Fatalf("the history is gone after the read: %v", err)
				}
				if string(historyAfter) != string(historyBefore) {
					t.Errorf("the read rewrote the history:\nbefore %q\nafter  %q", historyBefore, historyAfter)
				}
			} else if !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the read created a history file: err %v, contents %q", err, historyAfter)
			}
		})
	}
}
