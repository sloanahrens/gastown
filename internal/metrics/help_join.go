package metrics

import (
	"maps"
	"slices"
	"strconv"
)

// helpExplainOnly is the read-only list JoinHelps declares.
var helpExplainOnly = []string{"help_count"}

// JoinHelps appends each landing's HELP count, zero when unnamed; rows are copies.
func JoinHelps(header []string, rows []Row, counts map[string]int) ([]string, []Row) {
	header = slices.Clone(header)
	if !slices.Contains(header, "help_count") {
		header = append(header, helpExplainOnly...)
	}
	joined := make([]Row, len(rows))
	for i, row := range rows {
		joined[i] = maps.Clone(row)
		joined[i]["help_count"] = strconv.Itoa(counts[row["bead"]])
	}
	return header, joined
}
