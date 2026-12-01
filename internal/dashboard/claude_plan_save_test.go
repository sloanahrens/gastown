package dashboard

import (
	"slices"
	"testing"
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
