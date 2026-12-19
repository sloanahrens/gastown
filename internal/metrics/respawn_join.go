package metrics

import (
	"maps"
	"slices"
	"strconv"
)

// respawnExplainOnly is the read-only list JoinRespawns declares.
var respawnExplainOnly = []string{"respawn_count"}

// JoinRespawns appends each landing's bead respawn count, zero when unnamed; rows are copies.
func JoinRespawns(header []string, rows []Row, counts map[string]int) ([]string, []Row) {
	header = slices.Clone(header)
	if !slices.Contains(header, "respawn_count") {
		header = append(header, respawnExplainOnly...)
	}
	joined := make([]Row, len(rows))
	for i, row := range rows {
		joined[i] = maps.Clone(row)
		joined[i]["respawn_count"] = strconv.Itoa(counts[row["bead"]])
	}
	return header, joined
}
