package metrics

import (
	"maps"
	"slices"
	"testing"
)

func TestBeadKeys(t *testing.T) {
	t.Parallel()
	landed := []Row{{"bead": "gt-c"}, {"bead": "gt-a"}, {"bead": ""}}
	ci := map[string]CIFailures{"gt-b": {Lines: 1}, "gt-a": {Lines: 2}}
	respawns := map[string]int{"gt-d": 1, "gt-zero": 0}
	helps := map[string]int{"gt-e": 2, "gt-c": 1}
	want := []string{"gt-a", "gt-b", "gt-c", "gt-d", "gt-e"}
	if got := BeadKeys(landed, ci, respawns, helps); !slices.Equal(got, want) {
		t.Fatalf("BeadKeys = %v, want %v: landed, ci, respawns and helps merged, sorted, de-duplicated, zero counts and empty id dropped", got, want)
	}
}

func TestStubRows(t *testing.T) {
	t.Parallel()
	landed := []Row{{"bead": "gt-b", "pr": "1"}}
	got := StubRows([]string{"gt-c", "gt-b", "gt-a"}, landed)
	want := []Row{{"bead": "gt-c"}, {"bead": "gt-a"}}
	if !slices.EqualFunc(got, want, maps.Equal) {
		t.Fatalf("StubRows = %v, want %v: landed gt-b skipped, key order kept", got, want)
	}
}

func TestJoinBeadChanges(t *testing.T) {
	t.Parallel()
	secs := 90
	changes := []BeadChangeRow{
		{Database: "gt", IssueID: "gt-a", CreatedAt: "2026-12-01", FirstUpdateAt: "2026-12-02", ClosedAt: "2026-12-03", ClaimedAt: "2026-12-02", ReopenedCount: 1, UpdateCount: 4, TextUpdateCount: 2, LabelAddedCount: 3, LabelRemovedCount: 1, DistinctActorCount: 2, SecondsFromCreatedToFirstTextUpdate: &secs, FirstFiledDescription: "SECRET"},
		{Database: "gt", IssueID: "gt-b", CreatedAt: "2026-12-04"},
		{CreatedAt: "orphan"},
	}
	inRows := []Row{{"bead": "gt-a", "pr": "7"}, {"bead": "gt-b"}, {"bead": "gt-none"}, {"bead": ""}}
	header, rows := JoinBeadChanges([]string{"bead", "pr"}, inRows, changes)
	wantHeader := append([]string{"bead", "pr"}, beadChangeColumns...)
	wantA := Row{"bead": "gt-a", "pr": "7", "chg_created_at": "2026-12-01", "chg_first_update_at": "2026-12-02", "chg_closed_at": "2026-12-03", "chg_claimed_at": "2026-12-02", "chg_reopened_count": "1", "chg_update_count": "4", "chg_text_update_count": "2", "chg_label_added_count": "3", "chg_label_removed_count": "1", "chg_distinct_actors": "2", "chg_secs_to_first_text": "90"}
	emptyRow := func(bead string) Row {
		r := Row{"bead": bead}
		for _, column := range beadChangeColumns {
			r[column] = ""
		}
		return r
	}
	if !slices.Equal(header, wantHeader) || !maps.Equal(rows[0], wantA) {
		t.Fatalf("JoinBeadChanges header = %v, row gt-a = %v; want header %v, row %v", header, rows[0], wantHeader, wantA)
	}
	if !maps.Equal(rows[2], emptyRow("gt-none")) || !maps.Equal(rows[3], emptyRow("")) {
		t.Errorf("unnamed bead gt-none and empty id = %v and %v; want every chg_ cell empty", rows[2], rows[3])
	}
	if got := rows[1]["chg_secs_to_first_text"]; got != "" {
		t.Errorf("gt-b with no first text update has chg_secs_to_first_text %q, want empty", got)
	}
	if len(inRows[0]) != 2 || len(inRows[1]) != 1 {
		t.Errorf("JoinBeadChanges changed its input rows: gt-a has %d cells, gt-b has %d, want 2 and 1", len(inRows[0]), len(inRows[1]))
	}
}
