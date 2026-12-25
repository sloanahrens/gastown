package metrics

import (
	"context"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestSpecNumbers(t *testing.T) {
	t.Parallel()
	const shaped = "## Size\nChange: at most 90 added lines in 3 files.\n## Gate\n" +
		"go vet ./internal/metrics/... && go test ./internal/metrics/... -run 'SpecNumbers|JoinSpec' -count=1\n"
	tests := []struct {
		name     string
		text     string
		lines    int
		files    int
		gateRuns bool
		ok       bool
	}{
		{"a full shaped text", shaped, 90, 3, true, true},
		{"one added line in one file", "Change: at most 1 added line in 1 file.", 1, 1, false, true},
		{"many added lines in one file", "Change: at most 80 added lines in 1 file.", 80, 1, false, true},
		{"a singular line after a count over 1", "Change: at most 2 added line in 2 files.", 0, 0, false, false},
		{"a singular file after a count over 1", "Change: at most 2 added lines in 2 file.", 0, 0, false, false},
		{"no Change line", "## Size\nOne worker.\n## Gate\ngo test -run 'SpecNumbers'\n", 0, 0, false, false},
		{"a Gate with no -run", "## Size\nChange: at most 5 added lines in 1 files.\n## Gate\ngo test ./internal/x\n", 5, 1, false, true},
		{"a Gate with -run 'X|Y'", "## Size\nChange: at most 5 added lines in 1 files.\n## Gate\ngo test -run 'X|Y' -count=1\n", 5, 1, true, true},
		{"a Gate whose -run is followed by a flag", "## Size\nChange: at most 5 added lines in 1 files.\n## Gate\ngo test -run -count=1\n", 5, 1, false, true},
		{"a -run outside the Gate section", "## Size\nChange: at most 5 added lines in 1 files.\n## Notes\ngo test -run 'X'\n", 5, 1, false, true},
		{"numbers over 999", "Change: at most 1200 added lines in 250 files.", 1200, 250, false, true},
		{"a Change line in another case", "change: at most 5 added lines in 1 files.", 0, 0, false, false},
		{"a number too large to parse", "Change: at most 99999999999999999999999 added lines in 1 files.", 0, 0, false, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lines, files, gateRuns, ok := specNumbers(tc.text)
			if lines != tc.lines || files != tc.files || gateRuns != tc.gateRuns || ok != tc.ok {
				t.Errorf("specNumbers = (%d, %d, %t, %t), want (%d, %d, %t, %t)",
					lines, files, gateRuns, ok, tc.lines, tc.files, tc.gateRuns, tc.ok)
			}
		})
	}
}

func TestJoinSpecAppendsTheSpecCellsFromTheFiledText(t *testing.T) {
	t.Parallel()
	const first = "## Size\nChange: at most 90 added lines in 3 files.\n## Gate\ngo test -run 'SpecNumbers' -count=1"
	changes := []BeadChangeRow{
		{Database: "gt", IssueID: "gt-a", TextUpdateCount: 2, FirstFiledDescription: first},
		{Database: "gt", IssueID: "gt-b", FirstFiledDescription: "no Change line here"},
		{Database: "gt", IssueID: "", FirstFiledDescription: first},
		{Database: "", IssueID: "gt-c", FirstFiledDescription: first},
	}
	input := []Row{
		{"bead": "gt-a", "rig": "gastown"},
		{"bead": "gt-b"},
		{"bead": "gt-none"},
		{"bead": ""},
		{"bead": "gt-c"},
	}
	before := make([]Row, len(input))
	for i := range input {
		before[i] = maps.Clone(input[i])
	}
	header, rows := JoinSpec([]string{"bead", "rig"}, input, changes)
	wantHeader := []string{"bead", "rig", "spec_change_lines", "spec_change_files", "spec_gate_runs"}
	if !slices.Equal(header, wantHeader) {
		t.Errorf("header = %v, want %v", header, wantHeader)
	}
	wantCells := [][]string{
		{"90", "3", "1"}, // a named bead with a Change line
		{"", "", ""},     // a text with no Change line
		{"", "", ""},     // a landing with no change row
		{"", "", ""},     // a landing that names no bead
		{"", "", ""},     // a change row that names no database
	}
	for i, want := range wantCells {
		for j, column := range specColumns {
			if got := rows[i][column]; got != want[j] {
				t.Errorf("row %d %s = %q, want %q", i, column, got, want[j])
			}
		}
	}
	for i := range input {
		if !maps.Equal(input[i], before[i]) {
			t.Errorf("input row %d changed: %v, was %v", i, input[i], before[i])
		}
	}
}

func TestJoinSpecSecondCallDoesNotDuplicateColumns(t *testing.T) {
	t.Parallel()
	changes := []BeadChangeRow{
		{Database: "gt", IssueID: "gt-a", FirstFiledDescription: "Change: at most 2 added lines in 1 files."},
	}
	header, rows := JoinSpec([]string{"bead"}, []Row{{"bead": "gt-a"}}, changes)
	header, rows = JoinSpec(header, rows, changes)
	if err := headerNamesOnceInOrder(header, specColumns); err != nil {
		t.Errorf("header after a second call: %v", err)
	}
	if len(header) != 1+len(specColumns) {
		t.Errorf("header has %d names after a second call, want %d", len(header), 1+len(specColumns))
	}
	if got := rows[0]["spec_change_lines"]; got != "2" {
		t.Errorf("spec_change_lines after a second call = %q, want %q", got, "2")
	}
}

func TestJoinSpecAlwaysAddsTheColumns(t *testing.T) {
	t.Parallel()
	header, rows := JoinSpec([]string{"bead"}, nil, nil)
	if err := headerNamesOnceInOrder(header, specColumns); err != nil {
		t.Errorf("header with no changes: %v", err)
	}
	if len(rows) != 0 {
		t.Errorf("rows with no input = %d, want 0", len(rows))
	}
}

func TestJoinSpecColumnsAreNotExplainOnly(t *testing.T) {
	t.Parallel()
	explain := joinExplainOnlyColumns()
	for _, column := range specColumns {
		if slices.Contains(explain, column) {
			t.Errorf("%s is on the explain-only list, but the spec is known when the bead is filed", column)
		}
	}
}

// TestJoinSpecColumnsPrecedeShapeInRunAnalysis drives RunAnalysis over one
// archive read: the three spec columns sit in the published header before the
// shape columns, and the named landing carries its declared numbers.
func TestJoinSpecColumnsPrecedeShapeInRunAnalysis(t *testing.T) {
	t.Parallel()
	const first = `{"description":"## Size\nChange: at most 90 added lines in 3 files.\n## Gate\ngo test -run 'SpecNumbers' -count=1"}`
	archive := archiveDirWith(t, map[string][]byte{
		"events-gastown-20261102.csv.gz": eventsArchive(t, [][]string{
			archiveRowWithID("1", "gt-a000", "created", "alice", "", `{"title":"t"}`, "2026-10-01T00:00:00Z"),
			archiveRowWithID("2", "gt-a000", "updated", "alice", first, `{"description":"revised"}`, "2026-10-01T00:01:00Z"),
		}),
	})
	town, dayDir := analysisTown(t)
	opts := analysisOptions(town)
	opts.ArchiveDir, opts.ArchiveFS = archiveResolver(archive), func(string) fs.FS { return os.DirFS(archive) }
	env, _ := analysisEnv(t, town, dayDir, nil)
	res, err := RunAnalysis(context.Background(), env, opts)
	if err != nil || !res.Ran {
		t.Fatalf("RunAnalysis = %+v, %v; want a run", res, err)
	}
	f, err := os.Open(filepath.Join(res.Dir, joinedName))
	if err != nil {
		t.Fatalf("joined landings: %v", err)
	}
	defer f.Close()
	header, rows, err := ReadLandings(f)
	if err != nil {
		t.Fatalf("joined landings: %v", err)
	}
	if err := headerNamesOnceInOrder(header, slices.Concat(specColumns, []string{"shape_boxes"})); err != nil {
		t.Errorf("joined header spec columns before shape_boxes: %v", err)
	}
	if len(rows) == 0 {
		t.Fatal("joined landings have no rows")
	}
	for j, want := range []string{"90", "3", "1"} {
		if got := rows[0][specColumns[j]]; got != want {
			t.Errorf("gt-a000 %s = %q, want %q", specColumns[j], got, want)
		}
	}
}
