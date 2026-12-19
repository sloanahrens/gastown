package metrics

import (
	"maps"
	"slices"
	"strconv"
)

// ciFailExplainOnly is the read-only list JoinCIFailures declares.
var ciFailExplainOnly = []string{"ci_fail_lines", "ci_fail_tests", "ci_fail_packages", "ci_fail_unparsed"}

// JoinCIFailures appends each landing's gate-failure counts, matched on the bead
// id: a named bead gets its counts and any other gets zeros, since the ledger
// never named it. Rows returned are copies and existing header columns are not
// appended again.
func JoinCIFailures(header []string, rows []Row, f map[string]CIFailures) ([]string, []Row) {
	header = slices.Clone(header)
	for _, column := range ciFailExplainOnly {
		if !slices.Contains(header, column) {
			header = append(header, column)
		}
	}
	joined := make([]Row, len(rows))
	for i, row := range rows {
		out := make(Row, len(row)+len(ciFailExplainOnly))
		maps.Copy(out, row)
		c := f[row["bead"]]
		out["ci_fail_lines"], out["ci_fail_tests"] = strconv.Itoa(c.Lines), strconv.Itoa(c.Tests)
		out["ci_fail_packages"], out["ci_fail_unparsed"] = strconv.Itoa(c.Packages), strconv.Itoa(c.Unparsed)
		joined[i] = out
	}
	return header, joined
}
