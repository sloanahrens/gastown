package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/dashboard"
)

// TestUsageWeeks is the save `gt usage weeks` makes: a series read from a
// reader lands its closed weeks under the town and prints how many rows were
// added, and a series that is empty, unreadable, unsavable or unprintable is
// refused. The open week in the series is left out because its percentage is
// not final.
func TestUsageWeeks(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.October, 15, 12, 0, 0, 0, time.UTC)
	closed := time.Date(2026, time.October, 12, 12, 0, 0, 0, time.UTC)
	// The week that reset on the 12th closed at 44% (its last reading is the
	// 11th's), and the week running now reads 61%: only the closed one is saved.
	series := claudePlanSeriesLine(closed.Add(-24*time.Hour), 44, closed) + "\n" +
		claudePlanSeriesLine(now.Add(-time.Hour), 61, now.Add(4*24*time.Hour)) + "\n"

	testTown := func(t *testing.T) string {
		t.Helper()
		return t.TempDir()
	}

	t.Run("a series saves its closed weeks under the town and prints the count", func(t *testing.T) {
		t.Parallel()

		town := testTown(t)
		var out bytes.Buffer
		if err := runUsageWeeks(strings.NewReader(series), town, now, &out); err != nil {
			t.Fatalf("runUsageWeeks: %v", err)
		}
		if got, want := out.String(), "usage weeks: saved 1\n"; got != want {
			t.Errorf("output = %q, want %q", got, want)
		}
		data, err := os.ReadFile(dashboardClaudePlanWeeksPath(town))
		if err != nil {
			t.Fatalf("the closed week is not under the town: %v", err)
		}
		lines := strings.Split(strings.TrimSpace(string(data)), "\n")
		if len(lines) != 1 {
			t.Fatalf("the history holds %d rows, want the one closed week:\n%s", len(lines), data)
		}
		var week dashboard.ClaudePlanWeek
		if err := json.Unmarshal([]byte(lines[0]), &week); err != nil {
			t.Fatalf("decode the saved week %q: %v", lines[0], err)
		}
		if week.ResetsAt != closed.Unix() || week.FinalPct != 44 {
			t.Errorf("saved week = %+v, want the window resetting at %s at 44%%", week, closed)
		}
	})

	tests := []struct {
		name    string
		in      io.Reader
		town    func(*testing.T) string
		out     io.Writer
		want    string
		noWrite bool // the refusal comes before anything is saved
	}{
		{
			name:    "empty input",
			in:      strings.NewReader(""),
			town:    testTown,
			out:     &bytes.Buffer{},
			want:    "no sample",
			noWrite: true,
		},
		{
			name:    "input with no sample",
			in:      strings.NewReader(`{"five_hour":5}` + "\n"),
			town:    testTown,
			out:     &bytes.Buffer{},
			want:    "no sample",
			noWrite: true,
		},
		{
			name:    "a failing reader",
			in:      failingReader{},
			town:    testTown,
			out:     &bytes.Buffer{},
			want:    "reading the sample series",
			noWrite: true,
		},
		{
			name: "a failed save",
			in:   strings.NewReader(series),
			town: func(t *testing.T) string {
				t.Helper()
				// The town root is a file, so no history can exist under it.
				town := filepath.Join(t.TempDir(), "town-is-a-file")
				if err := os.WriteFile(town, nil, 0o644); err != nil {
					t.Fatal(err)
				}
				return town
			},
			out:  &bytes.Buffer{},
			want: "saving the weekly closeouts",
		},
		{
			name: "a failing output writer",
			in:   strings.NewReader(series),
			town: testTown,
			out:  failingWriter{},
			want: "writing the saved count",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			town := tc.town(t)
			err := runUsageWeeks(tc.in, town, now, tc.out)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("runUsageWeeks error = %v, want %q", err, tc.want)
			}
			if tc.noWrite {
				if _, err := os.Stat(dashboardClaudePlanWeeksPath(town)); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("a refused series wrote a history: stat err = %v", err)
				}
			}
		})
	}
}
