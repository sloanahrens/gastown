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

func TestBuildBeadTable(t *testing.T) {
	t.Parallel()
	secs := 30
	changes := []BeadChangeRow{{Database: "gt", IssueID: "gt-c", CreatedAt: "2026-12-01", UpdateCount: 2, SecondsFromCreatedToFirstTextUpdate: &secs}}
	inputs := joinInputs{changes: changes, respawns: map[string]int{"gt-a": 2}, helps: map[string]int{"gt-b": 1}}
	base := []string{"bead", "landed_at", "gate_result"}
	header, landed := inputs.apply(base, []Row{{"bead": "gt-c", "landed_at": "2026-12-19T10:00:00Z", "gate_result": "pass (test exit 0 12s)"}})
	landedBefore := make([]Row, len(landed))
	for i, row := range landed {
		landedBefore[i] = maps.Clone(row)
	}
	changesBefore := slices.Clone(changes)
	respawnsBefore, helpsBefore := maps.Clone(inputs.respawns), maps.Clone(inputs.helps)
	header, rows := buildBeadTable(inputs, header, landed, changes)
	if slices.Contains(header, "gate_result") || slices.Index(header, "landed") != slices.Index(header, "bead")+1 {
		t.Errorf("header = %v, want no gate_result and landed right after bead", header)
	}
	if len(rows) != 3 {
		t.Fatalf("got %d rows, want 3", len(rows))
	}
	for i, want := range []struct{ bead, landed string }{{"gt-c", "1"}, {"gt-a", "0"}, {"gt-b", "0"}} {
		got := rows[i]
		if got["bead"] != want.bead || got["landed"] != want.landed {
			t.Fatalf("row %d bead/landed = %q/%q, want %q/%q", i, got["bead"], got["landed"], want.bead, want.landed)
		}
	}
	if rows[0]["gate_verdict"] != "pass" || rows[0]["gate_s"] != "12" || rows[0]["chg_update_count"] != "2" || rows[0]["chg_secs_to_first_text"] != "30" {
		t.Errorf("landed row lost join columns: %v", rows[0])
	}
	stubCounts := map[string][2]string{"gt-a": {"2", "0"}, "gt-b": {"0", "1"}}
	for _, stub := range rows[1:] {
		want := stubCounts[stub["bead"]]
		if stub["respawn_count"] != want[0] || stub["help_count"] != want[1] || stub["ci_fail_lines"] != "0" {
			t.Errorf("stub %s count columns = respawn %q help %q ci %q, want %q %q 0", stub["bead"], stub["respawn_count"], stub["help_count"], stub["ci_fail_lines"], want[0], want[1])
		}
		for _, column := range []string{"landed_at", "gate_verdict", "gate_s", "chg_update_count"} {
			if stub[column] != "" {
				t.Errorf("stub %s %s = %q, want empty", stub["bead"], column, stub[column])
			}
		}
	}
	if !slices.Equal(base, []string{"bead", "landed_at", "gate_result"}) {
		t.Errorf("input header changed: %v", base)
	}
	if !slices.EqualFunc(landed, landedBefore, maps.Equal) {
		t.Errorf("input landed rows changed: %v, was %v", landed, landedBefore)
	}
	if !slices.Equal(changes, changesBefore) || !maps.Equal(inputs.respawns, respawnsBefore) || !maps.Equal(inputs.helps, helpsBefore) {
		t.Errorf("inputs changed: respawns %v, helps %v, changes %v", inputs.respawns, inputs.helps, changes)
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
