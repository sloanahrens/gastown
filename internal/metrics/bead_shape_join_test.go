package metrics

import (
	"slices"
	"testing"
)

func TestJoinShapeJoinsTheFirstFiledDescription(t *testing.T) {
	t.Parallel()
	// TextUpdateCount records later edits whose text JoinShape never reads.
	first := "## Acceptance\n- [x] a\n## Constraints\n- internal/x.go test"
	changes := []BeadChangeRow{
		{Database: "gt", IssueID: "gt-a", TextUpdateCount: 3, FirstFiledDescription: first},
	}
	header, rows := JoinShape([]string{"bead", "rig"}, []Row{{"bead": "gt-a", "rig": "gastown"}}, changes)
	wantHeader := []string{"bead", "rig", "shape_boxes", "shape_constraints", "shape_chars",
		"shape_files", "shape_packages", "shape_test_mentions"}
	if !slices.Equal(header, wantHeader) {
		t.Errorf("header = %v, want %v", header, wantHeader)
	}
	for i, want := range []string{"1", "1", "57", "1", "1", "1"} {
		if got := rows[0][shapeColumns[i]]; got != want {
			t.Errorf("%s = %q, want %q", shapeColumns[i], got, want)
		}
	}
	unchangedHeader, unchangedRows := JoinShape([]string{"bead"}, []Row{{"bead": "gt-a"}}, nil)
	if _, ok := unchangedRows[0]["shape_boxes"]; ok || len(unchangedHeader) != 1 {
		t.Errorf("no change rows changed the join: header %v, rows %v", unchangedHeader, unchangedRows)
	}
}

func TestJoinShapeLeavesUnjoinedBeadsEmpty(t *testing.T) {
	t.Parallel()
	changes := []BeadChangeRow{
		{Database: "gt", IssueID: "gt-empty", FirstFiledDescription: ""},
		{Database: "gt", IssueID: "", FirstFiledDescription: "x"},
		{Database: "", IssueID: "gt-unknown", FirstFiledDescription: "x"},
	}
	cases := []struct{ name, bead string }{
		{"a landing with no change row", "gt-none"},
		{"a change row with an empty first description", "gt-empty"},
		{"a change row that names no issue id", ""},
		{"a change row that names no database", "gt-unknown"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, rows := JoinShape([]string{"bead"}, []Row{{"bead": tc.bead}}, changes)
			for _, column := range shapeColumns {
				if got := rows[0][column]; got != "" {
					t.Errorf("%s = %q, want an empty cell", column, got)
				}
			}
		})
	}
}
