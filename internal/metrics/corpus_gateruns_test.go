package metrics

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// gateRunsTown is an Env over a town under t.TempDir() that holds each file of
// files by its path under the town root, read through the host's seams.
func gateRunsTown(t *testing.T, files map[string]string) Env {
	t.Helper()
	town := t.TempDir()
	for name, body := range files {
		path := filepath.Join(town, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return Env{Town: town, ReadDir: hostDir, ReadFile: os.ReadFile}
}

func TestCorpusGateRunsTableReadsTheNewestDay(t *testing.T) {
	t.Parallel()
	// The older day's table has another header, so a read of it cannot pass.
	env := gateRunsTown(t, map[string]string{
		".runtime/metrics/2026-12-22/gate_runs.csv": "ts,bead,queue_s\r\n2026-12-22T09:00:00Z,gt-old,9\r\n",
		".runtime/metrics/2026-12-23/gate_runs.csv": "ts,rig,bead,queue_s\r\n2026-12-23T09:00:00Z,gastown,gt-a,1.5\r\n2026-12-23T10:00:00Z,gastown,gt-b,2\r\n",
	})
	header, rows, err := buildGateRunsTable(env)
	wantHeader := []string{"ts", "rig", "bead", "queue_s"}
	wantRows := []Row{
		{"ts": "2026-12-23T09:00:00Z", "rig": "gastown", "bead": "gt-a", "queue_s": "1.5"},
		{"ts": "2026-12-23T10:00:00Z", "rig": "gastown", "bead": "gt-b", "queue_s": "2"},
	}
	if err != nil || !reflect.DeepEqual(header, wantHeader) || !reflect.DeepEqual(rows, wantRows) {
		t.Fatalf("buildGateRunsTable = %v, %v, %v; want %v, %v, nil", header, rows, err, wantHeader, wantRows)
	}
}

func TestCorpusGateRunsTableIgnoresANonDateDirectory(t *testing.T) {
	t.Parallel()
	// latest sorts after the newest date and holds a table of its own: it is not
	// a day, so its row must not come back.
	env := gateRunsTown(t, map[string]string{
		".runtime/metrics/2026-12-23/gate_runs.csv": "ts,bead\r\n2026-12-23T09:00:00Z,gt-a\r\n",
		".runtime/metrics/latest/gate_runs.csv":     "ts,bead\r\n2026-12-24T09:00:00Z,gt-stray\r\n",
	})
	_, rows, err := buildGateRunsTable(env)
	want := []Row{{"ts": "2026-12-23T09:00:00Z", "bead": "gt-a"}}
	if err != nil || !reflect.DeepEqual(rows, want) {
		t.Fatalf("buildGateRunsTable rows = %v, err = %v; want %v, nil", rows, err, want)
	}
}

func TestCorpusGateRunsTableErrorsNamingTheMetricsDirectory(t *testing.T) {
	t.Parallel()
	// Only a non-date directory sits under the metrics directory: no day to read.
	env := gateRunsTown(t, map[string]string{".runtime/metrics/cache/x.json": "{}"})
	root := filepath.Join(env.Town, ".runtime", "metrics")
	_, _, err := buildGateRunsTable(env)
	if err == nil || !strings.Contains(err.Error(), root) {
		t.Fatalf("buildGateRunsTable err = %v; want an error naming %s", err, root)
	}
}

func TestCorpusGateRunsTableCellsFailTheCellRule(t *testing.T) {
	t.Parallel()
	// ts is not a time and cgroup holds a space, so both cells fail their rule and
	// come back empty; the run's other cells and the row itself are kept.
	env := gateRunsTown(t, map[string]string{
		".runtime/metrics/2026-12-23/gate_runs.csv": "ts,run_id,rig,cgroup,num_cpu\r\nnot-a-time,gt-a,gastown,max 100000,4\r\n",
	})
	_, rows, err := buildGateRunsTable(env)
	want := []Row{{"ts": "", "run_id": "gt-a", "rig": "gastown", "cgroup": "", "num_cpu": "4"}}
	if err != nil || !reflect.DeepEqual(rows, want) {
		t.Fatalf("buildGateRunsTable rows = %v, err = %v; want %v, nil", rows, err, want)
	}
}

func TestCorpusGateRunsTableRefusesAFailedRead(t *testing.T) {
	t.Parallel()
	denied := errors.New("permission denied")
	cases := map[string]struct {
		body string
		hurt func(env *Env)
	}{
		"list":    {body: "ts\r\n", hurt: func(env *Env) { env.ReadDir = func(string) ([]DirEntry, error) { return nil, denied } }},
		"read":    {body: "ts\r\n", hurt: func(env *Env) { env.ReadFile = func(string) ([]byte, error) { return nil, denied } }},
		"unwired": {body: "ts\r\n", hurt: func(env *Env) { env.ReadFile = nil }},
		"empty":   {body: ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := gateRunsTown(t, map[string]string{".runtime/metrics/2026-12-23/gate_runs.csv": tc.body})
			if tc.hurt != nil {
				tc.hurt(&env)
			}
			if _, _, err := buildGateRunsTable(env); err == nil {
				t.Fatalf("buildGateRunsTable(%s) err = nil; want a refusal", name)
			}
		})
	}
}

// publishCorpusGateRuns publishes the header and rows of the newest day's gate_runs.csv as gate-runs.csv.
func TestCorpusGateRunsPublishWritesTheBuiltTable(t *testing.T) {
	t.Parallel()
	env := gateRunsTown(t, map[string]string{
		".runtime/metrics/2026-12-23/gate_runs.csv": "ts,rig,bead,queue_s\r\n2026-12-23T09:00:00Z,gastown,gt-a,1.5\r\n",
	})
	dir := t.TempDir()
	if err := publishCorpusGateRuns(env, dir); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "gate-runs.csv"))
	if want := "ts,rig,bead,queue_s\r\n2026-12-23T09:00:00Z,gastown,gt-a,1.5\r\n"; err != nil || string(got) != want {
		t.Errorf("gate-runs.csv = %q, %v; want %q", got, err, want)
	}
}

// A town with no day holding gate_runs.csv fails the build, so the stale file is removed.
func TestCorpusGateRunsPublishRemovesAStaleFileWhenThereIsNoDay(t *testing.T) {
	t.Parallel()
	env := gateRunsTown(t, map[string]string{".runtime/metrics/cache/x.json": "{}"})
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "gate-runs.csv"), []byte("ts\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := publishCorpusGateRuns(env, dir); err == nil {
		t.Fatal("publishCorpusGateRuns = nil, want an error for the town with no day")
	}
	if _, err := os.Lstat(filepath.Join(dir, "gate-runs.csv")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("gate-runs.csv: %v; want the stale file removed", err)
	}
}

// corpusPublishers holds exactly one gate-runs.csv entry, so RunAnalysis publishes the table once.
func TestCorpusGateRunsPublishIsOneCorpusPublisherEntry(t *testing.T) {
	t.Parallel()
	n := 0
	for _, p := range corpusPublishers() {
		if p.Name == "gate-runs.csv" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("corpusPublishers() has %d gate-runs.csv entries, want 1", n)
	}
}
