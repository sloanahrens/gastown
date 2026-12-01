package dashboard

import (
	"errors"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// mergeTestWeek is the closed week whose window resets at resetsAt, at pct.
func mergeTestWeek(resetsAt int64, pct float64) ClaudePlanWeek {
	return ClaudePlanWeek{StartAt: resetsAt - claudePlanWeekSecs, ResetsAt: resetsAt, FinalPct: pct}
}

// TestMergeClaudeWeeks is the closeout merge the weekly history takes: a window
// the history lacks is added, a larger closed figure raises the history's row,
// and a smaller or equal one leaves it and is not counted. The result is oldest
// first with one row per window, and neither input is written.
func TestMergeClaudeWeeks(t *testing.T) {
	t.Parallel()

	const (
		first  = int64(1_800_000_000)
		second = first + claudePlanWeekSecs
		third  = second + claudePlanWeekSecs
	)

	tests := []struct {
		name        string
		history     []ClaudePlanWeek
		closed      []ClaudePlanWeek
		wantRows    []ClaudePlanWeek
		wantChanged int
	}{
		{
			name:        "a window the history lacks is added and counted",
			history:     []ClaudePlanWeek{mergeTestWeek(first, 10)},
			closed:      []ClaudePlanWeek{mergeTestWeek(second, 30)},
			wantRows:    []ClaudePlanWeek{mergeTestWeek(first, 10), mergeTestWeek(second, 30)},
			wantChanged: 1,
		},
		{
			name:        "a larger closed figure raises the history row and is counted",
			history:     []ClaudePlanWeek{mergeTestWeek(first, 10)},
			closed:      []ClaudePlanWeek{mergeTestWeek(first, 40)},
			wantRows:    []ClaudePlanWeek{mergeTestWeek(first, 40)},
			wantChanged: 1,
		},
		{
			name:        "a smaller closed figure leaves the history row and is not counted",
			history:     []ClaudePlanWeek{mergeTestWeek(first, 40)},
			closed:      []ClaudePlanWeek{mergeTestWeek(first, 20)},
			wantRows:    []ClaudePlanWeek{mergeTestWeek(first, 40)},
			wantChanged: 0,
		},
		{
			name:        "an equal closed figure leaves the history row and is not counted",
			history:     []ClaudePlanWeek{mergeTestWeek(first, 40)},
			closed:      []ClaudePlanWeek{mergeTestWeek(first, 40)},
			wantRows:    []ClaudePlanWeek{mergeTestWeek(first, 40)},
			wantChanged: 0,
		},
		{
			name:        "the result is oldest first",
			history:     []ClaudePlanWeek{mergeTestWeek(third, 5)},
			closed:      []ClaudePlanWeek{mergeTestWeek(second, 2), mergeTestWeek(first, 1)},
			wantRows:    []ClaudePlanWeek{mergeTestWeek(first, 1), mergeTestWeek(second, 2), mergeTestWeek(third, 5)},
			wantChanged: 2,
		},
		{
			name:        "a closed window inside the slack of a history row is the same row",
			history:     []ClaudePlanWeek{mergeTestWeek(first, 10)},
			closed:      []ClaudePlanWeek{mergeTestWeek(first+30, 40)},
			wantRows:    []ClaudePlanWeek{mergeTestWeek(first, 40)},
			wantChanged: 1,
		},
		{
			name:        "a window added and then raised in one call is one row counted once",
			history:     []ClaudePlanWeek{mergeTestWeek(first, 10)},
			closed:      []ClaudePlanWeek{mergeTestWeek(second, 20), mergeTestWeek(second, 50)},
			wantRows:    []ClaudePlanWeek{mergeTestWeek(first, 10), mergeTestWeek(second, 50)},
			wantChanged: 1,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, changed := mergeClaudeWeeks(tc.history, tc.closed)
			if !slices.Equal(got, tc.wantRows) {
				t.Errorf("merged rows = %+v, want %+v", got, tc.wantRows)
			}
			if changed != tc.wantChanged {
				t.Errorf("changed = %d, want %d", changed, tc.wantChanged)
			}
		})
	}

	t.Run("the inputs are not modified", func(t *testing.T) {
		t.Parallel()
		history := []ClaudePlanWeek{mergeTestWeek(first, 10)}
		closed := []ClaudePlanWeek{mergeTestWeek(first, 40), mergeTestWeek(second, 30)}
		wantHistory := slices.Clone(history)
		wantClosed := slices.Clone(closed)

		mergeClaudeWeeks(history, closed)

		if !slices.Equal(history, wantHistory) {
			t.Errorf("history changed to %+v, want %+v", history, wantHistory)
		}
		if !slices.Equal(closed, wantClosed) {
			t.Errorf("closed changed to %+v, want %+v", closed, wantClosed)
		}
	})
}

// saveTestSample is the reading taken at instant at, whose seven-day window
// resets at resetsAt and stands at pct.
func saveTestSample(at, resetsAt int64, pct float64) ClaudePlanSample {
	return ClaudePlanSample{T: at, SevenDay: pct, SevenDayResetsAt: resetsAt}
}

// saveTestState describes what sits at path without following a symlink: nothing,
// a directory, a symlink's target, or a file's bytes.
func saveTestState(t *testing.T, path string) string {
	t.Helper()
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "nothing"
	}
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		target, err := os.Readlink(path)
		if err != nil {
			t.Fatalf("readlink %s: %v", path, err)
		}
		return "symlink to " + target
	}
	if info.IsDir() {
		return "directory"
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	return "file " + string(data)
}

// TestSaveClaudeWeeks is the closeout save a writer outside the dashboard makes:
// the closed windows of a sample series are merged into the weekly history at
// path. An open window is not recorded, an unchanged set writes nothing, and a
// refusal leaves what sits at path as it was.
func TestSaveClaudeWeeks(t *testing.T) {
	t.Parallel()

	const (
		first  = int64(1_800_000_000)
		second = first + claudePlanWeekSecs
		third  = second + claudePlanWeekSecs
	)

	tests := []struct {
		name        string
		history     []ClaudePlanWeek
		samples     []ClaudePlanSample
		now         int64
		wantRows    []ClaudePlanWeek
		wantChanged int
	}{
		{
			name: "a closed window is saved and an open one is not",
			samples: []ClaudePlanSample{
				saveTestSample(first-1000, first, 30),
				saveTestSample(first-10, first, 44),
				saveTestSample(first+90, second, 10),
			},
			now:         first + 100,
			wantRows:    []ClaudePlanWeek{mergeTestWeek(first, 44)},
			wantChanged: 1,
		},
		{
			name:        "a window the history lacks is added and counted",
			samples:     []ClaudePlanSample{saveTestSample(first-10, first, 44)},
			now:         first + 100,
			wantRows:    []ClaudePlanWeek{mergeTestWeek(first, 44)},
			wantChanged: 1,
		},
		{
			name:        "a larger closed figure raises the recorded row",
			history:     []ClaudePlanWeek{mergeTestWeek(first, 10)},
			samples:     []ClaudePlanSample{saveTestSample(first-10, first, 44)},
			now:         first + 100,
			wantRows:    []ClaudePlanWeek{mergeTestWeek(first, 44)},
			wantChanged: 1,
		},
		{
			name:        "a smaller closed figure leaves the recorded row and writes nothing",
			history:     []ClaudePlanWeek{mergeTestWeek(first, 50)},
			samples:     []ClaudePlanSample{saveTestSample(first-10, first, 44)},
			now:         first + 100,
			wantRows:    []ClaudePlanWeek{mergeTestWeek(first, 50)},
			wantChanged: 0,
		},
		{
			name:        "an equal closed figure leaves the recorded row and writes nothing",
			history:     []ClaudePlanWeek{mergeTestWeek(first, 44)},
			samples:     []ClaudePlanSample{saveTestSample(first-10, first, 44)},
			now:         first + 100,
			wantRows:    []ClaudePlanWeek{mergeTestWeek(first, 44)},
			wantChanged: 0,
		},
		{
			name:    "a window no reading names is not made up",
			history: []ClaudePlanWeek{mergeTestWeek(first, 44)},
			samples: []ClaudePlanSample{
				saveTestSample(first-1000, first, 30),
				saveTestSample(first-10, first, 44),
				saveTestSample(third-10, third, 20),
			},
			now:         third + 100,
			wantRows:    []ClaudePlanWeek{mergeTestWeek(first, 44), mergeTestWeek(third, 20)},
			wantChanged: 1,
		},
		{
			name:    "the saved rows are oldest first beside the rows already held",
			history: []ClaudePlanWeek{mergeTestWeek(third, 5)},
			samples: []ClaudePlanSample{
				saveTestSample(first-10, first, 1),
				saveTestSample(second-10, second, 2),
			},
			now:         second + 100,
			wantRows:    []ClaudePlanWeek{mergeTestWeek(first, 1), mergeTestWeek(second, 2), mergeTestWeek(third, 5)},
			wantChanged: 2,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "weeks.jsonl")
			if err := appendClaudePlanWeeks(path, tc.history); err != nil {
				t.Fatal(err)
			}
			before, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}

			got, err := SaveClaudeWeeks(path, tc.samples, time.Unix(tc.now, 0))
			if err != nil {
				t.Fatalf("SaveClaudeWeeks: %v", err)
			}
			if got != tc.wantChanged {
				t.Errorf("changed = %d, want %d", got, tc.wantChanged)
			}
			if rows := planHistoryRows(t, path); !slices.Equal(rows, tc.wantRows) {
				t.Errorf("the history holds %+v, want %+v", rows, tc.wantRows)
			}
			after, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantChanged == 0 && !os.SameFile(before, after) {
				t.Errorf("an unchanged set rewrote the history at %s", path)
			}
		})
	}

	t.Run("an open window alone writes no file and makes no directory", func(t *testing.T) {
		t.Parallel()
		dir := filepath.Join(t.TempDir(), "sub")
		path := filepath.Join(dir, "weeks.jsonl")

		got, err := SaveClaudeWeeks(path, []ClaudePlanSample{saveTestSample(first+90, second, 10)}, time.Unix(first+100, 0))
		if err != nil {
			t.Fatalf("SaveClaudeWeeks: %v", err)
		}
		if got != 0 {
			t.Errorf("changed = %d, want 0", got)
		}
		if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("a directory was made for no closed week: stat err = %v", err)
		}
	})

	refusals := []struct {
		name string
		// setup makes the state a refusal meets and returns the path to save to
		// and the path whose state must not change.
		setup   func(t *testing.T, dir string) (path, watch string)
		samples []ClaudePlanSample
	}{
		{
			name: "an unreadable history (a directory in its place)",
			setup: func(t *testing.T, dir string) (string, string) {
				path := filepath.Join(dir, "weeks.jsonl")
				if err := os.Mkdir(path, 0o755); err != nil {
					t.Fatal(err)
				}
				return path, path
			},
			samples: []ClaudePlanSample{saveTestSample(first-10, first, 44)},
		},
		{
			name: "a non-finite figure (NaN)",
			setup: func(t *testing.T, dir string) (string, string) {
				path := filepath.Join(dir, "weeks.jsonl")
				if err := appendClaudePlanWeeks(path, []ClaudePlanWeek{mergeTestWeek(third, 5)}); err != nil {
					t.Fatal(err)
				}
				return path, path
			},
			samples: []ClaudePlanSample{saveTestSample(first-10, first, math.NaN())},
		},
		{
			name: "a non-finite figure (+Inf)",
			setup: func(t *testing.T, dir string) (string, string) {
				path := filepath.Join(dir, "weeks.jsonl")
				if err := appendClaudePlanWeeks(path, []ClaudePlanWeek{mergeTestWeek(third, 5)}); err != nil {
					t.Fatal(err)
				}
				return path, path
			},
			samples: []ClaudePlanSample{saveTestSample(first-10, first, math.Inf(1))},
		},
		{
			// A regular file in that place is not used: opening a path under it fails
			// with ENOTDIR in the history read, before MkdirAll runs. A dangling
			// symlink passes the read as not-exist, so MkdirAll is the call that fails.
			name: "a directory that cannot be made (a dangling symlink in its place)",
			setup: func(t *testing.T, dir string) (string, string) {
				link := filepath.Join(dir, "gone")
				if err := os.Symlink(filepath.Join(dir, "missing"), link); err != nil {
					t.Fatal(err)
				}
				return filepath.Join(link, "weeks.jsonl"), link
			},
			samples: []ClaudePlanSample{saveTestSample(first-10, first, 44)},
		},
		{
			name: "a failed write (a base name of 250 characters)",
			setup: func(t *testing.T, dir string) (string, string) {
				path := filepath.Join(dir, strings.Repeat("w", 250))
				if err := appendClaudePlanWeeks(path, []ClaudePlanWeek{mergeTestWeek(third, 5)}); err != nil {
					t.Fatal(err)
				}
				return path, path
			},
			samples: []ClaudePlanSample{saveTestSample(first-10, first, 44)},
		},
	}
	for _, tc := range refusals {
		t.Run("refused: "+tc.name, func(t *testing.T) {
			t.Parallel()
			path, watch := tc.setup(t, t.TempDir())
			before := saveTestState(t, watch)

			got, err := SaveClaudeWeeks(path, tc.samples, time.Unix(first+100, 0))
			if err == nil {
				t.Fatalf("SaveClaudeWeeks = %d and no error, want a refusal", got)
			}
			if got != 0 {
				t.Errorf("changed = %d on a refusal, want 0", got)
			}
			if after := saveTestState(t, watch); after != before {
				t.Errorf("the refusal changed %s: was %q, now %q", watch, before, after)
			}
		})
	}
}
