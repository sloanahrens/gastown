package metrics

import "slices"

// joinExplainOnlyColumns returns the read-only explain-only lists the join files declare, concatenated.
func joinExplainOnlyColumns() []string {
	var columns []string // Join files add: columns = append(columns, <list>...)
	columns = append(columns, gateExplainOnly...)
	columns = append(columns, reviewExplainOnly...)
	columns = append(columns, ciFailExplainOnly...)
	columns = append(columns, respawnExplainOnly...)
	columns = append(columns, helpExplainOnly...)
	columns = append(columns, workUsageExplainOnly...)
	return columns
}

// withJoinExplainOnly returns a new slice: explainOnly in order, then each add name absent from it, once and sorted.
func withJoinExplainOnly(explainOnly, add []string) []string {
	out := slices.Clone(explainOnly)
	extra := slices.Sorted(slices.Values(add))
	for _, name := range slices.Compact(extra) {
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}
