package dashboard

import (
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// spendWatchNow is the instant every watch-file fixture is written at.
var spendWatchNow = time.Date(2026, 11, 1, 17, 4, 5, 0, time.UTC)

// spendSampleStamp is the last_sample the spend report fixture names, in the
// ledger's own minute-stamped local form.
const spendSampleStamp = "2026-11-01T16:04"

// spendReport is the spend tool's report with a balance, its two paces and the
// newest sample it read.
func spendReport(t *testing.T, balance, perHour1h, perHour24h float64) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"balance":                 balance,
		"pace_1h":                 map[string]any{"per_hour": perHour1h},
		"pace_24h":                map[string]any{"per_hour": perHour24h},
		"cash":                    60.0,
		"credit":                  14.55,
		"per_day":                 map[string]any{},
		"runway_days_at_24h_pace": 20.0,
		"last_sample":             spendSampleStamp,
	})
	require.NoError(t, err)
	return raw
}

// spendWatchDoc reads the watch file back the way the snapshot, gt tail and gt
// report read it.
type spendWatchDoc struct {
	TS      time.Time `json:"ts"`
	PerHour *float64  `json:"per_hour"`
	Balance *float64  `json:"balance"`
}

func readSpendWatch(t *testing.T, dir string) (spendWatchDoc, []byte) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, spendWatchName))
	require.NoError(t, err, "the poll wrote no %s", spendWatchName)
	var doc spendWatchDoc
	require.NoError(t, json.Unmarshal(data, &doc), "the watch file does not parse")
	return doc, data
}

// A spend poll writes nothing into the watch directory: the daemon's balance
// patrol writes the reading through WriteSpendReading (gt-fmaqha).
func TestPollSpendWritesNoFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	h := NewHub(Config{
		Now:      func() time.Time { return spendWatchNow },
		Spend:    func() json.RawMessage { return spendReport(t, 74.55, 1.25, 2.5) },
		WatchDir: dir,
	})

	h.pollSpend()

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Empty(t, entries, "a spend poll wrote %d entries into the watch directory", len(entries))
}

func TestSpendFileWriteIsAtomic(t *testing.T) {
	t.Parallel()

	oldDoc := `{"ts":"2026-10-14T21:06:00Z","per_hour":0.12,"balance":5.2}`
	newDoc := `{"ts":"2026-11-01T17:04:05Z","per_hour":1.25,"balance":74.55}`
	rate := 1.25

	t.Run("a good reading replaces the file by rename", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		path := filepath.Join(dir, spendWatchName)
		require.NoError(t, os.WriteFile(path, []byte(oldDoc), 0o644))
		before, err := os.Stat(path)
		require.NoError(t, err)

		require.NoError(t, WriteSpendReading(dir, spendWatchNow, 74.55, &rate))

		after, err := os.Stat(path)
		require.NoError(t, err)
		assert.False(t, os.SameFile(before, after), "the file was written in place, not renamed over")
		doc, _ := readSpendWatch(t, dir)
		require.NotNil(t, doc.Balance)
		assert.InDelta(t, 74.55, *doc.Balance, 1e-9)
		assert.Empty(t, spendTemps(t, dir), "a temporary file was left beside the reading")
	})

	t.Run("another writer's in-flight temporary file is left alone", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		// A second writer of the same town holds its own temporary file. The
		// name seeded here is the fixed one a writer would otherwise truncate and
		// rename over, which is the collision gt-h7vex fixes.
		other := filepath.Join(dir, spendWatchName+".tmp")
		require.NoError(t, os.WriteFile(other, []byte("the other writer's reading in flight"), 0o644))

		require.NoError(t, WriteSpendReading(dir, spendWatchNow, 74.55, &rate))

		data, err := os.ReadFile(other)
		require.NoError(t, err, "the writer took the other writer's temporary file")
		assert.Equal(t, "the other writer's reading in flight", string(data), "the writer overwrote the other writer's temporary file")
		doc, _ := readSpendWatch(t, dir)
		require.NotNil(t, doc.Balance)
		assert.InDelta(t, 74.55, *doc.Balance, 1e-9)
	})

	t.Run("the watch file takes the mode a plain write gives it", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		// The umask applies to a plain 0644 write, so that file's mode is the one
		// the reading must match whatever the umask is.
		plain := filepath.Join(dir, "plain")
		require.NoError(t, os.WriteFile(plain, nil, 0o644))
		want, err := os.Stat(plain)
		require.NoError(t, err)

		require.NoError(t, WriteSpendReading(dir, spendWatchNow, 74.55, &rate))

		got, err := os.Stat(filepath.Join(dir, spendWatchName))
		require.NoError(t, err)
		assert.Equal(t, want.Mode().Perm(), got.Mode().Perm(), "the watch file's mode is not the one a plain 0644 write gives")
	})

	// The temporary file's creation, write and close each refuse in turn. The
	// refusals are scripted rather than made by the directory's mode, which root
	// does not respect, so every row runs under any user.
	t.Run("a failed temporary file leaves the old file intact", func(t *testing.T) {
		t.Parallel()
		refused := errors.New("the directory refuses the write")
		for _, tc := range []struct {
			name   string
			create func(dir string) (spendTempFile, error)
		}{
			{"creation refused", scriptedTemp(refused, nil, nil)},
			{"write refused", scriptedTemp(nil, refused, nil)},
			{"close refused", scriptedTemp(nil, nil, refused)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				path := filepath.Join(dir, spendWatchName)
				require.NoError(t, os.WriteFile(path, []byte(oldDoc), 0o644))

				err := writeSpendWatchVia(dir, []byte(newDoc), tc.create)

				require.ErrorIs(t, err, refused, "a refused temporary file reported no error")
				data, readErr := os.ReadFile(path)
				require.NoError(t, readErr)
				assert.Equal(t, oldDoc, string(data), "a refused temporary file did not leave the old reading in place")
				assert.Empty(t, spendTemps(t, dir), "a refused temporary file left a temporary file behind")
			})
		}
	})

	t.Run("a temporary file in a missing directory is a failure", func(t *testing.T) {
		t.Parallel()
		// No directory to create the file in refuses it for any user, so this row
		// runs the production creator on a refusal the OS gives under root too.
		dir := filepath.Join(t.TempDir(), "missing")

		err := writeSpendWatchVia(dir, []byte(newDoc), createSpendTemp)

		require.ErrorIs(t, err, os.ErrNotExist, "a temporary file in a missing directory reported no error")
	})
}

// spendTemps is the writer's temporary files still in dir.
func spendTemps(t *testing.T, dir string) []string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(dir, "*.tmp"))
	require.NoError(t, err)
	return found
}

// scriptedTemp is a temporary file creator that refuses the creation, the write
// or the close as its arguments say. Each file it hands out is a real temporary
// file from createSpendTemp, so a refusal after creation is cleaned up as a
// real one would be.
func scriptedTemp(createErr, writeErr, closeErr error) func(dir string) (spendTempFile, error) {
	return func(dir string) (spendTempFile, error) {
		if createErr != nil {
			return nil, createErr
		}
		f, err := createSpendTemp(dir)
		if err != nil {
			return nil, err
		}
		return &scriptedFile{spendTempFile: f, writeErr: writeErr, closeErr: closeErr}, nil
	}
}

// scriptedFile is a temporary file whose write or close is refused as scripted.
// The real file is always closed, so no descriptor is left open by a refusal.
type scriptedFile struct {
	spendTempFile
	writeErr, closeErr error
}

func (f *scriptedFile) Write(p []byte) (int, error) {
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	return f.spendTempFile.Write(p)
}

func (f *scriptedFile) Close() error {
	err := f.spendTempFile.Close()
	if f.closeErr != nil {
		return f.closeErr
	}
	return err
}

// A spend tool or ledger absent where the dashboard runs gives the pane its
// reason and is not a failed read. A tool that is there and gives no report is
// the failed read, with no reason: the two are never confused.
func TestSpendAbsentIsNotAFailedRead(t *testing.T) {
	t.Parallel()

	absent := NewHub(Config{
		SpendReason: NotInClusterReason,
		SpendHours:  func() SpendRead { return SpendRead{Reason: NotInClusterReason} },
	})
	absent.pollSpend()
	st := absent.State()
	assert.Equal(t, NotInClusterReason, st.SpendReason, "the spend pane has no reason")
	assert.Equal(t, NotInClusterReason, st.SpendHoursReason, "the spend-by-hour pane has no reason")
	assert.False(t, st.Reads[SourceSpend].Error, "an absent tool is marked as a failed read")

	failed := NewHub(Config{Spend: func() json.RawMessage { return nil }})
	failed.pollSpend()
	st = failed.State()
	assert.True(t, st.Reads[SourceSpend].Error, "a tool that gives no report lost its failed-read mark")
	assert.Empty(t, st.SpendReason, "a tool that is there and fails was given the not-in-cluster reason")
}

// TestWriteSpendReading is the writer a caller with no hub uses for one reading:
// the file it leaves reads back the way the snapshot and gt tail read it.
func TestWriteSpendReading(t *testing.T) {
	t.Parallel()

	readAt := time.Date(2026, 12, 1, 11, 30, 0, 0, time.FixedZone("UTC+1", 3600)) // 10:30 UTC
	rate := 1.25

	t.Run("a reading is written with its instant, balance and rate", func(t *testing.T) {
		t.Parallel()
		dir := filepath.Join(t.TempDir(), "watch")

		require.NoError(t, WriteSpendReading(dir, readAt, 74.55, &rate))

		doc, raw := readSpendWatch(t, dir)
		require.NotNil(t, doc.Balance)
		require.NotNil(t, doc.PerHour, "the reading carries no per_hour")
		assert.InDelta(t, 74.55, *doc.Balance, 1e-9)
		assert.InDelta(t, 1.25, *doc.PerHour, 1e-9)
		assert.Contains(t, string(raw), `"ts":"2026-12-01T10:30:00Z"`, "ts is not the instant in UTC")
	})

	t.Run("a nil rate writes no per_hour", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()

		require.NoError(t, WriteSpendReading(dir, readAt, 74.55, nil))

		_, raw := readSpendWatch(t, dir)
		assert.NotContains(t, string(raw), "per_hour", "a nil rate wrote a per_hour")
	})

	t.Run("a newer reading on disk is kept", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		require.NoError(t, WriteSpendReading(dir, readAt, 74.55, &rate))
		_, before := readSpendWatch(t, dir)

		require.NoError(t, WriteSpendReading(dir, readAt.Add(-time.Hour), 12.5, nil))

		_, after := readSpendWatch(t, dir)
		assert.Equal(t, string(before), string(after), "an older reading replaced the newer one")
	})

	refusals := []struct {
		name string
		dir  func(t *testing.T) string
		at   time.Time
	}{
		{"an empty dir", func(*testing.T) string { return "" }, readAt},
		{"a zero instant", func(t *testing.T) string { return t.TempDir() }, time.Time{}},
		{"an uncreatable dir", func(t *testing.T) string {
			blocker := filepath.Join(t.TempDir(), "file")
			require.NoError(t, os.WriteFile(blocker, nil, 0o644))
			return filepath.Join(blocker, "watch")
		}, readAt},
	}
	for _, tc := range refusals {
		t.Run("refused: "+tc.name, func(t *testing.T) {
			t.Parallel()
			dir := tc.dir(t)

			require.Error(t, WriteSpendReading(dir, tc.at, 74.55, &rate))

			if dir != "" {
				_, statErr := os.Stat(filepath.Join(dir, spendWatchName))
				assert.Error(t, statErr, "%s left a watch file", tc.name)
			}
		})
	}

	t.Run("a watch file that cannot be replaced is an error", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(dir, spendWatchName, "held"), 0o755))

		err := WriteSpendReading(dir, readAt, 74.55, &rate)

		require.ErrorContains(t, err, "replacing")
		assert.Empty(t, spendTemps(t, dir), "a refused rename left a temporary file")
	})

	t.Run("a balance that cannot be encoded is refused and leaves the file", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		require.NoError(t, WriteSpendReading(dir, readAt, 74.55, &rate))
		_, before := readSpendWatch(t, dir)

		// json.Marshal refuses a NaN balance, so the encode is the failure. The
		// instant is an hour newer than the file's, so the call reaches the
		// encode instead of keeping the file.
		err := WriteSpendReading(dir, readAt.Add(time.Hour), math.NaN(), &rate)

		require.ErrorContains(t, err, "encoding the reading", "a NaN balance was not refused as an encoding failure")
		_, after := readSpendWatch(t, dir)
		assert.Equal(t, string(before), string(after), "a reading that could not be encoded replaced the file")
		assert.Empty(t, spendTemps(t, dir), "a reading that could not be encoded left a temporary file")
	})
}
