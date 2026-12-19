package metrics

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
)

// ReadRespawns reads <town>/.runtime/bead-respawn-counts.json through env.ReadFile
// and returns each bead's respawn count. A missing file is an empty map, JSON that
// does not parse is an error naming the file, and any other read error is returned
// with the file name.
func ReadRespawns(env Env) (map[string]int, error) {
	path := filepath.Join(env.Town, ".runtime", "bead-respawn-counts.json")
	data, err := env.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]int{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var file struct {
		Beads map[string]struct {
			Count int `json:"count"`
		} `json:"beads"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	counts := make(map[string]int, len(file.Beads))
	for bead, entry := range file.Beads {
		counts[bead] = entry.Count
	}
	return counts, nil
}
