package daemon

import (
	"bytes"
	"context"
	"log"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/dashboard"
	"github.com/steveyegge/gastown/internal/landworker"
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

// TestKeepEventsFromTheAttentionTick: the transitions an attention tick makes
// durable also reach the town's dashboard events file, so the EVENTS feed holds
// them across restarts (gt-n3lyiq).
func TestKeepEventsFromTheAttentionTick(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	const redKey = "red-main:gastown:internal/cmd"
	redMain := func(context.Context, string) ([]*beads.Issue, error) {
		return []*beads.Issue{{ID: "gt-red", Status: "open", Title: landworker.RedMainTitle(attentionRig, "internal/cmd")}}, nil
	}

	t.Run("a new waking item leaves its alert in the events file", func(t *testing.T) {
		t.Parallel()
		f := newAttentionFixture(t, now)
		f.src.redMain = redMain
		f.tickFrom(t, attention.State{}, now)
		got := keptEventsAt(t, f.d.config.TownRoot)
		if len(got) != 1 || got[0].Key != redKey {
			t.Fatalf("events file = %+v, want the one red-main alert", got)
		}
	})

	t.Run("a failed attention append keeps no alert", func(t *testing.T) {
		t.Parallel()
		f := newAttentionFixture(t, now)
		f.src.redMain = redMain
		// events.jsonl is a directory: the append cannot open it.
		if err := os.MkdirAll(attention.EventsPath(f.d.config.TownRoot), 0o755); err != nil {
			t.Fatal(err)
		}
		f.tickFrom(t, attention.State{}, now)
		path := keptEventsPath(f.d.config.TownRoot)
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("a failed append left %s behind: stat returned %v", path, err)
		}
	})

	t.Run("a tick with no transition writes no file", func(t *testing.T) {
		t.Parallel()
		f := newAttentionFixture(t, now)
		f.tickFrom(t, attention.State{}, now)
		path := keptEventsPath(f.d.config.TownRoot)
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("a tick with no transition left %s behind: stat returned %v", path, err)
		}
	})
}

// keptEventsAt reads the dashboard events file under a town root.
func keptEventsAt(t *testing.T, town string) []dashboard.Alert {
	t.Helper()
	got, err := dashboard.ReadEvents(keptEventsPath(town))
	if err != nil {
		t.Fatalf("read events: %v", err)
	}
	return got
}
