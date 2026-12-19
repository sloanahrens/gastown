package metrics

import (
	"maps"
	"slices"
	"strconv"
)

var workUsageExplainOnly = []string{"work_cost_usd", "work_wall_s", "work_tool_calls", "work_edits", "work_test_runs", "work_failed_test_runs", "work_sessions"} // read-only list JoinWorkUsage declares.

// JoinWorkUsage appends each landing's seven work cells; rows are copies.
func JoinWorkUsage(header []string, rows []Row, u map[string]WorkUsage) ([]string, []Row) {
	header = slices.Clone(header)
	for _, column := range workUsageExplainOnly {
		if !slices.Contains(header, column) {
			header = append(header, column)
		}
	}
	joined := make([]Row, len(rows))
	for i, row := range rows {
		out := make(Row, len(row)+len(workUsageExplainOnly))
		maps.Copy(out, row)
		cells := make([]string, len(workUsageExplainOnly))
		if v, ok := u[row["bead"]]; ok {
			cells = []string{v.CostUSD, strconv.Itoa(v.WallS), strconv.Itoa(v.ToolCalls), strconv.Itoa(v.Edits), strconv.Itoa(v.TestRuns), strconv.Itoa(v.FailedTestRuns), strconv.Itoa(v.Sessions)}
		}
		for j, column := range workUsageExplainOnly {
			out[column] = cells[j]
		}
		joined[i] = out
	}
	return header, joined
}
