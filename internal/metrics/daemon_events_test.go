package metrics

import (
	"testing"
	"time"
)

// TestDaemonEventParsesEachForm runs one line of each daemon form through the
// parser and asserts the event it keeps, its time read in the zone given. A line
// with no leading timestamp, or one that matches no form, yields no event.
func TestDaemonEventParsesEachForm(t *testing.T) {
	t.Parallel()
	loc := time.FixedZone("ahead", 2*60*60)
	at := time.Date(2026, 12, 23, 7, 12, 0, 0, loc)
	tests := []struct {
		name, line string
		want       daemonEvent
		ok         bool
	}{
		{name: "slung", line: "2026/12/23 07:12:00 spec_dispatch: dispatched: gt-abc123: slung to gastown/furiosa on seat-3 (sonnet)", want: daemonEvent{At: at, Kind: "slung", Rig: "gastown", Bead: "gt-abc123", Detail: "seat-3"}, ok: true},
		{name: "refused", line: "2026/12/23 07:12:00 spec_dispatch: refused: gt-abc123: spec lint refused: constraints: no size line", want: daemonEvent{At: at, Kind: "refused", Bead: "gt-abc123", Detail: "constraints"}, ok: true},
		{name: "landed", line: "2026/12/23 07:12:00 landing_worker: gastown: gt-abc123: landed 5e6f7a8b on main (bf78fba6)", want: daemonEvent{At: at, Kind: "landed", Rig: "gastown", Bead: "gt-abc123"}, ok: true},
		{name: "red_main", line: "2026/12/23 07:12:00 landing_worker: gastown: red-main: status: main RED at 5e6f7a8b (2 failing)", want: daemonEvent{At: at, Kind: "red_main", Rig: "gastown", Detail: "RED"}, ok: true},
		{name: "post_land", line: "2026/12/23 07:12:00 landing_worker: gastown: post-land: green at 5e6f7a8b (landed by gt-abc123): make gate passed", want: daemonEvent{At: at, Kind: "post_land", Rig: "gastown", Bead: "gt-abc123", Detail: "green"}, ok: true},
		{name: "no leading timestamp", line: "spec_dispatch: dispatched: gt-abc123: slung to gastown/furiosa on seat-3 (sonnet)"},
		{name: "matches no form", line: "2026/12/23 07:12:00 landing_worker: gastown: tier_sweep: sweep started 5e6f7a8b (bullet)"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := parseDaemonEvent(tc.line, loc)
			if ok != tc.ok || got.Kind != tc.want.Kind || got.Rig != tc.want.Rig || got.Bead != tc.want.Bead || got.Detail != tc.want.Detail || got.At.Format(time.RFC3339) != tc.want.At.Format(time.RFC3339) {
				t.Fatalf("parseDaemonEvent(%q) = %+v, %v; want %+v, %v", tc.line, got, ok, tc.want, tc.ok)
			}
		})
	}
}
