package cmd

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/dashboard"
)

// TestDashboardKeptEvents reads the alerts the town's dashboard events file
// holds, and none for a file that is not there: the hub opens with the feed the
// daemon kept instead of watching it arrive as news (gt-mw3olm).
func TestDashboardKeptEvents(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	alerts := []dashboard.Alert{
		{ID: "a1", At: at, Level: dashboard.LevelWarn, Key: "k1", Title: "first", Text: "one"},
		{ID: "a2", At: at.Add(time.Minute), Level: dashboard.LevelCrit, Key: "k2", Title: "second", Text: "two"},
	}

	t.Run("reads the alerts of the town events file", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		path := filepath.Join(town, ".runtime", "dashboard-events.jsonl")
		if err := dashboard.AppendEvents(path, alerts); err != nil {
			t.Fatalf("writing the events file: %v", err)
		}

		got, err := dashboardKeptEvents(town)()
		if err != nil {
			t.Fatalf("reading the kept events: %v", err)
		}
		if len(got) != len(alerts) {
			t.Fatalf("kept events read %d alerts, want %d", len(got), len(alerts))
		}
		for i := range alerts {
			if got[i].ID != alerts[i].ID {
				t.Errorf("kept alert %d is %q, want %q", i, got[i].ID, alerts[i].ID)
			}
		}
	})

	t.Run("a missing events file has no alerts and no error", func(t *testing.T) {
		t.Parallel()
		got, err := dashboardKeptEvents(t.TempDir())()
		if err != nil {
			t.Fatalf("reading a missing events file: %v", err)
		}
		if len(got) != 0 {
			t.Errorf("a missing events file read %d alerts, want none", len(got))
		}
	})
}
