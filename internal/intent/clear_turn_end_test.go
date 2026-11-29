package intent

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestClearTurnEndFails drives ClearTurnEnd's two error returns: an unreadable
// record and a lock that cannot be taken.
func TestClearTurnEndFails(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 29, 13, 5, 0, 0, time.UTC)
	t.Run("unreadable_record", func(t *testing.T) {
		town := t.TempDir()
		seed(t, town, func(*Record) {})
		must(t, os.WriteFile(polecat.Path(town), []byte("{not json"), 0o644))
		if err := ClearTurnEnd(town, polecat, "ESCALATED", "patrol scan", now); err == nil {
			t.Fatal("ClearTurnEnd on an unreadable record = nil, want an error")
		}
		if after, err := os.ReadFile(polecat.Path(town)); err != nil || string(after) != "{not json" {
			t.Fatalf("unreadable record rewritten: %s (read error %v)", after, err)
		}
	})
	t.Run("untakeable_lock", func(t *testing.T) {
		town := t.TempDir()
		lockPath := polecat.lockPath(town)
		must(t, os.MkdirAll(filepath.Dir(lockPath), 0o755))
		must(t, os.Symlink(lockPath, lockPath)) // fails the open for every uid, Linux and macOS
		if err := ClearTurnEnd(town, polecat, "ESCALATED", "patrol scan", now); err == nil {
			t.Fatal("ClearTurnEnd without the record lock = nil, want an error")
		}
	})
}
