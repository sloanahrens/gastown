package cmd

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

// claudePlanSeriesLine is one status line sample, the way the status line
// appends it, with the weekly percentage sevenDay and the weekly reset sevenResets.
func claudePlanSeriesLine(at time.Time, sevenDay int, sevenResets time.Time) string {
	return fmt.Sprintf(`{"t":%d,"five_hour":8,"five_hour_resets_at":%d,"seven_day":%d,"seven_day_resets_at":%d}`,
		at.Unix(), at.Add(time.Hour).Unix(), sevenDay, sevenResets.Unix())
}

// TestDashboardClaudePlanWeeksPath: the weekly closeout history is read from
// the town's runtime directory, whichever series file answers.
func TestDashboardClaudePlanWeeksPath(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	want := filepath.Join(root, ".runtime", "claude-plan", "weeks.jsonl")
	if got := dashboardClaudePlanWeeksPath(root); got != want {
		t.Errorf("the closeout history is %q, want %q", got, want)
	}
}
