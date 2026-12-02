package daemon

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/dashboard"
	"github.com/steveyegge/gastown/internal/testutil"
)

func TestKeepEvents(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	alerts := []dashboard.Alert{
		{ID: "a1", At: at, Level: dashboard.LevelWarn, Key: "k1", Title: "first", Text: "one"},
		{ID: "a2", At: at.Add(time.Minute), Level: dashboard.LevelCrit, Key: "k2", Title: "second", Text: "two"},
	}

	t.Run("appends alerts to the town events file", func(t *testing.T) {
		t.Parallel()
		town := testutil.PrivateTempDir(t)
		d := &Daemon{config: &Config{TownRoot: town}, logger: discardLogger}

		d.keepEvents(alerts)

		path := filepath.Join(town, ".runtime", "dashboard-events.jsonl")
		got, err := dashboard.ReadEvents(path)
		if err != nil {
			t.Fatalf("read events: %v", err)
		}
		if len(got) != len(alerts) {
			t.Fatalf("events file holds %d alerts, want %d", len(got), len(alerts))
		}
		for i := range alerts {
			if got[i].ID != alerts[i].ID {
				t.Fatalf("alert %d is %q, want %q", i, got[i].ID, alerts[i].ID)
			}
		}
	})

	t.Run("no alerts writes no file", func(t *testing.T) {
		t.Parallel()
		town := testutil.PrivateTempDir(t)
		d := &Daemon{config: &Config{TownRoot: town}, logger: discardLogger}

		d.keepEvents(nil)

		path := filepath.Join(town, ".runtime", "dashboard-events.jsonl")
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("no alerts left %s behind: stat returned %v", path, err)
		}
	})

	t.Run("a failed append is logged", func(t *testing.T) {
		t.Parallel()
		town := testutil.PrivateTempDir(t)
		// A regular file where .runtime belongs makes the append's directory.
		if err := os.WriteFile(filepath.Join(town, ".runtime"), []byte("x"), 0o644); err != nil {
			t.Fatalf("plant a file at .runtime: %v", err)
		}
		var buf bytes.Buffer
		d := &Daemon{config: &Config{TownRoot: town}, logger: log.New(&buf, "", 0)}

		d.keepEvents(alerts)

		if !bytes.Contains(buf.Bytes(), []byte("dashboard-events.jsonl")) {
			t.Fatalf("failed append not logged with the events file: %q", buf.String())
		}
	})
}
