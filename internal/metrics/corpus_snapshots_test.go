package metrics

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// snapshotsEnv is an Env whose snapshot log holds the given lines.
func snapshotsEnv(lines ...string) Env {
	path := SnapshotPath("/town")
	return Env{Town: "/town", ReadFile: func(name string) ([]byte, error) {
		if name != path {
			return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
		}
		return []byte(strings.Join(lines, "\n") + "\n"), nil
	}}
}

func TestCorpusSnapshotsOneRowPerRecordOverTheSortedUnionOfColumns(t *testing.T) {
	t.Parallel()
	header, rows, err := buildSnapshotsTable(snapshotsEnv(
		`{"v":1,"ts":"2026-12-23T10:00:00Z","placement":{"dolt":"mac"},"errors":[{"group":"queue","error":"timeout"}],"host":{"cpu_idle_pct":12.5}}`,
		`{"v":1,"ts":"2026-12-23T11:00:00Z","errors":[],"queue":{"open":3}}`,
	))
	wantHeader := []string{"ts", "snap_host_cpu_idle_pct", "snap_place_dolt", "snap_queue_open"}
	want := []Row{
		{"ts": "2026-12-23T10:00:00Z", "snap_host_cpu_idle_pct": "12.5", "snap_place_dolt": "mac", "snap_queue_open": ""},
		{"ts": "2026-12-23T11:00:00Z", "snap_host_cpu_idle_pct": "", "snap_place_dolt": "", "snap_queue_open": "3"},
	}
	if err != nil || !slices.Equal(header, wantHeader) || len(rows) != len(want) {
		t.Fatalf("header %v, %d rows, err %v; want %v and %d rows", header, len(rows), err, wantHeader, len(want))
	}
	for i := range want {
		if !maps.Equal(rows[i], want[i]) {
			t.Errorf("row %d = %v, want %v", i, rows[i], want[i])
		}
	}
}

// A ts that is not a time and a sentence in a string column are emptied; a number, a bool and a hash pass.
func TestCorpusSnapshotsCellsEmptyTheSentenceAndTheBadTimeOnly(t *testing.T) {
	t.Parallel()
	_, rows, err := buildSnapshotsTable(snapshotsEnv(
		`{"v":1,"ts":"not a time","placement":{"dolt":"a sentence with spaces"},"host":{"cpu_idle_pct":12.5,"ok":true,"commit":"9f3c2ab"}}`,
	))
	want := Row{"ts": "", "snap_place_dolt": "", "snap_host_cpu_idle_pct": "12.5", "snap_host_ok": "true", "snap_host_commit": "9f3c2ab"}
	if err != nil || len(rows) != 1 || !maps.Equal(rows[0], want) {
		t.Fatalf("rows = %v, err = %v; want one row %v", rows, err, want)
	}
}

func TestCorpusSnapshotsSkipsALineThatDoesNotDecode(t *testing.T) {
	t.Parallel()
	_, rows, err := buildSnapshotsTable(snapshotsEnv(
		`{"v":1,"ts":"2026-12-23T10:00:00Z","host":{"cpu_idle_pct":12.5}`,
		`{"v":1,"ts":"2026-12-23T11:00:00Z","host":{"cpu_idle_pct":40}}`,
	))
	if err != nil || len(rows) != 1 || rows[0]["ts"] != "2026-12-23T11:00:00Z" {
		t.Fatalf("rows = %v, err = %v; want only the 11:00 snapshot", rows, err)
	}
}

func TestCorpusSnapshotsNoLineDecodingIsAnErrorNamingTheFile(t *testing.T) {
	t.Parallel()
	_, _, err := buildSnapshotsTable(snapshotsEnv("not json", `{"ts": `))
	if path := SnapshotPath("/town"); err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("err = %v, want an error naming %s", err, path)
	}
}

func TestCorpusSnapshotsMissingLogIsAnErrorNamingTheFile(t *testing.T) {
	t.Parallel()
	missing := Env{Town: "/town", ReadFile: func(name string) ([]byte, error) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}}
	_, _, err := buildSnapshotsTable(missing)
	if path := SnapshotPath("/town"); err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("err = %v, want an error naming %s", err, path)
	}
}

// A town with a snapshot log publishes the built header and rows as snapshots.csv.
func TestCorpusPublishSnapshotsWritesTheBuiltTable(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	env := snapshotsEnv(`{"v":1,"ts":"2026-12-23T10:00:00Z","queue":{"open":3}}`)
	if err := publishCorpusSnapshots(env, dir); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "snapshots.csv"))
	if want := "ts,snap_queue_open\r\n2026-12-23T10:00:00Z,3\r\n"; err != nil || string(got) != want {
		t.Errorf("snapshots.csv = %q, %v; want %q", got, err, want)
	}
}

// A failed build returns its error and removes the snapshots.csv a previous run left.
func TestCorpusPublishSnapshotsRemovesAStaleFileWhenTheBuildFails(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	stale := filepath.Join(dir, "snapshots.csv")
	if err := os.WriteFile(stale, []byte("ts\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := publishCorpusSnapshots(snapshotsEnv(), dir); err == nil || !strings.Contains(err.Error(), "no line decodes") {
		t.Fatalf("publishCorpusSnapshots = %v, want the build error", err)
	}
	if _, err := os.Lstat(stale); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("snapshots.csv: %v; want the stale file removed", err)
	}
}

// A failed build whose stale file cannot be removed returns both causes.
func TestCorpusPublishSnapshotsJoinsTheBuildAndRemovalErrors(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "snapshots.csv", "held"), 0o755); err != nil {
		t.Fatal(err)
	}
	err := publishCorpusSnapshots(snapshotsEnv(), dir)
	if err == nil || !strings.Contains(err.Error(), "no line decodes") || !strings.Contains(err.Error(), "the old file could not be removed") {
		t.Errorf("publishCorpusSnapshots = %v, want the build error and the removal error", err)
	}
}

// The config and host name columns never reach the published file.
func TestCorpusPublishSnapshotsDropsTheScrubbedColumns(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	env := snapshotsEnv(`{"v":1,"ts":"2026-12-23T10:00:00Z","config":{"x":"c"},"host":{"cpu_a_name":"p","cpu_idle_pct":12.5}}`)
	if err := publishCorpusSnapshots(env, dir); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "snapshots.csv"))
	if want := "ts,snap_host_cpu_idle_pct\r\n2026-12-23T10:00:00Z,12.5\r\n"; err != nil || string(got) != want {
		t.Errorf("snapshots.csv = %q, %v; want %q", got, err, want)
	}
}
