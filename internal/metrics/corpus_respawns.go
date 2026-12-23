package metrics

import (
	"maps"
	"slices"
	"strconv"
)

// buildRespawnsTable is the header and one row per bead the respawn counter
// holds, sorted by bead, with the count as a number. An error from ReadRespawns
// is returned; a missing counter file is a header and no rows.
func buildRespawnsTable(env Env) ([]string, []Row, error) {
	counts, err := ReadRespawns(env)
	if err != nil {
		return nil, nil, err
	}
	rows := []Row{}
	for _, bead := range slices.Sorted(maps.Keys(counts)) {
		rows = append(rows, Row{"bead": bead, "respawn_count": strconv.Itoa(counts[bead])})
	}
	return []string{"bead", "respawn_count"}, rows, nil
}
