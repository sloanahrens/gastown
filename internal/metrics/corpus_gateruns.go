package metrics

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
)

// buildGateRunsTable reads gate_runs.csv from the newest day under
// <town>/.runtime/metrics that holds one, as ReadLandings reads it: the header
// and one Row per gate run. A day without the file is passed over; any other
// failure is an error, never an empty table.
func buildGateRunsTable(env Env) ([]string, []Row, error) {
	root := filepath.Join(env.Town, ".runtime", "metrics")
	if env.ReadDir == nil || env.ReadFile == nil {
		return nil, nil, errors.New("gate runs: Env.ReadDir or Env.ReadFile is unset")
	}
	entries, err := env.ReadDir(root)
	if err != nil {
		return nil, nil, fmt.Errorf("gate runs: list %s: %w", root, err)
	}
	for _, day := range extractDays(entries) {
		path := filepath.Join(root, day, gateRunsName)
		data, err := env.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, nil, fmt.Errorf("gate runs: read %s: %w", path, err)
		}
		header, rows, err := ReadLandings(bytes.NewReader(data))
		if err != nil {
			return nil, nil, fmt.Errorf("gate runs: %s: %w", path, err)
		}
		// A CSV is text from a file, so every cell passes the cell rule. A cell that
		// fails is emptied and its row kept, since a run is keyed by run_id.
		for _, row := range rows {
			for name, cell := range row {
				if name == "ts" {
					row[name] = timeCell(cell)
					continue
				}
				row[name] = plainCell(cell)
			}
		}
		return header, rows, nil
	}
	return nil, nil, fmt.Errorf("gate runs: no day under %s holds %s", root, gateRunsName)
}

// publishCorpusGateRuns publishes the gate runs as gate-runs.csv; a failed build removes the stale file.
func publishCorpusGateRuns(env Env, dir string) error {
	return publishCorpusBuilt(dir, "gate-runs.csv", func() ([]string, []Row, error) { return buildGateRunsTable(env) })
}
