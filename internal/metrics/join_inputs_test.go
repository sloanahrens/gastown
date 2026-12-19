package metrics

import (
	"maps"
	"reflect"
	"slices"
	"testing"
)

func TestJoinInputsApplyAddsEveryJoinColumnInOrder(t *testing.T) {
	t.Parallel()
	columns := []string{"bead", "landed_at"}
	rows := []Row{{"bead": "gt-a", "landed_at": "2026-12-19T10:00:00Z"}}
	header, _, _ := Join(columns, rows, nil, 0)
	got, _ := joinInputs{}.apply(header, rows)
	want := slices.Concat(header, specColumns, shapeColumns, gateExplainOnly, reviewExplainOnly, ciFailExplainOnly, respawnExplainOnly, helpExplainOnly, workUsageExplainOnly)
	if !slices.Equal(got, want) {
		t.Fatalf("apply header = %v, want %v", got, want)
	}
}

func TestJoinInputsApplyJoinsEachBeadByItsOwnID(t *testing.T) {
	t.Parallel()
	in := joinInputs{
		ciFails:  map[string]CIFailures{"gt-b": {Lines: 3}},
		respawns: map[string]int{"gt-a": 1, "gt-b": 4},
		helps:    map[string]int{"gt-b": 2},
	}
	_, rows := in.apply([]string{"bead"}, []Row{{"bead": "gt-a"}, {"bead": "gt-b"}})
	byBead := map[string]Row{}
	for _, row := range rows {
		byBead[row["bead"]] = row
	}
	for _, tc := range []struct{ bead, column, want string }{
		{"gt-a", "respawn_count", "1"}, {"gt-b", "respawn_count", "4"},
		{"gt-a", "ci_fail_lines", "0"}, {"gt-b", "ci_fail_lines", "3"},
		{"gt-a", "help_count", "0"}, {"gt-b", "help_count", "2"},
	} {
		if got := byBead[tc.bead][tc.column]; got != tc.want {
			t.Errorf("%s %s = %q, want %q", tc.bead, tc.column, got, tc.want)
		}
	}
}

func TestJoinInputsApplyLeavesInputsUnmodified(t *testing.T) {
	t.Parallel()
	header := []string{"bead"}
	rows := []Row{{"bead": "gt-a"}}
	wantHeader := slices.Clone(header)
	wantRows := []Row{maps.Clone(rows[0])}
	in := joinInputs{helps: map[string]int{"gt-a": 2}, respawns: map[string]int{"gt-a": 1}}
	in.apply(header, rows)
	if !slices.Equal(header, wantHeader) {
		t.Errorf("apply changed its input header to %v, want %v", header, wantHeader)
	}
	if !reflect.DeepEqual(rows, wantRows) {
		t.Errorf("apply changed its input rows to %v, want %v", rows, wantRows)
	}
}
