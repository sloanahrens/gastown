package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/steveyegge/gastown/internal/jev"
)

// newJevHealthTown writes a fixture town with two ledger calls in the half hour
// before now, from two callers.
func newJevHealthTown(t *testing.T, now time.Time) string {
	t.Helper()
	town := t.TempDir()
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
}

// TestJevCopyAgeReportsUnreadableInputAndNeverReturnsAnError covers the one
// helper gt jev spend calls: a file that cannot be read is the note's warning,
// never an error the caller must handle.
func TestJevCopyAgeReportsUnreadableInputAndNeverReturnsAnError(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)

	t.Run("an unreadable ledger is the warning, not a quiet copy", func(t *testing.T) {
		t.Parallel()
		town := newJevHealthTown(t, now)
		ledger := jev.UsageLedgerPath(town)
		require.NoError(t, os.Remove(ledger))
		// A symlink to itself: the stat fails with ELOOP, not with "not there".
		require.NoError(t, os.Symlink(filepath.Base(ledger), ledger))

		note := jevCopyAge(town, now, os.Stat, "")
		assert.Contains(t, note.Warning, filepath.Base(ledger))
		assert.Nil(t, note.Doc)
		assert.True(t, note.Stale)
	})

	t.Run("a ledger path that is a directory is the warning", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		require.NoError(t, os.MkdirAll(jev.UsageLedgerPath(town), 0o700))

		note := jevCopyAge(town, now, os.Stat, "")
		assert.Contains(t, note.Warning, "not a regular file")
		assert.Nil(t, note.Doc)
		assert.True(t, note.Stale)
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
		town := newJevHealthTown(t, now)
		ledger := jev.UsageLedgerPath(town)
		failing := func(name string) (fs.FileInfo, error) {
			if name == ledger {
				return nil, errors.New("the stat was refused")
			}
			return os.Stat(name)
		}
		note := jevCopyAge(town, now, failing, "")
		assert.Contains(t, note.Line, "log copy: WARNING: cannot be read: reading "+ledger+": the stat was refused")
		assert.Nil(t, note.Doc)
		assert.True(t, note.Stale)
		assert.Contains(t, note.Warning, "the stat was refused")
	})
}
