package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/stretchr/testify/require"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/update"
)

// TestRollHoldNotice: no item under two hours or with no hold; the sitting item at two hours or when garbled (gt-l40n9t).
func TestRollHoldNotice(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	collect := func(t *testing.T, root string) []attention.Item {
		items, err := (&attentionSources{d: &Daemon{config: &Config{TownRoot: root}, clock: clockwork.NewFakeClockAt(now)}}).collectUpdateRollHeld(context.Background())
		require.NoError(t, err)
		return items
	}

	t.Run("none under two hours", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		require.NoError(t, update.WriteRollHold(root, update.RollHold{Owner: "operator", Reason: "deployer sitting", Since: now.Add(-2*time.Hour + time.Second)}))
		require.Empty(t, collect(t, root))
	})
	t.Run("item at two hours", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		require.NoError(t, update.WriteRollHold(root, update.RollHold{Owner: "operator", Reason: "deployer sitting", Since: now.Add(-2 * time.Hour)}))
		items := collect(t, root)
		require.Len(t, items, 1)
		want := attention.Item{Key: "update-roll-held:sitting", Kind: attention.KindUpdateRollHeld, Severity: attention.SeverityMedium,
			Summary: "a person's roll hold has sat for 2h0m0s: owner operator, reason deployer sitting"}
		require.Equal(t, want, items[0])
	})
	t.Run("garbled record", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		require.NoError(t, os.MkdirAll(update.Dir(root), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(update.Dir(root), "roll-hold.json"), []byte("{not json"), 0o600))
		items := collect(t, root)
		require.Len(t, items, 1)
		require.Equal(t, "update-roll-held:sitting", items[0].Key)
		require.Contains(t, items[0].Summary, "parse roll hold")
	})
	t.Run("no hold", func(t *testing.T) {
		t.Parallel()
		require.Empty(t, collect(t, t.TempDir()))
	})
}

// TestSweepHoldCollect: the sitting item while a sweep hold is set or its record is garbled, and nothing for none or an expired hold (gt-pp9070).
func TestSweepHoldCollect(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	// collect runs the collector on a town root whose sweep-hold.json is record; nil leaves no file.
	collect := func(t *testing.T, record []byte) []attention.Item {
		root := t.TempDir()
		if record != nil {
			require.NoError(t, os.MkdirAll(update.Dir(root), 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(update.Dir(root), "sweep-hold.json"), record, 0o600))
		}
		items, err := (&attentionSources{d: &Daemon{config: &Config{TownRoot: root}, clock: clockwork.NewFakeClockAt(now)}}).collectSweepHeld(context.Background())
		require.NoError(t, err)
		return items
	}
	// hold is a sweep hold record ending at until, with fixed times so no real clock is read.
	hold := func(t *testing.T, until time.Time) []byte {
		data, err := json.Marshal(update.SweepHold{Owner: "operator", Reason: "deployer sitting", Since: now.Add(-time.Hour), Until: until})
		require.NoError(t, err)
		return data
	}

	t.Run("an active hold", func(t *testing.T) {
		t.Parallel()
		items := collect(t, hold(t, now.Add(time.Hour)))
		require.Len(t, items, 1)
		require.Equal(t, attention.Item{Key: "sweep-held:sitting", Kind: attention.KindSweepHeld, Severity: attention.SeverityMedium,
			Summary: "a person's sweep hold is set until 2026-12-25T13:00:00Z: owner operator, reason deployer sitting"}, items[0])
	})
	t.Run("a garbled record", func(t *testing.T) {
		t.Parallel()
		items := collect(t, []byte("{not json"))
		require.Len(t, items, 1)
		require.Equal(t, "sweep-held:sitting", items[0].Key)
		require.Contains(t, items[0].Summary, "parse sweep hold")
	})
	t.Run("an expired hold", func(t *testing.T) {
		t.Parallel()
		require.Empty(t, collect(t, hold(t, now)))
	})
	t.Run("no hold", func(t *testing.T) {
		t.Parallel()
		require.Empty(t, collect(t, nil))
	})
}
