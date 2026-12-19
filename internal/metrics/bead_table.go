package metrics

import (
	"maps"
	"slices"
	"strconv"
)

// beadChangeColumns are the columns JoinBeadChanges appends, in order.
var beadChangeColumns = []string{"chg_created_at", "chg_first_update_at", "chg_closed_at", "chg_claimed_at", "chg_reopened_count", "chg_update_count", "chg_text_update_count", "chg_label_added_count", "chg_label_removed_count", "chg_distinct_actors", "chg_secs_to_first_text"}

// BeadKeys returns the sorted beads of a per-bead table: landed, ci, and
// respawns or helps counts above zero. An empty id is dropped.
func BeadKeys(landed []Row, ci map[string]CIFailures, respawns, helps map[string]int) []string {
	keys := make(map[string]bool)
	for _, row := range landed {
		keys[row["bead"]] = true
	}
	for bead := range ci {
		keys[bead] = true
	}
	for _, counts := range []map[string]int{respawns, helps} {
		for bead, n := range counts {
			if n > 0 {
				keys[bead] = true
			}
		}
	}
	delete(keys, "")
	return slices.Sorted(maps.Keys(keys))
}

// StubRows returns a {"bead": id} row for each key no landed row names, in key order.
func StubRows(keys []string, landed []Row) []Row {
	seen := make(map[string]bool, len(landed))
	for _, row := range landed {
		seen[row["bead"]] = true
	}
	var stubs []Row
	for _, key := range keys {
		if !seen[key] {
			stubs = append(stubs, Row{"bead": key})
		}
	}
	return stubs
}

// buildBeadTable builds the per-bead table: the already-joined landed rows
// then a stub for each bead that never landed, under the joined header, with
// a landed flag after bead and the chg_ columns, and no gate_result text
// column. Input slices are not modified.
func buildBeadTable(inputs joinInputs, header []string, landed []Row, changes []BeadChangeRow) ([]string, []Row) {
	keys := BeadKeys(landed, inputs.ciFails, inputs.respawns, inputs.helps)
	joinedHeader, stubs := inputs.apply(header, StubRows(keys, landed))
	// changes feeds the chg_ columns here; apply reads inputs.changes for JoinSpec and JoinShape.
	header, rows := JoinBeadChanges(joinedHeader, slices.Concat(landed, stubs), changes)
	header = slices.Insert(header, slices.Index(header, "bead")+1, "landed")
	for i, row := range rows {
		row["landed"] = "0"
		if i < len(landed) {
			row["landed"] = "1"
		}
	}
	if at := slices.Index(header, "gate_result"); at >= 0 {
		header = slices.Delete(header, at, at+1)
		for _, row := range rows {
			delete(row, "gate_result")
		}
	}
	return header, rows
}

// JoinBeadChanges always appends the chg_ columns, matched on bead id against
// IssueID. A bead with no change row keeps empty cells, as does
// chg_secs_to_first_text with no first text update. FirstFiledDescription is
// never read. Rows returned are copies.
func JoinBeadChanges(header []string, rows []Row, changes []BeadChangeRow) ([]string, []Row) {
	byIssue := make(map[string]BeadChangeRow, len(changes))
	for _, change := range changes {
		if change.IssueID != "" {
			byIssue[change.IssueID] = change
		}
	}
	header = append(slices.Clone(header), beadChangeColumns...)
	joined := make([]Row, len(rows))
	for i, row := range rows {
		out := make(Row, len(row)+len(beadChangeColumns))
		maps.Copy(out, row)
		for _, column := range beadChangeColumns {
			out[column] = ""
		}
		if change, ok := byIssue[row["bead"]]; ok {
			secs := ""
			if change.SecondsFromCreatedToFirstTextUpdate != nil {
				secs = strconv.Itoa(*change.SecondsFromCreatedToFirstTextUpdate)
			}
			maps.Copy(out, map[string]string{
				"chg_created_at": change.CreatedAt, "chg_first_update_at": change.FirstUpdateAt,
				"chg_closed_at": change.ClosedAt, "chg_claimed_at": change.ClaimedAt,
				"chg_reopened_count": strconv.Itoa(change.ReopenedCount), "chg_update_count": strconv.Itoa(change.UpdateCount),
				"chg_text_update_count": strconv.Itoa(change.TextUpdateCount), "chg_label_added_count": strconv.Itoa(change.LabelAddedCount),
				"chg_label_removed_count": strconv.Itoa(change.LabelRemovedCount), "chg_distinct_actors": strconv.Itoa(change.DistinctActorCount),
				"chg_secs_to_first_text": secs,
			})
		}
		joined[i] = out
	}
	return header, joined
}
