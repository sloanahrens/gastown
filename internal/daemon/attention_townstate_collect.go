package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/steveyegge/gastown/internal/attention"
)

// readTownStateOmitted reads the record under townRoot; none reads as no files. A
// record that cannot be read or parsed, or lists a file with no name or rules, is
// an error (gt-hxe7ua).
func readTownStateOmitted(townRoot string) ([]attention.TownStateOmittedFile, error) {
	path := filepath.Join(townRoot, ".runtime", "attention", "town-state-omitted.json")
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var rec struct {
		Files []attention.TownStateOmittedFile `json:"files"`
	}
	if err == nil {
		err = json.Unmarshal(data, &rec)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if slices.ContainsFunc(rec.Files, func(f attention.TownStateOmittedFile) bool { return f.Name == "" || f.Rules == "" }) {
		return nil, fmt.Errorf("%s: a listed file has no name or no rules", path)
	}
	return rec.Files, nil
}

// collectTownStateOmitted raises one item per listed file; a record that cannot be
// read returns the error, so the tick keeps the items it already had (gt-hxe7ua).
func (s *attentionSources) collectTownStateOmitted(context.Context) ([]attention.Item, error) {
	if s.townStateOmitted == nil {
		return nil, nil
	}
	files, err := s.townStateOmitted()
	if err != nil {
		return nil, err
	}
	return attention.TownStateOmittedItems(files), nil
}
