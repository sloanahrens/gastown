package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/steveyegge/gastown/internal/daemon"
	"github.com/steveyegge/gastown/internal/jev"
	"github.com/steveyegge/gastown/internal/jev/health"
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

// writeJevPatrolRuns writes the daemon's last-run record with each patrol's
// last completion time.
func writeJevPatrolRuns(t *testing.T, town string, runs map[string]time.Time) {
	t.Helper()
	dir := filepath.Join(town, "daemon")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	data, err := json.Marshal(map[string]any{"last_run": runs})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, patrolLastRunFile), data, 0o644))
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

// runJevHealthCommand drives the subcommand it builds for the fixture town and
// clocks it at now, as gt would.
func runJevHealthCommand(t *testing.T, town string, now time.Time, asJSON bool) (string, error) {
	t.Helper()
	return runJevHealthCommandWithStat(t, town, now, asJSON, os.Stat)
}

// runJevHealthCommandWithStat is runJevHealthCommand with the copy's stat
// replaced, so a test can fail the copy's read of one file and no other.
func runJevHealthCommandWithStat(t *testing.T, town string, now time.Time, asJSON bool, stat jevStatFunc) (string, error) {
	t.Helper()
	var out bytes.Buffer
	cmd := newJevHealthCmd(townFinder(town), func() time.Time { return now }, stat, inPodEnv())
	cmd.SetOut(&out)
	cmd.SetErr(&bytes.Buffer{})
	if asJSON {
		cmd.SetArgs([]string{"--json"})
	} else {
		cmd.SetArgs([]string{})
	}
	err := cmd.Execute()
	return out.String(), err
}

// runJevHealthError drives the subcommand its constructor builds for findTown,
// writing to out, so every failure path is reached through the command the way
// gt reaches it, on the fixed clock and never on the wall clock.
func runJevHealthError(t *testing.T, findTown func() (string, error), out io.Writer, args ...string) error {
	t.Helper()
	if out == nil {
		out = &bytes.Buffer{}
	}
	cmd := newJevHealthCmd(findTown, jevHealthFixedNow, os.Stat, inPodEnv())
	cmd.SetOut(out)
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs(args)
	return cmd.Execute()
}

// jevHealthTableRow finds a battery's table line.
func jevHealthTableRow(t *testing.T, table, name string) string {
	t.Helper()
	for _, line := range strings.Split(table, "\n") {
		if fields := strings.Fields(line); len(fields) > 0 && fields[0] == name {
			return line
		}
	}
	t.Fatalf("no row for %s in:\n%s", name, table)
	return ""
}

// jevHealthFixedNow is the instant every fixture is judged at, so no test
// reaches the wall clock.
func jevHealthFixedNow() time.Time {
	return time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
}

// TestJevHealthRefusesAMissingTown covers the town lookup's failure path.
func TestJevHealthRefusesAMissingTown(t *testing.T) {
	t.Parallel()
	err := runJevHealthError(t, func() (string, error) { return "", errors.New("no town") }, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "finding the town root")
}

// TestJevHealthRefusesABrokenPatrolConfig covers the config read's failure
// path: a config that does not parse must fail the command, not read as a town
// with every battery off. The fixture is written where the loader reads it and
// the error must name that path, so a fixture that lands elsewhere fails here.
func TestJevHealthRefusesABrokenPatrolConfig(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	path := daemon.PatrolConfigFile(town)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte("{"), 0o644))

	err := runJevHealthError(t, townFinder(town), nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "reading the patrol config")
	assert.Contains(t, err.Error(), path, "the error names the file the fixture wrote")
}

// TestJevHealthRefusesAnUnreadableLedger covers the ledger read's failure
// path: a ledger that is a directory cannot be read, and must not read as no
// calls. The cause stays wrapped, so a caller can still name the file.
func TestJevHealthRefusesAnUnreadableLedger(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(jevHealthDir(t, town), "usage.jsonl"), 0o700))

	err := runJevHealthError(t, townFinder(town), nil)
	require.Error(t, err)
	assert.ErrorIs(t, err, errJevHealthLedger)
	var pathErr *fs.PathError
	assert.ErrorAs(t, err, &pathErr, "the ledger failure keeps its cause")
}

// TestJevHealthRefusesAnUnreadableLog covers the log read's failure path: a
// log that is a directory cannot be read, and must not read as a quiet
// battery.
func TestJevHealthRefusesAnUnreadableLog(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(jevHealthDir(t, town), "progress.jsonl"), 0o700))

	err := runJevHealthError(t, townFinder(town), nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "progress.jsonl")
}

// TestJevHealthRefusesAnUnreadableCursor covers the cursor stat's failure
// path: a cursor that cannot be statted must not read as a battery with no
// pass.
func TestJevHealthRefusesAnUnreadableCursor(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	dir := jevHealthDir(t, town)
	// A symlink to itself: the stat fails with ELOOP, not with "not there".
	require.NoError(t, os.Symlink("sample.cursor.json", filepath.Join(dir, "sample.cursor.json")))
	b := health.Battery{
		Name: "sample", ConfigKey: "jev_sample", Cadence: health.QuarterHour, Caller: "jev-sample",
		LogPath:    func(root string) string { return filepath.Join(root, ".runtime", "jev", "sample.jsonl") },
		CursorPath: func(root string) string { return filepath.Join(root, ".runtime", "jev", "sample.cursor.json") },
	}

	_, err := jevHealthInput(town, b)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "sample.cursor.json")
}

// TestJevHealthInputsReadThePatrolRecord: a last-run entry for the progress
// patrol reaches its battery's input, and a town with no record file names the
// missing record on the input.
func TestJevHealthInputsReadThePatrolRecord(t *testing.T) {
	t.Parallel()
	at := jevHealthFixedNow().Add(-3 * time.Minute)

	town := t.TempDir()
	writeJevPatrolRuns(t, town, map[string]time.Time{"jev_progress": at})
	inputs, err := jevHealthInputs(town)
	require.NoError(t, err)
	in := inputs["progress"]
	assert.True(t, in.HasPatrolRun, "the progress entry reaches its input")
	assert.True(t, in.PatrolRun.Equal(at), "the recorded time, got %s", in.PatrolRun)
	assert.NoError(t, in.PatrolRunErr)

	inputs, err = jevHealthInputs(t.TempDir())
	require.NoError(t, err)
	assert.Error(t, inputs["progress"].PatrolRunErr, "a town with no record file is an error on the input")
}

// TestJevHealthReportsAWriteFailure covers both write paths: the table's flush
// and the JSON encoder's write.
func TestJevHealthReportsAWriteFailure(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	for name, args := range map[string][]string{"table": nil, "json": {"--json"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := runJevHealthError(t, townFinder(town), jevHealthFailingWriter{}, args...)
			require.Error(t, err)
		})
	}
}

// TestJevHealthPatrolRuns reads the daemon's last-run record: a valid record
// gives each patrol's time, and a missing or corrupt one is an error that names
// the file and not its contents.
func TestJevHealthPatrolRuns(t *testing.T) {
	t.Parallel()
	now := jevHealthFixedNow()

	cases := []struct {
		name    string
		write   func(t *testing.T, town string)
		wantErr string
	}{
		{name: "missing", wantErr: "patrol_last_run.json is missing"},
		{
			name: "unreadable",
			write: func(t *testing.T, town string) {
				// A directory where the record should be: the read fails, and the file is not missing.
				require.NoError(t, os.MkdirAll(filepath.Join(town, "daemon", patrolLastRunFile), 0o755))
			},
			wantErr: "reading patrol_last_run.json",
		},
		{
			name: "corrupt",
			write: func(t *testing.T, town string) {
				dir := filepath.Join(town, "daemon")
				require.NoError(t, os.MkdirAll(dir, 0o755))
				require.NoError(t, os.WriteFile(filepath.Join(dir, patrolLastRunFile), []byte(`{"last_run": {not json`), 0o644))
			},
			wantErr: "patrol_last_run.json is not valid JSON",
		},
		{
			name: "valid",
			write: func(t *testing.T, town string) {
				writeJevPatrolRuns(t, town, map[string]time.Time{"jev_progress": now.Add(-3 * time.Minute)})
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			if tc.write != nil {
				tc.write(t, town)
			}
			runs := jevHealthPatrolRuns(town)
			if tc.wantErr != "" {
				require.Error(t, runs.err)
				assert.Contains(t, runs.err.Error(), tc.wantErr)
				assert.NotContains(t, runs.err.Error(), "not json", "the error must not quote the file")
				return
			}
			require.NoError(t, runs.err)
			assert.WithinDuration(t, now.Add(-3*time.Minute), runs.at["jev_progress"], time.Second)
		})
	}
}

// jevSetModTime stamps a fixture file with the time the test judges it at, so
// no verdict rests on when the test happened to write it.
func jevSetModTime(t *testing.T, path string, at time.Time) {
	t.Helper()
	require.NoError(t, os.Chtimes(path, at, at))
}

// TestJevHealthPrintsTheLogCopyAge prints the newest write among the town's Jev
// files above the table, so a reader can tell which copy the rows describe.
func TestJevHealthPrintsTheLogCopyAge(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	town := newJevHealthTown(t, now, 5*time.Minute)
	// The ledger's write is the newest, a minute after the progress log's.
	jevSetModTime(t, filepath.Join(jevHealthDir(t, town), "progress.jsonl"), now.Add(-3*time.Minute))
	ledger := jev.UsageLedgerPath(town)
	jevSetModTime(t, ledger, now.Add(-2*time.Minute))

	out, err := runJevHealthCommand(t, town, now, false)
	require.NoError(t, err)
	assert.Contains(t, out, "log copy: newest write 2026-10-30 11:58Z (2m ago) at "+ledger)
	assert.NotContains(t, out, "WARNING")
	assert.Less(t, strings.Index(out, "log copy:"), strings.Index(out, "BATTERY"), "the line sits above the table")
}

// TestJevHealthSaysWhenNoScheduledBatteryExistsToJudgeTheCopy covers the town
// whose enabled batteries all write only on their own item, event or landing:
// with no quarter-hour battery there is no age to judge, so the line says that
// in place of a verdict and does not warn.
func TestJevHealthSaysWhenNoScheduledBatteryExistsToJudgeTheCopy(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	town := t.TempDir()
	writeJevSpendLedger(t, town, jevSpendLine(now.Add(-3*time.Hour), "jev-stale", 10, 5))
	ledger := jev.UsageLedgerPath(town)
	jevSetModTime(t, ledger, now.Add(-2*time.Hour))

	out, err := runJevHealthCommand(t, town, now, false)
	require.NoError(t, err)
	assert.Contains(t, out, "log copy: newest write 2026-10-30 10:00Z (2h ago) at "+ledger+
		" — no scheduled battery, so the copy's age cannot be judged")
	assert.NotContains(t, out, "WARNING")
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

	t.Run("health", func(t *testing.T) {
		t.Parallel()
		town := newJevHealthTown(t, now, 5*time.Minute)
		jevSetModTime(t, filepath.Join(jevHealthDir(t, town), "progress.jsonl"), now.Add(-6*time.Minute))
		ledger := jev.UsageLedgerPath(town)
		jevSetModTime(t, ledger, now.Add(-2*time.Minute))

		out, err := runJevHealthCommand(t, town, now, true)
		require.NoError(t, err)
		raw := decode(t, []byte(out))
		assert.Contains(t, raw, "batteries")
		assert.Contains(t, out, "last_event", "each battery row keeps its last event")
		assert.Contains(t, out, "last_pass", "each battery row keeps its last pass")

		var doc jevHealthDoc
		require.NoError(t, json.Unmarshal([]byte(out), &doc))
		require.NotNil(t, doc.CopyNewestWrite)
		require.NotNil(t, doc.CopyNewestWrite.At)
		assert.True(t, doc.CopyNewestWrite.At.Equal(now.Add(-2*time.Minute)))
		assert.Equal(t, ledger, doc.CopyNewestWrite.Path)
		assert.False(t, doc.CopyStale)
	})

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

// TestJevHealthRefusesAnUnreadableBatteryLog covers a battery log that cannot be
// read: the rows cannot be judged without it, so health fails. The copy line is
// advisory and does not decide this; the rows do.
func TestJevHealthRefusesAnUnreadableBatteryLog(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	// A symlink to itself: the read fails with ELOOP, not with "not there".
	require.NoError(t, os.Symlink("progress.jsonl", filepath.Join(jevHealthDir(t, town), "progress.jsonl")))

	err := runJevHealthError(t, townFinder(town), nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "progress.jsonl")
}

// TestJevHealthStillPrintsNormalOutputWhenTheAgeReadFails fails the copy's stat
// of the one enabled battery's log. The copy is advisory: the line warns with the
// reason, and every row is printed as it is without the failure, with the copy
// fields in --json naming it.
func TestJevHealthStillPrintsNormalOutputWhenTheAgeReadFails(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	town := newJevHealthTown(t, now, 5*time.Minute)
	logPath := filepath.Join(jevHealthDir(t, town), "progress.jsonl")
	failing := func(name string) (fs.FileInfo, error) {
		if name == logPath {
			return nil, errors.New("the stat was refused")
		}
		return os.Stat(name)
	}

	out, err := runJevHealthCommandWithStat(t, town, now, false, failing)
	require.NoError(t, err, "the copy's read is not a row's verdict")
	assert.Contains(t, out, "log copy: WARNING: cannot be read: reading "+logPath+": the stat was refused")
	assert.Contains(t, jevHealthTableRow(t, out, "progress"), " idle by design", "health keeps its row as today")
	assert.Contains(t, out, "BATTERY", "the table is printed")

	js, err := runJevHealthCommandWithStat(t, town, now, true, failing)
	require.NoError(t, err)
	var doc jevHealthDoc
	require.NoError(t, json.Unmarshal([]byte(js), &doc))
	assert.Nil(t, doc.CopyNewestWrite)
	assert.True(t, doc.CopyStale, "a copy that cannot be read is not called fresh")
	assert.Contains(t, doc.CopyWarning, "the stat was refused")
	assert.NotEmpty(t, doc.Batteries, "the rows are in the document")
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
}

// TestJevHealthExit: a failing row makes the command exit 1 as a silent exit, so
// cobra prints no error; rows that do not fail exit nil.
func TestJevHealthExit(t *testing.T) {
	t.Parallel()
	t.Run("a stale row exits 1", func(t *testing.T) {
		t.Parallel()
		code, ok := IsSilentExit(jevHealthExit([]health.Row{{Name: "sample", Status: health.Stale}}))
		require.True(t, ok, "a failing row is a silent exit")
		assert.Equal(t, 1, code)
	})
	t.Run("idle and disabled rows exit nil", func(t *testing.T) {
		t.Parallel()
		assert.NoError(t, jevHealthExit([]health.Row{
			{Name: "sample", Status: health.Idle},
			{Name: "other", Status: health.Disabled},
		}))
	})
}
