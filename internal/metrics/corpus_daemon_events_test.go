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
	"time"
)

// TestCorpusDaemonEventRowOneRowPerForm asserts one row per line of each form, read in a zone that is not UTC, with ts in UTC.
func TestCorpusDaemonEventRowOneRowPerForm(t *testing.T) {
	t.Parallel()
	loc := time.FixedZone("test", -6*3600)
	const ts = "2026-12-23T13:12:00Z"
	for line, want := range map[string]Row{
		"2026/12/23 07:12:00 spec_dispatch: dispatched: gt-abc123: slung to gastown/furiosa on seat-3 (sonnet)":                 {"ts": ts, "kind": "slung", "rig": "gastown", "bead": "gt-abc123", "detail": "seat-3"},
		"2026/12/23 07:12:00 spec_dispatch: refused: gt-abc123: spec lint refused: constraints: no size line":                   {"ts": ts, "kind": "refused", "rig": "", "bead": "gt-abc123", "detail": "constraints"},
		"2026/12/23 07:12:00 landing_worker: gastown: gt-abc123: landed 5e6f7a8b on main (bf78fba6)":                            {"ts": ts, "kind": "landed", "rig": "gastown", "bead": "gt-abc123", "detail": ""},
		"2026/12/23 07:12:00 landing_worker: gastown: red-main: status: main RED at 5e6f7a8b (2 failing)":                       {"ts": ts, "kind": "red_main", "rig": "gastown", "bead": "", "detail": "RED"},
		"2026/12/23 07:12:00 landing_worker: gastown: post-land: green at 5e6f7a8b (landed by gt-abc123): make gate passed":     {"ts": ts, "kind": "post_land", "rig": "gastown", "bead": "gt-abc123", "detail": "green"},
		"2026/12/23 07:12:00 sandbox seat end gastown/toast: deleted its sandbox at submission, its bead gt-hook waits to land": {"ts": ts, "kind": "seat_end", "rig": "gastown", "bead": "gt-hook", "detail": ""},
	} {
		if got, ok := daemonEventRow(line, loc); !ok || !maps.Equal(got, want) {
			t.Fatalf("daemonEventRow(%q) = %v, %v; want %v, true", line, got, ok, want)
		}
	}
}

// TestCorpusDaemonEventRowCellsDropStrayToken asserts a slung line whose seat token holds a quote and a semicolon keeps its clean rig and bead and empties the detail cell.
func TestCorpusDaemonEventRowCellsDropStrayToken(t *testing.T) {
	t.Parallel()
	loc := time.FixedZone("test", -6*3600)
	const line = "2026/12/23 07:12:00 spec_dispatch: dispatched: gt-abc123: slung to gastown/furiosa on seat'3;"
	want := Row{"ts": "2026-12-23T13:12:00Z", "kind": "slung", "rig": "gastown", "bead": "gt-abc123", "detail": ""}
	if got, ok := daemonEventRow(line, loc); !ok || !maps.Equal(got, want) {
		t.Fatalf("daemonEventRow(%q) = %v, %v; want %v, true", line, got, ok, want)
	}
}

// TestCorpusDaemonEventRowRefusesUnrecognized asserts a line matching no form, or with no leading timestamp, is no row.
func TestCorpusDaemonEventRowRefusesUnrecognized(t *testing.T) {
	t.Parallel()
	loc := time.FixedZone("test", -6*3600)
	for _, line := range []string{"2026/12/23 07:12:00 landing_worker: gastown: tier_sweep: sweep started 5e6f7a8b (bullet)", "spec_dispatch: dispatched: gt-abc123: slung to gastown/furiosa on seat-3 (sonnet)"} {
		if got, ok := daemonEventRow(line, loc); ok {
			t.Fatalf("daemonEventRow(%q) = %v, true; want no row", line, got)
		}
	}
}

// TestCorpusDaemonEventRowMoreHeaderAndKeys asserts the header is ts,kind,rig,bead,detail and every form's row has exactly those keys.
func TestCorpusDaemonEventRowMoreHeaderAndKeys(t *testing.T) {
	t.Parallel()
	header := daemonEventsHeader()
	if got := strings.Join(header, ","); got != "ts,kind,rig,bead,detail" {
		t.Fatalf("daemonEventsHeader() = %q; want ts,kind,rig,bead,detail", got)
	}
	want := slices.Sorted(slices.Values(header))
	for line := range moreDaemonEventForms() {
		got, ok := daemonEventRow(line, time.UTC)
		if !ok || !slices.Equal(slices.Sorted(maps.Keys(got)), want) {
			t.Fatalf("daemonEventRow(%q) = %v, %v; want exactly the header keys %v", line, got, ok, header)
		}
	}
}

// TestCorpusDaemonEventRowMoreFreeTextStaysOut asserts no cell of a form's row holds a word of that line's own free text, the part of the message the parser drops.
func TestCorpusDaemonEventRowMoreFreeTextStaysOut(t *testing.T) {
	t.Parallel()
	for line, words := range moreDaemonEventForms() {
		got, ok := daemonEventRow(line, time.UTC)
		if !ok {
			t.Fatalf("daemonEventRow(%q) = %v, false; want a row", line, got)
		}
		for _, word := range words {
			for key, cell := range got {
				if strings.Contains(cell, word) {
					t.Fatalf("daemonEventRow(%q)[%q] = %q holds free-text word %q", line, key, cell, word)
				}
			}
		}
	}
}

// daemonEventsEnv is an Env whose daemon log holds the given lines.
func daemonEventsEnv(lines ...string) Env {
	files := map[string][]byte{daemonLogPath("/town"): []byte(strings.Join(lines, "\n") + "\n")}
	return Env{Town: "/town", ReadFile: func(name string) ([]byte, error) {
		data, ok := files[name]
		if !ok {
			return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
		}
		return data, nil
	}}
}

// TestCorpusDaemonEventsTableRowsInLogOrder asserts a log of three recognized lines and two that match none builds the daemon events header and the three rows, in the log's order.
func TestCorpusDaemonEventsTableRowsInLogOrder(t *testing.T) {
	t.Parallel()
	recognized := []string{
		"2026/12/23 07:12:00 spec_dispatch: dispatched: gt-abc123: slung to gastown/furiosa on seat-3 (sonnet)",
		"2026/12/23 07:14:00 landing_worker: gastown: gt-abc123: landed 5e6f7a8b on main (bf78fba6)",
		"2026/12/23 07:16:00 landing_worker: gastown: red-main: status: main RED at 5e6f7a8b (2 failing)",
	}
	header, rows, err := buildDaemonEventsTable(daemonEventsEnv(recognized[0], "2026/12/23 07:15:00 scheduler: tick: nothing to do", recognized[1], "heartbeat ok", recognized[2]))
	if err != nil || !slices.Equal(header, daemonEventsHeader()) || len(rows) != len(recognized) {
		t.Fatalf("header %v, %d rows, err %v; want %v and %d rows", header, len(rows), err, daemonEventsHeader(), len(recognized))
	}
	for i, line := range recognized {
		want, _ := daemonEventRow(line, time.Local)
		if !maps.Equal(rows[i], want) {
			t.Errorf("row %d = %v, want %v", i, rows[i], want)
		}
	}
}

// TestCorpusDaemonEventsTableMissingLogIsAnErrorNamingTheFile asserts a town with no daemon log builds no table and an error naming the log.
func TestCorpusDaemonEventsTableMissingLogIsAnErrorNamingTheFile(t *testing.T) {
	t.Parallel()
	missing := Env{Town: "/town", ReadFile: func(name string) ([]byte, error) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}}
	_, rows, err := buildDaemonEventsTable(missing)
	if path := daemonLogPath("/town"); err == nil || rows != nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("rows = %v, err = %v; want no rows and an error naming %s", rows, err, path)
	}
}

// A town with a daemon log publishes the built header and rows as daemon-events.csv. The log is read in
// time.Local, so the expected ts is the row daemonEventRow reads in time.Local.
func TestCorpusPublishDaemonEventsWritesTheBuiltTable(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	const line = "2026/12/23 07:12:00 spec_dispatch: dispatched: gt-abc123: slung to gastown/furiosa on seat-3 (sonnet)"
	if err := publishCorpusDaemonEvents(daemonEventsEnv(line), dir); err != nil {
		t.Fatal(err)
	}
	row, _ := daemonEventRow(line, time.Local)
	got, err := os.ReadFile(filepath.Join(dir, "daemon-events.csv"))
	if want := "ts,kind,rig,bead,detail\r\n" + row["ts"] + ",slung,gastown,gt-abc123,seat-3\r\n"; err != nil || string(got) != want {
		t.Errorf("daemon-events.csv = %q, %v; want %q", got, err, want)
	}
}

// A failed build returns its error and removes the daemon-events.csv a previous run left.
func TestCorpusPublishDaemonEventsRemovesAStaleFileWhenTheBuildFails(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	stale := filepath.Join(dir, "daemon-events.csv")
	if err := os.WriteFile(stale, []byte("ts\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	missing := Env{Town: "/town", ReadFile: func(name string) ([]byte, error) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}}
	if err := publishCorpusDaemonEvents(missing, dir); err == nil || !strings.Contains(err.Error(), daemonLogPath("/town")) {
		t.Fatalf("publishCorpusDaemonEvents = %v, want an error naming %s", err, daemonLogPath("/town"))
	}
	if _, err := os.Lstat(stale); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("daemon-events.csv: %v; want the stale file removed", err)
	}
}

// moreDaemonEventForms is one line per form the parser recognises, each with the words of its free text: the message tail no cell may keep.
func moreDaemonEventForms() map[string][]string {
	return map[string][]string{
		"2026/12/23 07:12:00 spec_dispatch: dispatched: gt-abc123: slung to gastown/furiosa on seat-3 (sonnet)":                 {"furiosa", "sonnet"},
		"2026/12/23 07:12:00 spec_dispatch: refused: gt-abc123: spec lint refused: constraints: no size line":                   {"size", "line"},
		"2026/12/23 07:12:00 landing_worker: gastown: gt-abc123: landed 5e6f7a8b on main (bf78fba6)":                            {"5e6f7a8b", "bf78fba6"},
		"2026/12/23 07:12:00 landing_worker: gastown: red-main: status: main RED at 5e6f7a8b (2 failing)":                       {"5e6f7a8b", "failing"},
		"2026/12/23 07:12:00 landing_worker: gastown: post-land: green at 5e6f7a8b (landed by gt-abc123): make gate passed":     {"make", "gate", "passed"},
		"2026/12/23 07:12:00 sandbox seat end gastown/toast: deleted its sandbox at submission, its bead gt-hook waits to land": {"toast", "deleted", "sandbox", "submission"},
	}
}
