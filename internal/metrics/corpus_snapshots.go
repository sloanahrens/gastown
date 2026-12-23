package metrics

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// buildSnapshotsTable is the snapshots table: one row per snapshot, ts first
// and then every flattened column sorted, empty where a snapshot lacks one. ts
// goes through timeCell and every column through plainCell, so a cell that is
// not an id, number, bool, hash or time is empty. A line that does not decode
// is skipped; a missing log, or one with no decodable line, is an error naming
// the file.
func buildSnapshotsTable(env Env) ([]string, []Row, error) {
	path := SnapshotPath(env.Town)
	data, err := env.ReadFile(path)
	if err != nil {
		return nil, nil, fmt.Errorf("snapshots %s: %w", path, err)
	}
	var recs []Record
	names := map[string]bool{}
	for _, line := range strings.Split(string(data), "\n") {
		var rec Record
		if json.Unmarshal([]byte(line), &rec) == nil {
			recs = append(recs, rec)
			for name := range flattenCells(rec) {
				names[name] = true
			}
		}
	}
	if len(recs) == 0 {
		return nil, nil, fmt.Errorf("snapshots %s: no line decodes as a snapshot", path)
	}
	header := append([]string{"ts"}, slices.Sorted(maps.Keys(names))...)
	rows := make([]Row, len(recs))
	for i, rec := range recs {
		cells := flattenCells(rec)
		rows[i] = Row{"ts": timeCell(rec.TS)}
		for _, name := range header[1:] {
			rows[i][name] = plainCell(cells[name])
		}
	}
	return header, rows, nil
}

// publishCorpusSnapshots publishes the snapshots table into dir as snapshots.csv.
func publishCorpusSnapshots(env Env, dir string) error {
	return publishCorpusBuilt(dir, "snapshots.csv", func() ([]string, []Row, error) { return buildSnapshotsTable(env) })
}
