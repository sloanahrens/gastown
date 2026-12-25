package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/steveyegge/gastown/internal/daemon"
	"github.com/steveyegge/gastown/internal/jev"
	"github.com/steveyegge/gastown/internal/jev/scorecard"
)

// newJevHealthTown writes a fixture town whose only battery is progress,
// enabled, with an answered log line written logAge ago and a day of ledger
// calls from two callers.
func newJevHealthTown(t *testing.T, now time.Time, logAge time.Duration) string {
	t.Helper()
	town := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(town, "mayor"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(town, "mayor", "town.json"), []byte("{}\n"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(town, "settings"), 0o755))
	cfg := `{"daemon":{"patrols":{"jev_progress":{"enabled":true}}}}`
	require.NoError(t, os.WriteFile(filepath.Join(town, "settings", "config.json"), []byte(cfg), 0o644))

	jevDir := filepath.Join(town, ".runtime", "jev")
	require.NoError(t, os.MkdirAll(jevDir, 0o700))
	line := fmt.Sprintf(`{"ts":%q,"answers":{"q":"a"}}`, now.Add(-logAge).UTC().Format(time.RFC3339))
	logPath := filepath.Join(jevDir, "progress.jsonl")
	require.NoError(t, os.WriteFile(logPath, []byte(line+"\n"), 0o600))
	jevSetModTime(t, logPath, now.Add(-logAge))

	writeJevSpendLedger(t, town,
		jevSpendLine(now.Add(-30*time.Minute), "jev-progress", 100, 50),
		jevSpendLine(now.Add(-20*time.Minute), "jev-thrash", 100, 50),
	)
	return town
}

// jevHealthFailingWriter refuses every write, for the report's write failures.
type jevHealthFailingWriter struct{}

func (jevHealthFailingWriter) Write([]byte) (int, error) { return 0, errors.New("the writer refused") }

// townFinder resolves the fixture town the test names.
func townFinder(town string) func() (string, error) {
	return func() (string, error) { return town, nil }
}

// jevHealthDir is the town's Jev runtime directory, created.
func jevHealthDir(t *testing.T, town string) string {
	t.Helper()
	dir := filepath.Join(town, ".runtime", "jev")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	return dir
}

// jevSetModTime stamps a fixture file with the time the test judges it at, so
// no verdict rests on when the test happened to write it.
func jevSetModTime(t *testing.T, path string, at time.Time) {
	t.Helper()
	require.NoError(t, os.Chtimes(path, at, at))
}

// TestJevLogCopyWarnsWhenNothingHasBeenWritten covers the empty copy: no log
// file and no ledger is not a fresh copy, so the line warns and --json says so.
func TestJevLogCopyWarnsWhenNothingHasBeenWritten(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)

	var out bytes.Buffer
	require.NoError(t, jevSpendWithFlags(&out, town, 24, 1e9, false, now))
	assert.Contains(t, out.String(), "log copy: WARNING: no file of the copy has been written")

	var doc jevSpendDoc
	var buf bytes.Buffer
	require.NoError(t, jevSpendWithFlags(&buf, town, 24, 1e9, true, now))
	require.NoError(t, json.Unmarshal(buf.Bytes(), &doc))
	assert.Nil(t, doc.CopyNewestWrite)
	assert.True(t, doc.CopyStale)
}

// TestJevJSONCarriesCopyFieldsAndKeepsTheOldOnes reads each command's --json
// document for the two copy fields beside the fields it already printed.
func TestJevJSONCarriesCopyFieldsAndKeepsTheOldOnes(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)

	decode := func(t *testing.T, data []byte) map[string]json.RawMessage {
		t.Helper()
		var raw map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(data, &raw))
		_, hasCopy := raw["copy_newest_write"]
		assert.True(t, hasCopy, "the document names the copy it read")
		_, hasStale := raw["copy_stale"]
		assert.True(t, hasStale, "the document carries the copy's verdict")
		return raw
	}

	t.Run("spend", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		writeJevSpendLedger(t, town, jevSpendLine(now.Add(-time.Hour), "attention", 10, 5))
		ledger := jev.UsageLedgerPath(town)
		jevSetModTime(t, ledger, now.Add(-10*time.Minute))

		var out bytes.Buffer
		require.NoError(t, jevSpendWithFlags(&out, town, 24, 1e9, true, now))
		raw := decode(t, out.Bytes())
		for _, key := range []string{"calls", "usd", "by_caller", "periods"} {
			assert.Contains(t, raw, key, "the old field %q stays", key)
		}

		var doc jevSpendDoc
		require.NoError(t, json.Unmarshal(out.Bytes(), &doc))
		require.NotNil(t, doc.CopyNewestWrite)
		assert.Equal(t, ledger, doc.CopyNewestWrite.Path)
		assert.False(t, doc.CopyStale)
		assert.Empty(t, doc.CopyWarning, "a copy that was read carries no warning")
	})

	t.Run("scorecard", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		writeScorecardFixture(t, town)

		var out bytes.Buffer
		require.NoError(t, jevScorecardWithFlags(context.Background(), &out, town, scorecard.FixtureBattery, "", true, false, now))
		raw := decode(t, out.Bytes())
		assert.Contains(t, raw, "battery")

		var doc jevScorecardDoc
		require.NoError(t, json.Unmarshal(out.Bytes(), &doc))
		assert.Equal(t, scorecard.FixtureBattery, doc.Battery)
		require.NotNil(t, doc.CopyNewestWrite)
		assert.Equal(t, scorecard.FixtureLogPath(town), doc.CopyNewestWrite.Path, "the copy is the log the report read")
		assert.False(t, doc.CopyStale)
	})
}

// TestJevCopyAgeReportsUnreadableInputAndNeverReturnsAnError covers the one
// helper all three commands call: a patrol config or a file that cannot be
// read is the note's warning, never an error the caller must handle.
func TestJevCopyAgeReportsUnreadableInputAndNeverReturnsAnError(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)

	t.Run("a patrol config that does not parse is the warning", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Dir(daemon.PatrolConfigFile(town)), 0o755))
		require.NoError(t, os.WriteFile(daemon.PatrolConfigFile(town), []byte("{"), 0o644))

		note := jevCopyAge(town, now, os.Stat, "")
		assert.Contains(t, note.Warning, "reading the patrol config")
		assert.Contains(t, note.Line, "log copy: WARNING: cannot be read: reading the patrol config")
		assert.Nil(t, note.Doc)
		assert.True(t, note.Stale)
	})

	t.Run("a file that cannot be read is the warning, and the other files still count", func(t *testing.T) {
		t.Parallel()
		town := newJevHealthTown(t, now, 5*time.Minute)
		logPath := filepath.Join(jevHealthDir(t, town), "progress.jsonl")
		require.NoError(t, os.Remove(logPath))
		// A symlink to itself: the stat fails with ELOOP, not with "not there".
		require.NoError(t, os.Symlink("progress.jsonl", logPath))

		note := jevCopyAge(town, now, os.Stat, "")
		assert.Contains(t, note.Warning, "progress.jsonl")
		assert.Nil(t, note.Doc)
		assert.True(t, note.Stale)
	})

	t.Run("an unreadable ledger is the warning, not a quiet copy", func(t *testing.T) {
		t.Parallel()
		town := newJevHealthTown(t, now, 5*time.Minute)
		ledger := jev.UsageLedgerPath(town)
		require.NoError(t, os.Remove(ledger))
		// A symlink to itself: the stat fails with ELOOP, not with "not there".
		require.NoError(t, os.Symlink(filepath.Base(ledger), ledger))

		note := jevCopyAge(town, now, os.Stat, "")
		assert.Contains(t, note.Warning, filepath.Base(ledger))
		assert.Nil(t, note.Doc)
		assert.True(t, note.Stale)
	})

	t.Run("a scorecard names only the one log it read", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		writeScorecardFixture(t, town)
		logPath := scorecard.FixtureLogPath(town)
		note := jevCopyAge(town, now, os.Stat, logPath)
		require.NotNil(t, note.Doc)
		assert.Equal(t, logPath, note.Doc.Path)
	})

	t.Run("a disabled battery's log is left out of the copy", func(t *testing.T) {
		t.Parallel()
		town := newJevHealthTown(t, now, 5*time.Minute)
		// Turn progress off, so its log is not the daemon's live copy.
		off := `{"daemon":{"patrols":{"jev_progress":{"enabled":false}}}}`
		require.NoError(t, os.WriteFile(filepath.Join(town, "settings", "config.json"), []byte(off), 0o644))
		ledger := jev.UsageLedgerPath(town)
		jevSetModTime(t, ledger, now.Add(-10*time.Minute))
		// The disabled battery's log is newer than the ledger, so it would be the
		// copy's newest write if it were counted.
		jevSetModTime(t, filepath.Join(jevHealthDir(t, town), "progress.jsonl"), now.Add(-time.Minute))

		note := jevCopyAge(town, now, os.Stat, "")
		require.NotNil(t, note.Doc)
		assert.Equal(t, ledger, note.Doc.Path, "the ledger is the copy's newest write")
	})

	t.Run("the newer of two files is the newest write", func(t *testing.T) {
		t.Parallel()
		town := newJevHealthTown(t, now, 5*time.Minute)
		jevSetModTime(t, filepath.Join(jevHealthDir(t, town), "progress.jsonl"), now.Add(-3*time.Minute))
		ledger := jev.UsageLedgerPath(town)
		jevSetModTime(t, ledger, now.Add(-2*time.Minute))
		note := jevCopyAge(town, now, os.Stat, "")
		assert.Equal(t, "log copy: newest write 2026-10-30 11:58Z (2m ago) at "+ledger, note.Line)
		require.NotNil(t, note.Doc)
		assert.Equal(t, ledger, note.Doc.Path)
		assert.True(t, note.Doc.At.Equal(now.Add(-2*time.Minute)))
	})

	t.Run("a quiet copy's line ends after the age", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		writeJevSpendLedger(t, town, jevSpendLine(now.Add(-3*time.Hour), "jev-stale", 10, 5))
		ledger := jev.UsageLedgerPath(town)
		jevSetModTime(t, ledger, now.Add(-2*time.Hour))
		note := jevCopyAge(town, now, os.Stat, "")
		assert.Equal(t, "log copy: newest write 2026-10-30 10:00Z (2h ago) at "+ledger, note.Line)
	})

	t.Run("a stat that fails is the warning, never an error", func(t *testing.T) {
		t.Parallel()
		town := newJevHealthTown(t, now, 5*time.Minute)
		logPath := filepath.Join(jevHealthDir(t, town), "progress.jsonl")
		failing := func(name string) (fs.FileInfo, error) {
			if name == logPath {
				return nil, errors.New("the stat was refused")
			}
			return os.Stat(name)
		}
		note := jevCopyAge(town, now, failing, "")
		assert.Contains(t, note.Line, "log copy: WARNING: cannot be read: reading "+logPath+": the stat was refused")
		assert.Nil(t, note.Doc)
		assert.True(t, note.Stale)
		assert.Contains(t, note.Warning, "the stat was refused")
	})
}
