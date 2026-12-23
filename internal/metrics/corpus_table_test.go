package metrics

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The file keeps the columns ScrubbedColumn does not name, in order.
func TestCorpusTableDropsTheScrubbedColumns(t *testing.T) {
	t.Parallel()
	dir, name := t.TempDir(), "corpus.csv"
	header := []string{"snap_config_x", "bead", "snap_host_cpu_name", "snap_host_cpu_idle_pct"}
	rows := []Row{{"snap_config_x": "c", "bead": "gt-1", "snap_host_cpu_name": "p", "snap_host_cpu_idle_pct": "0.5"}}
	if err := publishCorpusTable(dir, name, header, rows); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, name))
	if want := "bead,snap_host_cpu_idle_pct\r\ngt-1,0.5\r\n"; err != nil || string(got) != want {
		t.Errorf("%s = %q, %v; want %q", name, got, err, want)
	}
}

// An empty directory at the target is one rename refuses and removal takes.
func TestCorpusTableRemovesAPreviousRunsEntry(t *testing.T) {
	t.Parallel()
	dir, name := t.TempDir(), "corpus.csv"
	stale := filepath.Join(dir, name)
	if err := os.Mkdir(stale, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := publishCorpusTable(dir, name, []string{"bead"}, []Row{{"bead": "gt-1"}}); err == nil {
		t.Fatal("publishCorpusTable = nil, want the publish error")
	}
	if _, err := os.Lstat(stale); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s: %v; want the stale entry removed", name, err)
	}
}

// A table with no rows is its header line alone.
func TestCorpusTableWritesTheHeaderAloneForNoRows(t *testing.T) {
	t.Parallel()
	dir, name := t.TempDir(), "corpus.csv"
	if err := publishCorpusTable(dir, name, []string{"bead", "snap_config_x"}, nil); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, name))
	if want := "bead\r\n"; err != nil || string(got) != want {
		t.Errorf("%s = %q, %v; want %q", name, got, err, want)
	}
}

// A non-empty directory cannot be removed, so its error is joined; a missing entry is not an error.
func TestCorpusTableJoinsOnlyAFailedRemoval(t *testing.T) {
	t.Parallel()
	held := t.TempDir()
	if err := os.MkdirAll(filepath.Join(held, "corpus.csv", "held"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		dir    string
		joined bool
	}{{held, true}, {filepath.Join(t.TempDir(), "missing"), false}} {
		err := publishCorpusTable(tc.dir, "corpus.csv", []string{"bead"}, []Row{{"bead": "gt-1"}})
		if err == nil || strings.Contains(err.Error(), "could not be removed") != tc.joined {
			t.Errorf("publishCorpusTable in %s = %v, want the removal error joined: %t", tc.dir, err, tc.joined)
		}
	}
}

// publishCorpusBuilt publishes the header and rows its build returns as the named file.
func TestCorpusTablePublishBuiltWritesTheBuiltTable(t *testing.T) {
	t.Parallel()
	dir, name := t.TempDir(), "corpus.csv"
	build := func() ([]string, []Row, error) {
		return []string{"bead", "snap_queue_open"}, []Row{{"bead": "gt-1", "snap_queue_open": "3"}}, nil
	}
	if err := publishCorpusBuilt(dir, name, build); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, name))
	if want := "bead,snap_queue_open\r\ngt-1,3\r\n"; err != nil || string(got) != want {
		t.Errorf("%s = %q, %v; want %q", name, got, err, want)
	}
}

// A failed build returns its error and removes the file a previous run left.
func TestCorpusTablePublishBuiltRemovesAStaleFileWhenTheBuildFails(t *testing.T) {
	t.Parallel()
	dir, name := t.TempDir(), "corpus.csv"
	if err := os.WriteFile(filepath.Join(dir, name), []byte("bead\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	buildErr := errors.New("build failed")
	build := func() ([]string, []Row, error) { return nil, nil, buildErr }
	if err := publishCorpusBuilt(dir, name, build); !errors.Is(err, buildErr) {
		t.Fatalf("publishCorpusBuilt = %v, want the build error", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s: %v; want the stale file removed", name, err)
	}
}

// A failed build whose stale entry cannot be removed returns the build error joined with the removal error.
func TestCorpusTablePublishBuiltJoinsTheBuildAndRemovalErrors(t *testing.T) {
	t.Parallel()
	dir, name := t.TempDir(), "corpus.csv"
	if err := os.MkdirAll(filepath.Join(dir, name, "held"), 0o755); err != nil {
		t.Fatal(err)
	}
	buildErr := errors.New("build failed")
	build := func() ([]string, []Row, error) { return nil, nil, buildErr }
	if err := publishCorpusBuilt(dir, name, build); !errors.Is(err, buildErr) || !strings.Contains(err.Error(), "the old file could not be removed") {
		t.Errorf("publishCorpusBuilt = %v, want the build error and the removal error", err)
	}
}

// publishCorpus calls each table once, in list order, with the env and dir given.
func TestCorpusTableCallsEachPublisherInOrder(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var calls []string
	list := []corpusPublisher{
		{Name: "first", Publish: func(env Env, d string) error { calls = append(calls, "first "+env.Town+" "+d); return nil }},
		{Name: "second", Publish: func(env Env, d string) error { calls = append(calls, "second "+env.Town+" "+d); return nil }},
	}
	publishCorpus(Env{Town: "town-a"}, dir, func(string, ...any) {}, list)
	if want := []string{"first town-a " + dir, "second town-a " + dir}; !slices.Equal(calls, want) {
		t.Errorf("publishers called %q, want %q", calls, want)
	}
}

// A failed table is one report line naming it, and the table after it still runs.
func TestCorpusTableFailureIsOneLineAndTheNextStillRuns(t *testing.T) {
	t.Parallel()
	ran := false
	var reported []string
	list := []corpusPublisher{
		{Name: "bad", Publish: func(Env, string) error { return errors.New("disk full") }},
		{Name: "good", Publish: func(Env, string) error { ran = true; return nil }},
	}
	publishCorpus(Env{}, t.TempDir(), func(f string, a ...any) { reported = append(reported, fmt.Sprintf(f, a...)) }, list)
	want := "analyse: bad not published, the other outputs are: disk full"
	if !ran || !slices.Equal(reported, []string{want}) {
		t.Errorf("ran = %t, report = %q; want the next table run and one line %q", ran, reported, want)
	}
}

// CorpusTableNames names each corpusPublishers table in list order, and a caller's edit to the
// returned slice does not reach the next call.
func TestCorpusTableNamesMatchesThePublishersAndIsAFreshSlice(t *testing.T) {
	t.Parallel()
	var want []string
	for _, p := range corpusPublishers() {
		want = append(want, p.Name)
	}
	got := CorpusTableNames()
	if !slices.Equal(got, want) {
		t.Fatalf("CorpusTableNames() = %q, want %q", got, want)
	}
	got[0] = "edited"
	if again := CorpusTableNames(); !slices.Equal(again, want) {
		t.Errorf("CorpusTableNames() after an edit = %q, want %q", again, want)
	}
}

// RunAnalysis with the real empty list publishes the stamp.
func TestCorpusTableRunAnalysisWithNoTablesPublishesTheStamp(t *testing.T) {
	t.Parallel()
	town, dayDir := analysisTown(t)
	env, _ := analysisEnv(t, town, dayDir, nil)
	res, err := RunAnalysis(context.Background(), env, analysisOptions(town))
	if err != nil {
		t.Fatalf("RunAnalysis: %v", err)
	}
	if _, err := os.Stat(filepath.Join(res.Dir, stampName)); err != nil {
		t.Errorf("stamp: %v", err)
	}
}

// RunAnalysis calls each AnalysisOptions.CorpusPublishers table once, in order, before the
// stamp exists; a failed one is one line naming it and the stamp still publishes.
func TestCorpusTableRunAnalysisPublishesTheListBeforeTheStamp(t *testing.T) {
	t.Parallel()
	town, dayDir := analysisTown(t)
	env, _ := analysisEnv(t, town, dayDir, nil)
	opts := analysisOptions(town)
	var reported, calls []string
	opts.Reportf = func(f string, a ...any) { reported = append(reported, fmt.Sprintf(f, a...)) }
	fake := func(name string, err error) corpusPublisher {
		return corpusPublisher{Name: name, Publish: func(_ Env, d string) error {
			calls = append(calls, name+" "+d)
			if _, statErr := os.Stat(filepath.Join(d, stampName)); statErr == nil {
				t.Errorf("%s ran after the stamp was published", name)
			}
			return err
		}}
	}
	opts.CorpusPublishers = func() []corpusPublisher {
		return []corpusPublisher{fake("fake-ok", nil), fake("fake-bad", errors.New("disk full"))}
	}
	res, err := RunAnalysis(context.Background(), env, opts)
	if err != nil {
		t.Fatalf("RunAnalysis: %v", err)
	}
	if want := []string{"fake-ok " + res.Dir, "fake-bad " + res.Dir}; !slices.Equal(calls, want) {
		t.Errorf("publishers called %q, want %q", calls, want)
	}
	fakeLines := slices.DeleteFunc(reported, func(l string) bool { return !strings.Contains(l, "fake-") })
	if want := []string{"analyse: fake-bad not published, the other outputs are: disk full"}; !slices.Equal(fakeLines, want) {
		t.Errorf("report lines naming the fake tables = %q, want %q", fakeLines, want)
	}
	if _, err := os.Stat(filepath.Join(res.Dir, stampName)); err != nil {
		t.Errorf("stamp: %v", err)
	}
}

// The marker lists each failed table as its name, a tab and the first line of its error, in list order.
func TestCorpusTableMarkerListsEachFailedTableWithItsFirstErrorLine(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	list := []corpusPublisher{
		{Name: "first.csv", Publish: func(Env, string) error { return errors.New("disk full\nsee the log") }},
		{Name: "good.csv", Publish: func(Env, string) error { return nil }},
		{Name: "last.csv", Publish: func(Env, string) error { return errors.New("bad row") }},
	}
	publishCorpus(Env{}, dir, func(string, ...any) {}, list)
	got, err := os.ReadFile(filepath.Join(dir, corpusFailedName))
	if want := "first.csv\tdisk full\nlast.csv\tbad row\n"; err != nil || string(got) != want {
		t.Errorf("%s = %q, %v; want %q", corpusFailedName, got, err, want)
	}
}

// A marker a previous run left is removed once every table publishes.
func TestCorpusTableMarkerIsRemovedWhenEveryTableSucceeds(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	stale := filepath.Join(dir, corpusFailedName)
	if err := os.WriteFile(stale, []byte("old.csv\tdisk full\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	list := []corpusPublisher{{Name: "good.csv", Publish: func(Env, string) error { return nil }}}
	publishCorpus(Env{}, dir, func(string, ...any) {}, list)
	if _, err := os.Lstat(stale); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s: %v; want the stale marker removed", corpusFailedName, err)
	}
}

// When every table fails, the marker names all of them in list order.
func TestCorpusTableMarkerNamesEveryTableWhenEveryTableFails(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	list := []corpusPublisher{
		{Name: "a.csv", Publish: func(Env, string) error { return errors.New("no") }},
		{Name: "b.csv", Publish: func(Env, string) error { return errors.New("also no") }},
	}
	publishCorpus(Env{}, dir, func(string, ...any) {}, list)
	got, err := os.ReadFile(filepath.Join(dir, corpusFailedName))
	if want := "a.csv\tno\nb.csv\talso no\n"; err != nil || string(got) != want {
		t.Errorf("%s = %q, %v; want %q", corpusFailedName, got, err, want)
	}
}

// A marker that cannot be written is one report line, and publishCorpus still returns.
func TestCorpusTableMarkerReportsAnUnwritableMarkerAndReturns(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, corpusFailedName, "held"), 0o755); err != nil {
		t.Fatal(err)
	}
	list := []corpusPublisher{{Name: "bad.csv", Publish: func(Env, string) error { return errors.New("disk full") }}}
	var reported []string
	publishCorpus(Env{}, dir, func(f string, a ...any) { reported = append(reported, fmt.Sprintf(f, a...)) }, list)
	if n := strings.Count(strings.Join(reported, "\n"), "analyse: corpus-failed.txt not written, "); n != 1 {
		t.Errorf("report lines = %q, want one line that %s was not written", reported, corpusFailedName)
	}
}

// A marker that cannot be removed, with every table publishing, is one report line.
func TestCorpusTableMarkerReportsAnUnremovableMarkerWhenEveryTableSucceeds(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, corpusFailedName, "held"), 0o755); err != nil {
		t.Fatal(err)
	}
	list := []corpusPublisher{{Name: "good.csv", Publish: func(Env, string) error { return nil }}}
	var reported []string
	publishCorpus(Env{}, dir, func(f string, a ...any) { reported = append(reported, fmt.Sprintf(f, a...)) }, list)
	if len(reported) != 1 || !strings.HasPrefix(reported[0], "analyse: corpus-failed.txt not written, ") {
		t.Errorf("report lines = %q, want one line that %s was not written", reported, corpusFailedName)
	}
}

// corpusPublishers holds the daemon events table exactly once, and its Publish leaves daemon-events.csv
// in the directory with the header buildDaemonEventsTable returns.
func TestCorpusTableListHoldsDaemonEvents(t *testing.T) {
	t.Parallel()
	var entries []corpusPublisher
	for _, p := range corpusPublishers() {
		if p.Name == "daemon-events.csv" {
			entries = append(entries, p)
		}
	}
	if len(entries) != 1 {
		t.Fatalf("corpusPublishers() holds %d daemon-events.csv entries, want 1", len(entries))
	}
	const line = "2026/12/23 07:12:00 spec_dispatch: dispatched: gt-abc123: slung to gastown/furiosa on seat-3 (sonnet)"
	dir := t.TempDir()
	if err := entries[0].Publish(daemonEventsEnv(line), dir); err != nil {
		t.Fatal(err)
	}
	header, _, err := buildDaemonEventsTable(daemonEventsEnv(line))
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "daemon-events.csv"))
	if want := strings.Join(header, ",") + "\r\n"; err != nil || !strings.HasPrefix(string(got), want) {
		t.Errorf("daemon-events.csv = %q, %v; want it to start with the header %q", got, err, want)
	}
}
