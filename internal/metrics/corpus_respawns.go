package metrics

import (
	"maps"
	"slices"
	"strconv"
)

// buildRespawnsTable is the header and one row per bead the respawn counter
// holds, sorted by bead, with the count as a number. A bead key that is not a
// plain id is left out. An error from ReadRespawns is returned; a missing
// counter file is a header and no rows.
func buildRespawnsTable(env Env) ([]string, []Row, error) {
	counts, err := ReadRespawns(env)
	if err != nil {
		return nil, nil, err
	}
	rows := []Row{}
	for _, bead := range slices.Sorted(maps.Keys(counts)) {
		id := plainCell(bead)
		if id == "" {
			continue
		}
		rows = append(rows, Row{"bead": id, "respawn_count": strconv.Itoa(counts[bead])})
	}
	return []string{"bead", "respawn_count"}, rows, nil
}

// publishCorpusRespawns publishes the respawns table into dir as respawns.csv.
func publishCorpusRespawns(env Env, dir string) error {
	return publishCorpusBuilt(dir, "respawns.csv", func() ([]string, []Row, error) { return buildRespawnsTable(env) })
}
