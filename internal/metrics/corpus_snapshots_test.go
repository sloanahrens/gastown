package metrics

import (
	"io/fs"
	"maps"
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
