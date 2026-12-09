package cmd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/censustest"
	"github.com/steveyegge/gastown/internal/dispatch"
	"github.com/steveyegge/gastown/internal/metrics"
	"github.com/steveyegge/gastown/internal/update"
)

// A run that finds the lock held by another run records the hour as skipped and
// writes nothing: no snapshot is taken and no analysis runs. The lock is held
// here by a second open file description in this process, which is what a
// second run is to flock.
func TestMetricsRunSkipsAnHourWhenAnotherRunHoldsTheLock(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	lockPath := filepath.Join(town, ".runtime", "town-metrics.lock")
	held, err := metrics.AcquireTownLock(lockPath)
	if err != nil {
		t.Fatalf("hold the lock: %v", err)
	}
	defer held.Release()

	var out bytes.Buffer
	if err := runMetricsHour(context.Background(), &out, town, metricsHourOptions{}); err != nil {
		t.Fatalf("runMetricsHour with the lock held: %v", err)
	}
	got := out.String()
	if !strings.HasSuffix(got, "[plugin-result skipped]\n") {
		t.Errorf("output = %q, want it to end with the skipped marker", got)
	}
	if _, err := os.Stat(metrics.SnapshotPath(town)); !os.IsNotExist(err) {
		t.Errorf("a snapshot was appended while the lock was held (stat err = %v)", err)
	}
}

// TestMetricsRunCensusFlag is gt-ltvcz2's acceptance: --census-path reaches the
// hour's options, and a run without it leaves the field empty. The hour is a stub
// that records the options the command built, so no hour runs. The flagged run's
// path is under a temp dir, so the census file the command writes after the stub
// hour lands there and not in the checkout.
func TestMetricsRunCensusFlag(t *testing.T) {
	t.Parallel()
	errNoTown := errors.New("no town here")
	tests := []struct {
		name          string
		setCensusPath bool
		findErr       error
	}{
		{name: "the flag's value reaches the options", setCensusPath: true},
		{name: "no flag leaves the field empty"},
		{name: "a town it cannot find runs no hour", findErr: errNoTown},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			var args []string
			want := ""
			if tc.setCensusPath {
				want = filepath.Join(t.TempDir(), "plugin_census_town-metrics.txt")
				args = []string{"--census-path", want}
			}
			var gotTown []string
			var gotOpts []metricsHourOptions
			cmd := newMetricsRunCmd(
				func() (string, error) { return town, tc.findErr },
				func(_ context.Context, _ io.Writer, hourTown string, opts metricsHourOptions) error {
					gotTown = append(gotTown, hourTown)
					gotOpts = append(gotOpts, opts)
					return nil
				},
			)
			cmd.SetOut(&bytes.Buffer{})
			cmd.SetErr(&bytes.Buffer{})
			cmd.SetArgs(args)
			err := cmd.Execute()
			if tc.findErr != nil {
				if !errors.Is(err, tc.findErr) {
					t.Fatalf("err = %v, want the town lookup's error %v", err, tc.findErr)
				}
				if len(gotOpts) != 0 {
					t.Fatalf("the hour ran %d times, want none without a town", len(gotOpts))
				}
				return
			}
			if err != nil {
				t.Fatalf("gt metrics run: %v", err)
			}
			if len(gotOpts) != 1 {
				t.Fatalf("the hour ran %d times, want once", len(gotOpts))
			}
			if gotTown[0] != town {
				t.Errorf("the hour ran in %q, want %q", gotTown[0], town)
			}
			if gotOpts[0].CensusPath != want {
				t.Errorf("hour options CensusPath = %q, want %q", gotOpts[0].CensusPath, want)
			}
		})
	}
}

// TestMetricsRunCensusCallsTheWriter is gt-unau01's acceptance: with
// --census-path set, writeCensus is called once with that path and the snapshot
// the hour's own bd calls made, whether the hour succeeded or failed, and after
// a failed hour the hour's error is the one reported (gt-ojdn7c). writeCensus is
// the package variable the command reads, so the test replaces it and reads the
// rows where the command hands them over instead of from a file.
//
//testpolicy:allow parallel — the test replaces the census writer package variable, so no parallel test may share the process mid-run
func TestMetricsRunCensusCallsTheWriter(t *testing.T) {
	town := t.TempDir()
	censusPath := filepath.Join(town, "plugin_census_town-metrics.txt")

	// The census counts bd calls process-wide, so a row an earlier test left
	// would otherwise join this run's snapshot. This test is sequential, so
	// nothing else is counting between the reset and the command's snapshot.
	beads.CensusSnapshotAndReset()
	t.Cleanup(func() { beads.CensusSnapshotAndReset() })

	// The run's own bd read is the row its snapshot must carry.
	store, _ := censustest.FakeBD(town, nil)

	errHour := errors.New("the hour failed")
	errWrite := errors.New("census sink refused")
	tests := []struct {
		name     string
		hourErr  error
		writeErr error
		wantErrs []error
		// wantAbsent is an error the run must not carry; nil when the row has none.
		wantAbsent error
		wantCalls  int
	}{
		{name: "the writer takes the flag's path and the run's snapshot", wantCalls: 1},
		{name: "a failed write fails the run", writeErr: errWrite, wantErrs: []error{errWrite}, wantCalls: 1},
		{name: "a failed hour still writes and returns its own error", hourErr: errHour, wantErrs: []error{errHour}, wantCalls: 1},
		{name: "a failed hour and a failed write report the hour's error only", hourErr: errHour, writeErr: errWrite, wantErrs: []error{errHour}, wantAbsent: errWrite, wantCalls: 1},
	}
	old := writeCensus
	//testpolicy:allow no-global-swap — restores the writer the subtests replaced
	t.Cleanup(func() { writeCensus = old })
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			beads.CensusSnapshotAndReset()
			if _, err := store.List(beads.ListOptions{}); err != nil {
				t.Fatalf("count the run's bd read: %v", err)
			}
			type censusCall struct {
				path string
				rows []beads.CensusRow
			}
			var calls []censusCall
			//testpolicy:allow no-global-swap — writeCensus is the command's writer seam; replacing it is the behaviour under test
			writeCensus = func(path string, rows []beads.CensusRow) error {
				calls = append(calls, censusCall{path: path, rows: rows})
				return tc.writeErr
			}

			cmd := newMetricsRunCmd(
				func() (string, error) { return town, nil },
				func(context.Context, io.Writer, string, metricsHourOptions) error { return tc.hourErr },
			)
			var out bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetErr(&out)
			cmd.SetArgs([]string{"--census-path", censusPath})
			err := cmd.Execute()
			if len(tc.wantErrs) == 0 && err != nil {
				t.Fatalf("gt metrics run: %v", err)
			}
			for _, want := range tc.wantErrs {
				if !errors.Is(err, want) {
					t.Fatalf("gt metrics run: err = %v, want it to carry %v", err, want)
				}
			}
			if tc.wantAbsent != nil && errors.Is(err, tc.wantAbsent) {
				t.Fatalf("gt metrics run: err = %v, want it not to carry %v", err, tc.wantAbsent)
			}
			if len(calls) != tc.wantCalls {
				t.Fatalf("writeCensus ran %d times, want %d", len(calls), tc.wantCalls)
			}
			if tc.wantCalls == 0 {
				return
			}
			if calls[0].path != censusPath {
				t.Errorf("writeCensus path = %q, want %q", calls[0].path, censusPath)
			}
			if rows := calls[0].rows; len(rows) != 1 || rows[0].Verb != "list" || rows[0].Count != 1 {
				t.Errorf("writeCensus rows = %+v, want the run's one list call", rows)
			}
		})
	}
}

// TestMetricsRunCensusFailingHour is gt-vy6709's acceptance: a failing hour with
// --census-path still writes the census file, holding the rows the failed hour's
// own bd calls made, and the command returns the hour's error. The real writer is
// in place, so the test reads the rows back from the file the run left.
//
//testpolicy:allow parallel — the census counts bd calls process-wide, so no parallel test may share the process mid-run
func TestMetricsRunCensusFailingHour(t *testing.T) {
	// The census counts bd calls process-wide, so a row an earlier test left
	// would otherwise join this run's snapshot. This test is sequential, so
	// nothing else is counting between the reset and the command's snapshot.
	beads.CensusSnapshotAndReset()
	t.Cleanup(func() { beads.CensusSnapshotAndReset() })

	town := t.TempDir()
	censusPath := filepath.Join(town, "plugin_census_town-metrics.txt")

	// The failed hour's one bd read is the row its census file must carry.
	store, _ := censustest.FakeBD(town, nil)
	errHour := errors.New("the hour failed")

	cmd := newMetricsRunCmd(
		func() (string, error) { return town, nil },
		func(context.Context, io.Writer, string, metricsHourOptions) error {
			if _, err := store.List(beads.ListOptions{}); err != nil {
				return err
			}
			return errHour
		},
	)
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs([]string{"--census-path", censusPath})
	err := cmd.Execute()
	if !errors.Is(err, errHour) {
		t.Fatalf("gt metrics run: err = %v, want the failing hour's error %v", err, errHour)
	}

	rows, readErr := beads.ReadCensusSink(censusPath)
	if readErr != nil {
		t.Fatalf("the failing hour left no census file to read: %v", readErr)
	}
	if len(rows) != 1 || rows[0].Verb != "list" || rows[0].Count != 1 {
		t.Errorf("census file rows = %+v, want the failed hour's one list call", rows)
	}
}

// TestMetricsRunCensusWriteError is gt-ojdn7c's acceptance: a census write that
// fails after a good hour is the run's failure, and after a failed hour the
// hour's error is the run's one report — the write's failure is not carried
// beside it. writeCensus is the package variable the command reads, so the test
// replaces it and makes every write the row's failure.
//
//testpolicy:allow parallel — the test replaces the census writer package variable, so no parallel test may share the process mid-run
func TestMetricsRunCensusWriteError(t *testing.T) {
	town := t.TempDir()
	censusPath := filepath.Join(town, "plugin_census_town-metrics.txt")
	errHour := errors.New("the hour failed")
	errWrite := errors.New("census sink refused")
	tests := []struct {
		name    string
		hourErr error
		wantErr error
		// wantAbsent is an error the run must not carry; nil when the row has none.
		wantAbsent error
	}{
		{name: "a failed write after a good hour fails the run", wantErr: errWrite},
		{name: "a failed write after a failed hour leaves the hour's error alone", hourErr: errHour, wantErr: errHour, wantAbsent: errWrite},
	}
	old := writeCensus
	//testpolicy:allow no-global-swap — restores the writer the subtests replaced
	t.Cleanup(func() { writeCensus = old })
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			//testpolicy:allow no-global-swap — writeCensus is the command's writer seam; replacing it is the behaviour under test
			writeCensus = func(string, []beads.CensusRow) error {
				calls++
				return errWrite
			}

			cmd := newMetricsRunCmd(
				func() (string, error) { return town, nil },
				func(context.Context, io.Writer, string, metricsHourOptions) error { return tc.hourErr },
			)
			cmd.SetOut(&bytes.Buffer{})
			cmd.SetErr(&bytes.Buffer{})
			cmd.SetArgs([]string{"--census-path", censusPath})
			err := cmd.Execute()
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("gt metrics run: err = %v, want it to carry %v", err, tc.wantErr)
			}
			if tc.wantAbsent != nil && errors.Is(err, tc.wantAbsent) {
				t.Fatalf("gt metrics run: err = %v, want it not to carry %v", err, tc.wantAbsent)
			}
			if calls != 1 {
				t.Errorf("writeCensus ran %d times, want the write whatever the hour returned", calls)
			}
		})
	}
}

// TestMetricsRunCensusFileReadsBack is gt-nphfsu's acceptance: with the real
// writer (the command's own writeCensus, beads.WriteCensusSink) and
// --census-path set, the run leaves a file that beads.ReadCensusSink reads
// back, holding the rows the run's bd calls made. The hour is a stub that runs
// the two bd reads itself, so no real hour runs and the command writes the rows
// those reads counted to the flag's file.
//
//testpolicy:allow parallel — the census counts bd calls process-wide, so no parallel test may share the process mid-run
func TestMetricsRunCensusFileReadsBack(t *testing.T) {
	town := t.TempDir()
	censusPath := filepath.Join(town, "plugin_census_town-metrics.txt")

	// The census counts bd calls process-wide, so a row an earlier test left
	// would otherwise join the run's snapshot. This test is sequential, so
	// nothing else is counting between the reset and the command's snapshot.
	beads.CensusSnapshotAndReset()
	t.Cleanup(func() { beads.CensusSnapshotAndReset() })

	// The two reads the hour makes are the file's two rows. The fake answers
	// them in-process, and the census counts each the way it counts a live call.
	store, _ := censustest.FakeBD(town, nil)

	cmd := newMetricsRunCmd(
		func() (string, error) { return town, nil },
		func(context.Context, io.Writer, string, metricsHourOptions) error {
			if _, err := store.List(beads.ListOptions{}); err != nil {
				return err
			}
			_, err := store.Ready()
			return err
		},
	)
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs([]string{"--census-path", censusPath})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("gt metrics run: %v", err)
	}

	rows, err := beads.ReadCensusSink(censusPath)
	if err != nil {
		t.Fatalf("read the census file the run left: %v", err)
	}
	// The rows sort by count then verb: the run's one list call, then its one
	// ready call.
	if len(rows) != 2 {
		t.Fatalf("census file holds %d rows (%+v), want the run's 2 calls", len(rows), rows)
	}
	if rows[0].Verb != "list" || rows[0].Count != 1 {
		t.Errorf("census file row 0 = %+v, want the run's one list call", rows[0])
	}
	if rows[1].Verb != "ready" || rows[1].Count != 1 {
		t.Errorf("census file row 1 = %+v, want the run's one ready call", rows[1])
	}
	if total := beads.CensusRowsTotal(rows); total != 2 {
		t.Errorf("census file total = %d, want the run's 2 calls", total)
	}
}

// TestMetricsRunCensusNoFlagNoFile is gt-zqtpir's acceptance: a run without
// --census-path writes no census file, in the working directory or at the
// plugin's census path, and hands its rows to no writer. The hour is a stub
// that makes the run's bd read, so no real hour runs.
//
//testpolicy:allow parallel — the census counts bd calls process-wide, so no parallel test may share the process mid-run
func TestMetricsRunCensusNoFlagNoFile(t *testing.T) {
	// The census counts bd calls process-wide, so a row an earlier test left
	// would otherwise join this run's snapshot. This test is sequential, so
	// nothing else is counting between the reset and the command's snapshot.
	beads.CensusSnapshotAndReset()
	t.Cleanup(func() { beads.CensusSnapshotAndReset() })

	t.Run("the plugin's census path stays unwritten", func(t *testing.T) {
		town := t.TempDir()
		work := t.TempDir()
		//testpolicy:allow no-chdir — the working directory is one of the two places the run must not write
		t.Chdir(work)

		store, _ := censustest.FakeBD(town, nil)
		cmd := newMetricsRunCmd(
			func() (string, error) { return town, nil },
			func(context.Context, io.Writer, string, metricsHourOptions) error {
				_, err := store.List(beads.ListOptions{})
				return err
			},
		)
		cmd.SetOut(&bytes.Buffer{})
		cmd.SetErr(&bytes.Buffer{})
		cmd.SetArgs([]string{})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("gt metrics run with no --census-path: %v", err)
		}

		sink := dispatch.PluginCensusPath(town, "town-metrics")
		if _, err := os.Stat(sink); !os.IsNotExist(err) {
			t.Errorf("the run left %s (stat err = %v), want no file", sink, err)
		}
		entries, err := os.ReadDir(work)
		if err != nil {
			t.Fatalf("read the working directory: %v", err)
		}
		if len(entries) != 0 {
			names := make([]string, len(entries))
			for i, e := range entries {
				names[i] = e.Name()
			}
			t.Errorf("the working directory holds %v, want no file", names)
		}
	})

	t.Run("the writer is never called", func(t *testing.T) {
		town := t.TempDir()
		store, _ := censustest.FakeBD(town, nil)
		old := writeCensus
		//testpolicy:allow no-global-swap — restores the writer the subtest replaced
		t.Cleanup(func() { writeCensus = old })
		calls := 0
		//testpolicy:allow no-global-swap — writeCensus is the command's writer seam; replacing it is the behaviour under test
		writeCensus = func(string, []beads.CensusRow) error {
			calls++
			return nil
		}

		cmd := newMetricsRunCmd(
			func() (string, error) { return town, nil },
			func(context.Context, io.Writer, string, metricsHourOptions) error {
				_, err := store.List(beads.ListOptions{})
				return err
			},
		)
		cmd.SetOut(&bytes.Buffer{})
		cmd.SetErr(&bytes.Buffer{})
		cmd.SetArgs([]string{})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("gt metrics run with no --census-path: %v", err)
		}
		if calls != 0 {
			t.Errorf("the run called writeCensus %d times, want none", calls)
		}
	})
}

// The hour runs the snapshot, the regime step, the analysis and the weekly
// story-points job in that order, every step runs even when an earlier one
// fails, and the snapshot's error is the one reported when several fail.
func TestMetricsHourRunsEveryStepAndReportsTheFirstFailure(t *testing.T) {
	t.Parallel()
	errSnapshot := errors.New("snapshot failed")
	errRegime := errors.New("regime failed")
	errAnalyse := errors.New("analyse failed")
	errWeekly := errors.New("weekly failed")
	tests := []struct {
		name                                          string
		snapshotErr, regimeErr, analyseErr, weeklyErr error
		want                                          error
	}{
		{name: "all succeed", want: nil},
		{name: "the snapshot fails", snapshotErr: errSnapshot, want: errSnapshot},
		{name: "the regime step fails", regimeErr: errRegime, want: errRegime},
		{name: "the analysis fails", analyseErr: errAnalyse, want: errAnalyse},
		{name: "the weekly job fails", weeklyErr: errWeekly, want: errWeekly},
		{name: "the snapshot and the regime step fail", snapshotErr: errSnapshot, regimeErr: errRegime, want: errSnapshot},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var calls []string
			steps := metricsHourSteps{
				snapshot: func(context.Context, io.Writer, string) error {
					calls = append(calls, "snapshot")
					return tc.snapshotErr
				},
				regime: func(io.Writer, string) error {
					calls = append(calls, "regime")
					return tc.regimeErr
				},
				analyse: func(context.Context, io.Writer, string, func(context.Context, string)) (metrics.AnalysisResult, error) {
					calls = append(calls, "analyse")
					return metrics.AnalysisResult{}, tc.analyseErr
				},
				weekly: func(context.Context, io.Writer, string) error {
					calls = append(calls, "weekly")
					return tc.weeklyErr
				},
			}
			err := runMetricsHourWith(context.Background(), io.Discard, t.TempDir(), steps)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if got := strings.Join(calls, ","); got != "snapshot,regime,analyse,weekly" {
				t.Fatalf("steps ran %s, want every step in order", got)
			}
		})
	}
}

// The weekly job is the hour's way of retraining the story-point weights, so an
// hour wired without one is refused before it takes the lock rather than running
// for ever with no retrain.
func TestMetricsHourRefusesStepsWithNoWeeklyJob(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	var calls []string
	steps := fakeHourSteps(&calls, true, nil)
	steps.weekly = nil
	err := runMetricsHourWith(context.Background(), io.Discard, town, steps)
	if err == nil || !strings.Contains(err.Error(), "weekly") {
		t.Fatalf("err = %v, want a refusal naming the weekly job", err)
	}
	if len(calls) != 0 {
		t.Fatalf("steps ran %v, want none before the refusal", calls)
	}
}

// fakeStepClock is the clock the step timing lines are read on. Each fake step
// advances it by the duration the test gives that step, so a line's duration is
// exact and no test sleeps.
type fakeStepClock struct{ at time.Time }

func (c *fakeStepClock) now() time.Time { return c.at }

func (c *fakeStepClock) advance(d time.Duration) { c.at = c.at.Add(d) }

// The hour prints one line per step, in step order, naming the duration the
// injected clock measured. A step that fails still prints its line, because the
// slow hour's record is the timing whatever the outcome.
func TestMetricsHourStepTimes(t *testing.T) {
	t.Parallel()
	errFailed := errors.New("step failed")
	const wantLines = "[town-metrics] snapshot took 1.5s\n" +
		"[town-metrics] regime took 2s\n" +
		"[town-metrics] analyse took 3s\n" +
		"[town-metrics] weekly took 4s\n"
	tests := []struct {
		name                    string
		snapshotErr, analyseErr error
		want                    error
	}{
		{name: "every step succeeds", want: nil},
		{name: "the snapshot fails and still prints its line", snapshotErr: errFailed, want: errFailed},
		{name: "the analysis fails and still prints its line", analyseErr: errFailed, want: errFailed},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clock := &fakeStepClock{at: time.Date(2026, 11, 26, 1, 0, 0, 0, time.UTC)}
			steps := metricsHourSteps{
				now: clock.now,
				snapshot: func(context.Context, io.Writer, string) error {
					clock.advance(1500 * time.Millisecond)
					return tc.snapshotErr
				},
				regime: func(io.Writer, string) error {
					clock.advance(2 * time.Second)
					return nil
				},
				analyse: func(context.Context, io.Writer, string, func(context.Context, string)) (metrics.AnalysisResult, error) {
					clock.advance(3 * time.Second)
					return metrics.AnalysisResult{}, tc.analyseErr
				},
				weekly: func(context.Context, io.Writer, string) error {
					clock.advance(4 * time.Second)
					return nil
				},
			}
			var out bytes.Buffer
			err := runMetricsHourWith(context.Background(), &out, t.TempDir(), steps)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if got := out.String(); got != wantLines {
				t.Fatalf("output = %q, want %q", got, wantLines)
			}
		})
	}
}

// A run that finds the lock held runs no step, so it prints no step line: the
// skipped hour carries no timing it did not measure.
func TestMetricsHourStepTimesLockHeld(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	held, err := metrics.AcquireTownLock(filepath.Join(town, ".runtime", "town-metrics.lock"))
	if err != nil {
		t.Fatalf("hold the lock: %v", err)
	}
	defer held.Release()

	var calls []string
	clock := &fakeStepClock{at: time.Date(2026, 11, 26, 1, 0, 0, 0, time.UTC)}
	steps := fakeHourSteps(&calls, false, nil)
	steps.now = clock.now
	var out bytes.Buffer
	if err := runMetricsHourWith(context.Background(), &out, town, steps); err != nil {
		t.Fatalf("runMetricsHourWith with the lock held: %v", err)
	}
	if strings.Contains(out.String(), " took ") {
		t.Errorf("output = %q, want no step timing line", out.String())
	}
	if len(calls) != 0 {
		t.Errorf("steps ran %v, want none while the lock is held", calls)
	}
}

// writeHourFile writes content at the town-relative path under town.
func writeHourFile(t *testing.T, town, rel, content string) {
	t.Helper()
	path := filepath.Join(town, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The hour records the install receipts into the regime log under the process
// actor, and a second step over the same receipts prints nothing because the
// log holds every event.
func TestRecordInstallRegimeEventsRecordsTheReceipts(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	writeHourFile(t, town, "daemon/install-receipts.jsonl",
		`{"commit":"abc123","event":"installed","ts":"2026-11-10T12:00:00Z"}`+"\n")

	var out bytes.Buffer
	if err := recordInstallRegimeEvents(&out, metrics.OSEnv(town), townMetricsActor); err != nil {
		t.Fatalf("recordInstallRegimeEvents: %v", err)
	}
	if !strings.Contains(out.String(), "recorded 1 install regime events") {
		t.Fatalf("output = %q, want the receipt counted", out.String())
	}
	data, err := os.ReadFile(metrics.RegimeEventsPath(town))
	if err != nil {
		t.Fatalf("reading the record: %v", err)
	}
	if !strings.Contains(string(data), `"actor":"town-metrics"`) || !strings.Contains(string(data), `"after_ref":"abc123"`) {
		t.Fatalf("record = %q, want the install event under the process actor", data)
	}

	out.Reset()
	if err := recordInstallRegimeEvents(&out, metrics.OSEnv(town), townMetricsActor); err != nil {
		t.Fatalf("second recordInstallRegimeEvents: %v", err)
	}
	if out.Len() != 0 {
		t.Fatalf("second step printed %q, want nothing recorded", out.String())
	}
}

// The hour's regime step fails with the wiring error, so the hour is escalated
// rather than reading a town it could not record as clean.
func TestRecordInstallRegimeEventsReturnsTheWiringError(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	err := recordInstallRegimeEvents(&out, metrics.Env{Town: t.TempDir()}, townMetricsActor)
	if err == nil || !strings.Contains(err.Error(), "install regime events") || !strings.Contains(err.Error(), "ReadFile") {
		t.Fatalf("err = %v, want the wiring error under the step's name", err)
	}
}

// A receipts file the hour cannot read fails the step, so the hour exits non-zero,
// and the other receipts still record first.
func TestRecordInstallRegimeEventsReturnsAnUnreadableFileAndRecordsTheRest(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	// A directory where the installer's receipts file would be is a read the
	// host refuses, which is what a broken copy of the file looks like.
	if err := os.MkdirAll(filepath.Join(town, "daemon", "install-receipts.jsonl"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeHourFile(t, town, "daemon/install-om-receipts.jsonl",
		`{"commit":"om987","event":"installed","ts":"2026-11-11T01:30:00Z"}`+"\n")

	var out bytes.Buffer
	err := recordInstallRegimeEvents(&out, metrics.OSEnv(town), townMetricsActor)
	if err == nil || !strings.Contains(err.Error(), "install regime events") || !strings.Contains(err.Error(), "install-receipts.jsonl") {
		t.Fatalf("err = %v, want the unreadable receipts file named under the step's name", err)
	}
	if !strings.Contains(out.String(), "recorded 1 install regime events") {
		t.Fatalf("output = %q, want the readable receipt counted", out.String())
	}
	data, readErr := os.ReadFile(metrics.RegimeEventsPath(town))
	if readErr != nil {
		t.Fatalf("reading the record: %v", readErr)
	}
	if !strings.Contains(string(data), `"after_ref":"om987"`) {
		t.Fatalf("record = %q, want the readable receipt recorded", data)
	}
}

// gt-e4owc8: a history run is one install event after the first hour, none after the second.
func TestMetricsHourRegimeRecordsHistoryRunsOnce(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	if err := (&update.Store{Dir: update.Dir(town)}).AppendHistory(update.State{
		RunID: "run-1", Target: update.Target{SHA: "bbb222", InstalledSHA: "aaa111"},
		Steps: []update.StepRecord{{Name: update.StepInstall, Result: update.ResultOK, EndedAt: time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)}},
	}); err != nil {
		t.Fatalf("seed the update history: %v", err)
	}
	var out bytes.Buffer
	for i := 0; i < 2; i++ {
		if err := hourlyStepsOver(analysisOptions, metrics.OSEnv, nil).regime(&out, town); err != nil {
			t.Fatalf("one hour's regime step: %v", err)
		}
	}
	if got := out.String(); !strings.Contains(got, "recorded 1 applied update regime events (0 already recorded)") ||
		!strings.Contains(got, "recorded 0 applied update regime events (1 already recorded)") {
		t.Errorf("output = %q, want the first hour's count and the second's skip", got)
	}
	data, err := os.ReadFile(metrics.RegimeEventsPath(town))
	if err != nil {
		t.Fatalf("reading the change log: %v", err)
	}
	if got := strings.Count(string(data), `"after_ref":"bbb222"`); got != 1 {
		t.Errorf("events for bbb222 after two hours = %d, want 1: %s", got, data)
	}
}

// gt-e4owc8: an unreadable history fails the step after the receipts record.
func TestMetricsHourRegimeFailsOnAnUnreadableHistory(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	writeHourFile(t, town, "daemon/install-receipts.jsonl",
		`{"commit":"abc123","event":"installed","ts":"2026-11-10T12:00:00Z"}`+"\n")
	// A directory where history.jsonl belongs is a read the host refuses.
	if err := os.MkdirAll(filepath.Join(update.Dir(town), "history.jsonl"), 0o700); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err := hourlyStepsOver(analysisOptions, metrics.OSEnv, nil).regime(&out, town)
	if err == nil || !strings.Contains(err.Error(), "applied run regime events") || !strings.Contains(err.Error(), "history.jsonl") {
		t.Fatalf("regime step err = %v, want the unreadable history named under the step's name", err)
	}
	data, readErr := os.ReadFile(metrics.RegimeEventsPath(town))
	if readErr != nil || !strings.Contains(string(data), `"after_ref":"abc123"`) {
		t.Errorf("change log = %q (read error %v), want the receipt recorded before the history failed", data, readErr)
	}
}

// gt-e4owc8: a record the step cannot write fails it under its own name.
func TestRecordAppliedRunRegimeEventsReturnsTheWiringError(t *testing.T) {
	t.Parallel()
	err := recordAppliedRunRegimeEvents(io.Discard, metrics.Env{Town: t.TempDir()}, t.TempDir(), townMetricsActor)
	if err == nil || !strings.Contains(err.Error(), "applied run regime events") || !strings.Contains(err.Error(), "ReadFile") {
		t.Fatalf("err = %v, want the wiring error under the step's name", err)
	}
}

// analysis fake calls its BeforeRun only when due, as the real analysis does
// after its stamp check, and the dataset fake stands in for the real refresh.
func fakeHourSteps(calls *[]string, due bool, failures []error) metricsHourSteps {
	return metricsHourSteps{
		snapshot: func(context.Context, io.Writer, string) error {
			*calls = append(*calls, "snapshot")
			return nil
		},
		regime: func(io.Writer, string) error {
			*calls = append(*calls, "regime")
			return nil
		},
		dataset: func(context.Context, string) (int, []error) {
			*calls = append(*calls, "dataset")
			return 2, failures
		},
		analyse: func(ctx context.Context, _ io.Writer, _ string, beforeRun func(context.Context, string)) (metrics.AnalysisResult, error) {
			if due {
				beforeRun(ctx, "2026-11-12T00:00:00Z")
			}
			*calls = append(*calls, "analyse")
			return metrics.AnalysisResult{}, nil
		},
		weekly: func(context.Context, io.Writer, string) error {
			*calls = append(*calls, "weekly")
			return nil
		},
	}
}

// TestRefreshDatasets pins a due refresh's duration line, on the hour's clock, after the written count.
func TestRefreshDatasets(t *testing.T) {
	t.Parallel()
	clock := time.Date(2026, 11, 12, 3, 0, 0, 0, time.UTC)
	steps := fakeHourSteps(new([]string), true, nil)
	steps.now = func() time.Time { return clock }
	steps.dataset = func(context.Context, string) (int, []error) {
		clock = clock.Add(1500 * time.Millisecond)
		return 2, nil
	}
	var out bytes.Buffer
	if err := runMetricsHourWith(context.Background(), &out, t.TempDir(), steps); err != nil {
		t.Fatalf("runMetricsHourWith: %v", err)
	}
	if want := "[town-metrics] jev dataset: 2 written\n[town-metrics] jev dataset refresh took 1.5s\n"; !strings.Contains(out.String(), want) {
		t.Errorf("output %q does not contain %q", out.String(), want)
	}
}

// TestRefreshDatasetsCarriesTheTiming pins that the dataset call gets the hour's
// output and clock, so a battery's own timing line reaches the hour's log before
// the refresh's receipt.
func TestRefreshDatasetsCarriesTheTiming(t *testing.T) {
	t.Parallel()
	clock := time.Date(2026, 11, 12, 3, 0, 0, 0, time.UTC)
	steps := fakeHourSteps(new([]string), true, nil)
	steps.now = func() time.Time { return clock }
	steps.dataset = func(ctx context.Context, _ string) (int, []error) {
		timing, ok := datasetTimingFrom(ctx)
		if !ok {
			t.Fatalf("the dataset call carries no timing")
		}
		line := "[town-metrics] battery read at " + timing.now().Format(time.RFC3339) + "\n"
		if _, err := io.WriteString(timing.out, line); err != nil {
			t.Fatalf("write the battery timing line: %v", err)
		}
		return 2, nil
	}
	var out bytes.Buffer
	if err := runMetricsHourWith(context.Background(), &out, t.TempDir(), steps); err != nil {
		t.Fatalf("runMetricsHourWith: %v", err)
	}
	want := "[town-metrics] battery read at 2026-11-12T03:00:00Z\n[town-metrics] jev dataset: 2 written\n"
	if !strings.Contains(out.String(), want) {
		t.Errorf("output %q does not contain %q", out.String(), want)
	}
}

// TestRefreshDatasetsCurrent pins that current datasets print no dataset line at all.
func TestRefreshDatasetsCurrent(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	if err := writeDatasetStamp(filepath.Join(metrics.AnalysisDir(town), datasetStampName), "2026-11-12T00:00:00Z"); err != nil {
		t.Fatalf("seed the dataset stamp: %v", err)
	}
	var out bytes.Buffer
	if err := runMetricsHourWith(context.Background(), &out, town, fakeHourSteps(new([]string), true, nil)); err != nil {
		t.Fatalf("runMetricsHourWith: %v", err)
	}
	if strings.Contains(out.String(), "jev dataset") {
		t.Errorf("output %q prints a dataset line for current datasets", out.String())
	}
}

// On a due hour the dataset is refreshed after the snapshot and before the
// analysis, under the same lock.
func TestMetricsHourRefreshesDatasetBeforeAnalysisWhenDue(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	var calls []string
	var out bytes.Buffer
	if err := runMetricsHourWith(context.Background(), &out, town, fakeHourSteps(&calls, true, nil)); err != nil {
		t.Fatalf("runMetricsHourWith: %v", err)
	}
	want := []string{"snapshot", "regime", "dataset", "analyse", "weekly"}
	if !slices.Equal(calls, want) {
		t.Errorf("steps ran %v, want %v", calls, want)
	}
	if !strings.Contains(out.String(), "[town-metrics] jev dataset: 2 written\n") {
		t.Errorf("output %q does not print the dataset receipt", out.String())
	}
}

// An hour the analysis is not due on does not refresh the datasets. The
// analysis itself still runs, and its own stamp check makes that hour a no-op.
func TestMetricsHourSkipsDatasetOnANotDueHour(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	var calls []string
	var out bytes.Buffer
	if err := runMetricsHourWith(context.Background(), &out, town, fakeHourSteps(&calls, false, nil)); err != nil {
		t.Fatalf("runMetricsHourWith: %v", err)
	}
	want := []string{"snapshot", "regime", "analyse", "weekly"}
	if !slices.Equal(calls, want) {
		t.Errorf("steps ran %v, want %v", calls, want)
	}
	if strings.Contains(out.String(), "jev dataset") {
		t.Errorf("output %q mentions the dataset on a not-due hour", out.String())
	}
}

// A dataset failure is logged on one line, and the analysis still runs and the
// hour still succeeds.
func TestMetricsHourLogsADatasetFailureOnceAndAnalysesStill(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	var calls []string
	var out bytes.Buffer
	failure := errors.New("logtriage.needs_action: battery \"logtriage\" has no labeled rows")
	if err := runMetricsHourWith(context.Background(), &out, town, fakeHourSteps(&calls, true, []error{failure})); err != nil {
		t.Fatalf("a dataset failure failed the hour: %v", err)
	}
	if !slices.Contains(calls, "analyse") {
		t.Errorf("steps ran %v, want the analysis to run after the dataset failure", calls)
	}
	var lines []string
	for line := range strings.SplitSeq(out.String(), "\n") {
		if strings.Contains(line, "has no labeled rows") {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "[town-metrics] jev dataset: ") {
		t.Errorf("failure lines = %q, want exactly one dataset line", lines)
	}
}

// A refresh that had a failure leaves no stamp, so the period's next hour
// exports again rather than leaving the failed pairs stale until the next period.
func TestMetricsHourRetriesTheDatasetRefreshAfterAFailure(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	var calls []string
	failure := errors.New("logtriage.needs_action: battery \"logtriage\" has no labeled rows")
	steps := fakeHourSteps(&calls, true, []error{failure})
	for hour := 1; hour <= 2; hour++ {
		var out bytes.Buffer
		if err := runMetricsHourWith(context.Background(), &out, town, steps); err != nil {
			t.Fatalf("hour %d: %v", hour, err)
		}
		if got := strings.Count(strings.Join(calls, " "), "dataset"); got != hour {
			t.Fatalf("after hour %d the datasets exported %d times, want %d", hour, got, hour)
		}
	}
}

// An unreadable dataset stamp is logged one line and the refresh runs anyway: a
// stamp nobody can read must not leave the datasets stale.
func TestMetricsHourRefreshesDatasetsOnAnUnreadableStamp(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	// A directory where the stamp file goes makes every read of it fail.
	if err := os.MkdirAll(filepath.Join(metrics.AnalysisDir(town), datasetStampName), 0o755); err != nil {
		t.Fatalf("lay out an unreadable stamp: %v", err)
	}
	var calls []string
	var out bytes.Buffer
	if err := runMetricsHourWith(context.Background(), &out, town, fakeHourSteps(&calls, true, nil)); err != nil {
		t.Fatalf("runMetricsHourWith: %v", err)
	}
	if !slices.Contains(calls, "dataset") {
		t.Errorf("steps ran %v, want the refresh despite the unreadable stamp", calls)
	}
	if !strings.Contains(out.String(), "reading the dataset stamp") {
		t.Errorf("output %q does not name the unreadable stamp", out.String())
	}
}

// A dataset stamp that cannot be written is logged and fails nothing else: the
// refresh already ran, and the hour's analysis still runs.
func TestMetricsHourLogsADatasetStampItCannotWrite(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	// A file where the analysis directory goes makes the stamp unreadable and
	// unwritable.
	if err := os.MkdirAll(filepath.Join(town, ".runtime", "metrics"), 0o755); err != nil {
		t.Fatalf("lay out the town runtime: %v", err)
	}
	if err := os.WriteFile(metrics.AnalysisDir(town), []byte("not a directory\n"), 0o644); err != nil {
		t.Fatalf("lay out an unwritable stamp directory: %v", err)
	}
	var calls []string
	var out bytes.Buffer
	if err := runMetricsHourWith(context.Background(), &out, town, fakeHourSteps(&calls, true, nil)); err != nil {
		t.Fatalf("runMetricsHourWith: %v", err)
	}
	if !slices.Contains(calls, "analyse") {
		t.Errorf("steps ran %v, want the analysis after the stamp write failed", calls)
	}
	if !strings.Contains(out.String(), "jev dataset stamp") {
		t.Errorf("output %q does not name the stamp write that failed", out.String())
	}
}

// The refresh runs once a due period, decided by the analysis's own stamp check:
// the analysis is due and fails after the refresh every hour, so the period's
// next hour still finds it due and skips the refresh, and the next period
// exports again. Nothing here stubs the due decision: RunAnalysis reads the
// analysis stamp and beforeRun fires through the real BeforeRun seam.
func TestMetricsHourRefreshesDatasetOnceADuePeriod(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	now := time.Date(2026, 11, 12, 3, 0, 0, 0, time.UTC)
	exports := 0
	steps := metricsHourSteps{
		snapshot: func(context.Context, io.Writer, string) error { return nil },
		regime:   func(io.Writer, string) error { return nil },
		weekly:   func(context.Context, io.Writer, string) error { return nil },
		dataset: func(context.Context, string) (int, []error) {
			exports++
			return 1, nil
		},
		analyse: func(ctx context.Context, out io.Writer, _ string, beforeRun func(context.Context, string)) (metrics.AnalysisResult, error) {
			env := metrics.Env{
				Town:     town,
				Now:      func() time.Time { return now },
				ReadFile: os.ReadFile,
				Run: func(context.Context, []string) ([]byte, error) {
					return nil, errors.New("the analysis must fail before it runs a command")
				},
				RunEnv: func(context.Context, []string, []string) ([]byte, error) {
					return nil, errors.New("the analysis must fail before it runs a command")
				},
			}
			opts := analysisOptions(town)
			// No toolchain and no mango binary: the analysis fails after the
			// refresh, so it never writes its stamp and is due again next hour.
			opts.LookPath = func(string) (string, error) { return "", errors.New("no go toolchain in this test") }
			opts.Extract = func(context.Context, string, string) (string, error) {
				return "", errors.New("the analysis must fail before the extract")
			}
			opts.BeforeRun = beforeRun
			return runMetricsAnalyseResult(ctx, out, env, opts)
		},
	}
	hours := []struct {
		advance time.Duration
		want    int
		why     string
	}{
		{0, 1, "the due hour refreshes the datasets"},
		{time.Hour, 1, "the period's next hour does not refresh again"},
		{25 * time.Hour, 2, "the next period refreshes again"},
	}
	for i, h := range hours {
		now = now.Add(h.advance)
		var out bytes.Buffer
		if err := runMetricsHourWith(context.Background(), &out, town, steps); err == nil {
			t.Fatalf("%s: the hour succeeded though the analysis fails", h.why)
		}
		if exports != h.want {
			t.Fatalf("%s: datasets exported %d times, want %d", h.why, exports, h.want)
		}
		if i == 0 {
			stamp, err := os.ReadFile(filepath.Join(metrics.AnalysisDir(town), datasetStampName))
			if err != nil {
				t.Fatalf("the refresh wrote no dataset stamp: %v", err)
			}
			if period := metrics.DuePeriod(time.Time{}, now, metrics.DailyEvery); !strings.Contains(string(stamp), period) {
				t.Fatalf("dataset stamp %q does not name the due period %s", stamp, period)
			}
		}
	}
}

// footerHourSteps is the hour's steps over a town whose analysis is due, with
// its extract answered by the day's tables the test writes: the fake extract is
// analysisPaths, and every step but the analysis is a stub, so the hour reaches
// the gap check over the real footer reader.
func footerHourSteps(t *testing.T, town string) metricsHourSteps {
	t.Helper()
	writeAnalyseStamp(t, town, analyseNow.Add(-25*time.Hour))
	writeHourFile(t, town, ".runtime/metrics/2026-10-01/landings.csv", "bead,rig,landed_at\r\n")
	return metricsHourSteps{
		snapshot: func(context.Context, io.Writer, string) error { return nil },
		regime:   func(io.Writer, string) error { return nil },
		dataset:  func(context.Context, string) (int, []error) { return 0, nil },
		weekly:   func(context.Context, io.Writer, string) error { return nil },
		analyse: func(ctx context.Context, out io.Writer, town string, beforeRun func(context.Context, string)) (metrics.AnalysisResult, error) {
			opts := analysisPaths(town)
			opts.BeforeRun = beforeRun
			return runMetricsAnalyseResult(ctx, out, fakeAnalyseEnv(t, town), opts)
		},
	}
}

// A day whose extract footer carries a gap fails the hour with the count and
// the first gap named, so the plugin run is recorded as failed; the day's
// tables are still on disk, because the analysis published them before the
// check.
func TestMetricsRunGapsFail(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		gaps string
		want string
	}{
		{
			name: "one gap",
			gaps: `[["bd","bd show --json was refused (HTTP 403)"]]`,
			want: "extract left 1 gap, first: bd: bd show --json was refused (HTTP 403)",
		},
		{
			name: "a gap row that is not a source and a reason",
			gaps: `[["bd"]]`,
			want: "extract left 1 gap, and the first is not a source and a reason",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			writeHourFile(t, town, ".runtime/metrics/2026-10-01/weekly.csv",
				"week,rig,thin,dominant_model\r\n")
			writeHourFile(t, town, ".runtime/metrics/2026-10-01/footer.json",
				`{"rows_read":{"ledger":0,"reviews":0,"beads":0,"usage":0},"rows_dropped":[],"gaps":`+tc.gaps+
					`,"sources_unreadable":[],"model_unknown":0,"stage_stamp_missing_created_at":0,"stage_stamp_missing_dispatched_at":0,"stage_stamp_missing_submitted_at":0}`)

			var out bytes.Buffer
			err := runMetricsHourWith(context.Background(), &out, town, footerHourSteps(t, town))
			if err == nil {
				t.Fatalf("the hour returned no error for a footer with a gap; output %q", out.String())
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %q, want it to name the count and the first gap %q", err, tc.want)
			}
			for _, name := range []string{"landings.csv", "weekly.csv", "footer.json"} {
				if _, statErr := os.Stat(filepath.Join(town, ".runtime", "metrics", "2026-10-01", name)); statErr != nil {
					t.Errorf("%s is not on disk after the failed run: %v", name, statErr)
				}
			}
		})
	}
}

// The gap message counts in the singular for one gap and in the plural above
// it, so an operator reading a failed hour is not told "1 gaps" (gt-mhzci5).
func TestMetricsRunGapsMessage(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		gaps string
		want string
	}{
		{
			name: "one gap",
			gaps: `[["bd","bd show --json was refused (HTTP 403)"]]`,
			want: "extract left 1 gap, first: bd: bd show --json was refused (HTTP 403)",
		},
		{
			name: "two gaps",
			gaps: `[["bd","refused"],["gh","timed out"]]`,
			want: "extract left 2 gaps, first: bd: refused",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			writeHourFile(t, town, ".runtime/metrics/2026-10-01/weekly.csv",
				"week,rig,thin,dominant_model\r\n")
			writeHourFile(t, town, ".runtime/metrics/2026-10-01/footer.json",
				`{"rows_read":{"ledger":0,"reviews":0,"beads":0,"usage":0},"rows_dropped":[],"gaps":`+tc.gaps+
					`,"sources_unreadable":[],"model_unknown":0,"stage_stamp_missing_created_at":0,"stage_stamp_missing_dispatched_at":0,"stage_stamp_missing_submitted_at":0}`)

			err := runMetricsHourWith(context.Background(), io.Discard, town, footerHourSteps(t, town))
			if err == nil {
				t.Fatalf("the hour returned no error for a footer with a gap")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %q, want it to read %q", err, tc.want)
			}
		})
	}
}

// A footer with no gaps leaves the hour running.
func TestMetricsRunGapsClean(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	writeHourFile(t, town, ".runtime/metrics/2026-10-01/weekly.csv",
		"week,rig,thin,dominant_model\r\n")
	writeHourFile(t, town, ".runtime/metrics/2026-10-01/footer.json",
		`{"rows_read":{"ledger":0,"reviews":0,"beads":0,"usage":0},"rows_dropped":[],"gaps":[],"sources_unreadable":[],"model_unknown":0,"stage_stamp_missing_created_at":0,"stage_stamp_missing_dispatched_at":0,"stage_stamp_missing_submitted_at":0}`)
	if err := runMetricsHourWith(context.Background(), io.Discard, town, footerHourSteps(t, town)); err != nil {
		t.Fatalf("the hour failed on a footer with no gaps: %v", err)
	}
}

// A footer the hour cannot read, or cannot find, fails it rather than passing
// the day as gap-free.
func TestMetricsRunGapsFooterErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		footer string
	}{
		{name: "an unreadable footer", footer: "not json"},
		{name: "no footer at all"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			writeHourFile(t, town, ".runtime/metrics/2026-10-01/weekly.csv",
				"week,rig,thin,dominant_model\r\n")
			if tc.footer != "" {
				writeHourFile(t, town, ".runtime/metrics/2026-10-01/footer.json", tc.footer)
			}
			err := runMetricsHourWith(context.Background(), io.Discard, town, footerHourSteps(t, town))
			if err == nil {
				t.Fatalf("the hour passed over a footer it could not read")
			}
			if !strings.Contains(err.Error(), "extract footer:") {
				t.Fatalf("err = %q, want it to name %q", err, "extract footer:")
			}
		})
	}
}

// TestMetricsRunLeavesBoxSearchOff pins the hourly analysis to the box search
// off: the options gt metrics run builds leave BoxSearch false, so no mango
// command runs and the panel's targets is an empty list. The row drives the
// hourly step's real options builder through a fake analysis run, so setting
// BoxSearch true in the hourly run turns it red (gt-ltx5e9).
func TestMetricsRunLeavesBoxSearchOff(t *testing.T) {
	t.Parallel()
	const town = "/town"
	tests := []struct {
		name    string
		options func(string) metrics.AnalysisOptions
	}{
		{name: "hourly", options: analysisOptions},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var (
				calls   int
				gotOpts metrics.AnalysisOptions
			)
			steps := hourlyStepsOver(
				tc.options,
				func(string) metrics.Env { return metrics.Env{} },
				func(_ context.Context, _ io.Writer, _ metrics.Env, opts metrics.AnalysisOptions) (metrics.AnalysisResult, error) {
					calls++
					gotOpts = opts
					return metrics.AnalysisResult{}, nil
				},
			)
			if _, err := steps.analyse(context.Background(), io.Discard, town, func(context.Context, string) {}); err != nil {
				t.Fatalf("the hourly analysis step: %v", err)
			}
			if calls != 1 {
				t.Fatalf("the analysis ran %d times, want once", calls)
			}
			if gotOpts.BoxSearch {
				t.Errorf("BoxSearch = true, want false: the hourly run must keep the box search off")
			}
		})
	}
}
