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

// RunAnalysis with the real empty list publishes the stamp and reports no corpus table.
func TestCorpusTableRunAnalysisWithNoTablesPublishesTheStamp(t *testing.T) {
	t.Parallel()
	town, dayDir := analysisTown(t)
	env, _ := analysisEnv(t, town, dayDir, nil)
	opts := analysisOptions(town)
	var reported []string
	opts.Reportf = func(f string, a ...any) { reported = append(reported, fmt.Sprintf(f, a...)) }
	res, err := RunAnalysis(context.Background(), env, opts)
	if err != nil {
		t.Fatalf("RunAnalysis: %v", err)
	}
	if _, err := os.Stat(filepath.Join(res.Dir, stampName)); err != nil {
		t.Errorf("stamp: %v", err)
	}
	if i := slices.IndexFunc(reported, func(l string) bool { return strings.Contains(l, "not published") }); i >= 0 {
		t.Errorf("RunAnalysis reported %q, want no corpus table reported", reported[i])
	}
}
