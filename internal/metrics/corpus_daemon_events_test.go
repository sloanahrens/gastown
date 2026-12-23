package metrics

import (
	"maps"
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
