package daemon

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/intent"
)

// slungPolecats answers, in name order, the polecats of rig whose intent
// record names a slung bead, whatever its state or hold and whether or not it
// has a directory; an unreadable record is named in the error, others answered.
func slungPolecats(townRoot, rig string) ([]string, error) {
	dir := filepath.Join(constants.TownRuntimePath(townRoot), "agents", rig)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("listing the polecat records of %s: %w", rig, err)
	}
	var names []string
	var bad []error
	for _, entry := range entries {
		stem, isJSON := strings.CutSuffix(entry.Name(), ".json")
		name, isPolecat := strings.CutPrefix(stem, "polecat.")
		if !isJSON || !isPolecat || name == "" || entry.IsDir() {
			continue
		}
		rec, err := intent.ReadPath(filepath.Join(dir, entry.Name()))
		if err != nil {
			bad = append(bad, fmt.Errorf("slung polecat %s/%s: %w", rig, name, err))
			continue
		}
		if rec.SlungBead != "" {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names, errors.Join(bad...)
}
