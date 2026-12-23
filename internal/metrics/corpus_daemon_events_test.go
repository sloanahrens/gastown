package metrics

import (
	"maps"
	"strings"
	"testing"
	"time"
)

// TestCorpusDaemonEventRowOneRowPerForm asserts one row per line of each form: the header's columns, and ts in UTC.
func TestCorpusDaemonEventRowOneRowPerForm(t *testing.T) {
	t.Parallel()
	ts := time.Date(2026, 12, 23, 7, 12, 0, 0, time.Local).UTC().Format(time.RFC3339)
	for line, want := range map[string]Row{
		"2026/12/23 07:12:00 spec_dispatch: dispatched: gt-abc123: slung to gastown/furiosa on seat-3 (sonnet)":                 {"ts": ts, "kind": "slung", "rig": "gastown", "bead": "gt-abc123", "detail": "seat-3"},
		"2026/12/23 07:12:00 spec_dispatch: refused: gt-abc123: spec lint refused: constraints: no size line":                   {"ts": ts, "kind": "refused", "rig": "", "bead": "gt-abc123", "detail": "constraints"},
		"2026/12/23 07:12:00 landing_worker: gastown: gt-abc123: landed 5e6f7a8b on main (bf78fba6)":                            {"ts": ts, "kind": "landed", "rig": "gastown", "bead": "gt-abc123", "detail": ""},
		"2026/12/23 07:12:00 landing_worker: gastown: red-main: status: main RED at 5e6f7a8b (2 failing)":                       {"ts": ts, "kind": "red_main", "rig": "gastown", "bead": "", "detail": "RED"},
		"2026/12/23 07:12:00 landing_worker: gastown: post-land: green at 5e6f7a8b (landed by gt-abc123): make gate passed":     {"ts": ts, "kind": "post_land", "rig": "gastown", "bead": "gt-abc123", "detail": "green"},
		"2026/12/23 07:12:00 sandbox seat end gastown/toast: deleted its sandbox at submission, its bead gt-hook waits to land": {"ts": ts, "kind": "seat_end", "rig": "gastown", "bead": "gt-hook", "detail": ""},
	} {
		if got, ok := daemonEventRow(line); !ok || !maps.Equal(got, want) {
			t.Fatalf("daemonEventRow(%q) = %v, %v; want %v, true", line, got, ok, want)
		}
	}
}

// TestCorpusDaemonEventRowRefusesUnrecognized asserts a line matching no form, or with no leading timestamp, is no row.
func TestCorpusDaemonEventRowRefusesUnrecognized(t *testing.T) {
	t.Parallel()
	for _, line := range []string{"2026/12/23 07:12:00 landing_worker: gastown: tier_sweep: sweep started 5e6f7a8b (bullet)", "spec_dispatch: dispatched: gt-abc123: slung to gastown/furiosa on seat-3 (sonnet)"} {
		if got, ok := daemonEventRow(line); ok {
			t.Fatalf("daemonEventRow(%q) = %v, true; want no row", line, got)
		}
	}
}

// TestCorpusDaemonEventRowKeepsNoFreeText asserts no cell holds a word of the line's free text, only the ids it names.
func TestCorpusDaemonEventRowKeepsNoFreeText(t *testing.T) {
	t.Parallel()
	got, ok := daemonEventRow("2026/12/23 07:12:00 sandbox seat end gastown/toast: deleted its sandbox at submission, its bead gt-hook waits to land")
	if !ok {
		t.Fatalf("daemonEventRow reports no row; want a seat_end row naming gt-hook")
	}
	for col, cell := range got {
		for _, word := range []string{"deleted", "sandbox", "submission", "waits", "land", "toast"} {
			if strings.Contains(cell, word) {
				t.Fatalf("daemonEventRow column %s = %q keeps free text %q; want only the ids the line names", col, cell, word)
			}
		}
	}
}
