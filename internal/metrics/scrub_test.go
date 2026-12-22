package metrics

import (
	"maps"
	"reflect"
	"slices"
	"testing"
)

func TestScrubbedColumn(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]bool{
		"snap_config_seat_models":    true,
		"snap_host_cpu_other_1_name": true,
		"snap_host_cpu_idle_pct":     false,
		"agent_name":                 false,
		"bead":                       false,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := ScrubbedColumn(name); got != want {
				t.Errorf("ScrubbedColumn(%q) = %t, want %t", name, got, want)
			}
		})
	}
}

func TestScrubColumns(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name               string
		header, wantHeader []string
		rows, wantRows     []Row
	}{
		{"drops the scrubbed columns and keeps the rest in order",
			[]string{"bead", "snap_config_seat_models", "snap_host_cpu_other_1_name", "snap_host_cpu_idle_pct"},
			[]string{"bead", "snap_host_cpu_idle_pct"},
			[]Row{{"bead": "gt-1", "snap_config_seat_models": "opus", "snap_host_cpu_other_1_name": "node", "snap_host_cpu_idle_pct": "41"}},
			[]Row{{"bead": "gt-1", "snap_host_cpu_idle_pct": "41"}}},
		{"keeps a header with none of them",
			[]string{"bead", "agent_name"}, []string{"bead", "agent_name"},
			[]Row{{"bead": "gt-1", "agent_name": "mango"}}, []Row{{"bead": "gt-1", "agent_name": "mango"}}},
		{"keeps a snap_host_ column without the _name suffix",
			[]string{"snap_host_cpu_idle_pct"}, []string{"snap_host_cpu_idle_pct"},
			[]Row{{"snap_host_cpu_idle_pct": "41"}}, []Row{{"snap_host_cpu_idle_pct": "41"}}},
		{"keeps a _name column without the snap_host_ prefix",
			[]string{"agent_name"}, []string{"agent_name"},
			[]Row{{"agent_name": "polecat"}}, []Row{{"agent_name": "polecat"}}},
		{"keeps a row key the header does not name",
			[]string{"bead"}, []string{"bead"},
			[]Row{{"bead": "gt-1", "snap_config_extra": "v"}}, []Row{{"bead": "gt-1", "snap_config_extra": "v"}}},
		{"an empty header and no rows",
			[]string{}, []string{}, []Row{}, []Row{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gotHeader, gotRows := ScrubColumns(tc.header, tc.rows)
			if !reflect.DeepEqual(gotHeader, tc.wantHeader) {
				t.Errorf("header = %q, want %q", gotHeader, tc.wantHeader)
			}
			if !reflect.DeepEqual(gotRows, tc.wantRows) {
				t.Errorf("rows = %v, want %v", gotRows, tc.wantRows)
			}
		})
	}
}

func TestScrubColumnsLeavesInputsUnmodified(t *testing.T) {
	t.Parallel()
	header := []string{"bead", "snap_config_seat_models", "snap_host_cpu_other_1_name"}
	rows := []Row{{"bead": "gt-1", "snap_config_seat_models": "opus", "snap_host_cpu_other_1_name": "node"}}
	wantHeader := slices.Clone(header)
	wantRows := []Row{maps.Clone(rows[0])}
	ScrubColumns(header, rows)
	if !reflect.DeepEqual(header, wantHeader) {
		t.Errorf("header changed to %q, want %q", header, wantHeader)
	}
	if !reflect.DeepEqual(rows, wantRows) {
		t.Errorf("rows changed to %v, want %v", rows, wantRows)
	}
}
