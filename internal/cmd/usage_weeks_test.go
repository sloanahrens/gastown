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

// countingReader is a series source that records whether it was read at all.
type countingReader struct{ reads int }

func (r *countingReader) Read([]byte) (int, error) {
	r.reads++
	return 0, io.EOF
}

// TestUsageWeeksCommand drives `gt usage weeks` with a town finder of its own:
// the series on stdin saves under the town the finder names, and a town the
// finder cannot name is refused before the series is read.
func TestUsageWeeksCommand(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.October, 15, 12, 0, 0, 0, time.UTC)
	closed := time.Date(2026, time.October, 12, 12, 0, 0, 0, time.UTC)
	series := claudePlanSeriesLine(closed.Add(-24*time.Hour), 44, closed) + "\n"

	finder := func(town string, err error) func() (string, error) {
		return func() (string, error) { return town, err }
	}
	run := func(t *testing.T, findRoot func() (string, error), in io.Reader) (string, string, int) {
		t.Helper()
		var out, errOut bytes.Buffer
		c := newUsageWeeksCmd(findRoot, func() time.Time { return now })
		c.SetArgs([]string{}) // else Execute takes the test binary's flags
		c.SetIn(in)
		c.SetOut(&out)
		c.SetErr(&errOut)
		code, _ := CodeOfErr(t, c)
		return out.String(), errOut.String(), code
	}

	t.Run("saves the series under the found town", func(t *testing.T) {
		t.Parallel()

		town := t.TempDir()
		out, errOut, code := run(t, finder(town, nil), strings.NewReader(series))
		if code != 0 || out != "usage weeks: saved 1\n" {
			t.Fatalf("exit %d, stdout %q, stderr %q; want the save with exit 0", code, out, errOut)
		}
		if _, err := os.Stat(dashboardClaudePlanWeeksPath(town)); err != nil {
			t.Errorf("the closed week is not under the found town: %v", err)
		}
	})

	t.Run("refuses a town that is not found before reading the series", func(t *testing.T) {
		t.Parallel()

		town, in := t.TempDir(), &countingReader{}
		out, errOut, code := run(t, finder(town, errors.New("no town here")), in)
		if code != 1 || !strings.Contains(errOut, "finding the town") || out != "" {
			t.Fatalf("exit %d, stdout %q, stderr %q; want the town failure and no save", code, out, errOut)
		}
		if in.reads != 0 {
			t.Errorf("the series was read %d times, want the refusal before any read", in.reads)
		}
		if _, err := os.Stat(dashboardClaudePlanWeeksPath(town)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("a refused run wrote a history: stat err = %v", err)
		}
	})

	t.Run("refuses an argument", func(t *testing.T) {
		t.Parallel()

		c := newUsageWeeksCmd(finder(t.TempDir(), nil), func() time.Time { return now })
		c.SetArgs([]string{"extra"})
		if err := c.Execute(); err == nil || !strings.Contains(err.Error(), "unknown command") {
			t.Fatalf("Execute error = %v, want the argument refused", err)
		}
	})
}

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
