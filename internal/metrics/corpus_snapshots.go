package metrics

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// buildSnapshotsTable is the snapshots table: one row per snapshot, ts first
// and then every flattened column sorted, empty where a snapshot lacks one. A
// line that does not decode is skipped; a missing log, or one with no
// decodable line, is an error naming the file.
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
		rows[i] = Row{"ts": rec.TS}
		for _, name := range header[1:] {
			rows[i][name] = cells[name]
		}
	}
	return header, rows, nil
}

// publishCorpusSnapshots publishes the snapshots table into dir as snapshots.csv.
// When the table cannot be built, the file a previous run left is removed, so a
// reader finds no table rather than last run's, and the error is returned.
func publishCorpusSnapshots(env Env, dir string) error {
	const name = "snapshots.csv"
	header, rows, err := buildSnapshotsTable(env)
	if err != nil {
		if rmErr := os.Remove(filepath.Join(dir, name)); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
			return fmt.Errorf("%w; the old file could not be removed: %v", err, rmErr)
		}
		return err
	}
	return publishCorpusTable(dir, name, header, rows)
}
